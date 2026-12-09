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
        for row in FIXTURES["get"]["/v1/requests"]["requests"]:
            for line in ([row["gateway"]] if row["gateway"] else []) + row["decisions"]:
                for key in line:
                    self.assertIn(key, entry, f"a log row has '{key}', which gateway-logd's Entry does not write")
        # gateway rows carry no trace id (only gateway-authz rows do): guard the exact invention from last time
        for row in FIXTURES["get"]["/v1/requests"]["requests"]:
            if row["gateway"]:
                self.assertNotIn("trace_id", row["gateway"])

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

    def test_the_me_fixture_matches_the_label_rules(self):
        me = FIXTURES["get"]["/v1/me"]
        self.assertLessEqual(len(me["environment"]), DOC["paths"]["/v1/me"]["get"]["responses"]["200"]["content"]["application/json"]["schema"]["properties"]["environment"]["maxLength"])


if __name__ == "__main__":
    unittest.main()
