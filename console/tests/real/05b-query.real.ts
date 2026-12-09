// 请求查询（ADR-0032 工作包 2 的后端）对着真的进程：真的限流服务与 gateway-authz 的判定行经真的 gateway-logd 落盘，
// 真的 gateway-console 读。网关行是照网关的写法拼的（真的网关不在）。只测接口，请求页这一轮没有重做。
import { randomUUID } from "node:crypto";
import { expect, test, type APIRequestContext } from "@playwright/test";
import { apiGet, control, traffic } from "./support";

type Line = Record<string, any>;
type Row = { gateway: Line | null; decisions: Line[]; at: string; class: string; forwarded: string; duration_ms: number | null; trace_id: string | null };
type Result = { requests: Row[]; truncated: boolean; missing_days: string[]; next_cursor?: string; scan_limit_reached: boolean; scanned_lines: number };

const marker = "qq" + randomUUID().slice(0, 8);
const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));
const CLASSES = ["ok", "blocked", "upstream_error", "unauthenticated", "other"];
const traceId = "4bf92f3577b34da6a3ce929d0e0e4736";

async function query(request: APIRequestContext, params: Record<string, string | number>): Promise<Result> {
  const qs = new URLSearchParams(Object.entries(params).map(([k, v]) => [k, String(v)]));
  const r = await apiGet<Result>(request, `/requests?${qs}`);
  expect(r.status, JSON.stringify(r.body)).toBe(200);
  return r.body;
}

async function walk(request: APIRequestContext, params: Record<string, string | number>, size: number) {
  const rows: Row[] = [];
  let pages = 0;
  let cursor = "";
  for (; pages < 200; ) {
    const res = await query(request, { ...params, page_size: size, ...(cursor ? { cursor } : {}) });
    pages++;
    rows.push(...res.requests);
    if (!res.next_cursor) return { rows, pages };
    cursor = res.next_cursor;
  }
  throw new Error("the cursor never ends");
}

const ident = (r: Row) => JSON.stringify([r.gateway?.ts, r.gateway?.decision_id ?? r.decisions[0]?.decision_id, r.decisions.map((d) => d.ts)]);

test.describe.configure({ mode: "serial" });

