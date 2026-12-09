"""The console OpenAPI: a closed, authenticated contract for operating the pools."""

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
                "/v1/blocks",
                "/v1/blocks/remove",
                "/v1/limits",
                "/v1/limits/upsert_rule",
                "/v1/limits/remove_rule",
                "/v1/changes",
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

    def test_publish_and_rollback_are_absent(self):
        for path in DOC["paths"]:
            self.assertNotIn("rollback", path)
            self.assertNotIn("publish", path)
            self.assertNotIn("/v1/routes", path)
            self.assertNotIn("/admin", path)


if __name__ == "__main__":
    unittest.main()
