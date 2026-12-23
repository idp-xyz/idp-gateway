"""Loopback evidence for publishing and withdrawing INGRESS routes through gateway-fabric (ADR-0039).
Not an acceptance pass.

The pool gateway is the locked agentgateway 1.7.0 binary; gateway-fabric stages every candidate in a scratch
container of the locked image, as on a host. There is no front, no limiter and no Gatekeeper: tests/integration/ingress
covers those. The upstream is a TLS stand-in on the loopback.

    .venv/bin/python tests/integration/fabric/ingress.py
    .venv/bin/python tests/integration/fabric/ingress.py --control closed-backend

Same ports (27721-27735), temp-directory prefix and container name as run.py: do not run the two at the same time.
"""
import argparse
import atexit
import http.client
import json
import ssl
import subprocess
import tempfile
import threading
import time
from http.server import ThreadingHTTPServer
from pathlib import Path

from cryptography.x509.oid import ExtendedKeyUsageOID
from jwt import encode as jwt_encode

import run as base

TARGET = "fabric-target:ingress-test"
SHOP_HOST, HAND_HOST = "shop.idp.test", "hand.idp.test"
SHOP_AUD, HAND_AUD = "shop-api", "hand-api"
TOKENS = {}
HITS = []
HIT_LOCK = threading.Lock()


def issue_material():
    tls, pki = base.WORK / "tls", base.WORK / "pki"
    tls.mkdir(mode=0o700)
    pki.mkdir(mode=0o700)
    ca_key, ca_cert = base.make_ca("fabric-ingress-ca")
    base.write_cert(tls / "ca.crt", ca_cert)
    server, client = ExtendedKeyUsageOID.SERVER_AUTH, ExtendedKeyUsageOID.CLIENT_AUTH
    for folder, name, eku, dns, uris in (
        (tls, "gateway-readback", server, (base.READBACK_NAME,), ()),
        (tls, "gateway", client, (), (base.GATEWAY_ID,)),
        (pki, "upstream", server, (base.UPSTREAM_NAME,), ()),
        (pki, "fabric", server, (base.FABRIC_NAME,), ()),
        (pki, "publisher", client, (), (base.PUBLISHER_ID,)),
        (pki, "fabric-client", client, (), (base.FABRIC_ID,)),
        (pki, "other", client, (), (base.OTHER_ID,)),
    ):
        key, cert = base.make_leaf(ca_key, ca_cert, name, eku, dns=dns, uris=uris)
        base.write_key(folder / f"{name}.key", key)
        base.write_cert(folder / f"{name}.crt", cert)
    sign = base.new_key()
    numbers = sign.public_key().public_numbers()
    (tls / "jwks.json").write_text(json.dumps({"keys": [{
        "kty": "EC", "crv": "P-256", "kid": "suite", "alg": "ES256", "use": "sig",
        "x": base.b64_coord(numbers.x), "y": base.b64_coord(numbers.y),
    }]}), encoding="utf-8")
    now = int(time.time())
    for audience in (SHOP_AUD, HAND_AUD):
        TOKENS[audience] = jwt_encode(
            {"iss": base.ISSUER, "aud": audience, "sub": "caller-1", "tenant_id": "tenant-1", "exp": now + 3600, "nbf": now - 60},
            base.pem_key(sign), algorithm="ES256", headers={"kid": "suite", "typ": "JWT"})


def route(name, backend, path, *methods):
    return {"intent_id": f"gwi-hand-{name}", "route_id": f"hand-{name}", "backend": backend, "logical_path": path,
            "allowed_methods": list(methods), "api_asset_ref": f"apiasset:suite/{backend}/v1", "authz_profile": "public-oidc-jwt-v1",
            "approval_ref": "HAND-0001", "expected_generation": 0, "transport": "HTTP", "policy_bundle_ref": "policy:ingress-standard-v1"}