test.beforeAll(async ({ request }) => {
  const now = () => new Date().toISOString();
  const t = `t-${marker}`;
  // 入口：放行（五条，各有各的路径）、被限流、被封禁（真的封禁，之后解掉）、令牌里没有调用方
  const allowed = [];
  for (let i = 0; i < 5; i++) allowed.push(...(await traffic(request, [{ subject: `${marker}-caller-a`, tenant: t, backend: `be-${marker}`, route: "inv-get", path: `/v1/${marker}/items/${i}` }])));
  await traffic(request, [{ subject: `${marker}-caller-b`, tenant: t, backend: "orders", route: "orders-get", count: 8, path: `/v1/${marker}/orders` }]);
  const blk = await (await import("./support")).apiPost(request, "/blocks", { pool: "ingress", kind: "subject", value: `${marker}-blocked`, reason: "real: query fixture" });
  expect(blk.status).toBe(200);
  await traffic(request, [{ subject: `${marker}-blocked`, tenant: t, backend: `be-${marker}`, route: "inv-get", path: `/v1/${marker}/blocked` }]);
  const id = (await apiGet(request, "/blocks?pool=ingress")).body.blocks.find((b: any) => b.value === `${marker}-blocked`).id;
  expect((await (await import("./support")).apiPost(request, "/blocks/remove", { pool: "ingress", id, reason: "real: query fixture done" })).status).toBe(200);
  await traffic(request, [{ subject: "", tenant: t, backend: `be-${marker}`, route: "inv-get", path: `/v1/${marker}/nobody` }]);
  // 入口：转给后端而后端出错（真的放行判定加一条 502 的网关行）、没有匹配的路由（只有网关行）、令牌没过（401，没有判定）、只有判定行
  const at = now();
  const lim = (id: string, over: Line) => ({ tag: "ingress.gateway-limiter", text: JSON.stringify({ time: at, level: "INFO", msg: "ingress limit", decision_id: id, status: 200, result: "ALLOW", reason: "WITHIN_LIMITS", backend: `be-${marker}`, route_id: "r", subject: `${marker}-caller-c`, tenant: t, ...over }) });
  const gw = (status: number, path: string, extra = "") => ({ tag: "ingress.agentgateway", text: `${at}\tinfo\trequest listener=https http.method=GET http.status=${status} http.path="${path}" duration=9ms ${extra}` });
  await control(request, "/logs", [
    lim(`dec-${marker}-up`, {}),
    gw(502, `/v1/${marker}/upstream`, `tenant_ref="${t}" subject_ref="${marker}-caller-c" limit_decision_id="dec-${marker}-up"`),
    gw(404, `/v1/${marker}/no-route`),
    gw(401, `/v1/${marker}/no-token`),
    lim(`dec-${marker}-alone`, { status: 403, result: "DENY", reason: "RATE_LIMITED", subject: `${marker}-caller-d` }),
  ]);
  // 出站：放行（带 trace id）、操作不在清单里（被拒绝）、以及一条只有 gateway-authz 的行
  await traffic(request, [
    { pool: "wanbexpress", tenant: "t1", operation: "tracking.get", traceparent: `00-${traceId}-00f067aa0ba902b7-01` },
    { pool: "wanbexpress", subject: `${marker}-svc`, tenant: t, operation: "no.such.op" },
  ]);
  await control(request, "/logs", [
    { tag: "wanbexpress.gateway-authz", text: JSON.stringify({ time: now(), level: "WARN", msg: "egress authorization", endpoint: "/v1/extauthz/check", caller: "spiffe://idp.xyz/gateway", status: 403, result: "DENY", reason: "OPERATION_BANNED", decision_id: `dec-${marker}-egress-alone`, route_id: "carrier-cancel", provider_id: "carrier", operation_id: `op-${marker}`, environment: "TEST", tenant: t, subject: "svc", account: `acct-${marker}`, policy_version: "p-1", traceparent: "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01" }) },
  ]);
  void allowed;
  await expect.poll(async () => (await query(request, { pool: "ingress", q: marker, page_size: 200 })).requests.length, { timeout: 15_000 }).toBeGreaterThanOrEqual(5 + 8 + 1 + 1 + 4);
  await expect.poll(async () => (await query(request, { pool: "wanbexpress", q: marker, page_size: 200 })).requests.length, { timeout: 15_000 }).toBeGreaterThanOrEqual(2);
  await sleep(500);
});

test("the cursor pages are exactly the rows one big query gives, in the same order; every class is there and the five classes add up", async ({ request }) => {
  const once = await query(request, { pool: "ingress", q: marker, page_size: 200 });
  expect(once.next_cursor).toBeUndefined();
  expect(once.truncated).toBe(false);
  expect(once.scan_limit_reached).toBe(false);
  expect(once.requests.length).toBe(5 + 8 + 1 + 1 + 4);
  for (const size of [1, 3, 7, 50]) {
    const { rows, pages } = await walk(request, { pool: "ingress", q: marker }, size);
    expect(rows.map(ident), `page size ${size}`).toEqual(once.requests.map(ident));
    expect(pages).toBe(Math.ceil(once.requests.length / size));
  }
  const counts: Record<string, number> = {};
  let total = 0;
  for (const cls of CLASSES) {
    const rows = (await query(request, { pool: "ingress", q: marker, class: cls, page_size: 200 })).requests;
    expect(rows.every((r) => r.class === cls), cls).toBe(true);
    counts[cls] = rows.length;
    total += rows.length;
    // 翻着页也一样
    expect((await walk(request, { pool: "ingress", q: marker, class: cls }, 2)).rows.map(ident)).toEqual(rows.map(ident));
  }
  console.log("ingress classes for the batch: " + JSON.stringify(counts));
  expect(total).toBe(once.requests.length);
  // ok：五条放行加那些放行的（被限流那批八次里放行了几次）；每类至少有一条
  expect(counts.blocked).toBeGreaterThanOrEqual(3); // 被限流、被封禁、只有判定行的 429
  expect(counts.upstream_error).toBe(1);
  expect(counts.unauthenticated).toBe(2); // 令牌里没有调用方（判定行 UNAUTHENTICATED）与没有判定的 401
  expect(counts.other).toBe(1); // 没有匹配路由的 404
  expect(counts.ok).toBeGreaterThanOrEqual(5);
  // 每一类里行的内容：判定与转发
  const by = (cls: string) => once.requests.filter((r) => r.class === cls);
  for (const r of by("blocked")) expect(r.forwarded).toBe("no");
  for (const r of by("ok")) expect([r.forwarded, r.gateway?.status]).toEqual(["yes", 200]);
  expect(by("upstream_error")[0]).toMatchObject({ forwarded: "yes", duration_ms: 9 });
  expect(by("upstream_error")[0].gateway!.status).toBe(502);
});

