// 请求页与出站审计页：往真的限流服务与 gateway-authz 灌一批真的判定（它们的日志经 gateway-logd 落盘，审计行是 gateway-authz 自己写的），
// 页面读得出来，原因码都换成了话，没有「未收录」的标记（有的话说明对照表缺了真的会出现的码）。
import { expect, test, type APIRequestContext } from "@playwright/test";
import { apiPost, begin, control, expectClean, traffic, visit, waitContent, type Call } from "./support";

// 一批覆盖面尽量广的判定：入口——放行、被限流、被封禁、没有调用方；出站——放行、账户被停用、操作被停用、租户没授权、没有这个操作、环境不符、方法不对。
async function generate(request: APIRequestContext) {
  const out: Record<string, { status: number; reason: string; decision_id: string }> = {};
  const one = async (name: string, call: Call) => (out[name] = (await traffic(request, [call]))[0]);
  await one("ingress allow", { subject: "real-req-a", tenant: "t1", backend: "inventory", route: "inv-get" });
  const burst = await traffic(request, [{ subject: "real-req-b", tenant: "t1", backend: "orders", route: "orders-get", count: 8 }]);
  out["ingress limited"] = burst[burst.length - 1];
  expect((await apiPost(request, "/blocks", { pool: "ingress", kind: "subject", value: "real-req-blocked", reason: "real: requests fixture" })).status).toBe(200);
  await one("ingress blocked", { subject: "real-req-blocked", tenant: "t1", backend: "inventory", route: "inv-get" });
  await one("ingress no subject", { subject: "", tenant: "t1", backend: "inventory", route: "inv-get" });
  const blocks = (await request.get(`http://127.0.0.1:${process.env.REAL_PUBLIC_PORT}/ops/v1/blocks?pool=ingress`)).json();
  const id = (await blocks).blocks.find((b: any) => b.value === "real-req-blocked").id;
  expect((await apiPost(request, "/blocks/remove", { pool: "ingress", id, reason: "real: requests fixture done" })).status).toBe(200);

  const eg = { pool: "wanbexpress" };
  await one("egress allow", { ...eg, tenant: "t1", operation: "tracking.get" });
  expect((await apiPost(request, "/revocations", { pool: "wanbexpress", account_id: "acct-2", revoked: true, reason: "real: requests fixture" })).status).toBe(200);
  await one("egress account revoked", { ...eg, tenant: "t2", operation: "tracking.get" });
  expect((await apiPost(request, "/revocations", { pool: "wanbexpress", account_id: "acct-2", revoked: false, reason: "real: requests fixture done" })).status).toBe(200);
  expect((await apiPost(request, "/operation-bans", { pool: "wanbexpress", operation_id: "order.cancel", banned: true, reason: "real: requests fixture" })).status).toBe(200);
  await one("egress operation banned", { ...eg, operation: "order.cancel" });
  expect((await apiPost(request, "/operation-bans", { pool: "wanbexpress", operation_id: "order.cancel", banned: false, reason: "real: requests fixture done" })).status).toBe(200);
  await one("egress tenant not granted", { ...eg, tenant: "t3", operation: "tracking.get" });
  await one("egress no operation", { ...eg, operation: "no.such.op" });
  await one("egress env mismatch", { ...eg, operation: "tracking.get", environment: "PROD" });
  await one("egress method", { ...eg, operation: "tracking.get", method: "DELETE" });
  return out;
}

const RAW_CODE = /\b[A-Z][A-Z0-9]{2,}(?:_[A-Z0-9]+)+\b|\b(?:ALLOW|DENY|INDETERMINATE)\b/g;

test.describe.configure({ mode: "serial" });
let judged: Awaited<ReturnType<typeof generate>>;

