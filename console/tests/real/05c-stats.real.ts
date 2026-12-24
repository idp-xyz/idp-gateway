// 流量数字（ADR-0032 工作包 3 的后端）对着真的进程：真的限流服务与 gateway-authz 的判定行经真的 gateway-logd 落盘，
// gateway-logd 自己算计数文件，真的 gateway-console 读。网关行是照网关的写法拼的（真的网关不在）。
// 架子把 gateway-logd 的时间缩短了（存活标记 1 秒、落盘一轮 2 秒、一分钟结束 2 秒后定下来、每小时留 8 个调用方）：线上的缺省是 5 秒、30 秒、6 分钟、200 个。
import { randomUUID } from "node:crypto";
import { expect, test, type APIRequestContext } from "@playwright/test";
import { classOf } from "../stub/requests.mjs";
import { apiGet, control, damageStats, fileText, logFile, logFiles, startLogd, stopLogd, traffic } from "./support";

type Line = Record<string, any>;
type Point = { at: string; seconds: number; requests: number | null; ok: number | null; other: number | null; minutes: number; covered_minutes: number; settled: boolean; partial: boolean };
type Stats = {
  pool: string | null;
  from: string;
  to: string;
  granularity_seconds: number;
  summary: { requests: number | null; classes: Record<string, number> | null; gateway_5xx: number | null; forwarded: number | null; latency: { p50_ms: number | null; p95_ms: number | null }; blocked_reasons: { reason: string; count: number }[]; minutes: number; covered_minutes: number; partial_minutes: number; changing: boolean };
  series: Point[];
  backends: { pool: string; backend: string | null; requests: number; forwarded: number; gateway_5xx: number }[];
  callers: { items: { pool: string; id: string | null; requests: number; denied: number }[]; other: { requests: number; denied: number; merged_callers: number } | null; truncated: boolean; changing: boolean };
  pools: { name: string; no_data: boolean; data_until: string | null; settled_until: string | null; computed_at: string | null; last_line_at: string | null; covered_minutes: number; partial_minutes: number }[];
  collection: { alive: boolean; alive_at: string | null; age_seconds: number | null; stale_after_seconds: number };
};

const marker = "st" + randomUUID().slice(0, 8);
const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));
const CLASSES = ["ok", "blocked", "upstream_error", "unauthenticated", "other"];
const floorMinute = (t: number) => Math.floor(t / 60_000) * 60_000;
const iso = (t: number) => new Date(t).toISOString();

async function stats(request: APIRequestContext, params: Record<string, string | number>): Promise<Stats> {
  const qs = new URLSearchParams(Object.entries(params).map(([k, v]) => [k, String(v)]));
  const r = await apiGet<Stats>(request, `/stats?${qs}`);
  expect(r.status, JSON.stringify(r.body)).toBe(200);
  return r.body;
}

