"""The ingress compile spec is an input document.

The example is a legal ingress spec, and each route plus the pool and its
backend is a legal INGRESS RouteIntent. This test checks that contract and the
rules the schema can state. It does not run the compiler; the rules a schema
cannot state (unique keys, shapes) are checked on the example here and refused
by the compiler's own tests.
"""
import copy
import json
import re
import unittest
from pathlib import Path

from jsonschema import Draft202012Validator, FormatChecker

R = Path(__file__).resolve().parents[2]
SCHEMA = json.loads((R / "contracts/gateway/ingress-compile-spec.schema.json").read_text(encoding="utf-8"))
EXAMPLE = json.loads((R / "contracts/gateway/ingress-compile-spec.example.json").read_text(encoding="utf-8"))
INTENT = json.loads((R / "contracts/gateway/route-intent.schema.json").read_text(encoding="utf-8"))
FORBIDDEN = {
    "provider_id", "operation_id", "credential_binding_ref", "credential_scheme",
    "provider_account_strategy", "upstream_hostname", "accounts_by_tenant",
}
TEMPLATE = re.compile(r"\{[a-z][a-z0-9_]{0,31}\}")


def errors(doc):
    return list(Draft202012Validator(SCHEMA, format_checker=FormatChecker()).iter_errors(doc))


def shape(path):
    return TEMPLATE.sub("{}", path)


