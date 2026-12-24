import { randomUUID } from "node:crypto";
import { expect, test, type APIRequestContext } from "@playwright/test";
import { EDGES, stats as statsReport } from "./stub/stats.mjs";

// 替身后端的流量数字（GET /v1/stats）：页面那一轮靠它。内部自洽（五类之和等于总数，序列之和等于总数，各后端之和等于总数，
// 调用方表之和等于总数），并有几种情形：最近几分钟还在变、没有数据的一段、logd 没在跑、一个格子也没有、几乎没有流量、空。
// 真的后端的同样的几条在 cmd/gateway-console/stats_test.go 与 internal/opsconsole/domain/stats_test.go。

type Point = { at: string; seconds: number; requests: number | null; ok: number | null; other: number | null; minutes: number; covered_minutes: number; settled: boolean; partial: boolean };
type Stats = {
  pool: string | null;
  from: string;
  to: string;
  granularity_seconds: number;
  histogram_edges_ms: number[];
  summary: { requests: number | null; classes: Record<string, number> | null; gateway_5xx: number | null; forwarded: number | null; latency: { p50_ms: number | null; p95_ms: number | null }; blocked_reasons: { reason: string; count: number }[]; covered_minutes: number; partial_minutes: number; minutes: number; changing: boolean };
  series: Point[];
  backends: { pool: string; backend: string | null; requests: number; p95_ms: number | null }[];
  callers: { items: { pool: string; id: string | null; requests: number }[]; other: { requests: number; merged_callers: number } | null; truncated: boolean };
  pools: { name: string; no_data: boolean; data_until: string | null; settled_until: string | null; computed_at: string | null; last_line_at: string | null; covered_minutes: number }[];
  collection: { alive: boolean; alive_at: string | null; age_seconds: number | null };
};

async function get(request: APIRequestContext, query: string, scenario = "normal") {
  const r = await request.get(`/ops/v1/stats${query ? "?" + query : ""}`, { headers: { Cookie: `idp_stub=${scenario}.${randomUUID()}` } });
  return { status: r.status(), body: (await r.json()) as Stats };
}

const sum = (xs: (number | null)[]) => xs.reduce<number>((a, b) => a + (b ?? 0), 0);

test("the numbers add up for every pool and range: five classes, the series, the backends", async ({ request }) => {
  for (const pool of ["", "ingress", "wanbexpress", "sfintl"]) {
    for (const range of ["", "since=" + new Date(Date.now() - 15 * 60_000).toISOString(), "since=" + new Date(Date.now() - 24 * 3600_000).toISOString(), "since=" + new Date(Date.now() - 7 * 24 * 3600_000).toISOString()]) {
      const { status, body } = await get(request, [pool && `pool=${pool}`, range].filter(Boolean).join("&"));
      expect(status).toBe(200);
      const total = body.summary.requests!;
      expect(total, `${pool} ${range}`).toBeGreaterThan(0);
      expect(sum(Object.values(body.summary.classes!))).toBe(total);
      expect(sum(body.series.map((p) => p.requests))).toBe(total);
      expect(sum(body.backends.map((b) => b.requests))).toBe(total);
      expect(body.series.length).toBeLessThanOrEqual(120);
      for (const p of body.series) if (p.requests !== null) expect(p.ok! + p.other!).toBe(p.requests);
      expect(sum(body.summary.blocked_reasons.map((r) => r.count))).toBe(body.summary.classes!.blocked + body.summary.classes!.unauthenticated);
      expect(body.histogram_edges_ms).toEqual(EDGES);
      // 调用方：按整小时数，每个池每小时的调用方表加「其它」就是那个小时的总数；整段范围的总数不小于范围内的（小时是向外取整的）
      const callers = sum(body.callers.items.map((c) => c.requests)) + (body.callers.other?.requests ?? 0);
      if (!body.callers.truncated) expect(callers).toBeGreaterThanOrEqual(total);
    }
  }
});

test("per route: only when asked for, and the routes add up to the same requests as the callers do, class by class and hour by hour", async ({ request }) => {
  type Row = { pool: string; route: string | null; requests: number; forwarded: number; outcome: Record<string, number>; upstream_errors: number; gateway_5xx: number; p50_ms: number | null; p95_ms: number | null; trend: { requests: (number | null)[]; denied: (number | null)[] } };
  type Block = { from: string; to: string; items: Row[]; unknown_hours: number; trend_step_seconds: number };
  expect("routes" in (await get(request, "pool=ingress")).body).toBe(false);
  expect((await get(request, "pool=ingress&routes=1")).status).toBe(400);
  for (const pool of ["ingress", "wanbexpress", "sfintl"]) {
    const since = new Date(Date.now() - 24 * 3600_000).toISOString();
    const { body } = await get(request, `pool=${pool}&since=${since}&callers=50&routes=true`);
    const routes = (body as unknown as { routes: Block }).routes;
    const callers = sum(body.callers.items.map((c) => c.requests)) + (body.callers.other?.requests ?? 0);
    expect(sum(routes.items.map((r) => r.requests)), pool).toBe(callers);
    expect(routes.unknown_hours).toBe(0);
    for (const r of routes.items) {
      expect(sum(Object.values(r.outcome)), `${pool} ${r.route}`).toBe(r.requests);
      expect(sum(r.trend.requests)).toBe(r.requests);
      expect(sum(r.trend.denied)).toBe(r.outcome.denied);
      if (r.forwarded > 0) expect(r.p50_ms!).toBeLessThanOrEqual(r.p95_ms!);
    }
  }
  const old = (await get(request, `pool=ingress&routes=true&since=${new Date(Date.now() - 24 * 3600_000).toISOString()}`, "routesPartial")).body as unknown as { routes: Block };
  expect(old.routes.unknown_hours).toBeGreaterThan(10);
  expect(old.routes.items[0].trend.requests[0]).toBeNull(); // 不知道，不是 0
});