def pool_base(opened=True):
    def backend(key, host, audience):
        return {"key": key, "backend_service_ref": f"service:suite/{key}-api", "hostname": host, "audiences": [audience],
                "caller_token": "STRIP", "upstream_host": base.UPSTREAM_NAME, "upstream_port": base.UPSTREAM,
                "upstream_tls": "VERIFY_REQUIRED", "route_timeout": "5s", "max_request_body": "1m"}
    shop, hand = backend("shop", SHOP_HOST, SHOP_AUD), backend("hand", HAND_HOST, HAND_AUD)
    (shop if opened else hand)["fabric"] = {"path_prefixes": ["/v1"], "methods": ["GET", "HEAD", "POST"]}
    return {
        "traffic_class": "INGRESS",
        "pool": {"name": "ingress-test", "environment": "TEST", "listen_port": base.LISTEN, "bind_address": "127.0.0.1",
                 "admin_addr": f"127.0.0.1:{base.ADMIN}", "stats_addr": f"127.0.0.1:{base.STATS}", "readiness_addr": f"127.0.0.1:{base.READY}",
                 "readback_port": base.READBACK, "publisher_identity": base.PUBLISHER_ID, "tls_dir": "tls",
                 "jwt_issuer": base.ISSUER, "jwks_file": "tls/jwks.json"},
        "backends": [shop, hand],
        "routes": [route("items-list", "shop", "/v1/items", "GET"), route("items-one", "shop", "/v1/items/{id}", "GET", "POST"),
                   route("ping", "hand", "/v1/ping", "GET")],
    }


def write_base(document):
    (base.WORK / "pool-base.json").write_text(json.dumps(document, indent=2) + "\n", encoding="utf-8")


def compile_initial():
    proc = subprocess.run(
        [str(base.WORK / "gateway-control"), "compile", "--spec", str(base.WORK / "pool-base.json"),
         "--output-gateway", str(base.WORK / "config" / "config.yaml"), "--output-policy", str(base.WORK / "unused-policy.json"),
         "--agentgateway", str(base.BINARY), "--lock-file", str(base.LOCK)],
        cwd=base.WORK, env=base.go_env(), capture_output=True, text=True)
    if proc.returncode != 0 or json.loads(proc.stdout).get("native_validated") is not True:
        base.die("compile initial failed: " + (proc.stdout + proc.stderr)[-1500:])


def start_upstream():
    class Upstream(base.QuietHandler):
        def do_GET(self):
            self._read()
            with HIT_LOCK:
                HITS.append((self.command, self.path))
            self._send(200, json.dumps({"path": self.path}))
        do_POST = do_GET

    httpd = ThreadingHTTPServer((base.UPSTREAM_IP, base.UPSTREAM), Upstream)
    context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    context.load_cert_chain(base.WORK / "pki" / "upstream.crt", base.WORK / "pki" / "upstream.key")
    httpd.socket = context.wrap_socket(httpd.socket, server_side=True)
    httpd.daemon_threads = True
    threading.Thread(target=httpd.serve_forever, daemon=True).start()
    base.SERVERS.append(httpd)


def fabric_argv(*extra):
    """run.py's arguments without the four that only an egress pool takes."""
    argv = base.fabric_argv(base.WORK / "unused", base.WORK / "unused")
    out, skip = [], False
    for item in argv:
        if skip:
            skip = False
            continue
        if item in ("--bindings", "--authz-policy-file", "--authz", "--authz-name"):
            skip = True
            continue
        out.append(TARGET if item == base.TARGET else item)
    return out + list(extra)


def start_fabric():
    base.retire("fabric.log")
    base.wait_quiet((base.FABRIC,))
    proc, log = base.spawn(fabric_argv(), "fabric.log")
    base.wait_listen(proc, log, (base.FABRIC,), seconds=15)


def call(method, path, host=SHOP_HOST, audience=SHOP_AUD):
    """The status the pool gives, and how many requests reached the stand-in meanwhile."""
    with HIT_LOCK:
        before = len(HITS)
    conn = http.client.HTTPConnection("127.0.0.1", base.LISTEN, timeout=8)
    try:
        conn.request(method, path, headers={"Host": host, "Authorization": "Bearer " + TOKENS[audience]})
        response = conn.getresponse()
        response.read()
        status = response.status
    except OSError as exc:
        status = type(exc).__name__
    finally:
        conn.close()
    with HIT_LOCK:
        return status, len(HITS) - before