// 直接读落盘的天文件，按判定编号合起来，一条条数（与 gateway-logd 和控制台用的 Go 代码无关：这是另写的一遍，类别的规则取替身那份，
// 它与真的后端跑同一份例子 contracts/console/request-rules.json）。
type Cell = { n: number; classes: number[]; e5xx: number };
async function reference(request: APIRequestContext, pool: string): Promise<{ byMinute: Map<number, Map<string, Cell>>; lines: number }> {
  const files = (await logFiles(request)).filter((f) => f.path.startsWith(`${pool}/`) && f.path.endsWith(".jsonl") && !f.path.endsWith(".stats.jsonl")).sort((a, b) => (a.path < b.path ? -1 : 1));
  const entries: Line[] = [];
  for (const f of files) {
    for (const line of (await logFile(request, f.path)).split("\n")) if (line.trim()) entries.push(JSON.parse(line));
  }
  const groups = new Map<string, { gateway: Line | null; decisions: Line[] }>();
  const list: { gateway: Line | null; decisions: Line[] }[] = [];
  for (const e of entries) {
    const id = e.decision_id as string | undefined;
    if (!id && e.source !== "agentgateway") continue; // 没有判定编号的判定行接不到任何东西，不算请求
    let g = id ? groups.get(id) : undefined;
    if (!g) {
      g = { gateway: null, decisions: [] };
      list.push(g);
      if (id) groups.set(id, g);
    }
    if (e.source === "agentgateway" && !g.gateway) g.gateway = e;
    else g.decisions.push(e);
  }
  const byMinute = new Map<number, Map<string, Cell>>();
  for (const g of list) {
    const decisions = g.decisions.filter((d) => d.source !== "agentgateway");
    const anchor = g.gateway?.ts ?? decisions.at(-1)?.ts;
    if (!anchor) continue;
    const minute = floorMinute(Date.parse(anchor));
    const backend = decisions.find((d) => d.backend)?.backend ?? decisions.find((d) => d.provider_id)?.provider_id ?? "";
    const cells = byMinute.get(minute) ?? new Map<string, Cell>();
    byMinute.set(minute, cells);
    const cell = cells.get(backend) ?? { n: 0, classes: [0, 0, 0, 0, 0], e5xx: 0 };
    cells.set(backend, cell);
    cell.n++;
    cell.classes[CLASSES.indexOf(classOf(g))]++;
    if ((g.gateway?.status ?? 0) >= 500) cell.e5xx++;
  }
  return { byMinute, lines: entries.length };
}

const totalOf = (cells: Map<string, Cell> | undefined) => [...(cells?.values() ?? [])].reduce((a, c) => a + c.n, 0);

// 范围里每个分钟都有格子（听着）且都定下来了。
async function untilSettled(request: APIRequestContext, from: number, to: number, pool = "") {
  await expect
    .poll(
      async () => {
        const s = await stats(request, { ...(pool ? { pool } : {}), since: iso(from), until: iso(to) });
        return !s.summary.changing && s.series.every((p) => p.settled);
      },
      { timeout: 120_000, intervals: [1000] },
    )
    .toBe(true);
}

// 一批已知数量的请求。返回它们落在哪一段时间。
async function sendBatch(request: APIRequestContext, backend: string, t: string, n: { allowed: number; limited: number }) {
  // 别在一分钟的头尾发：批里的请求要落在同一分钟，再等一分钟才定下来
  while (new Date().getSeconds() < 2 || new Date().getSeconds() > 45) await sleep(500);
  const started = Date.now();
  for (let i = 0; i < n.allowed; i++) await traffic(request, [{ subject: `${marker}-a${i % 3}`, tenant: t, backend, route: "inv-get", path: `/v1/${marker}/${i}` }]);
  await traffic(request, [{ subject: `${marker}-lim`, tenant: t, backend: "orders", route: "orders-get", count: n.limited, path: `/v1/${marker}/orders` }]);
  await traffic(request, [{ subject: "", tenant: t, backend, route: "inv-get", path: `/v1/${marker}/nobody` }]);
  const at = new Date().toISOString();
  const lim = (id: string, over: Line) => ({ tag: "ingress.gateway-limiter", text: JSON.stringify({ time: at, level: "INFO", msg: "ingress limit", decision_id: id, status: 200, result: "ALLOW", reason: "WITHIN_LIMITS", backend, route_id: "r", subject: `${marker}-up`, tenant: t, ...over }) });
  await control(request, "/logs", [
    lim(`dec-${marker}-${backend}-up`, {}),
    { tag: "ingress.agentgateway", text: `${at}\tinfo\trequest listener=https http.method=GET http.status=502 http.path="/v1/${marker}/up" duration=9ms tenant_ref="${t}" subject_ref="${marker}-up" limit_decision_id="dec-${marker}-${backend}-up"` },
    { tag: "ingress.agentgateway", text: `${at}\tinfo\trequest listener=https http.method=GET http.status=404 http.path="/v1/${marker}/no-route" duration=1ms` },
    { tag: "ingress.agentgateway", text: `${at}\tinfo\trequest listener=https http.method=GET http.status=401 http.path="/v1/${marker}/no-token" duration=1ms` },
  ]);
  await traffic(request, [{ pool: "wanbexpress", tenant: "t1", operation: "tracking.get", count: 3 }, { pool: "wanbexpress", subject: `${marker}-svc`, tenant: t, operation: "no.such.op" }]);
  await sleep(700);
  return { started, ended: Date.now() };
}

