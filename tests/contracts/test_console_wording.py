"""Every code the console page may have to show has a sentence in the wording table (ADR-0032 decision 2).

The page writes sentences from codes: the limiter's and gateway-authz's results and reasons (shown on the requests and the egress
audit pages), the console audit's operations and results (the change log), the kinds of "needs attention", the keeper's
condition and reconcile outcomes (the pool page), and the console's own error codes (a failed write). The sentences live in
console/src/wording.json (code tables) and console/src/wording.ts (the eighteen kinds, a function each).

This test finds the codes in the Go source and fails, naming the code and the file it came from, when one has no sentence.
Adding a code in Go without adding its sentence turns this red; a code the page does not know is otherwise printed as it is
with a visible "not listed" mark (console/tests/codes.spec.ts), never swallowed - this test is what makes that rare.
"""

import json
import re
import unittest
from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parents[2]
TABLE = json.loads((ROOT / "console/src/wording.json").read_text(encoding="utf-8"))
WORDING_TS = (ROOT / "console/src/wording.ts").read_text(encoding="utf-8")
OPENAPI = yaml.safe_load((ROOT / "contracts/console/openapi.yaml").read_text(encoding="utf-8"))
FIXTURES = json.loads((ROOT / "console/tests/stub/fixtures.json").read_text(encoding="utf-8"))


def go(path):
    return (ROOT / path).read_text(encoding="utf-8")


def found(path, pattern, group=1):
    """All matches of pattern in the Go file, as (code, path) pairs."""
    return [(m.group(group), path) for m in re.finditer(pattern, go(path), re.MULTILINE)]


def table(section):
    return set(TABLE[section])


