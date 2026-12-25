// 「客户说调不通」怎么归原因（src/pages/tasks/diagnose.ts）。纯函数，不开浏览器。
import { expect, test } from "@playwright/test";
import type { RequestRow } from "../src/api";
import { diagnose } from "../src/pages/tasks/diagnose";

type Over = { status?: number; reason?: string; forwarded?: RequestRow["forwarded"]; method?: string; backend?: string; refused_by?: string; route?: string; path?: string };
let n = 0;
const row = (cls: string, over: Over = {}): RequestRow =>
  ({
    at: new Date(Date.UTC(2026, 11, 9, 8, 0, 0) - n++ * 1000).toISOString(),
    class: cls,
    forwarded: over.forwarded ?? "no",
    gateway: { status: over.status, method: over.method ?? "GET", path: over.path ?? "/orders/v1/orders", backend: over.backend ?? "orders" },
    decisions: over.reason ? [{ event: "ingress limit", result: "DENY", status: over.status, reason: over.reason, refused_by: over.refused_by, route: over.route }] : [],
  }) as unknown as RequestRow;
const causes = (rows: RequestRow[]) => diagnose(rows).findings.map((f) => [f.cause, f.rows.length]);

test("nothing failed, nothing to explain", () => {
  const d = diagnose([row("ok", { status: 200, forwarded: "yes" }), row("ok", { status: 201, forwarded: "yes" })]);
  expect(d).toMatchObject({ total: 2, failed: 0, findings: [], lastFailed: false });
  expect(diagnose([])).toMatchObject({ total: 0, failed: 0, findings: [], last: undefined, lastFailed: false });
});

test("each way of failing is its own cause, the block first, then by how often", () => {
  const rows = [
    row("unauthenticated", { status: 401 }),
    row("upstream_error", { status: 502, forwarded: "yes" }),
    row("upstream_error", { status: 502, forwarded: "yes" }),
    row("upstream_error", { status: 502, forwarded: "yes" }),
    row("other", { status: 404 }),
    row("other", { status: 422, forwarded: "yes" }),
    row("other", { status: 503 }),
    row("other", {}),
    row("blocked", { status: 429, reason: "RATE_LIMITED", refused_by: "default-per-subject" }),
    row("blocked", { status: 429, reason: "RATE_LIMITED", refused_by: "default-per-subject" }),
    row("blocked", { status: 503, reason: "BRAND_NEW" }),
    row("blocked", { status: 403, reason: "CALLER_BLOCKED" }),
  ];
  const got = causes(rows);
  expect(got.slice(0, 3)).toEqual([["blocked", 1], ["backend", 3], ["limited", 2]]);
  expect(got.slice(3).map(([c]) => c).sort()).toEqual(["app_refused", "gateway", "not_found", "refused", "token", "unknown"]);
  expect(diagnose(rows)).toMatchObject({ total: 12, failed: 12, lastFailed: true });
});

test("an interface that is not opened to the caller is one finding each, and the reply names it", () => {
  const no = (method: string, route: string, path: string) => row("blocked", { status: 403, reason: "ROUTE_NOT_ALLOWED", method, route, path });
  const d = diagnose([no("GET", "r1", "/orders/v1/orders/1"), no("POST", "r2", "/orders/v1/orders"), no("GET", "r1", "/orders/v1/orders/2"), no("DELETE", "r1", "/orders/v1/orders/2")]);
  expect(d.findings.map((f) => [f.cause, f.key, f.rows.length])).toEqual([["not_allowed", "not_allowed r1 GET", 2], ["not_allowed", "not_allowed r2 POST", 1], ["not_allowed", "not_allowed r1 DELETE", 1]]);
  expect(d.findings[1].title).toBe("POST /orders/v1/orders 没有对它开通（403）");
  expect(d.findings[1].reply).toContain("POST /orders/v1/orders 没有对你们开通");
});

test("a 404 from the application is not an unpublished address", () => {
  expect(causes([row("other", { status: 404, forwarded: "yes" })])).toEqual([["app_refused", 1]]);
  expect(causes([row("other", { status: 404, forwarded: "no" })])).toEqual([["not_found", 1]]);
});

test("two limits, two applications: told apart", () => {
  expect(causes([row("blocked", { status: 429, reason: "RATE_LIMITED", refused_by: "a" }), row("blocked", { status: 429, reason: "RATE_LIMITED", refused_by: "b" })])).toHaveLength(2);
  const d = diagnose([row("upstream_error", { status: 502, backend: "orders" }), row("upstream_error", { status: 502, backend: "labels" })]);
  expect(d.findings.map((f) => f.title).sort()).toEqual(["应用 labels 出错或没有及时答（502）", "应用 orders 出错或没有及时答（502）"]);
});

test("only a failed write tells the customer not to send it again", () => {
  const say = (method: string) => diagnose([row("upstream_error", { status: 502, method })]).findings[0].reply;
  expect(say("POST")).toContain("不要直接重发");
  expect(say("GET")).toContain("稍后可以重试");
  expect(say("GET")).not.toContain("不要直接重发");
});

test("what goes to the customer names nothing internal", () => {
  const all = ["unauthenticated", "upstream_error", "other", "blocked"].flatMap((c) => [401, 404, 429, 502].flatMap((status) => (["yes", "no"] as const).map((forwarded) => row(c, { status, forwarded, reason: c === "blocked" ? "BRAND_NEW" : undefined, backend: "orders-internal:8099", refused_by: "rule-7" }))));
  for (const f of diagnose(all).findings) expect(f.reply).not.toMatch(/orders-internal|rule-7|BRAND_NEW|后端|控制台|Fabric/);
});