test.describe.configure({ mode: "serial" });

test("the numbers are the ones in the log files and the ones the request list gives, minute by minute, backend by backend, class by class", async ({ request }) => {
  test.setTimeout(240_000);
  const backend = `be-${marker}`;
  const t = `t-${marker}`;
  const b = await sendBatch(request, backend, t, { allowed: 5, limited: 8 });
  const from = floorMinute(b.started) - 60_000;
  const to = floorMinute(b.ended) + 60_000;
  await untilSettled(request, from, to);
  const all = await stats(request, { since: iso(from), until: iso(to) });
  expect(all.from).toBe(iso(from).replace(".000", ""));
  expect(all.summary.covered_minutes).toBe(all.summary.minutes);
  const refs = { ingress: await reference(request, "ingress"), wanbexpress: await reference(request, "wanbexpress") };
  console.log(`log lines: ingress ${refs.ingress.lines}, wanbexpress ${refs.wanbexpress.lines}`);
  for (const pool of ["ingress", "wanbexpress"] as const) {
    const s = await stats(request, { pool, since: iso(from), until: iso(to) });
    const ref = refs[pool].byMinute;
    // 每分钟：序列里的数 = 文件里数出来的
    let seen = 0;
    for (const p of s.series) {
      const m = Date.parse(p.at);
      const want = totalOf(ref.get(m));
      expect(p.requests, `${pool} ${p.at}`).toBe(want);
      seen += want;
    }
    expect(seen, pool).toBeGreaterThan(0);
    expect(s.summary.requests).toBe(seen);
    // 每个后端：文件里的 = 控制台给的
    const perBackend = new Map<string, number>();
    for (const [m, cells] of ref) if (m >= from && m < to) for (const [k, c] of cells) perBackend.set(k, (perBackend.get(k) ?? 0) + c.n);
    const got = new Map(s.backends.map((x) => [x.backend ?? "", x.requests]));
    expect(Object.fromEntries(got), `${pool} backends`).toEqual(Object.fromEntries(perBackend));
    // 五类：文件里的 = 控制台给的 = 请求页翻完数的
    const classes = [0, 0, 0, 0, 0];
    let e5 = 0;
    for (const [m, cells] of ref) if (m >= from && m < to) for (const c of cells.values()) { c.classes.forEach((v, i) => (classes[i] += v)); e5 += c.e5xx; }
    expect(Object.values(s.summary.classes!), `${pool} classes`).toEqual(classes);
    expect(s.summary.gateway_5xx).toBe(e5);
    for (const [i, cls] of CLASSES.entries()) {
      let count = 0;
      let cursor = "";
      for (let page = 0; page < 500; page++) {
        const r = await apiGet<any>(request, `/requests?pool=${pool}&since=${encodeURIComponent(s.from)}&until=${encodeURIComponent(s.to)}&class=${cls}&page_size=50${cursor ? `&cursor=${cursor}` : ""}`);
        expect(r.status).toBe(200);
        count += r.body.requests.length;
        if (!r.body.next_cursor) break;
        cursor = r.body.next_cursor;
      }
      expect(count, `${pool} class ${cls}: the request list vs the stats`).toBe(Object.values(s.summary.classes!)[i]);
    }
    expect(sumOf(s.summary.classes!)).toBe(s.summary.requests);
  }
  // 已知数量：这一批里 be-<marker> 这个后端的请求（5 条放行、1 条令牌里没有调用方、1 条 502），其余是别的后端或没有判定
  const mine = all.backends.find((x) => x.pool === "ingress" && x.backend === backend);
  expect(mine?.requests).toBe(5 + 1 + 1);
  expect(mine?.gateway_5xx).toBe(1);
  // 没有判定的（没匹配路由的 404、没过令牌的 401）在「没有判定」那一项里，没有丢
  expect(all.backends.some((x) => x.pool === "ingress" && x.backend === null && x.requests >= 2)).toBe(true);
  // 被拦下的有原因
  expect(all.summary.blocked_reasons.some((r) => r.reason === "RATE_LIMITED")).toBe(true);
  expect(all.summary.blocked_reasons.some((r) => r.reason === "NO_DECISION")).toBe(true);
  // 延迟：转给后端的请求有直方图，P50 与 P95 有数，P95 不小于 P50
  expect(all.summary.latency.p95_ms).not.toBeNull();
  expect(all.summary.latency.p95_ms!).toBeGreaterThanOrEqual(all.summary.latency.p50_ms!);
  // 池的信息：数据到哪里、最后一行
  for (const p of all.pools) {
    expect(p.data_until, p.name).not.toBeNull();
    expect(p.last_line_at, p.name).not.toBeNull();
    expect(p.no_data).toBe(false);
  }
  expect(all.collection.alive).toBe(true);
});

