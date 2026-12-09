import fs from "node:fs";
import { randomUUID } from "node:crypto";
import { expect, test, type APIRequestContext } from "@playwright/test";
import { CLASSES, classOf, forwardedOf, matchesQ } from "./stub/requests.mjs";

// 替身后端的请求查询（翻页、结果类别、一个框搜）：页面那一轮靠它。规则与真的后端相同：同一份例子
// （contracts/console/request-rules.json）真的后端跑一遍（cmd/gateway-console/rows_test.go），这里跑一遍。

type Row = {
  gateway: Record<string, unknown> | null;
  decisions: Record<string, unknown>[];
  at: string;
  class: string;
  forwarded: string;
  duration_ms: number | null;
  trace_id: string | null;
};
type Result = { requests: Row[]; truncated: boolean; missing_days: string[]; next_cursor?: string; scan_limit_reached: boolean; scanned_lines: number };

const cases = JSON.parse(fs.readFileSync("../contracts/console/request-rules.json", "utf8")).rows as { name: string; gateway: Record<string, unknown> | null; decisions: Record<string, unknown>[]; class: string; forwarded: string }[];

test("the stub applies the same class and forwarded rules as the real back end", () => {
  for (const c of cases) {
    expect(classOf(c), c.name).toBe(c.class);
    expect(forwardedOf(c), c.name).toBe(c.forwarded);
  }
  expect(new Set(cases.map((c) => c.class))).toEqual(new Set(CLASSES));
});

// 时间每次按「现在」平移，所以不进键。
const key = (r: Row) => [r.gateway?.decision_id ?? r.decisions[0]?.decision_id, r.gateway?.path, r.gateway?.status, r.class].join("|");

async function get(request: APIRequestContext, query: string, scenario = "normal"): Promise<{ status: number; body: Result }> {
  const r = await request.get(`/ops/v1/requests?${query}`, { headers: { Cookie: `idp_stub=${scenario}.${randomUUID()}` } });
  return { status: r.status(), body: (await r.json()) as Result };
}

async function walk(request: APIRequestContext, base: string, size: number, scenario = "normal") {
  const rows: Row[] = [];
  let cursor = "";
  for (let i = 0; i < 100; i++) {
    const { status, body } = await get(request, `${base}&page_size=${size}${cursor ? `&cursor=${cursor}` : ""}`, scenario);
    expect(status).toBe(200);
    rows.push(...body.requests);
    if (!body.next_cursor) {
      expect(body.truncated).toBe(false);
      return rows;
    }
    expect(body.truncated).toBe(true);
    cursor = body.next_cursor;
  }
  throw new Error("the cursor never ends");
}

for (const pool of ["ingress", "wanbexpress"]) {
  test(`${pool}: the cursor pages are the same rows, in the same order, as one query`, async ({ request }) => {
    const once = (await get(request, `pool=${pool}&page_size=200`)).body;
    expect(once.next_cursor).toBeUndefined();
    expect(once.requests.length).toBeGreaterThanOrEqual(5);
    for (const size of [1, 2, 3, 50]) {
      const pages = await walk(request, `pool=${pool}`, size);
      expect(pages.map(key)).toEqual(once.requests.map(key));
    }
    // 老名字 limit 照旧
    expect((await get(request, `pool=${pool}&limit=2`)).body.requests).toHaveLength(2);
  });

  test(`${pool}: each class gives only its rows, and the classes together are all the rows`, async ({ request }) => {
    const all = (await get(request, `pool=${pool}&page_size=200`)).body.requests;
    let total = 0;
    for (const cls of CLASSES) {
      const rows = (await get(request, `pool=${pool}&page_size=200&class=${cls}`)).body.requests;
      expect(rows.every((r) => r.class === cls), cls).toBe(true);
      total += rows.length;
      // 翻着页也一样
      expect((await walk(request, `pool=${pool}&class=${cls}`, 1)).map(key)).toEqual(rows.map(key));
    }
    expect(total).toBe(all.length);
  });
}