class Wording(unittest.TestCase):
    def assert_covered(self, section, codes, what):
        self.assertTrue(codes, f"found no {what} in the Go source: the pattern in this test no longer matches")
        known = table(section)
        missing = sorted({(code, src) for code, src in codes if code not in known})
        self.assertEqual(
            missing, [],
            f"console/src/wording.json has no sentence in '{section}' for these {what} (code, found in): {missing}",
        )

    # ---- the limiter: ALLOW/DENY and the reason codes, as gateway-logd stores them on a decision row ----
    def test_limiter_results_and_reasons(self):
        results = found("internal/ingresslimit/adapters/httpapi/handler.go", r'^\s*result\w+\s*=\s*"([A-Z_]+)"')
        self.assert_covered("limiter_result", results, "limiter results")
        reasons = found("internal/ingresslimit/application/service.go", r'^\s*Reason\w+\s*=\s*"([A-Z_]+)"')
        reasons += found("internal/ingresslimit/adapters/httpapi/handler.go", r'^\s*reason\w+\s*=\s*"([A-Z_]+)"')
        self.assert_covered("limiter_reason", reasons, "limiter reason codes")
        self.assertGreaterEqual({c for c, _ in reasons}, {"WITHIN_LIMITS", "RATE_LIMITED", "UNAUTHENTICATED", "CALLER_BLOCKED", "ROUTE_NOT_ALLOWED"})

    # ---- gateway-authz: what it writes into its audit log ----
    def test_authz_results_and_reasons(self):
        handler = "internal/egressauthz/adapters/httpapi/handler.go"
        results = found(handler, r'^\s*result\w+\s*=\s*"([A-Za-z_]+)"')
        # the mutation rows (revocation and operation-ban changes) say ok or error (telemetry.go)
        results += found("internal/egressauthz/adapters/httpapi/telemetry.go", r'result := "([a-z]+)"')
        results += found("internal/egressauthz/adapters/httpapi/telemetry.go", r'Result: "([a-z]+)"')
        self.assert_covered("authz_result", results, "gateway-authz audit outcomes")
        self.assertGreaterEqual({c for c, _ in results}, {"ALLOW", "DENY", "INDETERMINATE", "ok", "error"})

        reasons = found("internal/egressauthz/application/service.go", r'^\s*Reason\w+\s*=\s*"([A-Z_]+)"')
        reasons += found("internal/egressauthz/domain/policy.go", r'^\s*Reason\w+\s+Reason\s*=\s*"([A-Z_]+)"')
        reasons += found(handler, r'^\s*reason\w+\s*=\s*"([A-Z_]+)"')
        reasons += found("internal/egressauthz/adapters/httpapi/policy_version.go", r'^const reason\w+\s*=\s*"([A-Z_]+)"')
        # the client errors (a request that was not a decision) go into the same field
        for path in (handler, "internal/egressauthz/adapters/httpapi/bans.go"):
            reasons += found(path, r'observeClientError\([^"\n]*"([a-z_]+)"\)')
        self.assert_covered("authz_reason", reasons, "gateway-authz reason codes")
        self.assertGreaterEqual({c for c, _ in reasons}, {"ACTIVE_ACCOUNT_GRANT", "ACCOUNT_REVOKED", "OPERATION_BANNED", "TENANT_NOT_GRANTED"})

    # ---- the console's own audit: operations and results ----
    def test_console_audit_operations_and_results(self):
        writes = "internal/opsconsole/adapters/httpapi/writes.go"
        operations = found(writes, r'"((?:block|limits|grant|account|operation)\.[a-z_]+)"')
        self.assert_covered("console_operation", operations, "console audit operations")
        self.assertEqual(len({c for c, _ in operations}), 10, "the console has ten write operations")
        # the reading of a whole body is audited as an operation too (ADR-0033)
        self.assertIn(("request.body.reveal", "x"), [(c, "x") for c, _ in found("internal/opsconsole/application/bodies.go", r'OperationRevealBody\s*=\s*"([a-z.]+)"')])
        results = found("internal/opsconsole/application/service.go", r'record\.Result\s*=\s*"([a-z]+)"')
        results += found("internal/opsconsole/application/changes.go", r'^\s*Result\w+\s*=\s*"([a-z]+)"')
        self.assert_covered("console_result", results, "console audit results")
        # the event's operation enum in the contract is the same list plus 'other'; the page has a sentence for each
        enum = OPENAPI["components"]["schemas"]["ChangeEvent"]["properties"]["operation"]["enum"]
        self.assertEqual(sorted(enum), sorted(table("console_operation")))
        enum = OPENAPI["components"]["schemas"]["ChangeEvent"]["properties"]["result"]["enum"]
        self.assertEqual(sorted(enum), sorted(table("console_result")))

    # ---- what needs attention: the nineteen kinds ----
    def test_attention_kinds(self):
        kinds = found("internal/opsconsole/application/attention.go", r'^\s*Kind\w+\s+Kind\s*=\s*"([a-z_]+)"')
        self.assertEqual(len(kinds), 19)
        block = WORDING_TS.split("// BEGIN ATTENTION", 1)[1].split("// END ATTENTION", 1)[0]
        in_table = set(re.findall(r"^  ([a-z_]+): \(i\) =>", block, re.MULTILINE))
        missing = sorted({(k, src) for k, src in kinds if k not in in_table})
        self.assertEqual(missing, [], f"console/src/wording.ts ATTENTION has no sentence for these kinds (kind, found in): {missing}")
        self.assertEqual(in_table, {k for k, _ in kinds}, "ATTENTION has a kind the back end does not have")
        self.assertEqual(sorted(OPENAPI["components"]["schemas"]["AttentionItem"]["properties"]["kind"]["enum"]), sorted(in_table))
        # the stub's 'all nineteen' scenario has exactly one item of each, with the facts the contract describes
        items = FIXTURES["attention_all"]
        self.assertEqual(sorted(i["kind"] for i in items), sorted(in_table))

    # ---- the keeper: condition and reconcile outcome, as the pool page prints them ----
    def test_keeper_conditions_and_outcomes(self):
        conditions = found("internal/gatewayconfig/domain/members.go", r'^\s*Condition\w+\s+Condition\s*=\s*"([a-z]+)"')
        conditions += found("internal/gatewayconfig/adapters/telemetry/telemetry.go", r'^const Condition\w+\s*=\s*"([a-z]+)"')
        self.assert_covered("keeper_condition", conditions, "keeper conditions")
        telemetry = go("internal/gatewayconfig/adapters/telemetry/telemetry.go")
        listed = re.search(r"var outcomes = \[\]application\.Outcome\{(.*?)\}", telemetry, re.DOTALL)
        self.assertIsNotNone(listed, "telemetry.go no longer has the list of reconcile outcomes")
        names = re.findall(r"application\.Outcome(\w+)", listed.group(1))
        values = {}
        for m in re.finditer(r'^\s*Outcome(\w+)\s+Outcome\s*=\s*"([A-Z_]+)"', go("internal/gatewayconfig/application/publish.go"), re.MULTILINE):
            values[m.group(1)] = m.group(2)
        outcomes = [(values[n], "internal/gatewayconfig/adapters/telemetry/telemetry.go") for n in names]
        self.assert_covered("reconcile_outcome", outcomes, "reconcile outcomes")
        self.assertEqual({c for c, _ in outcomes}, {"IN_SYNC", "RESTORED", "RESTART_PENDING", "UNKNOWN", "UNCONFIRMED"})

    # ---- the console's own error codes and what the downstream services answer through it ----
    def test_error_codes_of_a_failed_write(self):
        codes = []
        for path in ("internal/opsconsole/adapters/httpapi/handler.go", "internal/opsconsole/adapters/httpapi/writes.go"):
            codes += found(path, r'writeError\(w, http\.\w+, "([a-z_]+)"\)')
            codes += found(path, r'"error":\s*"([a-z_]+)"')
        codes += found("cmd/gateway-console/revoker.go", r'"error":\s*"([a-z_]+)"')
        codes += found("internal/opsconsole/application/service.go", r'"error":\s*"([a-z_]+)"')
        # the limiter's admin API (passed through for 400, 404, 409, 422; inside 'downstream' for the rest)
        for path in ("internal/ingresslimit/adapters/httpapi/admin.go", "internal/ingresslimit/adapters/httpapi/handler.go"):
            codes += found(path, r'(?:adminError\{Error:|"error":|body\["error"\](?:, body\["persisted"\])? =)\s*"([a-z_]+)"')
            codes += found(path, r'status, body\["error"\](?:, body\["persisted"\])? = [^,]+, (?:"([a-z_]+)")')
        codes += found("internal/ingresslimit/adapters/httpapi/admin.go", r'^\s*reason\w+\s*=\s*"([A-Z_]+)"')
        # gateway-authz's mutation endpoints and the outcomes the revoker client names
        codes += found("internal/egressauthz/adapters/httpapi/handler.go", r'^\s*error\w+\s*=\s*"([a-z_]+)"')
        codes += found("internal/egressauthz/adapters/httpapi/bans.go", r'^const error\w+\s*=\s*"([a-z_]+)"')
        codes += found("internal/egressauthz/adapters/revokerclient/client.go", r'^\s*Outcome\w+\s+Outcome\s*=\s*"([A-Z_]+)"')
        self.assert_covered("console_error", codes, "error codes and outcomes")
        found_codes = {c for c, _ in codes}
        for must in ("downstream_unreachable", "downstream_error", "block_in_effect_not_persisted", "REVOKED_NOT_WRITTEN", "version_conflict", "already_blocked"):
            self.assertIn(must, found_codes, f"the pattern in this test no longer finds '{must}'")

    # ---- the requests page: the short mark in a row and the one-sentence verdict in the detail ----
    def test_request_page_marks_and_verdicts(self):
        """Every reason code a denying decision line can carry has a mark (the words after the status code in a row) and a verdict.

        The codes come from the limiter_reason and authz_reason tables, which the tests above tie to the Go source. A decision that
        allows (WITHIN_LIMITS, ACTIVE_ACCOUNT_GRANT) has none: an allowed request is written by its status alone. The lower-case
        authz reasons are client errors (a request that was not a decision), not decision lines. A reason without these sentences
        is shown by the page as a generic 'blocked' mark with the code as it is and a visible 'not listed' mark, never swallowed.
        """
        limiter = set(table("limiter_reason")) - {"WITHIN_LIMITS"}
        authz = {c for c in table("authz_reason") if c.isupper()} - {"ACTIVE_ACCOUNT_GRANT"}
        self.assertTrue(limiter and authz)
        marks = table("request_mark")
        self.assertEqual(sorted(limiter - set(table("verdict_limiter"))), [], "limiter reasons without a verdict sentence")
        self.assertEqual(sorted(authz - set(table("verdict_authz"))), [], "gateway-authz reasons without a verdict sentence")
        self.assertEqual(sorted((limiter | authz) - marks), [], "reasons without a mark")
        self.assertEqual(sorted(marks - (limiter | authz)), [], "a mark for a code that is not a reason")
        self.assertEqual(sorted(set(table("verdict_limiter")) - limiter), [], "a limiter verdict for a code that is not a reason")
        self.assertEqual(sorted(set(table("verdict_authz")) - authz), [], "an authz verdict for a code that is not a reason")
        # the one verdict that names a rule has the place for it
        self.assertIn("{rule}", TABLE["verdict_limiter"]["RATE_LIMITED"])
        # the page's list of marks is short: a status code and a few characters fit in the result column
        for code, text in TABLE["request_mark"].items():
            self.assertLessEqual(len(text), 8, f"request_mark.{code} is too long for a table cell: {text}")

    # ---- the request detail's headers and bodies (ADR-0033): the states of one lookup and the reasons for "not recorded" ----
    def test_bodies_states_and_reasons(self):
        why = found("internal/opsconsole/domain/bodies.go", r'^\s*Why\w+\s*=\s*"([a-z_]+)"')
        self.assert_covered("bodies_why", why, "reasons something was not recorded")
        states = found("internal/opsconsole/domain/bodies.go", r'^\s*Bodies\w+\s+BodiesState\s*=\s*"([a-z_]+)"')
        self.assertEqual(sorted(c for c, _ in states), ["file_missing", "no_req_id", "not_in_file", "ok", "pool_off", "unreadable"])
        self.assertEqual(set(table("bodies_state")), {c for c, _ in states} - {"ok"})
        # the console's list is the same list the format contract between gateway-logd and the console fixes
        logs = found("internal/gatewaylogs/domain/bodies.go", r'^\s*Why\w+\s*=\s*"([a-z_]+)"')
        logs += found("internal/gatewaylogs/domain/bodiesread.go", r'^(?:const)?\s*Why\w+\s*=\s*"([a-z_]+)"')
        self.assertEqual({c for c, _ in why}, {c for c, _ in logs})
        reveal = found("internal/opsconsole/domain/bodies.go", r'^const Reveal\w+\s+BodiesState\s*=\s*"([a-z_]+)"')
        self.assert_covered("reveal_state", reveal, "states of a reveal")
        self.assertEqual(set(table("reveal_state")), {c for c, _ in reveal})
        self.assertEqual({c for c, _ in reveal} | {"ok", "no_req_id", "pool_off", "file_missing", "not_in_file", "unreadable"}, set(OPENAPI["components"]["schemas"]["RevealedBody"]["properties"]["state"]["enum"]))
        enum = OPENAPI["components"]["schemas"]["BodiesFullSide"]["properties"]["why"]["enum"]
        self.assertEqual({c for c, _ in why}, {c for c in enum if c})

    # ---- the table itself ----
    def test_every_sentence_is_a_sentence(self):
        for section, rows in TABLE.items():
            if section.startswith("_"):
                continue
            for code, text in rows.items():
                self.assertIsInstance(text, str, f"{section}.{code}")
                self.assertGreater(len(text.strip()), 1, f"{section}.{code}")
                self.assertNotEqual(text, code, f"{section}.{code} just repeats its code")