const sumOf = (c: Record<string, number>) => Object.values(c).reduce((a, b) => a + b, 0);

test("viewers read it too, and a bad range or pool is refused", async ({ request }) => {
  const viewer = await request.get(`${(await control<any>(request, "/info")).public}/ops/v1/stats?pool=ingress`, { headers: { Cookie: "real_user=viewer" } });
  expect(viewer.status()).toBe(200);
  expect((await request.get(`${(await control<any>(request, "/info")).public}/ops/v1/stats?pool=ingress`, { headers: { Cookie: "real_user=none" } })).status()).toBe(401);
  expect((await apiGet(request, "/stats?pool=nope")).status).toBe(404);
  expect((await apiGet(request, `/stats?since=${iso(Date.now() - 8 * 86400_000)}`)).status).toBe(400);
  expect((await apiGet(request, "/stats?callers=51")).status).toBe(400);
  // 默认范围：最近一小时；序列每分钟一点
  const s = await stats(request, { pool: "ingress" });
  expect(s.series.length).toBeGreaterThanOrEqual(60);
  expect(s.granularity_seconds).toBe(60);
  // 最近几分钟还在变（最后一个点没定下来），标出来了
  expect(s.series.at(-1)!.settled).toBe(false);
  expect(s.summary.changing).toBe(true);
});

test("the busiest callers: past the per-hour cap the rest is merged into 'other' and the numbers still add up", async ({ request }) => {
  test.setTimeout(120_000);
  const t = `t-${marker}-c`;
  for (let i = 0; i < 12; i++) await traffic(request, [{ subject: `${marker}-c${String(i).padStart(2, "0")}`, tenant: t, backend: `be-${marker}-c`, route: "inv-get", count: i + 1 }]);
  await sleep(2500); // 一轮落盘（每 2 秒）
  const hour = Math.floor(Date.now() / 3600_000) * 3600_000;
  const s = await stats(request, { pool: "ingress", since: iso(hour), callers: 50 });
  // 每小时只留 8 个（架子里 --max-callers 8），其余并进「其它」，并了几个也记下
  expect(s.callers.other, "callers beyond the cap of the hour").not.toBeNull();
  expect(s.callers.other!.merged_callers).toBeGreaterThan(0);
  expect(s.callers.truncated).toBe(false);
  expect(s.callers.items.length).toBeLessThanOrEqual(16); // 每小时最多 8 个（含「没有调用方」那一项），这一段最多跨两个小时
  const sum = s.callers.items.reduce((a, c) => a + c.requests, 0) + s.callers.other!.requests;
  expect(sum, "the callers add up to the requests of the same hours").toBe(s.summary.requests);
  // 最忙的在前
  const counts = s.callers.items.map((c) => c.requests);
  expect([...counts].sort((a, b) => b - a)).toEqual(counts);
  expect(s.callers.changing).toBe(true); // 这个小时还没过完
});