class IngressCompileSpec(unittest.TestCase):
    def test_example_matches_the_schema(self):
        self.assertEqual(errors(EXAMPLE), [])

    def test_example_carries_no_egress_credential_fields(self):
        self.assertFalse(FORBIDDEN & set(EXAMPLE))
        self.assertFalse(FORBIDDEN & set(EXAMPLE["pool"]))
        for backend in EXAMPLE["backends"]:
            self.assertFalse(FORBIDDEN & set(backend))
        for route in EXAMPLE["routes"]:
            self.assertFalse(FORBIDDEN & set(route))

    def test_each_route_is_an_ingress_intent(self):
        pool = EXAMPLE["pool"]
        backends = {b["key"]: b for b in EXAMPLE["backends"]}
        validator = Draft202012Validator(INTENT, format_checker=FormatChecker())
        for route in EXAMPLE["routes"]:
            backend = backends[route["backend"]]
            intent = {
                "intent_id": route["intent_id"],
                "gateway_pool": pool["name"],
                "traffic_class": "INGRESS",
                "environment": pool["environment"],
                "logical_path": route["logical_path"],
                "allowed_methods": route["allowed_methods"],
                "public_hostname": backend["hostname"],
                "backend_service_ref": backend["backend_service_ref"],
                "backend_key": backend["key"],
                "api_asset_ref": route["api_asset_ref"],
                "authz_profile": route["authz_profile"],
                "approval_ref": route["approval_ref"],
                "expected_generation": route["expected_generation"],
                "transport": route["transport"],
                "policy_bundle_ref": route["policy_bundle_ref"],
            }
            self.assertEqual(list(validator.iter_errors(intent)), [])

    def test_only_the_ingress_branch_takes_templates_and_a_backend_key(self):
        validator = Draft202012Validator(INTENT, format_checker=FormatChecker())
        load = lambda name: json.loads((R / "contracts/gateway" / name).read_text(encoding="utf-8"))
        ingress, egress, ai = load("route-intent.ingress.example.json"), load("route-intent.example.json"), load("route-intent.ai.example.json")
        good = lambda doc, **change: not list(validator.iter_errors({**doc, **change}))
        self.assertIn("{", ingress["logical_path"])
        for path in ("/v1/orders", "/v1/orders/", "/v1/{a}/x/{b}"):
            self.assertTrue(good(ingress, logical_path=path), path)
        for path in ("/", "v1", "/v1//x", "/v1/{A}", "/v1/x{a}", "/v1/{a}.json", "/v1/../x", "/v1/%2e"):
            self.assertFalse(good(ingress, logical_path=path), path)
        self.assertFalse(good({k: v for k, v in ingress.items() if k != "backend_key"}))
        for doc in (egress, ai):
            self.assertTrue(good(doc))
            self.assertFalse(good(doc, logical_path="/v1/{a}"))
            self.assertFalse(good(doc, backend_key="shipment"))

    def test_a_backend_opened_to_fabric(self):
        """fabric is the gateway's own bound on what API Fabric may open (ADR-0039)."""
        scope = {"path_prefixes": ["/v1/shipments"], "methods": ["GET", "HEAD"]}
        self.assertEqual(self.mutated(lambda d: d["backends"][0].update(fabric=scope)), [])
        self.assertEqual(self.mutated(lambda d: d["backends"][0].update(fabric={"path_prefixes": ["/"]})), [])
        # routes may be empty only when a backend is opened to Fabric
        self.assertTrue(self.mutated(lambda d: d.update(routes=[])))
        self.assertEqual(self.mutated(lambda d: (d["backends"][0].update(fabric=scope), d.update(routes=[]))), [])
        for wrong in ({}, {"path_prefixes": []}, {"path_prefixes": ["v1"]}, {"path_prefixes": ["/v1/"]}, {"path_prefixes": ["/v1/{id}"]},
                      {"path_prefixes": ["/"], "methods": []}, {"path_prefixes": ["/"], "methods": ["TRACE"]}, {"path_prefixes": ["/"], "note": "x"}):
            self.assertTrue(self.mutated(lambda d: d["backends"][0].update(fabric=wrong)), wrong)

    def test_the_environment_words_are_those_of_the_route_intent(self):
        words = SCHEMA["$defs"]["pool"]["properties"]["environment"]["enum"]
        self.assertEqual(words, INTENT["properties"]["environment"]["enum"])

    def test_example_backends_and_routes_are_consistent(self):
        keys = [b["key"] for b in EXAMPLE["backends"]]
        hosts = [b["hostname"] for b in EXAMPLE["backends"]]
        self.assertEqual(len(keys), len(set(keys)))
        self.assertEqual(len(hosts), len(set(hosts)))
        named = {r["backend"] for r in EXAMPLE["routes"]}
        self.assertEqual(named, set(keys))
        seen = set()
        for route in EXAMPLE["routes"]:
            for method in route["allowed_methods"]:
                key = (route["backend"], method, shape(route["logical_path"]))
                self.assertNotIn(key, seen)
                seen.add(key)
            slots = TEMPLATE.findall(route["logical_path"])
            self.assertEqual(len(slots), len(set(slots)))

    def test_example_covers_both_caller_token_modes_and_an_overlap(self):
        modes = {b.get("caller_token", "STRIP") for b in EXAMPLE["backends"]}
        self.assertEqual(modes, {"STRIP", "PRESERVE"})
        paths = {r["logical_path"] for r in EXAMPLE["routes"]}
        self.assertIn("/v1/orders/{order_id}", paths)
        self.assertIn("/v1/orders/{order_id}/items", paths)

    def mutated(self, change):
        doc = copy.deepcopy(EXAMPLE)
        change(doc)
        return errors(doc)

    def test_old_shape_is_refused(self):
        self.assertTrue(self.mutated(lambda d: d["pool"].update(public_hostname="api.cargopai.example")))
        self.assertTrue(self.mutated(lambda d: d["pool"].update(jwt_audiences=["a"])))
        # 后端的 hostname 原先叫 public_hostname：旧名字当未知字段拒绝，只换名字不改值也一样。
        self.assertTrue(self.mutated(lambda d: d["backends"][0].update(public_hostname="api.cargopai.example")))
        self.assertTrue(self.mutated(lambda d: d["backends"][0].update(public_hostname=d["backends"][0].pop("hostname"))))
        self.assertTrue(self.mutated(lambda d: d.update(backend=d["backends"][0])))
        self.assertTrue(self.mutated(lambda d: d.pop("backends")))

    def test_backend_rules(self):
        def first(**kw):
            return lambda d: d["backends"][0].update(**kw)

        self.assertTrue(self.mutated(first(audiences=[])))
        self.assertTrue(self.mutated(first(audiences=["a", "a"])))
        self.assertTrue(self.mutated(first(audiences=["has space"])))
        self.assertTrue(self.mutated(first(caller_token="KEEP")))
        self.assertTrue(self.mutated(first(key="A")))
        self.assertTrue(self.mutated(first(hostname="not_a_dns_name")))
        self.assertEqual(self.mutated(first(caller_token="STRIP")), [])
        self.assertTrue(self.mutated(lambda d: d["backends"][0].pop("audiences")))
        self.assertTrue(self.mutated(lambda d: d["routes"][0].pop("backend")))
        self.assertTrue(self.mutated(lambda d: d.update(backends=[])))

    def test_max_request_body(self):
        def first(**kw):
            return lambda d: d["backends"][0].update(**kw)

        # 必填，没有默认值：没人选过的上限正是这个字段要消灭的状态。
        self.assertTrue(self.mutated(lambda d: d["backends"][0].pop("max_request_body")))
        for good in ("1k", "512k", "999k", "1m", "4m", "10m", "64m"):
            self.assertEqual(self.mutated(first(max_request_body=good)), [], good)
        # 0 在 nginx 里是不限；g、小数、大写、带空格、超过 64m、1000k（要写 1m）都不收。
        for bad in ("", "0", "0m", "0k", "1", "1g", "65m", "100m", "1000k", "1.5m", "1M", "1 m", " 1m", "-1m", "01m", "m", 1048576, None):
            self.assertTrue(self.mutated(first(max_request_body=bad)), repr(bad))

    def test_example_has_the_limiter_and_frontend_limits(self):
        pool = EXAMPLE["pool"]
        self.assertEqual(set(pool["limiter"]), {"host", "port", "tls_hostname", "timeout"})
        self.assertEqual(set(pool["frontend_limits"]), {"max_concurrent_requests", "max_connections"})
        self.assertIn("examples", pool["notes"])
        # 没有 limiter、没有 frontend_limits 也是合法的规格：这两项可选。
        doc = copy.deepcopy(EXAMPLE)
        del doc["pool"]["limiter"], doc["pool"]["frontend_limits"]
        self.assertEqual(errors(doc), [])

    def test_limiter_rules(self):
        def limiter(**kw):
            return lambda d: d["pool"]["limiter"].update(**kw)

        self.assertEqual(self.mutated(limiter(timeout="2s")), [])
        self.assertTrue(self.mutated(limiter(timeout="500ms")))
        self.assertTrue(self.mutated(limiter(timeout="0s")))
        self.assertTrue(self.mutated(limiter(timeout=1)))
        self.assertTrue(self.mutated(limiter(host="limiter")))
        self.assertTrue(self.mutated(limiter(host="127.0.0.1")))
        self.assertTrue(self.mutated(limiter(tls_hostname="Not_DNS")))
        self.assertTrue(self.mutated(limiter(port=0)))
        self.assertTrue(self.mutated(limiter(port=65536)))
        self.assertTrue(self.mutated(limiter(unknown=1)))
        for name in ("host", "port", "tls_hostname", "timeout"):
            self.assertTrue(self.mutated(lambda d, n=name: d["pool"]["limiter"].pop(n)), name)

    def test_frontend_limits_rules(self):
        def limits(value):
            return lambda d: d["pool"].update(frontend_limits=value)

        self.assertEqual(self.mutated(limits({"max_connections": 1})), [])
        self.assertEqual(self.mutated(limits({"max_concurrent_requests": 1000000})), [])
        self.assertTrue(self.mutated(limits({})))
        self.assertTrue(self.mutated(limits({"max_connections": 0})))
        self.assertTrue(self.mutated(limits({"max_concurrent_requests": 1000001})))
        self.assertTrue(self.mutated(limits({"max_connections": 1.5})))
        self.assertTrue(self.mutated(limits({"max_connections": 5, "unknown": 1})))

    def test_forward_request_headers(self):
        def headers(*names):
            return lambda d: d["backends"][1].update(forward_request_headers=list(names))

        self.assertEqual(self.mutated(headers("idempotency-key", "x-request-source")), [])
        for refused in (
            "authorization", "cookie", "set-cookie", "host", "connection", "keep-alive",
            "proxy-authenticate", "proxy-authorization", "proxy-connection", "te", "trailer",
            "transfer-encoding", "upgrade", "content-length", "forwarded",
            "x-forwarded-for", "x-idp-verified-subject", "x-idp-anything",
            "accept", "content-type", "traceparent", "Upper-Case", "9lives",
        ):
            self.assertTrue(self.mutated(headers(refused)), refused)
        self.assertTrue(self.mutated(headers("idempotency-key", "idempotency-key")))

    def test_logical_path_syntax(self):
        def path(value):
            return lambda d: d["routes"][0].update(logical_path=value)

        for ok in ("/v1/x", "/v1/{id}", "/v1/ship.ments/{id}/items", "/a/{a_1}/{b}", "/api/v1/categories/", "/v1/{id}/"):
            self.assertEqual(self.mutated(path(ok)), [], ok)
        for bad in (
            "/", "v1/x", "/v1/x//", "//v1/x", "/v1//x", "/v1/..", "/v1/.hidden", "/v1/{Id}", "/v1/{1id}",
            "/v1/{}", "/v1/{id", "/v1/a{id}", "/v1/{id}b", "/v1/{" + "a" * 33 + "}", "/v1/a%2Fb", "/v1/a b",
        ):
            self.assertTrue(self.mutated(path(bad)), bad)
