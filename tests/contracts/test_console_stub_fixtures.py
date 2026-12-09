"""The browser tests' stub back end must not drift from the real console API.

console/tests/stub/fixtures.json holds the fixed answers the stub gives (ADR-0032 decision 13: the stub's shapes
come from the real handlers, not from the test writer). Every top-level field of every 200 answer must be
described in contracts/console/openapi.yaml; a field the contract does not know is the stub inventing something
(the earlier throw-away stub put trace_id on a gateway row, which the real gateway-logd never writes). The
fields of the log rows are checked against the Go struct that writes them.
"""

import json
import re
import unittest
from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parents[2]
DOC = yaml.safe_load((ROOT / "contracts/console/openapi.yaml").read_text(encoding="utf-8"))
FIXTURES = json.loads((ROOT / "console/tests/stub/fixtures.json").read_text(encoding="utf-8"))
ENTRY_GO = (ROOT / "internal/gatewaylogs/domain/entry.go").read_text(encoding="utf-8")
AUDIT_GO = (ROOT / "internal/platform/audit/audit.go")


def resolve(schema):
    while "$ref" in schema:
        node = DOC
        for part in schema["$ref"].lstrip("#/").split("/"):
            node = node[part]
        schema = node
    return schema


def response_schema(path, method):
    ok = DOC["paths"][path][method]["responses"]["200"]
    ok = resolve(ok) if "$ref" in ok else ok
    return resolve(ok["content"]["application/json"]["schema"])


def go_json_names(source):
    return set(re.findall(r'`json:"([a-z_0-9]+)[,"]', source))