test("the range is rounded out to whole minutes, bounded to seven days, and the series keeps to 120 points", async ({ request }) => {
  const a = await get(request, "since=2026-01-01T00:00:00Z");
  expect(a.status).toBe(400);
  expect((await get(request, "callers=51")).status).toBe(400);
  expect((await get(request, "pool=nope")).status).toBe(404);
  const t = Date.now();
  const r = (await get(request, `since=${new Date(t - 3600_000 - 20_000).toISOString()}&until=${new Date(t - 5000).toISOString()}`)).body;
  expect(Date.parse(r.from) % 60_000).toBe(0);
  expect(Date.parse(r.to) % 60_000).toBe(0);
  expect(Date.parse(r.from)).toBeLessThanOrEqual(t - 3600_000 - 20_000);
  expect(Date.parse(r.to)).toBeGreaterThanOrEqual(t - 5000);
  for (const [span, g] of [[15 * 60_000, 60], [3600_000, 60], [24 * 3600_000, 900], [7 * 24 * 3600_000, 7200]] as const) {
    const s = (await get(request, `since=${new Date(Date.now() - span).toISOString()}`)).body;
    expect(s.granularity_seconds, `${span}`).toBe(g);
  }
});

test("the newest minutes are still changing and the older ones are settled", async ({ request }) => {
  const { body } = await get(request, "pool=ingress");
  expect(body.summary.changing).toBe(true);
  const unsettled = body.series.filter((p) => !p.settled);
  expect(unsettled.length).toBeGreaterThanOrEqual(6);
  expect(unsettled.length).toBeLessThanOrEqual(8);
  expect(body.series.slice(0, 40).every((p) => p.settled)).toBe(true);
  // 已经定下来的在前：不会有「已定下来」夹在「还在变」之后
  const first = body.series.findIndex((p) => !p.settled);
  expect(body.series.slice(first).every((p) => !p.settled)).toBe(true);
  const pool = body.pools[0];
  expect(Date.parse(pool.settled_until!)).toBeLessThan(Date.now() - 5 * 60_000);
  expect(Date.parse(pool.computed_at!)).toBeGreaterThan(Date.now() - 60_000);
  expect(body.collection.alive).toBe(true);
});

test("a stretch the collector did not listen to is null, not zero", async ({ request }) => {
  const { body } = await get(request, "pool=ingress", "statsGap");
  const nulls = body.series.filter((p) => p.requests === null);
  expect(nulls.length).toBeGreaterThan(10);
  expect(nulls.every((p) => p.ok === null && p.other === null && p.covered_minutes === 0)).toBe(true);
  // 前后都有数
  expect(body.series[0].requests).not.toBeNull();
  expect(body.series.at(-1)!.requests).not.toBeNull();
  // 停和起的那两个分钟只听了一部分
  expect(body.series.filter((p) => p.partial).length).toBeGreaterThanOrEqual(2);
  expect(body.summary.partial_minutes).toBeGreaterThanOrEqual(2);
  expect(sum(body.series.map((p) => p.requests))).toBe(body.summary.requests);
});

test("the collector is not running: no cells after it stopped, the marker is old, nothing says zero", async ({ request }) => {
  const { body } = await get(request, "", "statsDown");
  expect(body.collection.alive).toBe(false);
  expect(body.collection.age_seconds).toBeGreaterThan(40 * 60);
  const tail = body.series.slice(-30);
  expect(tail.every((p) => p.requests === null)).toBe(true);
  expect(body.summary.requests).toBeGreaterThan(0);
  // 总览里每个池一项「日志收集没在跑」
  const r = await request.get("/ops/v1/overview", { headers: { Cookie: `idp_stub=statsDown.${randomUUID()}` } });
  const items = ((await r.json()) as { attention: { kind: string; pool: string; severity: string; facts: Record<string, unknown> }[] }).attention.filter((a) => a.kind === "log_collection_down");
  // 一个 logd 一项：pool 为空，facts.pools 列出它管的三个池
  expect(items.length).toBe(1);
  expect(items[0].pool).toBe("");
  expect(items[0].facts.pools).toEqual(["ingress", "sfintl", "wanbexpress"]);
  expect(items.every((i) => i.severity === "watch" && i.facts.marker === "stale" && typeof i.facts.last_alive_at === "string")).toBe(true);
});

