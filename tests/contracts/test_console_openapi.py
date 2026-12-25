"""The console OpenAPI: a closed, authenticated contract for operating the pools."""

import json
import unittest
from pathlib import Path

import yaml

DOC = yaml.safe_load(
    (Path(__file__).resolve().parents[2] / "contracts/console/openapi.yaml").read_text(encoding="utf-8")
)

WRITES = {
    "/v1/blocks": "BlockAdd",
    "/v1/blocks/remove": "BlockRemove",
    "/v1/limits/upsert_rule": "UpsertRule",
    "/v1/limits/remove_rule": "RemoveRule",
    "/v1/grants/set": "GrantSet",
    "/v1/grants/remove": "GrantRemove",
    "/v1/revocations": "RevocationChange",
    "/v1/operation-bans": "OperationBanChange",
    "/v1/pools/rollback": "PoolRollback",
}


class ConsoleOpenAPI(unittest.TestCase):
    def test_paths(self):
        self.assertEqual(
            set(DOC["paths"]),
            {
                "/v1/me",
                "/v1/overview",
                "/v1/requests",
                "/v1/requests/detail",
                "/v1/requests/body",
                "/v1/requests/body/reveal",
                "/v1/stats",
                "/v1/blocks",
                "/v1/blocks/remove",
                "/v1/grants",
                "/v1/grants/set",
                "/v1/grants/remove",
                "/v1/limits",
                "/v1/limits/upsert_rule",
                "/v1/limits/remove_rule",
                "/v1/changes",
                "/v1/roles",
                "/v1/audit",
                "/v1/revocations",
                "/v1/operation-bans",
                "/v1/pools/releases",
                "/v1/pools/release-routes",
                "/v1/pools/release-diff",
                "/v1/pools/fabric",
                "/v1/callers/names",
                "/v1/docs",
                "/v1/limits/usage",
                "/v1/onboarding",
                "/v1/onboarding/clients",
                "/v1/pools/rollback",
            },
        )

    def test_me_carries_an_optional_bounded_environment_label(self):
        schema = DOC["paths"]["/v1/me"]["get"]["responses"]["200"]["content"]["application/json"]["schema"]
        self.assertEqual(schema["required"], ["sub", "role"])
        self.assertEqual(schema["properties"]["environment"]["type"], "string")
        self.assertEqual(schema["properties"]["environment"]["maxLength"], 32)
        self.assertIs(schema["additionalProperties"], False)

    def test_forbidden_may_carry_the_callers_own_sub(self):
        schema = DOC["components"]["responses"]["Forbidden"]["content"]["application/json"]["schema"]
        self.assertEqual(schema["required"], ["error"])
        self.assertEqual(schema["properties"]["sub"]["type"], "string")

    def test_the_server_carries_the_base_path(self):
        self.assertTrue(DOC["servers"][0]["url"].endswith("/ops"))

    def test_every_operation_needs_a_token_and_says_401_and_403(self):
        self.assertEqual(DOC["security"], [{"bearer": []}])
        self.assertEqual(DOC["components"]["securitySchemes"]["bearer"]["scheme"], "bearer")
        for path, item in DOC["paths"].items():
            for method, op in item.items():
                self.assertIn("401", op["responses"], f"{method} {path}")
                self.assertIn("403", op["responses"], f"{method} {path}")

    def test_write_bodies_are_closed_and_require_a_reason(self):
        schemas = DOC["components"]["schemas"]
        for path, name in WRITES.items():
            schema = schemas[name]
            self.assertIs(schema["additionalProperties"], False, name)
            self.assertIn("reason", schema["required"], name)
            self.assertEqual(schema["properties"]["reason"]["maxLength"], 512, name)
            self.assertEqual(schema["properties"]["reason"]["minLength"], 1, name)
            self.assertNotIn("by", schema["properties"], f"{name}: the operator is the token's sub, never a field")
            self.assertIn("415", DOC["paths"][path]["post"]["responses"], path)
        for name in ("Outcome", "RequestResult"):
            self.assertIs(schemas[name]["additionalProperties"], False)
        for table in ("revoked_accounts", "banned_operations"):
            row = schemas["Outcome"]["properties"][table]["items"]
            self.assertIs(row["additionalProperties"], False)

    def test_limits_changes_surface_conflict_and_invalid(self):
        for path in ("/v1/limits/upsert_rule", "/v1/limits/remove_rule"):
            self.assertIn("409", DOC["paths"][path]["post"]["responses"])
            self.assertIn("422", DOC["paths"][path]["post"]["responses"])

    def test_interface_permissions_are_what_the_limiter_writes_and_takes(self):
        import re

        root = Path(__file__).resolve().parents[2]
        schemas = DOC["components"]["schemas"]
        wire = (root / "internal/ingresslimit/adapters/wire/grants.go").read_text(encoding="utf-8")
        start = wire.index("type Grant struct")
        tags = re.findall(r'`json:"([a-z_]+)[,"]', wire[start: wire.index("\n}\n", start)])
        self.assertEqual(set(schemas["Grant"]["properties"]), set(tags))
        self.assertEqual(set(schemas["Grant"]["required"]), set(tags))
        kinds = re.findall(r'Grant(?:Subject|Tenant|Default)\s*=\s*"([a-z]+)"', (root / "internal/ingresslimit/domain/grants.go").read_text(encoding="utf-8"))
        for name in ("Grant", "GrantSet", "GrantRemove"):
            self.assertEqual(schemas[name]["properties"]["kind"]["enum"], kinds, name)
        for path in ("/v1/grants/set", "/v1/grants/remove"):
            for status in ("404", "409", "422"):
                self.assertIn(status, DOC["paths"][path]["post"]["responses"], path)
        limit = int(re.search(r"MaxGrantRoutes\s*=\s*(\d+)", (root / "internal/ingresslimit/domain/grants.go").read_text(encoding="utf-8")).group(1))
        self.assertEqual(schemas["GrantRoutes"]["maxProperties"], limit)

    def test_request_lookup_is_bounded(self):
        params = {p["name"]: p for p in DOC["paths"]["/v1/requests"]["get"]["parameters"]}
        self.assertEqual(params["limit"]["schema"]["maximum"], 200)
        self.assertTrue(params["pool"]["required"])
        self.assertIn("truncated", DOC["components"]["schemas"]["RequestResult"]["required"])

    def test_request_lookup_pages_filters_and_searches(self):
        params = {p["name"]: p for p in DOC["paths"]["/v1/requests"]["get"]["parameters"]}
        for name in ("cursor", "page_size", "class", "q", "limit", "subject", "backend", "route", "no_route", "status", "decision_id", "since", "until"):
            self.assertIn(name, params)
        self.assertEqual(params["page_size"]["schema"]["maximum"], 200)
        self.assertEqual(params["page_size"]["schema"]["default"], 50)
        self.assertEqual(params["q"]["schema"]["maxLength"], 128)
        self.assertEqual(params["class"]["schema"], {"$ref": "#/components/schemas/RequestClass"})
        result = DOC["components"]["schemas"]["RequestResult"]
        for name in ("next_cursor", "scan_limit_reached", "scanned_lines", "missing_days", "truncated"):
            self.assertIn(name, result["properties"])
        self.assertNotIn("next_cursor", result["required"], "no cursor means nothing older")

    def test_request_classes_and_row_fields_are_the_back_ends(self):
        import re

        root = Path(__file__).resolve().parents[2]
        source = (root / "internal/opsconsole/domain/requests.go").read_text(encoding="utf-8")
        in_go = re.findall(r'Class\w+\s*=\s*"([a-z_]+)"', source)
        self.assertEqual(sorted(in_go), sorted(DOC["components"]["schemas"]["RequestClass"]["enum"]))
        self.assertEqual(len(in_go), 5)
        row = DOC["components"]["schemas"]["RequestRow"]
        self.assertIs(row["additionalProperties"], False)
        self.assertEqual(set(row["required"]), set(row["properties"]))
        body = source[source.index("type RequestRow struct"): source.index("type RequestResult struct")]
        self.assertEqual(set(re.findall(r'`json:"([a-z_]+)"`', body)), set(row["properties"]))
        body = source[source.index("type RequestResult struct"): source.index("// ErrBadQuery")]
        names = set(re.findall(r'`json:"([a-z_]+)[,"]', body))
        self.assertEqual(names, set(DOC["components"]["schemas"]["RequestResult"]["properties"]))
        # the rule cases the real back end and the stub both run cover every class
        cases = json.loads((root / "contracts/console/request-rules.json").read_text(encoding="utf-8"))["rows"]
        self.assertEqual({c["class"] for c in cases}, set(in_go))
        self.assertEqual({c["forwarded"] for c in cases}, {"yes", "no", "unknown"})

    def test_stats_is_read_only_bounded_and_closed(self):
        self.assertEqual(set(DOC["paths"]["/v1/stats"]), {"get"})
        params = {p["name"]: p for p in DOC["paths"]["/v1/stats"]["get"]["parameters"]}
        self.assertEqual(set(params), {"pool", "since", "until", "callers", "caller_trend", "routes"})
        self.assertFalse(params["pool"].get("required"))
        self.assertEqual(params["callers"]["schema"]["maximum"], 50)
        report = DOC["components"]["schemas"]["StatsReport"]
        self.assertIs(report["additionalProperties"], False)
        # routes comes only when asked for (routes=true): the overview reads this path twice a minute
        self.assertEqual(set(report["required"]), set(report["properties"]) - {"routes"})
        self.assertEqual(report["properties"]["series"]["maxItems"], 120)
        for name in ("summary", "callers", "routes", "collection"):
            self.assertIs(report["properties"][name]["additionalProperties"], False)
        # the five classes of the summary are the five of the request list
        counts = DOC["components"]["schemas"]["StatsCounts"]
        self.assertEqual(set(counts["properties"]), set(DOC["components"]["schemas"]["RequestClass"]["enum"]))
        # the response fields are the back end's
        import re

        source = (Path(__file__).resolve().parents[2] / "internal/opsconsole/domain/stats.go").read_text(encoding="utf-8")

        def fields(struct):
            body = source[source.index(f"type {struct} struct"):]
            body = body[: body.index("\n}\n")]
            return set(re.findall(r'`json:"([a-z_0-9]+)[,"]', body))

        self.assertEqual(fields("StatsReport"), set(report["properties"]))
        self.assertEqual(fields("StatsSummary"), set(report["properties"]["summary"]["properties"]))
        self.assertEqual(fields("SeriesPoint"), set(report["properties"]["series"]["items"]["properties"]))
        self.assertEqual(fields("PoolInfo"), set(report["properties"]["pools"]["items"]["properties"]))
        self.assertEqual(fields("BackendRow"), set(report["properties"]["backends"]["items"]["properties"]))
        self.assertEqual(fields("CallersBlock"), set(report["properties"]["callers"]["properties"]))
        self.assertEqual(fields("CallerRow"), set(report["properties"]["callers"]["properties"]["items"]["items"]["properties"]))
        self.assertEqual(fields("CallersOther"), set(report["properties"]["callers"]["properties"]["other"]["properties"]))
        routes = report["properties"]["routes"]["properties"]
        self.assertEqual(fields("RoutesBlock"), set(routes))
        self.assertEqual(fields("RouteRow"), set(routes["items"]["items"]["properties"]))
        self.assertEqual(fields("RoutesOther"), set(routes["other"]["properties"]))
        self.assertEqual(fields("CallerTrend"), set(routes["items"]["items"]["properties"]["trend"]["properties"]))
        self.assertEqual(fields("CallerTrend"), set(report["properties"]["callers"]["properties"]["items"]["items"]["properties"]["trend"]["properties"]))
        self.assertEqual(fields("Outcome"), set(DOC["components"]["schemas"]["StatsOutcome"]["properties"]))
        self.assertEqual(fields("Collection"), set(report["properties"]["collection"]["properties"]))

    def test_attention_kinds_are_the_ones_the_back_end_has(self):
        import re

        source = (Path(__file__).resolve().parents[2] / "internal/opsconsole/application/attention.go").read_text(encoding="utf-8")
        in_go = set(re.findall(r'Kind\w+\s+Kind\s*=\s*"([a-z_]+)"', source))
        in_contract = set(DOC["components"]["schemas"]["AttentionItem"]["properties"]["kind"]["enum"])
        self.assertEqual(in_go, in_contract)
        self.assertEqual(
            DOC["components"]["schemas"]["AttentionItem"]["properties"]["severity"]["enum"], ["action", "watch"]
        )

    def test_the_eight_keeper_rules_each_have_a_kind(self):
        import re

        rules = (Path(__file__).resolve().parents[2] / "deploy/compose/idp-gateway-pool.rules.yml").read_text(encoding="utf-8")
        alerts = re.findall(r"alert:\s*(\w+)", rules)
        self.assertEqual(len(alerts), 8)
        source = (Path(__file__).resolve().parents[2] / "internal/opsconsole/application/attention.go").read_text(encoding="utf-8")
        for alert in alerts:
            self.assertIn(alert, source, f"{alert} is not mapped to an attention kind")

    def test_roles_is_read_only_and_closed(self):
        self.assertEqual(set(DOC["paths"]["/v1/roles"]), {"get"})
        schema = DOC["components"]["schemas"]["RoleList"]
        self.assertIs(schema["additionalProperties"], False)
        self.assertEqual(set(schema["properties"]["roles"]["items"]["properties"]), {"sub", "role", "name"})
        self.assertEqual(schema["properties"]["roles"]["items"]["required"], ["sub", "role"])
        self.assertEqual(set(schema["properties"]["former"]["items"]["properties"]), {"sub", "name"})

    def test_change_events_are_closed_and_carry_both_raw_rows(self):
        event = DOC["components"]["schemas"]["ChangeEvent"]
        self.assertIs(event["additionalProperties"], False)
        for field in ("console_record", "limiter_record", "via_console", "result", "operation", "sub", "reason"):
            self.assertIn(field, event["required"])
        self.assertTrue(event["properties"]["console_record"]["nullable"])
        self.assertTrue(event["properties"]["limiter_record"]["nullable"])

    def test_publish_is_absent_and_rollback_is_the_one_pool_write(self):
        # ADR-0032 decision 11 (owner, 2026-12-09) brought the pool rollback into the console; it is the only path with "rollback" in it
        self.assertEqual([p for p in DOC["paths"] if "rollback" in p], ["/v1/pools/rollback"])
        self.assertEqual(set(DOC["paths"]["/v1/pools/rollback"]), {"post"})
        self.assertNotIn("restart", DOC["components"]["schemas"]["PoolRollback"]["properties"], "a rollback with a restart is not offered")
        self.assertEqual(set(DOC["components"]["schemas"]["PoolRollback"]["required"]), {"pool", "to", "expect_current", "reason"})
        for path in DOC["paths"]:
            self.assertNotIn("publish", path)
            self.assertNotIn("/v1/routes", path)
            self.assertNotIn("/admin", path)

    def test_caller_names_and_usage_are_read_only_closed_and_bounded(self):
        for path in ("/v1/callers/names", "/v1/limits/usage"):
            self.assertEqual(set(DOC["paths"][path]), {"get"}, path)
        schemas = DOC["components"]["schemas"]
        for name in ("CallerNames", "CallerName", "LimitUsage", "RuleUsage", "BucketUsage"):
            self.assertIs(schemas[name]["additionalProperties"], False, name)
        self.assertEqual(schemas["CallerNames"]["properties"]["count"]["maximum"], 5000)
        self.assertEqual(schemas["CallerName"]["properties"]["name"]["maxLength"], 128)
        self.assertEqual(schemas["CallerName"]["properties"]["kind"]["enum"], ["internal", "external"])
        self.assertEqual(schemas["RuleUsage"]["properties"]["nearest"]["maxItems"], 50)
        params = {p.get("name"): p for p in DOC["paths"]["/v1/limits/usage"]["get"]["parameters"] if "name" in p}
        self.assertEqual(params["per_rule"]["schema"]["maximum"], 50)
        self.assertIn("404", DOC["paths"]["/v1/limits/usage"]["get"]["responses"])
        self.assertIn("502", DOC["paths"]["/v1/limits/usage"]["get"]["responses"])

    def test_the_caller_list_limits_are_the_back_ends(self):
        import re

        root = Path(__file__).resolve().parents[2]
        go = (root / "internal/opsconsole/domain/callers.go").read_text(encoding="utf-8")
        self.assertEqual(int(re.search(r"MaxCallers\s*=\s*(\d+)", go).group(1)), 5000)
        self.assertEqual(int(re.search(r"MaxCallerText\s*=\s*(\d+)", go).group(1)), 128)
        limiter = (root / "internal/platform/tokenbucket/usage.go").read_text(encoding="utf-8")
        self.assertEqual(int(re.search(r"MaxUsagePerRule\s*=\s*(\d+)", limiter).group(1)), 50)