test("the real judgements, all of them, are on the requests page in words: no 'not catalogued' mark, no raw code", async ({ page, context, request }) => {
  judged = await generate(request);
  console.log("real decisions: " + JSON.stringify(Object.fromEntries(Object.entries(judged).map(([k, v]) => [k, `${v.status} ${v.reason || "-"}`]))));
  const s = await begin(page, context);
  for (const pool of ["ingress", "wanbexpress"]) {
    await visit(s, `/requests?pool=${pool}`);
    await waitContent(page, "requests");
    const table = page.locator("table.requests");
    await expect(table).toBeVisible();
    const rows = await table.locator("tbody tr").count();
    expect(rows, `${pool} rows`).toBeGreaterThanOrEqual(pool === "ingress" ? 10 : 7);
    const text = await table.innerText();
    expect(await table.getByText("未收录").count(), `${pool}: codes the table does not know`).toBe(0);
    const raw = text.match(RAW_CODE) ?? [];
    expect(raw, `${pool}: raw codes shown as text`).toEqual([]);
    console.log(`${pool}: ${rows} rows, sentences: ${[...new Set(text.match(/(放行|拒绝|没有)[^\n\t]*/g) ?? [])].join(" | ")}`);
  }
  await visit(s, "/requests?pool=ingress");
  await waitContent(page, "requests");
  const table = page.locator("table.requests");
  await expect(table).toContainText("放行 · 在额度之内");
  await expect(table).toContainText("拒绝 · 超过额度，被限流（429）");
  await expect(table).toContainText("拒绝 · 调用方或租户被封禁（403）");
  // 按调用方查
  await page.getByLabel("调用方（subject）").fill("real-req-b");
  await page.getByRole("button", { name: "查询", exact: true }).click();
  await expect(table.locator("tbody tr")).toHaveCount(8);
  // 详情里是原始的记录
  await table.getByRole("button", { name: "详情" }).first().click();
  await expect(page.locator(".detail-row pre").first()).toContainText("decision_id");
  await expectClean(s);
});

test("a request that matched no route has a gateway line and no decision; a decision whose gateway line is missing shows only when searched by its id", async ({ page, context, request }) => {
  const now = new Date().toISOString();
  await control(request, "/logs", [
    { tag: "ingress.agentgateway", text: `${now}\tinfo\trequest listener=https http.method=GET http.status=404 http.path="/no/such/route" duration=1ms` },
    { tag: "ingress.gateway-limiter", text: JSON.stringify({ time: now, level: "INFO", msg: "ingress limit", decision_id: "dec-no-gateway-line", status: 403, result: "DENY", reason: "CALLER_BLOCKED", backend: "orders", route_id: "r", subject: "no-gateway-line", tenant: "t1" }) },
    { tag: "ingress.gateway-limiter", text: JSON.stringify({ time: now, level: "WARN", msg: "ingress limit refused", decision_id: "dec-workload", caller: "spiffe://idp.xyz/other", status: 401, result: "DENY", reason: "GATEWAY_WORKLOAD_UNAUTHENTICATED" }) },
  ]);
  const s = await begin(page, context);
  await visit(s, "/requests?pool=ingress");
  await waitContent(page, "requests");
  const row404 = page.getByRole("row", { name: /\/no\/such\/route/ }).first();
  await expect(row404).toContainText("404");
  await expect(row404).toContainText("无判定行");
  // 判定行单独的：按判定编号才查得到，写着「只有判定行，没有网关行」
  await expect(page.getByText("dec-no-gateway-line")).toHaveCount(0);
  await page.getByLabel("判定编号（decision id）").fill("dec-no-gateway-line");
  await page.getByRole("button", { name: "查询", exact: true }).click();
  const only = page.locator("table.requests tbody tr").first();
  await expect(only).toContainText("只有判定行，没有网关行");
  await expect(only).toContainText("调用方或租户被封禁");
  await page.getByLabel("判定编号（decision id）").fill("dec-workload");
  await page.getByRole("button", { name: "查询", exact: true }).click();
  await expect(page.locator("table.requests tbody tr").first()).toContainText("来问限流服务的不是网关");
  await expect(page.locator("table.requests").getByText("未收录")).toHaveCount(0);
  await expectClean(s);
});

test("the egress audit page reads gateway-authz's own audit file: outcomes and reasons are words, nothing is 'not catalogued'", async ({ page, context }) => {
  const s = await begin(page, context);
  await visit(s, "/audit");
  await waitContent(page, "audit");
  const table = page.locator("table");
  await expect(table).toBeVisible();
  const rows = await table.locator("tbody tr").count();
  expect(rows).toBeGreaterThanOrEqual(8);
  const text = await table.innerText();
  expect(await table.getByText("未收录").count(), "codes the table does not know").toBe(0);
  expect(text.match(RAW_CODE) ?? [], "raw codes shown as text").toEqual([]);
  console.log(`audit: ${rows} rows, sentences: ${[...new Set(text.match(/[^\n\t]*(放行|拒绝|停用|授权|没有|无法|改动)[^\n\t]*/g) ?? [])].join(" | ")}`);
  await expect(table).toContainText("放行");
  // 一条一条按判定编号找
  const denied = judged["egress tenant not granted"];
  await page.getByRole("form", { name: "审计筛选" }).getByLabel("判定编号").fill(denied.decision_id);
  await page.getByRole("form", { name: "审计筛选" }).getByRole("button", { name: "查询" }).click();
  await expect(table.locator("tbody tr")).toHaveCount(1);
  await expect(table).toContainText("这个租户没有被授权");
  await expectClean(s);
});