def envelope(name, path, methods, generation, attempt=1, **overrides):
    intent = {"intent_id": f"gwi-{name}", "gateway_pool": "ingress-test", "traffic_class": "INGRESS", "environment": "TEST",
              "logical_path": path, "allowed_methods": methods, "public_hostname": SHOP_HOST, "backend_service_ref": "service:suite/shop-api",
              "backend_key": "shop", "api_asset_ref": "apiasset:suite/shop/v1", "authz_profile": "public-oidc-jwt-v1",
              "approval_ref": "APPROVAL-0001", "expected_generation": generation, "transport": "HTTP",
              "policy_bundle_ref": "policy:ingress-standard-v1"}
    intent.update(overrides)
    return {"idempotency_key": f"pub-{name}-{attempt:08d}", "release_ref": f"fabric-release:{name}/{attempt}", "target_id": TARGET, "intent": intent}


def withdraw(intent_id, generation, attempt=1, **overrides):
    body = {"idempotency_key": f"wd-{intent_id}-{attempt:08d}", "release_ref": f"fabric-release:withdraw/{attempt}", "target_id": TARGET,
            "approval_ref": "APPROVAL-0002", "expected_generation": generation, **overrides}
    return base.fabric_request("POST", f"/v1/route-intents/{intent_id}/withdrawal", json.dumps(body))[:2]


def settle(intent_id, want, seconds=60):
    """Wait for `want`: after a withdrawal the last publication's ACTIVE may still be what an early read shows."""
    end = time.monotonic() + seconds
    view = {}
    while time.monotonic() < end:
        _status, view = base.wait_state(intent_id, seconds=10)
        if view.get("state") == want:
            break
        time.sleep(0.2)
    return view


class Watch:
    """Calls one route all the time and keeps every status, so that a gap during a switch is seen."""

    def __init__(self, *args, **kwargs):
        self.args, self.kwargs, self.statuses, self.stop = args, kwargs, [], threading.Event()
        self.thread = threading.Thread(target=self.run, daemon=True)

    def run(self):
        while not self.stop.is_set():
            self.statuses.append(call(*self.args, **self.kwargs)[0])
            time.sleep(0.01)

    def __enter__(self):
        self.thread.start()
        return self

    def __exit__(self, *_exc):
        self.stop.set()
        self.thread.join(10)