class ConsoleStubFixtures(unittest.TestCase):
    def test_every_stub_path_is_in_the_contract(self):
        for path in FIXTURES["get"]:
            self.assertIn("get", DOC["paths"][path], path)
        for path in FIXTURES["post"]:
            self.assertIn("post", DOC["paths"][path], path)
        # and the other way round: every readable or writable path has a fixed answer
        for path, item in DOC["paths"].items():
            if "get" in item:
                self.assertIn(path, FIXTURES["get"], f"no fixture for GET {path}")
            if "post" in item:
                self.assertIn(path, FIXTURES["post"], f"no fixture for POST {path}")

    def test_top_level_fields_of_every_answer_are_in_the_contract(self):
        for method in ("get", "post"):
            for path, body in FIXTURES[method].items():
                schema = response_schema(path, method)
                props = schema.get("properties")
                self.assertIsNotNone(props, f"{method.upper()} {path}: the contract describes no fields")
                for key in body:
                    self.assertIn(key, props, f"{method.upper()} {path}: '{key}' is not in the contract")
                for key in schema.get("required", []):
                    self.assertIn(key, body, f"{method.upper()} {path}: required '{key}' is missing")

    def test_nested_rows_use_only_described_fields_where_the_contract_describes_them(self):
        overview = FIXTURES["get"]["/v1/overview"]
        pool_props = DOC["components"]["schemas"]["PoolOverview"]["properties"]
        for pool in overview["pools"]:
            for key in pool:
                self.assertIn(key, pool_props, f"pool field {key}")
            for key in pool["keeper"]:
                self.assertIn(key, pool_props["keeper"]["properties"], f"keeper field {key}")
            for cert in pool["certificates"]:
                for key in cert:
                    self.assertIn(key, pool_props["certificates"]["items"]["properties"], f"certificate field {key}")
            for key in pool.get("limiter", {}):
                self.assertIn(key, pool_props["limiter"]["properties"], f"limiter field {key}")
        schemas = DOC["components"]["schemas"]
        for block in FIXTURES["get"]["/v1/blocks"]["blocks"]:
            for key in block:
                self.assertIn(key, schemas["Block"]["properties"], f"block field {key}")
        for rule in FIXTURES["get"]["/v1/limits"]["rules"]:
            for key in rule:
                self.assertIn(key, schemas["LimitRule"]["properties"], f"rule field {key}")
        for account in FIXTURES["get"]["/v1/revocations"]["revoked_accounts"]:
            for key in account:
                self.assertIn(key, schemas["Outcome"]["properties"]["revoked_accounts"]["items"]["properties"], key)

    def test_log_rows_only_have_fields_the_real_writer_has(self):
        # gateway-logd's Entry is what is on disk for gateway rows and decision rows alike
        entry = go_json_names(ENTRY_GO)
        rows = FIXTURES["get"]["/v1/requests"]["requests"] + FIXTURES["requests_egress"]
        for row in rows:
            for line in ([row["gateway"]] if row["gateway"] else []) + row["decisions"]:
                for key in line:
                    self.assertIn(key, entry, f"a log row has '{key}', which gateway-logd's Entry does not write")
        # gateway rows carry no trace id (only gateway-authz rows do): guard the exact invention from last time
        for row in rows:
            if row["gateway"]:
                self.assertNotIn("trace_id", row["gateway"])
                # nor a backend: only the limiter's rows have it (found by console/tests/real, 2026-12-09)
                self.assertNotIn("backend", row["gateway"])

    def test_stats_fixture_has_the_contract_shape_and_adds_up(self):
        body = FIXTURES["get"]["/v1/stats"]
        schema = DOC["components"]["schemas"]["StatsReport"]["properties"]

        def check(obj, spec, where):
            if spec.get("type") == "object" and "properties" in spec and isinstance(obj, dict):
                for key in obj:
                    self.assertIn(key, spec["properties"], f"{where}.{key}")
                for key in spec.get("required", []):
                    self.assertIn(key, obj, f"{where}.{key} is required")
                for key, sub in spec["properties"].items():
                    if key in obj and obj[key] is not None:
                        check(obj[key], resolve(sub) if "$ref" in sub else sub, f"{where}.{key}")
            elif spec.get("type") == "array" and isinstance(obj, list):
                for i, item in enumerate(obj):
                    check(item, resolve(spec["items"]) if "$ref" in spec["items"] else spec["items"], f"{where}[{i}]")

        check(body, {"type": "object", "properties": schema, "required": DOC["components"]["schemas"]["StatsReport"]["required"]}, "stats")
        total = body["summary"]["requests"]
        self.assertEqual(sum(body["summary"]["classes"].values()), total)
        self.assertEqual(sum(p["requests"] for p in body["series"] if p["requests"] is not None), total)
        self.assertEqual(sum(b["requests"] for b in body["backends"]), total)
        for p in body["series"]:
            if p["requests"] is not None:
                self.assertEqual(p["ok"] + p["other"], p["requests"])
        self.assertLessEqual(len(body["series"]), 120)
        self.assertEqual(sum(r["count"] for r in body["summary"]["blocked_reasons"]), body["summary"]["classes"]["blocked"] + body["summary"]["classes"]["unauthenticated"])
        self.assertTrue(any(not p["settled"] for p in body["series"]), "the newest minutes are still changing")
        self.assertEqual(body["histogram_edges_ms"], [1, 2, 5, 10, 20, 50, 100, 200, 500, 1000, 2000, 5000, 10000])
        # the edges the stub and the back end use are the same list
        go = (ROOT / "internal/gatewaylogs/domain/stats.go").read_text(encoding="utf-8")
        edges = re.search(r"var HistEdgesMS = \[\]int64\{([^}]*)\}", go).group(1)
        self.assertEqual([int(x) for x in edges.split(",")], body["histogram_edges_ms"])

    def test_audit_rows_only_have_fields_the_real_writer_has(self):
        names = go_json_names(AUDIT_GO.read_text(encoding="utf-8"))
        for record in FIXTURES["get"]["/v1/audit"]["records"]:
            for key in record:
                self.assertIn(key, names, f"an audit record has '{key}', which internal/platform/audit does not write")

    def test_change_records_use_the_real_field_names(self):
        console = go_json_names((ROOT / "internal/opsconsole/domain/audit.go").read_text(encoding="utf-8")) | {"source"}
        limiter = go_json_names((ROOT / "internal/ingresslimit/adapters/filestore/changelog.go").read_text(encoding="utf-8")) | {"source", "pool"}
        for record in FIXTURES["get"]["/v1/changes"]["records"]:
            allowed = console if record["source"] == "console" else limiter
            for key in record:
                self.assertIn(key, allowed, f"{record['source']} change record has '{key}'")

    def test_attention_items_use_the_contract_kinds_and_carry_no_prose(self):
        item_schema = DOC["components"]["schemas"]["AttentionItem"]
        pools = {pool["name"] for pool in FIXTURES["get"]["/v1/overview"]["pools"]}
        order = {"action": 0, "watch": 1}
        previous = None
        for item in FIXTURES["get"]["/v1/overview"]["attention"]:
            for key in item:
                self.assertIn(key, item_schema["properties"], f"attention field {key}")
            for key in item_schema["required"]:
                self.assertIn(key, item, f"attention item lacks {key}")
            self.assertIn(item["kind"], item_schema["properties"]["kind"]["enum"])
            self.assertIn(item["severity"], item_schema["properties"]["severity"]["enum"])
            self.assertIn(item["pool"], pools)
            self.assertTrue(item["kind"].isascii() and item["severity"].isascii(), "kind and severity are names, not prose")
            # action first, then pool name, then kind: the order the back end gives
            key = (order[item["severity"]], item["pool"], item["kind"])
            if previous is not None:
                self.assertLessEqual(previous, key)
            previous = key
        for pool in FIXTURES["get"]["/v1/overview"]["pools"]:
            nearest = pool.get("nearest_certificate")
            if nearest:
                self.assertEqual(
                    nearest, min(({"file": c["file"], "days_left": c["days_left"]} for c in pool["certificates"]), key=lambda c: c["days_left"])
                )

    def test_change_events_are_consistent_with_the_rows_they_merge(self):
        schema = DOC["components"]["schemas"]["ChangeEvent"]
        events = FIXTURES["get"]["/v1/changes"]["events"]
        records = FIXTURES["get"]["/v1/changes"]["records"]
        raw_console = [{k: v for k, v in r.items() if k != "source"} for r in records if r["source"] == "console"]
        raw_limiter = [{k: v for k, v in r.items() if k not in ("source", "pool")} for r in records if r["source"] == "limiter"]
        for event in events:
            for key in event:
                self.assertIn(key, schema["properties"], f"event field {key}")
            for key in schema["required"]:
                self.assertIn(key, event, f"event lacks {key}")
            self.assertIn(event["operation"], schema["properties"]["operation"]["enum"])
            self.assertIn(event["result"], schema["properties"]["result"]["enum"])
            if event["console_record"] is not None:
                self.assertIn(event["console_record"], raw_console)
                self.assertTrue(event["via_console"])
            else:
                self.assertFalse(event["via_console"])
            if event["limiter_record"] is not None:
                self.assertIn(event["limiter_record"], raw_limiter)
                self.assertEqual(event.get("before"), event["limiter_record"].get("before") or None)
                self.assertEqual(event.get("after"), event["limiter_record"].get("after") or None)
            else:
                self.assertNotIn("before", event)
                self.assertNotIn("after", event)
        # every raw row belongs to exactly one event: one thing is one event
        for rows, field in ((raw_console, "console_record"), (raw_limiter, "limiter_record")):
            for row in rows:
                self.assertEqual(sum(1 for e in events if e[field] == row), 1, row)
        # newest first
        times = [e["time"] for e in events]
        self.assertEqual(times, sorted(times, reverse=True))
        # the fixture shows each shape the page must handle
        self.assertTrue(any(e["via_console"] and e["limiter_record"] for e in events), "a merged event")
        self.assertTrue(any(e["result"] == "refused" and "after" not in e for e in events), "a refused one without after")
        self.assertTrue(any(not e["via_console"] for e in events), "a limiter-only one")

    def test_roles_fixture_has_the_listed_shape(self):
        roles = FIXTURES["get"]["/v1/roles"]["roles"]
        self.assertTrue(roles)
        for entry in roles:
            self.assertEqual(set(entry), {"sub", "role"})
            self.assertIn(entry["role"], ("operator", "viewer"))
        self.assertIn(FIXTURES["get"]["/v1/me"]["sub"], [r["sub"] for r in roles])

    def test_the_me_fixture_matches_the_label_rules(self):
        me = FIXTURES["get"]["/v1/me"]
        self.assertLessEqual(len(me["environment"]), DOC["paths"]["/v1/me"]["get"]["responses"]["200"]["content"]["application/json"]["schema"]["properties"]["environment"]["maxLength"])


if __name__ == "__main__":
    unittest.main()
