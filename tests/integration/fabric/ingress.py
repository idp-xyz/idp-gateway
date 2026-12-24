"""Loopback evidence for publishing an application's routes as a whole set into an INGRESS pool through gateway-fabric (ADR-0039).
Not an acceptance pass.

The pool gateway is the locked agentgateway 1.7.0 binary; gateway-fabric stages every candidate in a scratch
container of the locked image, as on a host. There is no front, no limiter and no Gatekeeper: tests/integration/ingress
covers those. The upstream is a TLS stand-in on the loopback. All paths are synthetic.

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

TARGET, OTHER_TARGET = "fabric-target:ingress-test", "fabric-target:ingress-other"
# key -> (hostname, audience). `shop` has hand-written routes and is opened, `hand` is not opened, `big` is opened and has none.
BACKENDS = {"shop": ("shop.idp.test", "shop-api"), "hand": ("hand.idp.test", "hand-api"), "big": ("big.idp.test", "big-api")}
SHOP_AUD, HAND_AUD, BIG_AUD = "shop-api", "hand-api", "big-api"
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
    for audience in (SHOP_AUD, HAND_AUD, BIG_AUD):
        TOKENS[audience] = jwt_encode(
            {"iss": base.ISSUER, "aud": audience, "sub": "caller-1", "tenant_id": "tenant-1", "exp": now + 3600, "nbf": now - 60},
            base.pem_key(sign), algorithm="ES256", headers={"kid": "suite", "typ": "JWT"})


def route(name, backend, path, *methods):
    return {"intent_id": f"gwi-hand-{name}", "route_id": f"hand-{name}", "backend": backend, "logical_path": path,
            "allowed_methods": list(methods), "api_asset_ref": f"apiasset:suite/{backend}/v1", "authz_profile": "public-oidc-jwt-v1",
            "approval_ref": "HAND-0001", "expected_generation": 0, "transport": "HTTP", "policy_bundle_ref": "policy:ingress-standard-v1"}


def pool_base(opened=("shop", "big")):
    def backend(key):
        host, audience = BACKENDS[key]
        out = {"key": key, "backend_service_ref": f"service:suite/{key}-api", "hostname": host, "audiences": [audience],
               "caller_token": "STRIP", "upstream_host": base.UPSTREAM_NAME, "upstream_port": base.UPSTREAM,
               "upstream_tls": "VERIFY_REQUIRED", "route_timeout": "5s", "max_request_body": "1m"}
        if key in opened:
            out["fabric"] = {"path_prefixes": ["/v1"], "methods": ["GET", "HEAD", "POST"]}
        return out
    routes = [route("items-list", "shop", "/v1/items", "GET"), route("items-one", "shop", "/v1/items/{id}", "GET", "POST"),
              route("ping", "hand", "/v1/ping", "GET")]
    # A backend that is neither opened nor named by a route does not compile.
    if "big" not in opened:
        routes.append(route("big-ping", "big", "/v1/ping", "GET"))
    return {
        "traffic_class": "INGRESS",
        "pool": {"name": "ingress-test", "environment": "TEST", "listen_port": base.LISTEN, "bind_address": "127.0.0.1",
                 "admin_addr": f"127.0.0.1:{base.ADMIN}", "stats_addr": f"127.0.0.1:{base.STATS}", "readiness_addr": f"127.0.0.1:{base.READY}",
                 "readback_port": base.READBACK, "publisher_identity": base.PUBLISHER_ID, "tls_dir": "tls",
                 "jwt_issuer": base.ISSUER, "jwks_file": "tls/jwks.json"},
        "backends": [backend(key) for key in BACKENDS],
        "routes": routes,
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
    """run.py's arguments without the ones only an egress pool takes."""
    argv = base.fabric_argv(base.WORK / "unused", base.WORK / "unused")
    out, skip = [], False
    for item in argv:
        if skip:
            skip = False
            continue
        if item in ("--target-id", "--bindings", "--authz-policy-file", "--authz", "--authz-name"):
            skip = True
            continue
        out.append(item)
    return out + list(extra)


def start_fabric():
    base.retire("fabric.log")
    base.wait_quiet((base.FABRIC,))
    proc, log = base.spawn(fabric_argv(), "fabric.log")
    base.wait_listen(proc, log, (base.FABRIC,), seconds=15)


def call(method, path, backend="shop"):
    """The status the pool gives, and how many requests reached the stand-in meanwhile."""
    host, audience = BACKENDS[backend]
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