def run_suite(results):
    ping = lambda: call("GET", "/v1/ping", HAND_HOST, HAND_AUD)

    results.case("FI-01", "a hand-written pool: its routes serve, a path nobody published is 404")
    results.check("GET /v1/items, GET and POST /v1/items/{id}, and the other backend's /v1/ping are 200 and reach the stand-in",
                  [call("GET", "/v1/items"), call("GET", "/v1/items/7"), call("POST", "/v1/items/7"), ping()] == [(200, 1)] * 4)
    results.check("POST /v1/orders is 404 and does not reach it", call("POST", "/v1/orders") == (404, 0))
    gateway = base.gateway_pid()

    results.case("FI-02", "the first publication opens its route and loses none of the hand-written ones")
    with Watch("GET", "/v1/items") as watch:
        status, accepted, _raw = base.post_json(envelope("orders-create", "/v1/orders", ["POST"], 0))
        view = settle("gwi-orders-create", "ACTIVE")
    results.check("202 DRAFT, then ACTIVE with equal digests", status == 202 and accepted.get("state") == "DRAFT" and view.get("state") == "ACTIVE"
                  and bool(view.get("desired_digest")) and view["desired_digest"] == view.get("observed_digest"))
    results.check("POST /v1/orders is 200, GET /v1/orders is still 404", call("POST", "/v1/orders") == (200, 1) and call("GET", "/v1/orders") == (404, 0))
    results.check("every hand-written route still serves", [call("GET", "/v1/items"), call("GET", "/v1/items/7"), call("POST", "/v1/items/7"), ping()] == [(200, 1)] * 4)
    results.check("no request to a hand-written route failed during the switch", len(watch.statuses) > 20 and set(watch.statuses) == {200})
    results.note("requests during the switch", len(watch.statuses))
    results.check("the gateway process is the same one", base.gateway_pid() == gateway)
    state = base.load_state()
    results.check("the hand-written routes of the opened backend are recorded as taken over",
                  state.get("ingress_taken") == ["shop"] and [r["route_id"] for r in state["ingress_active"] if r.get("handwritten")] == ["hand-items-list", "hand-items-one"])
    results.check("a finished record keeps no copy of the configuration", all(not r.get("gateway_yaml") for r in state["records"]))

    results.case("FI-03", "an intent for a hand-written route takes it over: same path shape, no gap, the method it does not name stays")
    with Watch("GET", "/v1/items/7") as watch:
        status, _accepted, _raw = base.post_json(envelope("items-get", "/v1/items/{item_id}", ["GET"], 1))
        view = settle("gwi-items-get", "ACTIVE")
    results.check("ACTIVE", status == 202 and view.get("state") == "ACTIVE")
    results.check("GET /v1/items/7 never failed while it changed hands", len(watch.statuses) > 20 and set(watch.statuses) == {200})
    results.check("POST /v1/items/7, still hand-written, serves", call("POST", "/v1/items/7") == (200, 1))
    rows = {r["route_id"]: (r["allowed_methods"], bool(r.get("handwritten"))) for r in base.load_state()["ingress_active"]}
    results.check("the active set says who owns what", rows.get("items-get") == (["GET"], False) and rows.get("hand-items-one") == (["POST"], True))

    results.case("FI-04", "what the gateway did not open is refused with 422, and nothing changes")
    before = base.config_sha()
    for label, reason, body in (
        ("a path outside the prefixes", "path_not_opened", envelope("admin", "/admin/users", ["GET"], 2)),
        ("a template in place of the prefix", "path_not_opened", envelope("any", "/{x}/users", ["GET"], 2)),
        ("a method that is not opened", "method_not_opened", envelope("items-del", "/v1/items/{id}", ["DELETE"], 2)),
        ("the backend that is not opened", "backend_not_opened_to_fabric", envelope(
            "ping2", "/v1/ping2", ["GET"], 2, backend_key="hand", public_hostname=HAND_HOST, backend_service_ref="service:suite/hand-api")),
        ("another backend's hostname", "backend_mismatch", envelope("steal", "/v1/steal", ["GET"], 2, public_hostname=HAND_HOST)),
        ("a shape another intent holds", "route_taken_by_another_intent", envelope("items-get-2", "/v1/items/{other}", ["GET"], 2)),
        ("another pool", "pool_mismatch", envelope("elsewhere", "/v1/x", ["GET"], 2, gateway_pool="ingress-test-b")),
        ("an intent without backend_key", "schema", envelope("nokey", "/v1/x", ["GET"], 2, backend_key=None)),
    ):
        if body["intent"].get("backend_key") is None:
            del body["intent"]["backend_key"]
        status, answer, _raw = base.post_json(body)
        results.check(f"{label}: 422 {reason}", status == 422 and answer.get("reason") == reason)
        if answer.get("reason") != reason:
            results.note(label, {"status": status, "answer": answer})
    results.check("a stale generation is 409", base.post_json(envelope("late", "/v1/late", ["GET"], 0))[0] == 409)
    results.check("another workload's certificate is 401", base.fabric_request("POST", "/v1/route-intents/gwi-items-get/withdrawal", "{}", cert="other")[0] == 401)
    results.check("the configuration did not change", base.config_sha() == before)

    results.case("FI-05", "a withdrawal closes the route it names and no other")
    with Watch("GET", "/v1/items/7") as watch:
        status, accepted = withdraw("gwi-orders-create", 2)
        view = settle("gwi-orders-create", "REVOKED")
    results.check("202 WITHDRAW_REQUESTED, then REVOKED", status == 202 and accepted.get("state") == "WITHDRAW_REQUESTED" and view.get("state") == "REVOKED")
    results.check("POST /v1/orders is 404 and does not reach the application", call("POST", "/v1/orders") == (404, 0))
    results.check("the other routes never failed", len(watch.statuses) > 20 and set(watch.statuses) == {200} and ping() == (200, 1))
    results.check("the same request again answers the same and does nothing", withdraw("gwi-orders-create", 2) == (202, accepted) and base.load_state()["generation"] == 3)
    status, answer = withdraw("gwi-orders-create", 3, attempt=2)
    results.check("a second withdrawal is 409 intent_not_active", status == 409 and answer.get("reason") == "intent_not_active")

    results.case("FI-06", "after a restart the published set is still the set, whatever the base's hand-written routes now say")
    changed = pool_base()
    changed["routes"] = [r for r in changed["routes"] if r["backend"] == "hand"] + [route("sneaked", "shop", "/v1/sneaked", "GET")]
    write_base(changed)
    start_fabric()
    status, _accepted, _raw = base.post_json(envelope("orders-create", "/v1/orders", ["POST"], 3, attempt=2))
    view = settle("gwi-orders-create", "ACTIVE")
    results.check("the withdrawn route can be published again", status == 202 and view.get("state") == "ACTIVE" and call("POST", "/v1/orders") == (200, 1))
    results.check("a route written into the base by hand after the take-over is not served", call("GET", "/v1/sneaked") == (404, 0))
    results.check("the routes taken over before still are", [call("GET", "/v1/items"), call("GET", "/v1/items/7"), call("POST", "/v1/items/7"), ping()] == [(200, 1)] * 4)

    results.case("FI-07", "a taken-over hand-written route can be withdrawn too")
    status, _accepted = withdraw("gwi-hand-items-list", 4)
    view = settle("gwi-hand-items-list", "REVOKED")
    results.check("REVOKED, and GET /v1/items is 404 while /v1/items/7 serves",
                  status == 202 and view.get("state") == "REVOKED" and call("GET", "/v1/items") == (404, 0) and call("GET", "/v1/items/7") == (200, 1))

    results.case("FI-08", "gateway-fabric does not start with the wrong flags for its pool")
    proc = subprocess.run(base.fabric_argv(base.WORK / "unused", base.WORK / "unused"), cwd=base.WORK, env=base.go_env(), capture_output=True, text=True, timeout=20)
    results.check("the egress flags with an ingress base: exit 1 and a plain reason", proc.returncode == 1 and "is an ingress pool: it takes no --bindings" in proc.stderr)