test("the ingress fixture has every class; the egress fixture has a decision with no gateway line and a trace id", async ({ request }) => {
  const ingress = (await get(request, "pool=ingress&page_size=200")).body.requests;
  expect(new Set(ingress.map((r) => r.class))).toEqual(new Set(CLASSES));
  const egress = (await get(request, "pool=wanbexpress&page_size=200")).body.requests;
  const orphan = egress.filter((r) => r.gateway === null);
  expect(orphan).toHaveLength(1);
  expect(orphan[0]).toMatchObject({ class: "blocked", forwarded: "no", duration_ms: null, trace_id: "9a0364b9e99bb480dd25e1f0284c8555" });
  const ok = egress.find((r) => r.class === "ok")!;
  expect(ok.trace_id).toBe("4bf92f3577b34da6a3ce929d0e0e4736");
  expect(ok.duration_ms).toBe(212);
  expect(ok.decisions[0]).toMatchObject({ account: "acct-wanb-0042", operation_id: "createOrder", policy_version: "p-17", result: "ALLOW", reason: "ACTIVE_ACCOUNT_GRANT" });
});

test("a query that finds one row by each of the eight fields; a trace id is the 32 characters only", async ({ request }) => {
  const find = async (pool: string, q: string) => (await get(request, `pool=${pool}&page_size=200&q=${encodeURIComponent(q)}`)).body.requests;
  expect((await find("ingress", "SKU-1002")).map((r) => r.gateway?.path)).toEqual(["/api/v2/inventory/items/SKU-1002"]); // 路径
  expect((await find("ingress", "load-test")).length).toBe(1); // 调用方
  expect((await find("ingress", "myshop-0193")).length).toBeGreaterThan(1); // 租户
  expect((await find("ingress", "orders-service-prod")).length).toBeGreaterThan(1); // 后端（只在限流服务的行里）
  expect((await find("ingress", "dec-5a17cc51-0003")).length).toBe(1); // 判定编号
  expect((await find("wanbexpress", "acct-wanb-0042")).length).toBeGreaterThan(1); // 账户
  expect((await find("wanbexpress", "noSuchOperation")).length).toBe(1); // 操作
  expect((await find("wanbexpress", "4bf92f3577b34da6")).map((r) => r.trace_id)).toEqual(["4bf92f3577b34da6a3ce929d0e0e4736"]); // trace id
  expect(await find("wanbexpress", "00f067aa0ba902b7")).toEqual([]); // span id 不是
  expect(await find("ingress", ".*")).toEqual([]); // 不是正则
  expect((await find("wanbexpress", "ACCT-WANB")).length).toBeGreaterThan(1); // 不分大小写
  expect(matchesQ({ gateway: null, decisions: [{ traceparent: "00-" + "a".repeat(32) + "-bbbbbbbbbbbbbbbb-01" }] }, "00-")).toBe(false);
});

test("bad parameters are 400 and a cursor only works with the filters it was made for", async ({ request }) => {
  for (const query of ["page_size=201", "page_size=0", "page_size=x", "class=fine", `q=${"a".repeat(129)}`, "cursor=garbage"]) {
    expect((await get(request, `pool=ingress&${query}`)).status, query).toBe(400);
  }
  const first = (await get(request, "pool=ingress&page_size=2&class=ok")).body;
  expect(first.next_cursor).toBeTruthy();
  expect((await get(request, `pool=ingress&page_size=2&class=blocked&cursor=${first.next_cursor}`)).status).toBe(400);
  expect((await get(request, `pool=ingress&page_size=2&class=ok&q=x&cursor=${first.next_cursor}`)).status).toBe(400);
  expect((await get(request, `pool=ingress&page_size=2&class=ok&cursor=${first.next_cursor}`)).status).toBe(200);
});

test("scanLimit: a filtered query stops early, says so, and the cursor goes on to the same rows", async ({ request }) => {
  const once = (await get(request, "pool=ingress&page_size=200&class=blocked")).body.requests;
  const first = (await get(request, "pool=ingress&page_size=50&class=blocked", "scanLimit")).body;
  expect(first.scan_limit_reached).toBe(true);
  expect(first.next_cursor).toBeTruthy();
  expect(first.requests.length).toBeLessThan(once.length);
  const all = await walk(request, "pool=ingress&class=blocked", 50, "scanLimit");
  expect(all.map(key)).toEqual(once.map(key));
  // 不带条件的不受影响
  expect((await get(request, "pool=ingress&page_size=3", "scanLimit")).body.scan_limit_reached).toBe(false);
});

test("missingDay: the missing days are listed; otherwise none", async ({ request }) => {
  expect((await get(request, "pool=ingress")).body.missing_days).toEqual([]);
  expect((await get(request, "pool=ingress", "missingDay")).body.missing_days).toHaveLength(1);
});