def entry(path, *methods):
    return {"path": path, "methods": list(methods or ("GET",))}


def set_body(n, generation, routes, backend="shop", ack=(), target=TARGET, **overrides):
    route_set = {"gateway_pool": "ingress-test", "environment": "TEST", "public_hostname": BACKENDS[backend][0],
                 "backend_service_ref": f"service:suite/{backend}-api", "api_asset_ref": f"apiasset:suite/{backend}/v1",
                 "approval_ref": "APPROVAL-0001", "expected_generation": generation, "routes": list(routes)}
    if ack:
        route_set["acknowledged_closures"] = list(ack)
    route_set.update(overrides)
    return {"idempotency_key": f"fabric-op:{backend}:{n:08d}", "release_ref": f"fabric-release:{backend}/{n}", "target_id": target,
            "route_set": route_set}


def post_set(body, backend="shop", cert="fabric-client"):
    status, answer, _raw = base.fabric_request("POST", f"/v1/route-sets/{backend}", json.dumps(body), cert=cert)
    return status, answer


def view(backend="shop"):
    status, answer, _raw = base.fabric_request("GET", f"/v1/route-sets/{backend}/status", timeout=10)
    return status, answer


def target_excerpt(cert="fabric-client"):
    status, answer, _raw = base.fabric_request("GET", "/v1/ingress-target", cert=cert, timeout=10)
    return status, answer


# What GET /v1/ingress-target gives for pool_base(): the two opened backends and their hand-written routes, nothing about the upstreams.
EXCERPT = {"format": "idp-ingress-target/v1", "gateway_pool": "ingress-test", "gateway_environment": "TEST", "backends": [
    {"backend_key": key, "public_hostname": BACKENDS[key][0], "backend_service_ref": f"service:suite/{key}-api", "path_prefixes": ["/v1"],
     "methods": ["GET", "HEAD", "POST"], "handwritten_routes": handwritten}
    for key, handwritten in (("shop", [{"path": "/v1/items", "methods": ["GET"]}, {"path": "/v1/items/{id}", "methods": ["GET", "POST"]}]),
                             ("big", []))]}


def settle(body, backend="shop", seconds=60):
    """The status once the publication `body` has an outcome."""
    end, answer = time.monotonic() + seconds, {}
    while time.monotonic() < end:
        _status, answer = view(backend)
        latest = answer.get("latest") or {}
        if latest.get("idempotency_key") == body["idempotency_key"] and latest.get("state") in ("ACTIVE", "REVOKED", "REJECTED", "FAILED", "PARTIAL", "UNKNOWN"):
            break
        time.sleep(0.05)
    return answer


def publish(results, what, body, backend="shop", want="ACTIVE"):
    status, answer = post_set(body, backend)
    results.check(f"{what}: 202 {'WITHDRAW_REQUESTED' if want == 'REVOKED' else 'DRAFT'}",
                  status == 202 and answer.get("state") == ("WITHDRAW_REQUESTED" if want == "REVOKED" else "DRAFT"))
    if status != 202:
        results.note(what, {"status": status, "answer": answer})
        return {}
    got = settle(body, backend)
    latest = got.get("latest") or {}
    results.check(f"{what}: {want} with equal digests", latest.get("state") == want and bool(latest.get("desired_digest"))
                  and latest.get("desired_digest") == latest.get("observed_digest"))
    return got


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


PING = lambda: call("GET", "/v1/ping", "hand")  # noqa: E731
FIRST = [entry("/v1/items"), entry("/v1/items/{itemId}"), entry("/v1/orders", "POST")]
ACK = ["POST /v1/items/{id}"]
BIG = [entry(path) for i in range(43) for path in (f"/v1/res{i}", f"/v1/res{i}/{{resId}}", f"/v1/res{i}/{{resId}}/parts")]


def rows():
    return {(r["route_id"], tuple(r["allowed_methods"]), r["logical_path"]) for r in base.load_state()["ingress_taken"]["shop"]["routes"]}