def run_control(results):
    results.case("control-closed-backend", "FI-02 must fail when the backend is not opened to Fabric in the pool's own spec")
    before = base.config_sha()
    status, answer, _raw = base.post_json(envelope("orders-create", "/v1/orders", ["POST"], 0))
    results.check("422 backend_not_opened_to_fabric", status == 422 and answer.get("reason") == "backend_not_opened_to_fabric")
    results.check("the route is not open and the configuration did not change", call("POST", "/v1/orders") == (404, 0) and base.config_sha() == before)


def prepare(opened):
    base.scrub_proxy()
    base.ensure_free(base.PORTS)
    base.say("agentgateway sha256 " + base.check_binary())
    base.image_present()
    if base.fabric_containers():
        base.die("a container named idp-gateway-fabric* is there: run.py is running, or was killed")
    base.UPSTREAM_NAME, base.UPSTREAM_IP = base.loopback_name()
    base.WORK = Path(tempfile.mkdtemp(prefix="idp-gateway-fabric-"))
    (base.WORK / "config").mkdir(mode=0o755)
    for name in ("state", "history", "staging-work"):
        base.mkdir0700(base.WORK / name)
    issue_material()
    write_base(pool_base(opened))
    base.build("./cmd/gateway-control", base.WORK / "gateway-control")
    base.build("./cmd/gateway-fabric", base.WORK / "gateway-fabric")
    compile_initial()
    start_upstream()
    gateway = base.start_gateway()
    base.wait_listen(gateway, base.WORK / "gateway.log", (base.LISTEN, base.READBACK, base.ADMIN), seconds=15)
    start_fabric()


def main():
    parser = argparse.ArgumentParser(description="Ingress publication loopback evidence. Not an acceptance pass.")
    parser.add_argument("--control", choices=("closed-backend",), help="negative control; not part of the default run")
    args = parser.parse_args()
    atexit.register(base.cleanup)
    results = base.Results()
    try:
        prepare(opened=args.control != "closed-backend")
        run_control(results) if args.control else run_suite(results)
        if results.failed():
            base.say("fabric log: " + base.tail(base.WORK / "fabric.log"))
            base.say("gateway log: " + base.tail(base.WORK / "gateway.log"))
        passed, total = results.report()
        if results.failed():
            raise SystemExit(1)
        base.say(f"passed {passed}/{total}")
    finally:
        base.cleanup()
        if base.listening_ports(base.PORTS) or base.fabric_containers():
            base.say("something was left behind")
            raise SystemExit(1)


if __name__ == "__main__":
    main()