class PoolPageWording(unittest.TestCase):
    """The pool page's release history and Fabric block (ADR-0032 work package 5): every word the back ends can send has a sentence."""

    def words(self, path, pattern):
        found = set(re.findall(pattern, go(path), re.MULTILINE))
        self.assertTrue(found, f"found nothing in {path}: the pattern no longer matches")
        return found

    def test_release_states_commands_and_fabric_states(self):
        states = self.words("internal/gatewayconfig/domain/release.go", r'^\s*State\w+\s+ReleaseState\s*=\s*"([A-Z]+)"')
        self.assertEqual(sorted(states - table("release_state")), [], "release states without a sentence")
        commands = self.words("cmd/gateway-control/main.go", r'^\s*command(?:Publish|Restart|Rollback)\s*=\s*"([a-z]+)"')
        self.assertEqual(sorted(commands - table("release_command")), [])
        self.assertEqual(sorted(set(OPENAPI["components"]["schemas"]["ReleaseView"]["properties"]["command"]["enum"]) - table("release_command")), [])
        fabric = self.words("internal/fabricpub/domain/state.go", r'^\s*State\w+\s+ReleaseState\s*=\s*"([A-Z_]+)"')
        self.assertEqual(len(fabric), 16)
        self.assertEqual(sorted(fabric - table("fabric_state")), [], "Fabric states without a sentence")
        self.assertEqual(sorted(table("fabric_state") - fabric), [], "a sentence for a Fabric state that does not exist")

    def test_route_fields_and_path_kinds(self):
        fields = self.words("internal/gatewayconfig/domain/routes.go", r'^\s*Field\w+\s*=\s*"([a-z]+)"')
        self.assertEqual(sorted(fields - table("route_field")), [])
        kinds = self.words("internal/gatewayconfig/domain/routes.go", r'^\s*Path\w+\s*=\s*"([a-z]+)"')
        self.assertEqual(sorted(kinds - table("path_match")), [])

    def test_the_page_never_shows_an_internal_code_as_the_words_for_a_state(self):
        for section in ("release_state", "release_command", "fabric_state"):
            for code, text in TABLE[section].items():
                self.assertNotRegex(text, r"[A-Z]{4,}", f"{section}.{code} shows a raw code: {text}")

    # ---- the caller names list (ADR-0032 work package 4): states and kinds ----
    def test_caller_names_states_and_kinds(self):
        schemas = OPENAPI["components"]["schemas"]
        self.assertEqual(sorted(set(schemas["CallerNames"]["properties"]["status"]["enum"]) - table("caller_names_status")), [], "list states without a sentence")
        self.assertEqual(sorted(set(schemas["CallerName"]["properties"]["kind"]["enum"]) - table("caller_kind")), [], "caller kinds without a word")
        self.assertEqual(sorted(table("caller_names_status") - set(schemas["CallerNames"]["properties"]["status"]["enum"])), [])
        for section in ("caller_names_status", "caller_kind"):
            for code, text in TABLE[section].items():
                self.assertNotRegex(text, r"[A-Za-z_]{4,}", f"{section}.{code} shows a raw code: {text}")