test("gateway-logd killed and started again: settled minutes do not change, minutes it did not listen to are null, minutes not yet written are recomputed", async ({ request }) => {
  test.setTimeout(280_000);
  // 先让出一个分钟，再发一批：它还没有定下来的时候杀掉 logd
  const pre = await sendBatch(request, `be-${marker}-pre`, `t-${marker}`, { allowed: 2, limited: 0 });
  const from = floorMinute(pre.started) - 3 * 60_000;
  await untilSettled(request, from, floorMinute(pre.ended) + 60_000);
  const before = await stats(request, { pool: "ingress", since: iso(from), until: iso(floorMinute(pre.ended) + 60_000) });
  const settledBefore = before.series.map((p) => ({ at: p.at, requests: p.requests, ok: p.ok }));
  // 这一批的分钟还没有定下来就杀（logd 崩了：没有最后一次心跳，没有落盘）
  const during = await sendBatch(request, `be-${marker}-during`, `t-${marker}`, { allowed: 3, limited: 0 });
  const killedAt = Date.now();
  await stopLogd(request, "kill");
  // 总览：日志收集没在跑（架子里 10 秒没动就算）
  await expect
    .poll(async () => (await apiGet<any>(request, "/overview")).body.attention.filter((a: any) => a.kind === "log_collection_down").flatMap((a: any) => a.facts.pools).sort(), { timeout: 40_000, intervals: [1000] })
    .toEqual(["ingress", "wanbexpress"]);
  const down = (await apiGet<any>(request, "/overview")).body.attention.find((a: any) => a.kind === "log_collection_down");
  expect(down.severity).toBe("watch");
  expect(down.facts.marker).toBe("stale");
  // 最后一次心跳就在杀掉之前（时间戳取到秒）
  expect(Date.parse(down.facts.last_alive_at)).toBeLessThanOrEqual(killedAt + 2000);
  expect(Date.parse(down.facts.last_alive_at)).toBeGreaterThan(killedAt - 4000);
  const stale = await stats(request, { pool: "ingress", since: iso(from) });
  expect(stale.collection.alive).toBe(false);
  // 停到至少有一整分钟没在听
  while (Date.now() < floorMinute(killedAt) + 2 * 60_000 + 2000) await sleep(1000);
  const restartedAt = Date.now();
  await startLogd(request);
  await expect
    .poll(async () => (await apiGet<any>(request, "/overview")).body.attention.filter((a: any) => a.kind === "log_collection_down").length, { timeout: 30_000, intervals: [500] })
    .toBe(0);
  // 那一批所在的分钟：重启后从日志重算出来（崩溃前没有落盘），与从文件里数出来的一样
  const batchMinute = floorMinute(during.started);
  const to = floorMinute(restartedAt) + 60_000;
  await untilSettled(request, from, to);
  const after = await stats(request, { pool: "ingress", since: iso(from), until: iso(to) });
  const ref = await reference(request, "ingress");
  const at = after.series.find((p) => Date.parse(p.at) === batchMinute)!;
  expect(at.requests, "the minute of the batch, recomputed after the crash").toBe(totalOf(ref.byMinute.get(batchMinute)));
  expect(at.requests!).toBeGreaterThanOrEqual(3);
  expect(at.partial, "logd was not listening for the whole minute it was killed in").toBe(true);
  // 停着的分钟：没有数据，是 null，不是 0
  const gap = after.series.filter((p) => Date.parse(p.at) > floorMinute(killedAt) && Date.parse(p.at) + 60_000 <= floorMinute(restartedAt));
  expect(gap.length, "at least one whole minute without logd").toBeGreaterThanOrEqual(1);
  for (const p of gap) {
    expect(p.requests, `${p.at} is a minute logd did not listen to`).toBeNull();
    expect(p.covered_minutes).toBe(0);
  }
  // 重启前已经落盘的分钟不变
  for (const old of settledBefore) {
    const now = after.series.find((p) => p.at === old.at);
    expect(now, old.at).toBeDefined();
    expect({ at: now!.at, requests: now!.requests, ok: now!.ok }, `settled minute ${old.at}`).toEqual(old);
  }
  // 总数还是那几条：序列之和 = 合计 = 请求页的
  expect(after.series.reduce((a, p) => a + (p.requests ?? 0), 0)).toBe(after.summary.requests);
  expect(after.collection.alive).toBe(true);
});

