"""The fabric publication HTTP surface stays aligned with its OpenAPI document."""

import json
import re
import unittest
from pathlib import Path

import jsonschema
import yaml

ROOT = Path(__file__).resolve().parents[2]
DOC = yaml.safe_load((ROOT / "contracts/fabric/route-publication-intent.openapi.yaml").read_text(encoding="utf-8"))
HANDLER = (ROOT / "internal/fabricpub/adapters/httpapi/handler.go").read_text(encoding="utf-8")
STATES = (ROOT / "internal/fabricpub/domain/state.go").read_text(encoding="utf-8")

CANONICAL = [
    "DRAFT", "VALIDATED", "APPROVED", "STAGED", "APPLYING", "OBSERVING", "ACTIVE",
    "REJECTED", "CANCELED", "FAILED", "PARTIAL", "UNKNOWN", "SUPERSEDED",
    "WITHDRAW_REQUESTED", "REVOKING", "REVOKED",
]
NOT_STATES = ["RECEIVED", "REVIEW", "ROLLOUT", "RECONCILED", "REVERTED", "OVERTAKEN"]


def fields(source, struct):
    body = re.search(rf"^type {struct} struct \{{$\n(.*?)^\}}$", source, re.S | re.M)
    if body is None:
        raise AssertionError(f"struct {struct} not found")
    found = re.findall(r'^\s+\w+\s+\S+\s+`json:"([a-z_]+)(,omitempty)?"`', body.group(1), re.M)
    return {name: bool(omit) for name, omit in found}


class FabricOpenAPI(unittest.TestCase):
    def test_only_these_paths(self):
        paths = {"/v1/route-intents", "/v1/route-intents/{intent_id}/status", "/v1/route-sets/{backend_key}", "/v1/route-sets/{backend_key}/status", "/v1/ingress-target"}
        self.assertEqual(set(DOC["paths"]), paths)
        for path in paths:
            self.assertIn(f'"{path}"', HANDLER)

    def test_route_set_body_matches_the_document(self):
        source = (ROOT / "internal/fabricpub/domain/routeset.go").read_text(encoding="utf-8")
        schemas = DOC["components"]["schemas"]
        for name, schema, optional in (("setBodyFields", "RouteSetPublication", set()), ("setFields", "RouteSet", {"acknowledged_closures"}),
                                       ("setRouteFields", "RouteSetRoute", set())):
            listed = re.search(rf"{name}\s*=\s*\[\]string\{{(.*?)\}}", source).group(1)
            self.assertEqual(set(re.findall(r'"([a-z_]+)"', listed)), set(schemas[schema]["properties"]), schema)
            self.assertEqual(set(schemas[schema]["required"]), set(schemas[schema]["properties"]) - optional, schema)
            self.assertFalse(schemas[schema]["additionalProperties"])
        for shared in ("idempotency_key", "release_ref", "target_id"):
            for rule in ("minLength", "maxLength", "pattern"):
                self.assertEqual(schemas["RouteSetPublication"]["properties"][shared].get(rule),
                                 schemas["RoutePublicationIntent"]["properties"][shared].get(rule), shared)
        order = (ROOT / "internal/fabricpub/domain/routeset.go").read_text(encoding="utf-8").split("var methodOrder = []string{", 1)[1].split("}", 1)[0]
        self.assertEqual(set(re.findall(r'"([A-Z]+)"', order)), set(schemas["RouteSetRoute"]["properties"]["methods"]["items"]["enum"]))

    def test_every_reason_of_a_refused_set_is_in_the_document(self):
        source = "".join((ROOT / "internal/fabricpub" / name).read_text(encoding="utf-8")
                         for name in ("domain/routeset.go", "application/routeset.go", "application/service.go"))
        sent = set(re.findall(r'add\("([a-z_]+)"', source)) | {"schema", "compile_refused"}
        self.assertEqual(sent, set(DOC["components"]["schemas"]["RouteSetReason"]["enum"]))

    def test_route_set_answers_match_the_document(self):
        schemas = DOC["components"]["schemas"]
        status = schemas["RouteSetStatus"]
        accepted = DOC["paths"]["/v1/route-sets/{backend_key}"]["post"]["responses"]["202"]["content"]["application/json"]["schema"]
        domain = (ROOT / "internal/fabricpub/domain/routeset.go").read_text(encoding="utf-8")
        for struct, schema, source in (("setAcceptedBody", accepted, HANDLER), ("setStatusBody", status, HANDLER),
                                       ("servingBody", status["properties"]["serving"], HANDLER),
                                       ("latestBody", status["properties"]["latest"]["oneOf"][1], HANDLER),
                                       ("setRefusedBody", schemas["RouteSetRefusal"], HANDLER),
                                       ("Problem", schemas["RouteSetRefusal"]["properties"]["problems"]["items"], domain)):
            sent = fields(source, struct)
            self.assertEqual(set(sent), set(schema["properties"]), struct)
            self.assertEqual(set(sent), set(schema["required"]), struct)
            self.assertFalse(any(sent.values()), struct)

    def test_ingress_target_answer_matches_the_document(self):
        schemas = DOC["components"]["schemas"]
        source = (ROOT / "internal/fabricpub/domain/ingresstarget.go").read_text(encoding="utf-8")
        backend = schemas["IngressTargetBackend"]
        for struct, schema, text in (("ingressTargetBody", schemas["IngressTargetAnswer"], HANDLER), ("IngressTarget", schemas["IngressTarget"], source),
                                     ("IngressTargetBackend", backend, source),
                                     ("IngressTargetRoute", backend["properties"]["handwritten_routes"]["items"], source)):
            sent = fields(text, struct)
            self.assertEqual(set(sent), set(schema["properties"]), struct)
            self.assertEqual(set(sent), set(schema["required"]), struct)
            self.assertFalse(schema["additionalProperties"], struct)
            self.assertFalse(any(sent.values()), struct)
        golden = json.loads((ROOT / "contracts/fabric/ingress-target.golden.json").read_text(encoding="utf-8"))
        jsonschema.validate({"generation": 0, "target": golden["target"]},
                            {"$ref": "#/components/schemas/IngressTargetAnswer", "components": DOC["components"]},
                            cls=jsonschema.Draft202012Validator)

    def test_response_fields_match_the_document(self):
        accepted = DOC["paths"]["/v1/route-intents"]["post"]["responses"]["202"]["content"]["application/json"]["schema"]
        status = DOC["paths"]["/v1/route-intents/{intent_id}/status"]["get"]["responses"]["200"]["content"]["application/json"]["schema"]
        sent202 = fields(HANDLER, "acceptedBody")
        sent200 = fields(HANDLER, "statusBody")
        self.assertEqual(set(sent202), set(accepted["properties"]))
        self.assertEqual(set(sent202), set(accepted["required"]))
        self.assertFalse(any(sent202.values()))
        self.assertEqual(set(sent200), set(status["properties"]))
        self.assertTrue(set(status["required"]) <= set(sent200))
        self.assertFalse(any(sent200.values()), "status fields are always present")

    def test_release_state_matches_the_sixteen_words(self):
        words = re.findall(r'ReleaseState = "([A-Z_]+)"', STATES)
        self.assertEqual(words, CANONICAL)
        self.assertEqual(DOC["components"]["schemas"]["ReleaseState"]["enum"], CANONICAL)
        for banned in NOT_STATES:
            self.assertNotIn(banned, words)


if __name__ == "__main__":
    unittest.main()