class PoolRollbackWording(unittest.TestCase):
    """Pool rollback (ADR-0032 work package 6): every code the keeper's write path and the console can answer with has a sentence."""

    def codes(self):
        found_codes = set()
        keeper = go("internal/gatewayconfig/adapters/opsapi/rollback.go")
        found_codes |= set(re.findall(r'rejected\("([a-z_]+)"', keeper))
        found_codes |= set(re.findall(r'Result: "rejected", Error: "([a-z_]+)"', keeper))
        found_codes |= set(re.findall(r'^\s*Code\w+\s*=\s*"([a-z_]+)"', go("internal/gatewayconfig/application/rollback_expecting.go"), re.MULTILINE))
        found_codes |= set(re.findall(r'refusal\("([a-z_]+)"', go("internal/opsconsole/application/poolrollback.go")))
        return found_codes

    def test_every_code_of_a_rollback_has_a_sentence(self):
        codes = self.codes()
        self.assertGreaterEqual(codes, {"busy", "current_changed", "never_active", "fabric_published", "not_configured", "rollback_disabled", "not_effective"},
                                "the patterns in this test no longer find the rollback codes")
        self.assertEqual(sorted(codes - table("console_error")), [], "rollback codes without a sentence")

    def test_the_operation_is_named_in_the_source_and_the_table(self):
        self.assertIn('Operation: "pool.rollback"', go("internal/opsconsole/application/poolrollback.go"))
        self.assertIn("pool.rollback", table("console_operation"))


if __name__ == "__main__":
    unittest.main()
