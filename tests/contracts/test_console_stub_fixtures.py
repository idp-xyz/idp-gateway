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
POOL_DETAIL_PATHS = {"/v1/pools/releases", "/v1/pools/release-routes", "/v1/pools/release-diff", "/v1/pools/fabric"}


# Paths whose fixed answers sit under their own top-level keys (added after the "get" table, ADR-0032 work package 4).
EXTRA_GET_FIXTURES = {"/v1/callers/names": "callers_names", "/v1/limits/usage": "limits_usage", "/v1/requests/detail": "request_bodies", "/v1/requests/body": "request_body_part", "/v1/docs": "docs", "/v1/onboarding": "onboarding"}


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
            if "get" in item and path in POOL_DETAIL_PATHS:
                continue  # pool_detail answers these (see PoolDetailFixtures)
            if "get" in item:
                self.assertTrue(path in FIXTURES["get"] or path in EXTRA_GET_FIXTURES, f"no fixture for GET {path}")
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

    def test_docs_and_onboarding_fixtures_have_the_contract_shape(self):
        schemas = DOC["components"]["schemas"]
        for body, schema in ((FIXTURES["docs"], schemas["Docs"]), (FIXTURES["docs"]["status"], schemas["DocsStatus"]), (FIXTURES["onboarding"], schemas["OnboardChoices"]),
                             *((t, schemas["OnboardChoices"]["properties"]["tenants"]["items"]) for t in FIXTURES["onboarding"]["tenants"])):
            self.assertEqual(set(body) - set(schema["properties"]), set())
            self.assertEqual(set(schema.get("required", [])) - set(body), set())

    def test_request_bodies_fixture_has_the_contract_shape(self):
        schemas = DOC["components"]["schemas"]
        full = schemas["BodiesFullSide"]
        table = FIXTURES["request_bodies"]
        states = set(schemas["RequestBodies"]["properties"]["state"]["enum"])
        self.assertTrue(table["cases"])
        for rid, case in table["cases"].items():
            self.assertIn(case["state"], states, rid)
            self.assertEqual(case["state"] == "ok", "req" in case and "resp" in case, rid)
            for name in ("req", "resp"):
                if case["state"] != "ok":
                    continue
                side = case[name]
                self.assertEqual(sorted(side), sorted(full["required"]), f"{rid} {name}")
                self.assertIn(side["body_state"], full["properties"]["body_state"]["enum"])
                self.assertIn(side["headers_state"], full["properties"]["headers_state"]["enum"])
                self.assertEqual(side["body"] is not None, side["body_state"] == "recorded", f"{rid} {name}: body only when recorded")
                if side["body_truncated"]:
                    self.assertGreater(side["body_size"], len(side["body"].encode()), f"{rid} {name}: truncated must be shorter")
                if side["why"] is not None:
                    self.assertIn(side["why"], full["properties"]["why"]["enum"])
                if side["body_state"] == "not_recorded" or side["headers_state"] == "not_recorded":
                    self.assertIsNotNone(side["why"], f"{rid} {name}: not recorded needs a why")
                for item in side["masked"]:
                    self.assertEqual(sorted(item), ["name", "value"])
        # every row points at a case of its own pool, and the row has a gateway line (only that line has a req_id)
        for pool, rows in table["rows"].items():
            source = FIXTURES["get"]["/v1/requests"]["requests"] if pool == "ingress" else FIXTURES["requests_egress"]
            for index, rid in rows.items():
                self.assertEqual(table["cases"][rid]["pool"], pool)
                self.assertIsNotNone(source[int(index)]["gateway"], f"{pool} row {index}")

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
        for part in ("passed", "denied", "unrouted", "unchecked"):
            self.assertEqual(sum(b["outcome"][part] for b in body["backends"]), body["summary"]["outcome"][part])
        self.assertEqual(sum(body["summary"]["outcome"].values()), total)
        self.assertEqual(body["summary"]["outcome"]["denied"], body["summary"]["classes"]["blocked"] + body["summary"]["classes"]["unauthenticated"])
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
        self.assertEqual(FIXTURES["get"]["/v1/changes"]["total"], len(events))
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
            self.assertEqual(set(entry) - {"name"}, {"sub", "role"})
            self.assertIn(entry["role"], ("operator", "viewer"))
        # one with a name and one without: the page has to show both
        self.assertEqual({"name" in entry for entry in roles}, {True, False})
        for entry in FIXTURES["get"]["/v1/roles"]["former"]:
            self.assertEqual(set(entry), {"sub", "name"})
            self.assertNotIn(entry["sub"], [r["sub"] for r in roles])
        self.assertIn(FIXTURES["get"]["/v1/me"]["sub"], [r["sub"] for r in roles])

    def test_the_me_fixture_matches_the_label_rules(self):
        me = FIXTURES["get"]["/v1/me"]
        self.assertLessEqual(len(me["environment"]), DOC["paths"]["/v1/me"]["get"]["responses"]["200"]["content"]["application/json"]["schema"]["properties"]["environment"]["maxLength"])

    # ---- ADR-0032 work package 4: caller names and limiter usage ----

    def check_closed(self, schema_name, body, where):
        schema = DOC["components"]["schemas"][schema_name]
        for key in body:
            self.assertIn(key, schema["properties"], f"{where}: '{key}' is not in {schema_name}")
        for key in schema.get("required", []):
            self.assertIn(key, body, f"{where}: required '{key}' is missing from {schema_name}")

    def test_caller_names_fixtures_follow_the_contract_and_the_handler(self):
        states = FIXTURES["callers_names"]
        self.assertEqual(set(states), {"ok", "stale", "unreadable", "not_configured"})
        enum = DOC["components"]["schemas"]["CallerNames"]["properties"]["status"]["enum"]
        go = (ROOT / "internal/opsconsole/domain/callers.go").read_text(encoding="utf-8")
        self.assertEqual(set(re.findall(r'Callers\w+\s*=\s*"([a-z_]+)"', go)), set(enum))
        for name, body in states.items():
            self.check_closed("CallerNames", body, name)
            self.assertEqual(body["status"], name)
            self.assertEqual(body["count"], len(body["callers"]))
            for caller in body["callers"]:
                self.check_closed("CallerName", caller, name)
                self.assertIn(caller["kind"], ("internal", "external"))
        self.assertNotIn("error", states["ok"])
        self.assertTrue(states["stale"]["error"] and states["stale"]["loaded_at"] and states["stale"]["callers"])
        self.assertEqual(states["unreadable"]["callers"], [])
        self.assertNotIn("/", states["stale"]["error"].replace("looking for", ""), "the reason carries no path")
        # the list has both kinds and leaves out subjects that the request fixtures mention
        kinds = {c["kind"] for c in states["ok"]["callers"]}
        self.assertEqual(kinds, {"internal", "external"})
        listed = {c["subject"] for c in states["ok"]["callers"]}
        seen = set()
        for row in FIXTURES["get"]["/v1/requests"]["requests"]:
            for line in [row["gateway"]] + row["decisions"]:
                if line and line.get("subject"):
                    seen.add(line["subject"])
        self.assertTrue(seen - listed, "some subject in the requests is missing from the names")
        self.assertTrue(seen & listed, "some subject in the requests is on the names list")

    def test_usage_fixture_follows_the_contract_and_the_limits_fixture(self):
        usage = FIXTURES["limits_usage"]
        self.check_closed("LimitUsage", usage, "usage")
        table = FIXTURES["get"]["/v1/limits"]
        self.assertEqual(usage["version"], table["version"])
        by_id = {r["id"]: r for r in table["rules"]}
        self.assertEqual({r["rule_id"] for r in usage["rules"]}, set(by_id))
        for rule in usage["rules"]:
            self.check_closed("RuleUsage", rule, rule["rule_id"])
            spec = by_id[rule["rule_id"]]
            for key in ("max_requests", "window_seconds", "key_dimensions"):
                self.assertEqual(rule[key], spec[key])
            self.assertEqual(rule.get("burst"), spec.get("burst"))
            capacity = spec.get("burst") or spec["max_requests"]
            rate = spec["max_requests"] / spec["window_seconds"]
            self.assertLessEqual(len(rule["nearest"]), rule["buckets"])
            remaining = [b["remaining"] for b in rule["nearest"]]
            self.assertEqual(remaining, sorted(remaining), "fewest remaining first")
            for bucket in rule["nearest"]:
                self.check_closed("BucketUsage", bucket, rule["rule_id"])
                self.assertEqual(set(bucket["key"]), set(spec["key_dimensions"]))
                self.assertEqual(bucket["capacity"], capacity)
                self.assertLessEqual(bucket["remaining"], capacity)
                self.assertAlmostEqual(bucket["seconds_to_full"], (capacity - bucket["remaining"]) / rate, places=3)
        all_buckets = [b for r in usage["rules"] for b in r["nearest"]]
        self.assertTrue(any(b["remaining"] == 0 for b in all_buckets), "one bucket has just been emptied")
        self.assertTrue(any(0 < b["remaining"] <= 0.05 * b["capacity"] for b in all_buckets), "one bucket is nearly at its limit")

    def test_usage_fixture_matches_what_the_limiter_writes(self):
        go = (ROOT / "internal/ingresslimit/adapters/httpapi/usage.go").read_text(encoding="utf-8")
        for key in DOC["components"]["schemas"]["BucketUsage"]["properties"]:
            self.assertIn(f'"{key}"', go)
        for key in DOC["components"]["schemas"]["RuleUsage"]["properties"]:
            self.assertIn(f'"{key}"', go)