test("a collector that never ran: no cells at all, everything null", async ({ request }) => {
  const { body } = await get(request, "", "statsNone");
  expect(body.summary.requests).toBeNull();
  expect(body.summary.classes).toBeNull();
  expect(body.summary.latency.p95_ms).toBeNull();
  expect(body.series.every((p) => p.requests === null)).toBe(true);
  expect(body.pools.every((p) => p.no_data && p.data_until === null && p.last_line_at === null)).toBe(true);
  expect(body.collection).toMatchObject({ alive: false, alive_at: null, age_seconds: null });
  const r = await request.get("/ops/v1/overview", { headers: { Cookie: `idp_stub=statsNone.${randomUUID()}` } });
  const items = ((await r.json()) as { attention: { kind: string; facts: Record<string, unknown> }[] }).attention.filter((a) => a.kind === "log_collection_down");
  expect(items.length).toBe(1);
  expect(items[0].facts.marker).toBe("missing");
});

test("almost no traffic: mostly zeros, a few ones, and the last line is days old without that being 'no data'", async ({ request }) => {
  const { body } = await get(request, "", "quiet");
  expect(body.summary.requests).toBeLessThan(200);
  const zeros = body.series.filter((p) => p.requests === 0).length;
  expect(zeros).toBeGreaterThan(body.series.length / 2);
  expect(body.series.every((p) => p.requests !== null)).toBe(true);
  expect(body.pools.every((p) => !p.no_data && Date.now() - Date.parse(p.last_line_at!) > 2 * 24 * 3600_000)).toBe(true);
  expect(body.collection.alive).toBe(true);
});

// 几乎没有流量的情形一天里任何时候都是这个样子：直接问替身的函数（它的 now 是参数，页面够不到），一天 24 个整点各问一次（再错开 17 分钟零 5 秒与半小时）。
test("almost no traffic holds at every hour of the day, not only when the test happens to run", () => {
  const base = Date.UTC(2026, 11, 9);
  let ones = 0;
  for (const offset of [0, 17 * 60_000 + 5000, 30 * 60_000]) {
    for (let h = 0; h < 24; h++) {
      const now = base + h * 3600_000 + offset;
      for (const pool of ["", "ingress", "wanbexpress", "sfintl"]) {
        const r = statsReport(new URLSearchParams(pool ? { pool } : {}), "quiet", pool || undefined, now);
        const body = r.body as unknown as Stats;
        const at = `hour ${h} +${offset / 1000}s pool ${pool || "all"}`;
        expect(body.summary.requests, at).toBeLessThan(200);
        const zeros = body.series.filter((p) => p.requests === 0).length;
        expect(zeros, at).toBeGreaterThan(body.series.length / 2);
        expect(body.series.every((p) => p.requests !== null), at).toBe(true);
        ones += body.summary.requests!;
      }
    }
  }
  expect(ones).toBeGreaterThan(20); // 有那么几个 1，不是全零
  // 24 小时的范围（总览与调用方页的默认）也是几十个，不是几百个
  for (let h = 0; h < 24; h++) {
    const r = statsReport(new URLSearchParams({ since: new Date(base + h * 3600_000 - 24 * 3600_000).toISOString() }), "quiet", undefined, base + h * 3600_000);
    expect((r.body as unknown as Stats).summary.requests, `24h range ending hour ${h}`).toBeLessThan(400);
  }
});

test("empty: listening, but nothing came", async ({ request }) => {
  const { body } = await get(request, "", "empty");
  expect(body.summary.requests).toBe(0);
  expect(Object.values(body.summary.classes!).every((n) => n === 0)).toBe(true);
  expect(body.summary.latency.p50_ms).toBeNull();
  expect(body.series.every((p) => p.requests === 0)).toBe(true);
  expect(body.backends).toEqual([]);
  expect(body.callers.items).toEqual([]);
});

test("callers: the cap merges the rest into other and says how many", async ({ request }) => {
  const { body } = await get(request, "pool=ingress&callers=3");
  expect(body.callers.items.length).toBe(3);
  expect(body.callers.truncated).toBe(true);
  expect(body.callers.other!.merged_callers).toBeGreaterThan(0);
  const pools = new Set(body.callers.items.map((c) => c.pool));
  expect(pools).toEqual(new Set(["ingress"]));
  const eg = (await get(request, "pool=wanbexpress")).body;
  expect(eg.callers.other).toBeNull();
});

test("a viewer reads it too", async ({ request }) => {
  const { status } = await get(request, "", "viewer");
  expect(status).toBe(200);
});
