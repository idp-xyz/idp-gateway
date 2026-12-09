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
    "/v1/revocations": "RevocationChange",
    "/v1/operation-bans": "OperationBanChange",
}


class ConsoleOpenAPI(unittest.TestCase):
    def test_paths(self):
        self.assertEqual(
            set(DOC["paths"]),
            {
                "/v1/me",
                "/v1/overview",
                "/v1/requests",
                "/v1/stats",
                "/v1/blocks",
                "/v1/blocks/remove",
                "/v1/limits",
                "/v1/limits/upsert_rule",
                "/v1/limits/remove_rule",
                "/v1/changes",
                "/v1/roles",
                "/v1/audit",
                "/v1/revocations",
                "/v1/operation-bans",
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

    def test_request_lookup_is_bounded(self):
        params = {p["name"]: p for p in DOC["paths"]["/v1/requests"]["get"]["parameters"]}
        self.assertEqual(params["limit"]["schema"]["maximum"], 200)
        self.assertTrue(params["pool"]["required"])
        self.assertIn("truncated", DOC["components"]["schemas"]["RequestResult"]["required"])

    def test_request_lookup_pages_filters_and_searches(self):
        params = {p["name"]: p for p in DOC["paths"]["/v1/requests"]["get"]["parameters"]}
        for name in ("cursor", "page_size", "class", "q", "limit", "subject", "backend", "status", "decision_id", "since", "until"):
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
        self.assertEqual(set(params), {"pool", "since", "until", "callers"})
        self.assertFalse(params["pool"].get("required"))
        self.assertEqual(params["callers"]["schema"]["maximum"], 50)
        report = DOC["components"]["schemas"]["StatsReport"]
        self.assertIs(report["additionalProperties"], False)
        self.assertEqual(set(report["required"]), set(report["properties"]))
        self.assertEqual(report["properties"]["series"]["maxItems"], 120)
        for name in ("summary", "callers", "collection"):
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
        self.assertEqual(set(schema["properties"]["roles"]["items"]["properties"]), {"sub", "role"})

    def test_change_events_are_closed_and_carry_both_raw_rows(self):
        event = DOC["components"]["schemas"]["ChangeEvent"]
        self.assertIs(event["additionalProperties"], False)
        for field in ("console_record", "limiter_record", "via_console", "result", "operation", "sub", "reason"):
            self.assertIn(field, event["required"])
        self.assertTrue(event["properties"]["console_record"]["nullable"])
        self.assertTrue(event["properties"]["limiter_record"]["nullable"])

    def test_publish_and_rollback_are_absent(self):
        for path in DOC["paths"]:
            self.assertNotIn("rollback", path)
            self.assertNotIn("publish", path)
            self.assertNotIn("/v1/routes", path)
            self.assertNotIn("/admin", path)


if __name__ == "__main__":
    unittest.main()