class PoolDetailFixtures(unittest.TestCase):
    """ADR-0032 work package 5: the pool page's fixed answers keep to the contract and the real writers' words."""

    DETAIL = FIXTURES["pool_detail"]
    SCHEMAS = DOC["components"]["schemas"]

    def test_the_four_paths_have_their_answers_in_pool_detail_not_in_get(self):
        for path in POOL_DETAIL_PATHS:
            self.assertIn("get", DOC["paths"][path])
            self.assertNotIn(path, FIXTURES["get"])
        self.assertEqual(set(self.DETAIL["releases"]), {"ingress", "wanbexpress"}, "sfintl's keeper is the one that cannot be read")
        self.assertEqual(set(self.DETAIL["fabric"]), {"wanbexpress"}, "only the Fabric pool has a status")

    def test_release_rows_are_the_contracts_and_use_the_real_state_words(self):
        schema = self.SCHEMAS["ReleaseView"]
        release_go = (ROOT / "internal/gatewayconfig/domain/release.go").read_text(encoding="utf-8")
        states = set(re.findall(r'State\w+\s+ReleaseState\s*=\s*"([A-Z]+)"', release_go))
        for pool, listing in self.DETAIL["releases"].items():
            for key in listing:
                self.assertIn(key, self.SCHEMAS["PoolReleases"]["properties"], key)
            for key in self.SCHEMAS["PoolReleases"]["required"]:
                self.assertIn(key, listing, key)
            rows = listing["releases"]
            self.assertEqual([r["number"] for r in rows], sorted((r["number"] for r in rows), reverse=True), "newest first")
            self.assertEqual(listing["total"], len(rows))
            self.assertIn(len(rows), (3, 4))
            self.assertEqual(listing["current"], [r["number"] for r in rows if r["current"]][0])
            self.assertEqual(sum(1 for r in rows if r["current"]), 1)
            self.assertTrue(any(r["recorded_state"] == "FAILED" for r in rows), f"{pool}: one release did not take effect")
            for row in rows:
                for key in row:
                    self.assertIn(key, schema["properties"], f"release field {key}")
                for key in schema["required"]:
                    self.assertIn(key, row, f"release lacks {key}")
                self.assertIn(row["recorded_state"], states)
                self.assertIn(row["state"], states | {"SUPERSEDED"})
                self.assertIn(row["command"], ("publish", "restart", "rollback"))
                self.assertEqual(row["snapshot"], row["snapshot_id"][:12])
                self.assertEqual(len(row["snapshot_id"]), 64)
                self.assertEqual(row["has_note"], row["note"] != "")
                self.assertEqual(row["finished_at"] != "", row["recorded_state"] in ("ACTIVE", "FAILED", "OVERTAKEN"))
                if row["state"] == "SUPERSEDED":
                    self.assertEqual(row["recorded_state"], "ACTIVE")
                    later = [r for r in rows if r["number"] == row["superseded_by"]]
                    self.assertTrue(later and later[0]["recorded_state"] == "ACTIVE", "superseded by a later ACTIVE release")
                    self.assertGreater(row["superseded_by"], row["number"])
                else:
                    self.assertNotIn("superseded_by", row)
                if row["state"] == "FAILED":
                    self.assertTrue(row["reason"])
                    self.assertFalse(row["current"])

    def test_the_current_release_is_the_one_the_overview_shows(self):
        for pool in FIXTURES["get"]["/v1/overview"]["pools"]:
            if pool["name"] in self.DETAIL["releases"]:
                listing = self.DETAIL["releases"][pool["name"]]
                current = [r for r in listing["releases"] if r["current"]][0]
                self.assertEqual(str(current["number"]), pool["keeper"]["release"]["id"], pool["name"])
                # 看守的指标给的是快照 SHA-256 的前 12 位（internal/gatewayconfig/adapters/telemetry），历史给完整的 64 位：
                # 两种写法都要和真的一样，页面按前缀比（宿主机上因为替身两边都给 64 位，一条假警报没有被看到）。
                reported = pool["keeper"]["release"]["snapshot"]
                self.assertRegex(reported, r"^[0-9a-f]{12}$", pool["name"])
                self.assertRegex(current["snapshot_id"], r"^[0-9a-f]{64}$", pool["name"])
                self.assertRegex(current["snapshot"], r"^[0-9a-f]{12}$", pool["name"])
                self.assertEqual(current["snapshot_id"][:12], current["snapshot"], pool["name"])
                self.assertEqual(current["snapshot_id"][:12], reported, pool["name"])

    def test_routes_use_the_contracts_fields_and_cover_every_release(self):
        schema = self.SCHEMAS["SnapshotRoute"]
        for pool, per_release in self.DETAIL["routes"].items():
            numbers = {str(r["number"]) for r in self.DETAIL["releases"][pool]["releases"]}
            self.assertEqual(set(per_release), numbers, pool)
            for number, routes in per_release.items():
                self.assertTrue(3 <= len(routes) <= 15, f"{pool} {number}: {len(routes)} routes")
                self.assertEqual([r["name"] for r in routes], sorted(r["name"] for r in routes), "sorted by name, as the reader gives them")
                self.assertEqual(len({r["name"] for r in routes}), len(routes))
                for route in routes:
                    # app 和 route_id 只有入口的路由有（ADR-0041、ADR-0045），其余的字段每条都有
                    self.assertEqual(set(route), set(schema["properties"]) - (set() if pool in self.DETAIL["apps"] else {"app", "route_id"}))
                    self.assertIn(route["path_match"], schema["properties"]["path_match"]["enum"])
                    if route["path_match"] == "template":
                        self.assertIn("{*}", route["path"])

    def test_the_applications_use_the_contracts_fields_and_cover_the_routes(self):
        fields = set(self.SCHEMAS["SnapshotApp"]["properties"])
        self.assertEqual(set(self.DETAIL["apps"]), {"ingress"})
        apps = self.DETAIL["apps"]["ingress"]
        for app in apps:
            self.assertEqual(set(app), fields)
        used = {r["app"] for routes in self.DETAIL["routes"]["ingress"].values() for r in routes}
        self.assertEqual({a["app"] for a in apps}, used)

    def test_the_fixed_routes_have_adds_removals_and_changes(self):
        def diff(a, b):
            before = {r["name"]: r for r in a}
            after = {r["name"]: r for r in b}
            changed = [n for n in after if n in before and before[n] != after[n]]
            return [n for n in after if n not in before], [n for n in before if n not in after], changed

        for pool, per_release in self.DETAIL["routes"].items():
            added = removed = changed = 0
            ordered = sorted(per_release, key=int)
            for a, b in zip(ordered, ordered[1:]):
                x, y, z = diff(per_release[a], per_release[b])
                added, removed, changed = added + len(x), removed + len(y), changed + len(z)
            self.assertTrue(added and removed and changed, f"{pool}: needs an add, a removal and a change ({added}/{removed}/{changed})")

    def test_the_fabric_status_is_the_contracts(self):
        status = self.DETAIL["fabric"]["wanbexpress"]
        schema = self.SCHEMAS["FabricStatus"]
        self.assertEqual(set(status), set(schema["properties"]))
        self.assertEqual(set(status["last_intent"]), set(self.SCHEMAS["FabricIntent"]["properties"]))
        self.assertTrue(status["configured"] and status["connected"])
        for item in status["active_intents"]:
            self.assertEqual(set(item), set(schema["properties"]["active_intents"]["items"]["properties"]))
        states = set(re.findall(r'State\w+\s+ReleaseState\s*=\s*"([A-Z_]+)"', (ROOT / "internal/fabricpub/domain/state.go").read_text(encoding="utf-8")))
        self.assertIn(status["last_intent"]["state"], states)