test("a request with only a decision line is in the ordinary query, marked by a null gateway", async ({ request }) => {
  const rows = (await query(request, { pool: "ingress", q: marker, page_size: 200 })).requests;
  const alone = rows.filter((r) => r.gateway === null);
  expect(alone).toHaveLength(1);
  expect(alone[0]).toMatchObject({ class: "blocked", forwarded: "no", duration_ms: null, trace_id: null });
  expect(alone[0].decisions[0]).toMatchObject({ decision_id: `dec-${marker}-alone`, reason: "RATE_LIMITED" });
  expect(alone[0].at).toBe(alone[0].decisions[0].ts);
  // 没有判定行的网关行也在：没有匹配路由的 404
  const noRoute = rows.find((r) => r.gateway?.path === `/v1/${marker}/no-route`)!;
  expect(noRoute).toMatchObject({ decisions: [], class: "other", forwarded: "unknown", duration_ms: 9 });
});

test("the search box: caller, tenant, path, backend, decision id, trace id, account, operation; not a regular expression", async ({ request }) => {
  const find = async (pool: string, q: string) => (await query(request, { pool, q, page_size: 200 })).requests;
  // 入口：调用方、租户、路径、后端（只在限流服务的行里）、判定编号
  expect((await find("ingress", `${marker}-caller-a`)).length).toBe(5);
  expect((await find("ingress", `t-${marker}`.toUpperCase())).length).toBe(5 + 8 + 1 + 1 + 2); // 租户，不分大小写
  expect((await find("ingress", `/v1/${marker}/items/3`)).map((r) => r.gateway?.path)).toEqual([`/v1/${marker}/items/3`]);
  expect((await find("ingress", `be-${marker}`)).length).toBeGreaterThanOrEqual(9);
  expect((await find("ingress", `dec-${marker}-up`)).map((r) => r.class)).toEqual(["upstream_error"]);
  expect((await find("ingress", `${marker}-caller-d`)).map((r) => r.gateway)).toEqual([null]); // 只有判定行的，按它的调用方也找得到
  // 出站：账户、操作、trace id（整个 traceparent 里只有中间那 32 个字符算）
  expect((await find("wanbexpress", `acct-${marker}`)).map((r) => r.decisions[0].decision_id)).toEqual([`dec-${marker}-egress-alone`]);
  expect((await find("wanbexpress", `op-${marker}`)).length).toBe(1);
  const tr = await find("wanbexpress", traceId.slice(4, 24));
  expect(tr).toHaveLength(1);
  expect(tr[0].trace_id).toBe(traceId);
  expect(await find("wanbexpress", "00f067aa0ba902b7")).toEqual([]);
  expect(await find("ingress", ".*")).toEqual([]);
  expect((await apiGet(request, `/requests?pool=ingress&q=${"x".repeat(129)}`)).status).toBe(400);
});