class PoolDetailReads(unittest.TestCase):
    """ADR-0032 work package 5: the release list, the routes of a release, the difference, the Fabric status."""

    ROOT = Path(__file__).resolve().parents[2]
    PATHS = ("/v1/pools/releases", "/v1/pools/release-routes", "/v1/pools/release-diff", "/v1/pools/fabric")

    def go_tags(self, relative, struct):
        import re

        source = (self.ROOT / relative).read_text(encoding="utf-8")
        start = source.index(f"type {struct} struct")
        body = source[start: source.index("\n}\n", start)]
        return set(re.findall(r'`json:"([a-z_]+)[,"]', body))

    def test_the_four_reads_are_get_only_and_say_502(self):
        for path in self.PATHS:
            self.assertEqual(set(DOC["paths"][path]), {"get"}, path)
            responses = DOC["paths"][path]["get"]["responses"]
            self.assertIn("502", responses, path)
            self.assertIn("400", responses, path)

    def test_the_schemas_have_the_fields_the_back_ends_write(self):
        schemas = DOC["components"]["schemas"]
        pairs = {
            "ReleaseView": ("internal/gatewayconfig/adapters/opsapi/handler.go", "releaseView"),
            "PoolReleases": ("internal/gatewayconfig/adapters/opsapi/handler.go", "listBody"),
            "SnapshotRoute": ("internal/gatewayconfig/domain/routes.go", "SnapshotRoute"),
            "ReleaseRoutes": ("internal/gatewayconfig/adapters/opsapi/handler.go", "routesBody"),
            "RouteChange": ("internal/gatewayconfig/domain/routes.go", "RouteChange"),
            "ReleaseDiff": ("internal/gatewayconfig/adapters/opsapi/handler.go", "diffBody"),
            "FabricIntent": ("internal/fabricpub/adapters/httpapi/ops.go", "opsIntentBody"),
        }
        for name, (relative, struct) in pairs.items():
            self.assertIs(schemas[name]["additionalProperties"], False, name)
            self.assertEqual(set(schemas[name]["properties"]), self.go_tags(relative, struct), name)
        # what the console adds on top of the Fabric adapter's answer
        fabric = set(schemas["FabricStatus"]["properties"])
        self.assertEqual(fabric - {"configured", "connected"}, self.go_tags("internal/fabricpub/adapters/httpapi/ops.go", "opsStatusBody"))
        self.assertEqual(
            set(schemas["FabricStatus"]["properties"]["active_intents"]["items"]["properties"]),
            self.go_tags("internal/fabricpub/adapters/httpapi/ops.go", "opsActiveBody"),
        )
        diff = schemas["ReleaseDiff"]["properties"]["diff"]
        self.assertEqual(set(diff["properties"]), self.go_tags("internal/gatewayconfig/domain/routes.go", "RouteDiff"))

    def test_the_keepers_command_words_and_the_diff_fields_are_the_contracts(self):
        import re

        schemas = DOC["components"]["schemas"]
        fields = re.findall(r'Field\w+\s*=\s*"([a-z]+)"', (self.ROOT / "internal/gatewayconfig/domain/routes.go").read_text(encoding="utf-8"))
        self.assertEqual(set(fields), set(schemas["RouteChange"]["properties"]["fields"]["items"]["enum"]))
        kinds = re.findall(r'Path\w+\s*=\s*"([a-z]+)"', (self.ROOT / "internal/gatewayconfig/domain/routes.go").read_text(encoding="utf-8"))
        self.assertEqual(set(kinds) | {""}, set(schemas["SnapshotRoute"]["properties"]["path_match"]["enum"]))

    def test_not_configured_is_an_answer_not_an_error(self):
        for path in self.PATHS:
            options = DOC["paths"][path]["get"]["responses"]["200"]["content"]["application/json"]["schema"]["oneOf"]
            self.assertIn({"$ref": "#/components/schemas/PoolPortNotConfigured"}, options, path)
        schema = DOC["components"]["schemas"]["PoolPortNotConfigured"]
        self.assertEqual(schema["properties"]["configured"]["enum"], [False])


if __name__ == "__main__":
    unittest.main()