test("per route: each route's number is what the request list holds for it, and together they are all the requests", async ({ request }) => {
  test.setTimeout(120_000);
  type Block = { from: string; to: string; items: { route: string | null; requests: number }[]; other: unknown; unknown_hours: number };
  const listed = async (query: string) => {
    let count = 0;
    let cursor = "";
    do {
      const r = await apiGet<any>(request, `/requests?pool=ingress&${query}&page_size=200${cursor ? `&cursor=${cursor}` : ""}`);
      expect(r.status).toBe(200);
      count += r.body.requests.length;
      cursor = r.body.next_cursor ?? "";
    } while (cursor);
    return count;
  };
  // 按整小时数的，这个小时还没过完：日志收集每隔几秒重算一次，等两边对上
  await expect.poll(async () => {
    const r = await apiGet<any>(request, "/stats?pool=ingress&routes=true");
    const b = r.body.routes as Block;
    const span = `since=${encodeURIComponent(b.from)}&until=${encodeURIComponent(iso(Math.min(Date.parse(b.to), Date.now())))}`;
    const off: string[] = b.items.length > 1 && b.unknown_hours === 0 && !b.other ? [] : ["no routes"];
    for (const i of b.items) {
      const n = await listed(`${span}&${i.route === null ? "no_route=true" : `route=${encodeURIComponent(i.route)}`}`);
      if (n !== i.requests) off.push(`${i.route}: stats ${i.requests}, list ${n}`);
    }
    const all = await listed(span);
    const sum = b.items.reduce((x, i) => x + i.requests, 0);
    if (all !== sum) off.push(`all: stats ${sum}, list ${all}`);
    return off;
  }, { timeout: 90_000, intervals: [3000] }).toEqual([]);
});

test("a stats file that is deleted or has a broken line is built again from the log files with the same numbers", async ({ request }) => {
  test.setTimeout(200_000);
  const files = (await logFiles(request)).filter((f) => f.path.endsWith(".stats.jsonl"));
  expect(files.length).toBeGreaterThan(0);
  const range = { since: iso(floorMinute(Date.now() - 100 * 60_000)) }; // 固定的起点：各次读的点对得上，不超过 120 个点
  const snapshot = async () => {
    const s = await stats(request, { pool: "ingress", ...range });
    return { points: s.series.filter((p) => p.requests !== null && p.requests > 0 && p.settled).map((p) => `${p.at} ${p.requests} ${p.ok}`), s };
  };
  const original = await snapshot();
  expect(original.points.length).toBeGreaterThan(1);
  console.log(`settled minutes with requests before the damage: ${original.points.length}`);
  const originalCallers = original.s.callers.items.map((c) => `${c.id} ${c.requests}`).join(",");
  for (const mode of ["garble", "delete"] as const) {
    await stopLogd(request, "term");
    for (const f of files.filter((x) => x.path.startsWith("ingress/"))) await damageStats(request, f.path, mode);
    await startLogd(request);
    // gateway-logd 说了它在重建（诊断行写进它的标准错误）：不是没动过
    const said = await fileText(request, "logd-log");
    expect(said, `logd's diagnostics after ${mode}`).toContain(mode === "garble" ? "the stats file is damaged" : "no stats file; building it from the log");
    // 重建在后台：等到每个有请求的分钟都回来
    await expect
      .poll(async () => (await snapshot()).points.join("\n"), { timeout: 60_000, intervals: [1000], message: `after ${mode}` })
      .toBe(original.points.join("\n"));
    const again = await stats(request, { pool: "ingress", ...range, callers: 10 });
    expect(again.callers.items.map((c) => `${c.id} ${c.requests}`).join(","), `callers after ${mode}`).toBe(originalCallers);
    // 重建之后的数仍然与文件里数出来的一致
    const ref = await reference(request, "ingress");
    for (const p of again.series.filter((x) => x.requests !== null && x.settled)) expect(p.requests, `${mode} ${p.at}`).toBe(totalOf(ref.byMinute.get(Date.parse(p.at))));
  }
});