test("an egress row carries gateway-authz's fields; a denied one was not forwarded; the trace id is the one the request carried", async ({ request }) => {
  const rows = (await query(request, { pool: "wanbexpress", q: marker, page_size: 200 })).requests;
  expect(rows).toHaveLength(2);
  const traced = (await query(request, { pool: "wanbexpress", q: traceId, page_size: 200 })).requests;
  expect(traced).toHaveLength(1);
  const ok = traced[0];
  expect(ok).toMatchObject({ class: "ok", forwarded: "yes", duration_ms: 7 });
  expect(ok.decisions).toHaveLength(1);
  expect(ok.decisions[0]).toMatchObject({ source: "gateway-authz", result: "ALLOW", operation_id: "tracking.get", provider_id: "carrier", environment: "TEST", tenant: "t1", subject: "svc" });
  expect(ok.decisions[0].reason).toBeTruthy();
  expect(ok.decisions[0].policy_version).toBeTruthy();
  expect(ok.decisions[0].decision_id).toBe(ok.gateway!.decision_id); // 按判定编号接到网关行上
  expect(ok.decisions[0].traceparent).toContain(traceId);
  const denied = rows.find((r) => r.gateway?.status === 403)!;
  expect(denied).toMatchObject({ class: "blocked", forwarded: "no", trace_id: null });
  const alone = rows.find((r) => r.gateway === null)!;
  expect(alone).toMatchObject({ class: "blocked", forwarded: "no", trace_id: "0af7651916cd43dd8448eb211c80319c" });
  expect(alone.decisions[0]).toMatchObject({ account: `acct-${marker}`, operation_id: `op-${marker}`, reason: "OPERATION_BANNED" });
});

test("lines written while paging do not show up in later pages and nothing that was shown comes again", async ({ request }) => {
  const once = await query(request, { pool: "ingress", q: marker, page_size: 200 });
  const first = await query(request, { pool: "ingress", q: marker, page_size: 4 });
  expect(first.next_cursor).toBeTruthy();
  // 写进来的新请求带着同一个标记，所以如果后面的页里出现了它们，就是错的
  await traffic(request, [{ subject: `${marker}-caller-late`, tenant: `t-${marker}`, backend: `be-${marker}`, route: "inv-get", count: 3, path: `/v1/${marker}/late` }]);
  await sleep(1200);
  const rows = [...first.requests];
  let cursor = first.next_cursor;
  while (cursor) {
    const res = await query(request, { pool: "ingress", q: marker, page_size: 4, cursor });
    rows.push(...res.requests);
    cursor = res.next_cursor;
  }
  expect(rows.map(ident)).toEqual(once.requests.map(ident));
  expect(rows.some((r) => r.gateway?.path === `/v1/${marker}/late`)).toBe(false);
  // 而新的一次查询里有它们
  expect((await query(request, { pool: "ingress", q: `${marker}-caller-late`, page_size: 200 })).requests).toHaveLength(3);
});

test("bad cursors and filters are refused; missing days are listed", async ({ request }) => {
  const first = await query(request, { pool: "ingress", q: marker, page_size: 2 });
  const c = first.next_cursor!;
  for (const path of [
    `/requests?pool=ingress&q=${marker}&page_size=2&cursor=garbage`,
    `/requests?pool=ingress&q=${marker}&page_size=2&class=ok&cursor=${c}`,
    `/requests?pool=ingress&q=other&page_size=2&cursor=${c}`,
    `/requests?pool=ingress&page_size=201`,
    `/requests?pool=ingress&class=nope`,
  ]) expect((await apiGet(request, path)).status, path).toBe(400);
  const days = (await query(request, { pool: "ingress", since: new Date(Date.now() - 3 * 86400_000).toISOString(), page_size: 1 })).missing_days;
  expect(days.length).toBeGreaterThanOrEqual(2);
  expect([...days].sort()).toEqual(days);
  expect(days.every((d) => /^\d{4}-\d\d-\d\d$/.test(d))).toBe(true);
});