class PoolRollbackStub(unittest.TestCase):
    """ADR-0032 work package 6: the stub's pool rollback answers only with words the real back ends have, and the fixed success keeps to the contract."""

    def test_the_stub_uses_only_codes_the_real_back_ends_send(self):
        stub = (ROOT / "console/tests/stub/rollback.mjs").read_text(encoding="utf-8")
        used = set(re.findall(r'rejected\(\d+, "([a-z_]+)"', stub)) | set(re.findall(r'error: "([a-z_]+)"', stub))
        keeper = (ROOT / "internal/gatewayconfig/adapters/opsapi/rollback.go").read_text(encoding="utf-8")
        expecting = (ROOT / "internal/gatewayconfig/application/rollback_expecting.go").read_text(encoding="utf-8")
        console = (ROOT / "internal/opsconsole/application/poolrollback.go").read_text(encoding="utf-8")
        real = set(re.findall(r'rejected\("([a-z_]+)"', keeper)) | set(re.findall(r'Result: "rejected", Error: "([a-z_]+)"', keeper)) | set(re.findall(r'Code\w+\s*=\s*"([a-z_]+)"', expecting))
        real |= set(re.findall(r'refusal\("([a-z_]+)"', console)) | {"downstream_unreachable", "downstream_error", "not_found", "bad_request",
                                                                    "change_in_effect_console_audit_not_written"}
        self.assertTrue(used)
        self.assertEqual(sorted(used - real), [], "the stub says something the real back ends never say")

    def test_the_fixed_success_is_the_contracts_and_says_what_the_keeper_says(self):
        done = FIXTURES["post"]["/v1/pools/rollback"]
        schema = DOC["components"]["schemas"]["PoolRollbackDone"]
        self.assertEqual(sorted(set(schema["required"]) - set(done)), [])
        self.assertEqual(sorted(set(done) - set(schema["properties"])), [])
        self.assertEqual(done["result"], "done")
        self.assertEqual(done["snapshot"], done["snapshot_id"][:12])
        keeper = (ROOT / "internal/gatewayconfig/adapters/opsapi/rollback.go").read_text(encoding="utf-8")
        fields = set(re.findall(r'`json:"([a-z_]+)[,"]', keeper[keeper.index("type reply struct"): keeper.index("// historyPosition")]))
        self.assertEqual(sorted(set(schema["properties"]) - fields), [], "the contract has a field the keeper does not send")


if __name__ == "__main__":
    unittest.main()