def run_suite(results):
    results.case("FI-01", "a hand-written pool: its routes serve, the status says so")
    results.check("GET /v1/items, GET and POST /v1/items/{id}, and the other backend's /v1/ping are 200 and reach the stand-in",
                  [call("GET", "/v1/items"), call("GET", "/v1/items/7"), call("POST", "/v1/items/7"), PING()] == [(200, 1)] * 4)
    results.check("POST /v1/orders is 404 and does not reach it", call("POST", "/v1/orders") == (404, 0))
    status, got = view()
    results.check("status: HANDWRITTEN, two routes, generation 0, latest null",
                  status == 200 and got == {"backend_key": "shop", "generation": 0, "latest": None,
                                            "serving": {"source": "HANDWRITTEN", "release_ref": "", "target_id": "", "route_count": 2}})
    results.check("no status for a backend that is not opened, or unknown", view("hand")[0] == 404 and view("nothing")[0] == 404)
    results.check("the ingress target before any publication: generation 0 and the excerpt of the spec",
                  target_excerpt() == (200, {"generation": 0, "target": EXCERPT}))
    status, answer = target_excerpt(cert="other")
    results.check("another workload's certificate cannot read it: 401", status == 401 and "target" not in answer)
    gateway = base.gateway_pid()

    results.case("FI-02", "the first set replaces the backend's hand-written routes; what it would close must be acknowledged")
    before = base.config_sha()
    status, answer = post_set(set_body(1, 0, FIRST))
    results.check("422 handwritten_route_would_close, naming the hand-written path and method",
                  status == 422 and answer.get("reason") == "handwritten_route_would_close" and answer.get("problem_count") == 1
                  and answer.get("problems") == [{"reason": "handwritten_route_would_close", "path": "/v1/items/{id}", "method": "POST"}])
    results.check("nothing changed", base.config_sha() == before and base.load_state()["generation"] == 0)
    body = set_body(1, 0, FIRST, ack=ACK)  # the refused attempt did not take the key
    with Watch("GET", "/v1/items") as watch, Watch("GET", "/v1/items/7") as item, Watch("GET", "/v1/ping", "hand") as other:
        got = publish(results, "acknowledged", body)
    results.check("serving: FABRIC, this release and target, three routes, generation 1", got.get("generation") == 1 and got.get("serving") ==
                  {"source": "FABRIC", "release_ref": "fabric-release:shop/1", "target_id": TARGET, "route_count": 3})
    results.check("POST /v1/orders is 200; the acknowledged POST /v1/items/7 is 404", call("POST", "/v1/orders") == (200, 1) and call("POST", "/v1/items/7") == (404, 0))
    results.check("routes that stay never failed during the switch, nor did the other backend",
                  all(len(w.statuses) > 20 and set(w.statuses) == {200} for w in (watch, item, other)))
    results.note("requests during the switch", len(watch.statuses) + len(item.statuses) + len(other.statuses))
    results.check("the gateway process is the same one", base.gateway_pid() == gateway)
    results.check("the ingress target after it: the generation moved, the excerpt did not",
                  target_excerpt() == (200, {"generation": 1, "target": EXCERPT}))
    state = base.load_state()
    names = {r[2]: r[0] for r in rows()}
    results.check("the routes of the same shape keep the hand-written names",
                  names["/v1/items"] == "hand-items-list" and names["/v1/items/{itemid}"] == "hand-items-one" and names["/v1/orders"].startswith("shop-v1-orders-"))
    results.check("only this backend is taken over; a finished record keeps no copy of the configuration",
                  list(state["ingress_taken"]) == ["shop"] and all(not r.get("gateway_yaml") and not r.get("new_taken") for r in state["records"]))

    results.case("FI-03", "a second set adds and drops in one publication; replay, and a set that changes nothing")
    second = set_body(2, 1, [entry("/v1/items"), entry("/v1/items/{itemId}"), entry("/v1/invoices", "GET", "HEAD")])
    with Watch("GET", "/v1/items/7") as watch, Watch("GET", "/v1/ping", "hand") as other:
        publish(results, "second set", second)
    results.check("the dropped route is 404, the new one 200", call("POST", "/v1/orders") == (404, 0) and call("GET", "/v1/invoices") == (200, 1))
    results.check("the kept route and the other backend never failed", all(len(w.statuses) > 20 and set(w.statuses) == {200} for w in (watch, other)))
    status, answer = post_set(second)
    results.check("the same request again: the same 202, nothing done", status == 202 and answer.get("state") == "DRAFT" and base.load_state()["generation"] == 2
                  and len(base.load_state()["records"]) == 2)
    status, answer = post_set({**second, "release_ref": "fabric-release:shop/other"})
    results.check("the same key with another body: 409 idempotency_key_reused", status == 409 and answer.get("reason") == "idempotency_key_reused")
    before = base.config_sha()
    same = set_body(3, 2, second["route_set"]["routes"])
    got = publish(results, "a set that changes nothing", same)
    results.check("accepted: serving names the new release, the configuration is byte for byte the same",
                  got.get("serving", {}).get("release_ref") == "fabric-release:shop/3" and got.get("generation") == 3 and base.config_sha() == before)

    results.case("FI-04", "what is wrong is refused, all at once, and nothing changes")
    for label, reason, body, backend in (
        ("another pool", "pool_mismatch", set_body(10, 3, FIRST, gateway_pool="ingress-test-b"), "shop"),
        ("an unknown backend", "backend_unknown", set_body(11, 3, FIRST), "nothing"),
        ("the backend that is not opened", "backend_not_opened_to_fabric", set_body(12, 3, [entry("/v1/a")], backend="hand"), "hand"),
        ("another backend's hostname", "backend_mismatch", set_body(13, 3, FIRST, public_hostname=BACKENDS["hand"][0]), "shop"),
        ("another target's backend", "backend_held_by_another_target", set_body(14, 3, FIRST, target=OTHER_TARGET), "shop"),
        ("a missing member", "schema", {k: v for k, v in set_body(15, 3, FIRST).items() if k != "release_ref"}, "shop"),
    ):
        status, answer = post_set(body, backend)
        results.check(f"{label}: 422 {reason}", status == 422 and answer.get("reason") == reason and answer.get("problem_count") == 1)
        if answer.get("reason") != reason:
            results.note(label, {"status": status, "answer": answer})
    status, answer = post_set(set_body(16, 3, [entry("/admin"), entry("/{x}/users"), entry("/v1/a.{ext}"), entry("/v1/a", "DELETE"),
                                                entry("/v1/b"), entry("/v1/b", "POST")]))
    want = [("path_not_opened", "/admin", ""), ("path_not_opened", "/{x}/users", ""), ("path_not_expressible", "/v1/a.{ext}", ""),
            ("method_not_opened", "/v1/a", "DELETE"), ("duplicate_route", "/v1/b", "")]
    results.check("every problem of one set is listed", status == 422 and answer.get("problem_count") == 5
                  and [(p["reason"], p["path"], p["method"]) for p in answer.get("problems", [])] == want)
    status, answer = post_set(set_body(17, 0, FIRST))
    results.check("a stale generation is 409", status == 409 and answer.get("reason") == "generation_conflict")
    results.check("another workload's certificate is 401", post_set(set_body(18, 3, FIRST), cert="other")[0] == 401)
    status, answer, _raw = base.post_json({"idempotency_key": "pub-single-intent-0001"})
    results.check("POST /v1/route-intents is 422 use_route_sets", status == 422 and answer == {"error": "invalid", "reason": "use_route_sets"})
    results.check("there is no withdrawal", base.fabric_request("POST", "/v1/route-intents/gwi-hand-items-list/withdrawal", "{}")[0] == 404)
    results.check("the configuration and the generation did not change", base.config_sha() == before and base.load_state()["generation"] == 3)

    results.case("FI-05", "an empty set takes the application off the ingress and nothing else; a set brings it back")
    with Watch("GET", "/v1/ping", "hand") as other:
        got = publish(results, "empty set", set_body(4, 3, []), want="REVOKED")
    results.check("serving: NONE, no route", got.get("serving") == {"source": "NONE", "release_ref": "fabric-release:shop/4", "target_id": TARGET, "route_count": 0})
    results.check("every route of the application is 404", [call("GET", p) for p in ("/v1/items", "/v1/items/7", "/v1/invoices")] == [(404, 0)] * 3)
    results.check("the other backend never failed", len(other.statuses) > 20 and set(other.statuses) == {200})
    publish(results, "back to the first set, from another target (an empty set holds nothing)",
            set_body(5, 4, FIRST, target=OTHER_TARGET))
    results.check("its routes serve again", [call("GET", "/v1/items"), call("GET", "/v1/items/7"), call("POST", "/v1/orders")] == [(200, 1)] * 3)

    results.case("FI-06", "restarts: in the middle of a publication, and with the pool's spec changed")
    body = set_body(6, 5, [entry("/v1/items"), entry("/v1/restarted")], target=OTHER_TARGET)
    status, _answer = post_set(body)
    base.retire("fabric.log")  # killed
    interrupted = base.load_state()["records"][-1]["state"]
    changed = pool_base()
    changed["routes"] = [r for r in changed["routes"] if r["backend"] == "hand"] + [route("sneaked", "shop", "/v1/sneaked", "GET")]
    write_base(changed)
    start_fabric()
    base.fabric_request("GET", "/v1/route-sets/shop/status")
    got = settle(body)
    results.note("state when gateway-fabric was killed", interrupted)
    results.check("202, killed before an outcome, and ACTIVE after the restart",
                  status == 202 and interrupted not in ("ACTIVE", "FAILED", "REJECTED") and (got.get("latest") or {}).get("state") == "ACTIVE")
    results.check("the published set is still the set; a route written into the spec by hand is not served",
                  call("GET", "/v1/restarted") == (200, 1) and call("GET", "/v1/sneaked") == (404, 0))

    results.case("FI-07", f"{len(BIG)} routes in one publication")
    with Watch("GET", "/v1/items") as watch, Watch("GET", "/v1/ping", "hand") as other:
        start = time.monotonic()
        got = publish(results, f"{len(BIG)} routes", set_body(1, 6, BIG, backend="big"), backend="big")
        seconds = time.monotonic() - start
    results.note("seconds from POST to ACTIVE", round(seconds, 2))
    base.say(f"    {len(BIG)} routes: {seconds:.2f} s from POST to ACTIVE")
    results.check("route_count is 129", got.get("serving", {}).get("route_count") == 129 == len(BIG))
    paths = [e["path"].replace("{resId}", "42") for e in BIG]
    results.check("every one of them serves", [call("GET", p, "big") for p in paths] == [(200, 1)] * len(BIG))
    results.check("no other backend's request failed meanwhile", all(len(w.statuses) > 20 and set(w.statuses) == {200} for w in (watch, other)))

    results.case("FI-08", "the scope is narrowed in the spec: what is outside closes with the next publication, whichever backend it is for")
    narrowed = pool_base()
    narrowed["backends"][0]["fabric"]["path_prefixes"] = ["/v1/items"]
    write_base(narrowed)
    start_fabric()
    results.check("before it, everything still serves", [call("GET", "/v1/items"), call("GET", "/v1/restarted")] == [(200, 1)] * 2 and view()[1]["serving"]["route_count"] == 2)
    publish(results, "another backend publishes", set_body(2, 7, BIG[:2], backend="big"), backend="big")
    results.check("the route outside is closed, the one inside serves", call("GET", "/v1/restarted") == (404, 0) and call("GET", "/v1/items") == (200, 1))
    serving = view()[1]["serving"]
    results.check("the status counts what really serves, under the same release", serving["route_count"] == 1 and serving["release_ref"] == "fabric-release:shop/6")

    results.case("FI-09", "the scope is taken out of the spec: the backend's hand-written routes serve again")
    closed = pool_base(opened=("big",))
    write_base(closed)
    start_fabric()
    results.check("no status for it any more", view()[0] == 404)
    publish(results, "another backend publishes", set_body(3, 8, BIG[:1], backend="big"), backend="big")
    results.check("the hand-written routes of the closed backend serve, Fabric's do not",
                  call("POST", "/v1/items/7") == (200, 1) and call("GET", "/v1/items") == (200, 1) and call("GET", "/v1/restarted") == (404, 0))
    results.check("its published set is forgotten", list(base.load_state()["ingress_taken"]) == ["big"])

    results.case("FI-10", "gateway-fabric does not start with the wrong flags for its pool")
    for label, argv, text in (
        ("the egress flags with an ingress base", base.fabric_argv(base.WORK / "unused", base.WORK / "unused"), "is an ingress pool: it takes no --bindings"),
        ("--target-id with an ingress base", fabric_argv("--target-id", TARGET), "takes no --target-id. Every publication names its target"),
    ):
        proc = subprocess.run(argv, cwd=base.WORK, env=base.go_env(), capture_output=True, text=True, timeout=20)
        results.check(f"{label}: exit 1 and a plain reason", proc.returncode == 1 and text in proc.stderr)


def run_control(results):
    results.case("control-closed-backend", "FI-02 must fail when the backend is not opened to Fabric in the pool's own spec")
    before = base.config_sha()
    status, answer = post_set(set_body(1, 0, FIRST, ack=ACK))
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
    write_base(pool_base(("shop", "big") if opened else ("big",)))
    base.build("./cmd/gateway-control", base.WORK / "gateway-control")
    base.build("./cmd/gateway-fabric", base.WORK / "gateway-fabric")
    compile_initial()
    start_upstream()
    gateway = base.start_gateway()
    base.wait_listen(gateway, base.WORK / "gateway.log", (base.LISTEN, base.READBACK, base.ADMIN), seconds=15)
    start_fabric()


def main():
    parser = argparse.ArgumentParser(description="Ingress route-set loopback evidence. Not an acceptance pass.")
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
