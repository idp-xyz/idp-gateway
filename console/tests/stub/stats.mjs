// GET /v1/stats 的替身（ADR-0032 工作包 3）。真的后端从 gateway-logd 落盘的计数文件读（internal/opsconsole/domain/stats.go 的
// BuildStats）；这里没有文件，就用一个确定的函数给每个池每个分钟造一个格子（同一个池同一分钟总是同一个数，页面反复读不跳），
// 再照 BuildStats 的规则拼：合计、序列、每个后端一行、调用方、每个池数据到哪里、日志收集在不在跑。
// 内部自洽是硬要求：五类之和等于总数，序列之和等于总数，各后端之和等于总数，每小时调用方表之和等于那个小时的总数。
//
// 情形（server.mjs 里 cookie 选）：
//   normal / viewer / …  每个池每个分钟都有格子；最近 6 分钟还没定下来（settled false），最近一次算出来是 10 秒前：「还在变」
//   statsGap       logd 45 分钟前停了 15 分钟：那一段没有格子（序列里是 null），停和起的那两个分钟只听了一部分
//   statsDown      logd 45 分钟前停的，到现在没起：最后一个格子在 45 分钟前，存活标记 45 分钟前；总览多一项「日志收集没在跑」
//   statsNone      一个格子也没有，也没有存活标记（从来没跑过这个版本）
//   quiet          几乎没有流量：每分钟 0 到 2 个请求，多半是 0；池的最后一行是三天前。不跟一天里的高低走：每个格子每分钟有大约 2% 的机会是 1，
//                  所以一天里任何时候都是这个样子（tests/stubstats.spec.ts 逐小时核过）
//   empty          听着，但一个请求也没有：全是 0，调用方空
//   lull           三个池都正常，最近 3 小时一个请求也没有，再往前照 normal（用得不多的环境平常就是这样）
//   many           照 normal，但入口池有 80 个调用方（只列出 50 个）
//   routesPartial  照 normal，但 12 小时之前的那些小时没有按路由数过（旧版本的 gateway-logd 写的）：unknown_hours 大于 0
//   backendErrors  最近 15 分钟 ingress 的 items 有四成出错，别的照常；总览里的那一项由 backendErrorItems 照后端的规则从同一批格子算出来
// 数字是造的，不是任何环境的数。

import { MANY_CALLERS, MANY_ROUTES } from "./many.mjs";

export const EDGES = [1, 2, 5, 10, 20, 50, 100, 200, 500, 1000, 2000, 5000, 10000];
export const CLASSES = ["ok", "blocked", "upstream_error", "unauthenticated", "other"];
const QUIET_SCALE = 0.015;
const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const SETTLE_LAG = 6 * MINUTE;
const STALE_AFTER = 120;
const GRANULARITIES = [60, 120, 300, 600, 900, 1800, 3600, 7200, 10800, 21600, 43200, 86400];
const MAX_POINTS = 120;
const TREND_HOURS = [1, 2, 3, 6, 12, 24];
const MAX_TREND_POINTS = 60;
const MAX_RANGE = 7 * 24 * HOUR + 2 * MINUTE; // 与后端一样多给 2 分钟：范围向外取整，页面的钟与这边差几毫秒

// 池：种类、请求量的基数（每分钟）、后端与份额、拦下的原因。
const POOLS = {
  ingress: { kind: "ingress", rate: 90, backends: [["orders", 0.55], ["items", 0.3], ["billing", 0.15]], reasons: [["RATE_LIMITED", 0.7], ["CALLER_BLOCKED", 0.3]], callers: ["3f6a1c9e-77b2-4d51-9a0e-5c2d8e41b7f0", "b41f0d2c-5e6a-4c11-8f93-0a7d6c2e9b15", "9c0e8a47-13d5-4b6f-a2e8-71f4d0c35e69", "e07b5d93-8a21-4f4c-b6d0-2c8f1a9e4d73", "load-test-client", null, "5d2a7f10-c9b4-4e83-9a65-f01e3b8d27c4", "partner-acme", "partner-globex"] },
  wanbexpress: { kind: "egress", rate: 30, backends: [["wanbexpress", 1]], reasons: [["OPERATION_BANNED", 0.5], ["TENANT_NOT_GRANTED", 0.5]], callers: ["acct-wanb-01", "acct-wanb-02", "acct-wanb-03", "acct-wanb-ops"] },
  sfintl: { kind: "egress", rate: 6, backends: [["sfintl", 1]], reasons: [["ACCOUNT_REVOKED", 1]], callers: ["acct-sf-01", "acct-sf-02"] },
};
export const POOL_KINDS = Object.fromEntries(Object.entries(POOLS).map(([k, v]) => [k, v.kind]));

// 每个后端的请求分到哪几条路由：[名字, 份额, 发布里的后端]。名字照 fixtures.json 里在用的那一条发布；另有一条现在的发布里没有的（shipments-old-get）、
// 一条只有准入检查记录、说不出方法的（public-shipments-get，发布里是 …-get 和 …-head），和一条测试用的后端的（ping）。没列的几条就是没人调用。
const ROUTES = {
  orders: [["orders-collection-get", 0.5], ["orders-item-get", 0.25], ["orders-collection-post", 0.15], ["orders-item-items-get", 0.1]],
  items: [["tracking-get", 0.6, "tracking"], ["tracking-item-get", 0.25, "tracking"], ["labels-create", 0.12, "labels"], ["ping", 0.03, "standin"]],
  billing: [["public-shipments-get-get", 0.7, "shipment"], ["shipments-old-get", 0.2, "shipment"], ["public-shipments-get", 0.1, "shipment"]],
  wanbexpress: [["wanbexpress-parcels-create", 0.55], ["wanbexpress-parcels-get", 0.45]],
  sfintl: [["sfintl-orders-create", 0.7], ["sfintl-orders-get", 0.3]],
};

// 一个小时里各路由的数：把这个小时每个后端的五类按份额分给它的路由，所以各路由之和恰好等于总数。每条路由有自己的快慢。
function hourRoutes(minutes, scenario) {
  const rows = new Map();
  const sums = new Map();
  for (const cells of minutes) for (const c of cells) {
    const s = sums.get(c.backend) ?? { none: c.noBackend, classes: [0, 0, 0, 0, 0] };
    sums.set(c.backend, s);
    c.classes.forEach((v, i) => (s.classes[i] += v));
  }
  for (const [backend, s] of sums) {
    const routes = s.none ? [[null, 1]] : scenario === "many" && ROUTES[backend] !== ROUTES.wanbexpress && ROUTES[backend] !== ROUTES.sfintl ? MANY_ROUTES.filter((_, i) => i % 3 === Object.keys(ROUTES).indexOf(backend)) : ROUTES[backend];
    const by = s.classes.map((v) => split(v, routes.map((r) => r[1])));
    routes.forEach(([name, , app], i) => {
      const classes = by.map((x) => x[i]);
      const n = classes.reduce((a, b) => a + b, 0);
      if (n === 0) return;
      const forwarded = s.none ? 0 : classes[0] + classes[2] + classes[4];
      const slow = 0.5 * (mix("slow", name) - 0.5);
      rows.set(name, { route: name, backend: s.none ? null : (app ?? backend), n, classes, e5: classes[2], hist: split(forwarded, HIST_WEIGHTS.map((w, k) => w * Math.exp(slow * (k - 5)))) });
    });
  }
  return rows;
}

// 一个 32 位的混合，给「同一个池同一分钟总是同一个数」。
function mix(...xs) {
  let h = 0x811c9dc5;
  for (const x of xs) {
    for (const c of String(x)) {
      h ^= c.charCodeAt(0);
      h = Math.imul(h, 0x01000193);
    }
    h ^= h >>> 13;
    h = Math.imul(h, 0x5bd1e995);
  }
  return (h >>> 0) / 4294967296;
}

// 把 total 按权重分成整数，和恰好是 total。
function split(total, weights) {
  const sum = weights.reduce((a, b) => a + b, 0);
  const out = [];
  let acc = 0;
  let given = 0;
  for (const w of weights) {
    acc += w;
    const upto = Math.round((total * acc) / sum);
    out.push(upto - given);
    given = upto;
  }
  return out;
}

const HIST_WEIGHTS = [2, 5, 12, 20, 20, 15, 10, 7, 4, 2, 1.5, 0.8, 0.3, 0.1];
// 延迟也有起伏：把份额往慢的档位或快的档位挪一点，几小时一个来回。
const histOf = (n, m) => split(n, HIST_WEIGHTS.map((w, i) => w * Math.exp(0.12 * (i - 5) * (Math.sin((m / HOUR) * 0.9) + 0.5 * Math.sin((m / HOUR) * 5)))));

function backendCell(poolName, pool, name, share, m, scale, noBackend = false) {
  const u = mix(poolName, name, m);
  if (scale === QUIET_SCALE) {
    // 几乎没有流量：不骑在一天的曲线上（曲线高的时候下取整会给出一串 1）；每个格子每分钟约 2% 的机会是一个请求，全是通过的。
    if (noBackend || u < 0.98) return null;
    return { backend: name, noBackend: false, n: 1, classes: [1, 0, 0, 0, 0], e5xx: 0, reasons: {}, hist: split(1, HIST_WEIGHTS) };
  }
  let n = Math.floor(pool.rate * share * scale * (0.5 + u) * (1 + 0.5 * Math.sin((m / HOUR) * 0.26)));
  if (noBackend) n = Math.floor(pool.rate * scale * 0.01 * (1 + u) + (scale >= 1 && u > 0.9 ? 1 : 0));
  if (n <= 0) return null;
  const v = (k) => mix(poolName, name, m, k);
  let blocked = noBackend ? 0 : Math.round(n * 0.04 * v(1) * 2);
  let unauth = noBackend ? Math.floor(n * 0.6 + v(5)) : Math.round(n * 0.02 * v(2) * 2);
  let upstream = noBackend ? 0 : v(3) > 0.8 ? Math.max(1, Math.round(n * 0.03)) : 0;
  let other = noBackend ? n - unauth : Math.round(n * 0.01 * v(4) * 2); // 没有后端的：没匹配到路由的 404；有后端的：后端自己答的 4xx
  blocked = Math.min(blocked, n);
  unauth = Math.min(unauth, n - blocked);
  upstream = Math.min(upstream, n - blocked - unauth);
  other = Math.min(other, n - blocked - unauth - upstream);
  const ok = n - blocked - unauth - upstream - other;
  const reasons = {};
  const addReasons = (count, list) => {
    split(count, list.map((x) => x[1])).forEach((c, i) => {
      if (c > 0) reasons[list[i][0]] = (reasons[list[i][0]] ?? 0) + c;
    });
  };
  if (blocked) addReasons(blocked, pool.reasons);
  if (unauth) reasons[noBackend ? "NO_DECISION" : pool.kind === "ingress" ? "UNAUTHENTICATED" : "NO_DECISION"] = unauth;
  const forwarded = noBackend ? 0 : ok + upstream + other;
  const hist = forwarded > 0 ? histOf(forwarded, m) : null;
  return { backend: noBackend ? "" : name, noBackend, n, classes: [ok, blocked, upstream, unauth, other], e5xx: upstream, reasons, hist };
}

// 「走到了哪一步」的四份，照 internal/opsconsole/domain/stats.go 的 outcomeOf。
function outcomeOf({ classes, e5, hist, n, backend }) {
  const none = backend === null;
  const denied = classes[1] + classes[3];
  const rest = n - denied;
  let answered = classes[0] + classes[2];
  if (none) answered = Math.max(answered, hist.reduce((a, b) => a + b, 0));
  const unchecked = Math.max(0, Math.min(e5 - classes[2] - classes[1], rest - answered));
  return none ? { passed: answered, denied, unrouted: rest - answered - unchecked, unchecked } : { passed: rest - unchecked, denied, unrouted: 0, unchecked };
}

function minuteCell(poolName, m, scale, failing) {
  const pool = POOLS[poolName];
  const cells = [];
  for (const [name, share] of pool.backends) {
    const c = backendCell(poolName, pool, name, share, m, scale);
    if (c && failing && poolName === "ingress" && name === "items") {
      const bad = Math.round((c.classes[0] + c.classes[2]) * 0.4);
      c.classes[0] += c.classes[2] - bad;
      c.classes[2] = c.e5xx = bad;
    } else if (c && failing) {
      // 这个情形只有 items 在出错：顺丰池一分钟才几个请求，随手的一两个错有些时刻就过了 5%，测试会随钟点红
      c.classes[0] += c.classes[2];
      c.classes[2] = c.e5xx = 0;
    }
    if (c) cells.push(c);
  }
  const none = backendCell(poolName, pool, "", 0, m, scale, true);
  if (none) cells.push(none);
  return cells;
}

// 一个小时里各调用方的数：把这个小时有格子的分钟的总数按权重分给调用方（和恰好等于总数），超过 4 个的并进「其它」。
function hourCallers(poolName, hour, minutes, scenario) {
  const pool = scenario === "many" && poolName === "ingress" ? { ...POOLS[poolName], callers: MANY_CALLERS } : POOLS[poolName];
  let total = 0, denied = 0, e5 = 0;
  for (const cells of minutes) for (const c of cells) {
    total += c.n;
    denied += c.classes[1] + c.classes[3];
    e5 += c.e5xx;
  }
  if (total === 0) return null;
  const weights = pool.callers.map((_, i) => 1 / (i + 1) ** 1.3 * (0.8 + 0.4 * mix(poolName, hour, i)));
  const n = split(total, weights);
  const d = split(denied, weights);
  const e = split(e5, weights);
  const rows0 = pool.callers.map((id, i) => ({ id, subject: id == null ? undefined : pool.kind === "egress" ? "svc-" + id.slice(-2) : id, n: n[i], denied: d[i], e5xx: e[i] }));
  const rows = rows0.filter((r) => r.n > 0); // 这个小时没有请求的调用方不在表里（也不算并进「其它」的个数）
  rows.sort((a, b) => b.n - a.n || (String(a.id) < String(b.id) ? -1 : 1));
  const cap = poolName === "ingress" && scenario !== "many" ? 6 : 99;
  const kept = rows.slice(0, cap);
  const rest = rows.slice(cap);
  const other = rest.length ? { requests: rest.reduce((a, r) => a + r.n, 0), denied: rest.reduce((a, r) => a + r.denied, 0), gateway_5xx: rest.reduce((a, r) => a + r.e5xx, 0), merged: rest.length } : null;
  return { kept, other };
}

function quantile(hist, q) {
  const total = hist.reduce((a, b) => a + b, 0);
  if (total === 0) return null;
  const rank = q * total;
  let before = 0;
  for (let i = 0; i < hist.length; i++) {
    const c = hist[i];
    if (c === 0) continue;
    if (before + c >= rank) {
      const lower = i > 0 ? EDGES[i - 1] : 0;
      if (i >= EDGES.length) return { ms: lower, capped: true };
      return { ms: lower + ((EDGES[i] - lower) * (rank - before)) / c, capped: false };
    }
    before += c;
  }
  return { ms: EDGES.at(-1), capped: true };
}
const round1 = (v) => Math.round(v * 10) / 10;
const iso = (t) => new Date(t).toISOString().replace(/\.\d+Z$/, "Z");
const isoOrNull = (t) => (t == null ? null : iso(t));

// 一个情形下 logd 听着的分钟：[minute] -> 听了多少毫秒（0 是没听）。
function listening(scenario, now) {
  const alive = Math.floor(now / MINUTE) * MINUTE;
  switch (scenario) {
    case "statsNone":
      return () => 0;
    case "statsDown": {
      const stoppedAt = now - 45 * MINUTE;
      return (m) => (m + MINUTE <= stoppedAt ? MINUTE : m < stoppedAt ? stoppedAt - m : 0);
    }
    case "statsGap": {
      const from = Math.floor((now - 45 * MINUTE) / MINUTE) * MINUTE + 25_000; // 停在某分钟的第 25 秒
      const to = from + 15 * MINUTE + 10_000; // 起在 15 分钟零 10 秒之后
      return (m) => {
        if (m + MINUTE <= from || m >= to) return MINUTE;
        if (m + MINUTE > from && m < from) return from - m;
        if (m < to && m + MINUTE > to) return m + MINUTE - to;
        return 0;
      };
    }
    default:
      return (m) => (m >= alive ? now - m : MINUTE);
  }
}

// 总览的 backend_errors（internal/opsconsole/application/attention.go 的 backendErrorItems）：最近 15 分钟，转过去不到 20 个不判断，5% 起要留意，20% 起要处理。
export function backendErrorItems(scenario, now = Date.now()) {
  if (scenario !== "backendErrors") return [];
  const from = Math.floor((now - 15 * MINUTE) / MINUTE) * MINUTE;
  return Object.keys(POOLS).flatMap((pool) => {
    const sums = new Map();
    for (let m = from; m < now; m += MINUTE)
      for (const c of minuteCell(pool, m, 1, true)) {
        if (c.noBackend) continue;
        const s = sums.get(c.backend) ?? { backend: c.backend, forwarded: 0, errors: 0 };
        s.forwarded += c.classes[0] + c.classes[2] + c.classes[4];
        s.errors += c.classes[2];
        sums.set(c.backend, s);
      }
    const backends = [...sums.values()].map((s) => ({ ...s, ratio: s.forwarded ? s.errors / s.forwarded : 0 })).filter((s) => s.forwarded >= 20 && s.ratio >= 0.05).sort((a, b) => b.ratio - a.ratio);
    return backends.length ? [{ kind: "backend_errors", pool, severity: backends[0].ratio >= 0.2 ? "action" : "watch", facts: { window_seconds: 900, min_requests: 20, backends } }] : [];
  });
}

export function stats(params, scenario, pool, now = Date.now()) {
  const bad = (detail) => ({ status: 400, body: { error: "bad_request", detail } });
  const time = (k) => {
    const raw = params.get(k);
    if (!raw) return null;
    const t = Date.parse(raw);
    return Number.isNaN(t) || !/^\d{4}-\d\d-\d\dT/.test(raw) ? NaN : t;
  };
  let since = time("since");
  let until = time("until");
  if (Number.isNaN(since)) return bad("since is not RFC 3339");
  if (Number.isNaN(until)) return bad("until is not RFC 3339");
  const callersN = params.has("callers") ? Number(params.get("callers")) : 10;
  if (!Number.isInteger(callersN)) return bad("callers");
  if (until == null || until > now) until = now;
  if (since == null) since = until - HOUR;
  if (since >= until || until - since > MAX_RANGE) return bad("bad query: the time range must be positive and at most 7 days");
  if (callersN < 1 || callersN > 50) return bad("bad query: callers must be 1 to 50");
  if (params.get("caller_trend") && !["true", "false"].includes(params.get("caller_trend"))) return bad("caller_trend must be true or false");
  const wantTrend = params.get("caller_trend") === "true";
  if (params.get("routes") && !["true", "false"].includes(params.get("routes"))) return bad("routes must be true or false");
  const wantRoutes = params.get("routes") === "true";
  const from = Math.floor(since / MINUTE) * MINUTE;
  const to = Math.ceil(until / MINUTE) * MINUTE;

  const names = pool ? [pool] : Object.keys(POOLS);
  const scale = scenario === "quiet" ? QUIET_SCALE : scenario === "empty" ? 0 : 1;
  const listened = listening(scenario, now);
  const settledUntil = Math.floor((now - SETTLE_LAG) / MINUTE) * MINUTE;
  const computedAt = now - 10_000;
  const alive = scenario === "statsNone" ? null : scenario === "statsDown" ? now - 45 * MINUTE : now - 3000;
  const lastLine = scenario === "quiet" ? now - 3 * 24 * HOUR : now - 4000;
  const dataUntilOf = () => {
    // 最后一个已落盘的格子的终点
    for (let m = Math.floor(settledUntil / MINUTE) * MINUTE; m > now - 8 * 24 * HOUR; m -= MINUTE) if (listened(m) > 0 && m + MINUTE <= settledUntil) return m + MINUTE;
    return null;
  };
  const dataUntil = scenario === "statsNone" ? null : dataUntilOf();
  // 停着的 logd 不再往前推「定下来到哪里」：最后一次推到的就是最后一个格子的终点。
  const settledOf = dataUntil == null ? null : scenario === "statsDown" ? dataUntil : Math.max(settledUntil, dataUntil);

  // 格子：有「听」的记录（且已经算出来）的分钟才有。
  const cellOf = (poolName, m) => {
    const l = listened(m);
    if (l <= 0 || m >= now) return null; // 已经开始的分钟都有格子（不然每分钟头 10 秒，最后一格是 null，「全是 0」的情形就有一个 null）;
    return { m, listenedMs: Math.min(l, MINUTE), settled: m + MINUTE <= settledUntil, backends: minuteCell(poolName, m, scenario === "lull" && m >= now - 3 * HOUR ? 0 : scale, scenario === "backendErrors" && m >= now - 16 * MINUTE) };
  };

  const granularity = GRANULARITIES.find((g) => Math.ceil((to - from) / 1000 / g) <= MAX_POINTS) ?? GRANULARITIES.at(-1);
  const step = granularity * 1000;
  const nPoints = Math.ceil((to - from) / step);
  const points = Array.from({ length: nPoints }, () => ({ n: 0, ok: 0, covered: 0, partial: false, unsettled: false, hist: new Array(EDGES.length + 1).fill(0) }));
  const total = { n: 0, classes: [0, 0, 0, 0, 0], e5: 0, reasons: {}, hist: new Array(EDGES.length + 1).fill(0) };
  const perBackend = new Map();
  const poolInfos = [];
  const callerRows = new Map();
  let othersAgg = null;
  let changing = false;
  let callersChanging = false;
  let routesChanging = false;
  let coveredTotal = 0;
  let partialTotal = 0;
  const configured = names.length;
  const hourFrom = Math.floor(from / HOUR) * HOUR;
  const hourTo = Math.floor((to - 1) / HOUR) * HOUR + HOUR;
  const trendStep = (TREND_HOURS.find((h) => Math.ceil((hourTo - hourFrom) / HOUR / h) <= MAX_TREND_POINTS) ?? 24) * HOUR;
  const trendLen = Math.ceil((hourTo - hourFrom) / trendStep);
  const routeRows = new Map();
  const routeHours = []; // { name, h, rows }：rows 是 null 的小时没有按路由数过
  let unknownHours = 0;
  const hourTables = []; // { name, h, table }：走势在调用方选出来之后再填

  for (const name of names) {
    let covered = 0;
    let partial = 0;
    for (let m = from; m < to; m += MINUTE) {
      const c = cellOf(name, m);
      if (!c) continue;
      const pt = points[Math.floor((m - from) / step)];
      pt.covered++;
      covered++;
      if (c.listenedMs < MINUTE && m + MINUTE <= now) {
        pt.partial = true;
        partial++;
      }
      if (!c.settled) {
        pt.unsettled = true;
        changing = true;
      }
      for (const b of c.backends) {
        pt.n += b.n;
        pt.ok += b.classes[0];
        total.n += b.n;
        total.e5 += b.e5xx;
        b.classes.forEach((v, i) => (total.classes[i] += v));
        for (const [k, v] of Object.entries(b.reasons)) total.reasons[k] = (total.reasons[k] ?? 0) + v;
        if (b.hist) b.hist.forEach((v, i) => ((total.hist[i] += v), (pt.hist[i] += v)));
        const key = name + "\0" + (b.noBackend ? "" : b.backend);
        const row = perBackend.get(key) ?? { pool: name, backend: b.noBackend ? null : b.backend, n: 0, e5: 0, classes: [0, 0, 0, 0, 0], hist: new Array(EDGES.length + 1).fill(0) };
        perBackend.set(key, row);
        b.classes.forEach((v, i) => (row.classes[i] += v));
        row.n += b.n;
        row.e5 += b.e5xx;
        if (b.hist) b.hist.forEach((v, i) => (row.hist[i] += v));
      }
    }
    coveredTotal += covered;
    partialTotal += partial;
    // 调用方：按整小时
    for (let h = hourFrom; h < hourTo; h += HOUR) {
      const cells = [];
      for (let m = h; m < h + HOUR; m += MINUTE) {
        const c = cellOf(name, m);
        if (c) cells.push(c.backends);
      }
      if (wantRoutes && cells.length) {
        if (h + HOUR > settledUntil) routesChanging = true;
        if (scenario === "routesPartial" && h < now - 12 * HOUR) {
          unknownHours++;
        } else {
          const rows = hourRoutes(cells, scenario);
          routeHours.push({ name, h, rows });
          for (const r of rows.values()) {
            const key = name + "\0" + (r.route ?? "");
            const sum = routeRows.get(key) ?? { pool: name, route: r.route, backend: r.backend, n: 0, e5: 0, classes: [0, 0, 0, 0, 0], hist: new Array(EDGES.length + 1).fill(0) };
            routeRows.set(key, sum);
            sum.n += r.n;
            sum.e5 += r.e5;
            r.classes.forEach((v, i) => (sum.classes[i] += v));
            r.hist.forEach((v, i) => (sum.hist[i] += v));
          }
        }
      }
      const t = hourCallers(name, h, cells, scenario);
      if (cells.length) hourTables.push({ name, h, table: t }); // 有分钟格子就是听着的：没有调用方是 0，不是不知道
      if (!t) continue;
      if (h + HOUR > settledUntil) callersChanging = true;
      for (const r of t.kept) {
        const key = name + "\0" + r.id;
        const row = callerRows.get(key) ?? { pool: name, id: r.id, ...(r.subject ? { subject: r.subject } : {}), requests: 0, denied: 0, gateway_5xx: 0 };
        callerRows.set(key, row);
        row.requests += r.n;
        row.denied += r.denied;
        row.gateway_5xx += r.e5xx;
      }
      if (t.other) {
        othersAgg ??= { requests: 0, denied: 0, gateway_5xx: 0, merged_callers: 0 };
        othersAgg.requests += t.other.requests;
        othersAgg.denied += t.other.denied;
        othersAgg.gateway_5xx += t.other.gateway_5xx;
        othersAgg.merged_callers += t.other.merged;
      }
    }
    poolInfos.push({
      name,
      kind: POOLS[name].kind,
      log_configured: true,
      data_until: isoOrNull(dataUntil),
      settled_until: isoOrNull(settledOf),
      changing_from: isoOrNull(settledOf),
      computed_at: dataUntil == null ? null : iso(Math.min(computedAt, alive ?? computedAt)),
      last_line_at: scenario === "statsNone" ? null : iso(lastLine),
      no_data: covered === 0,
      covered_minutes: covered,
      partial_minutes: partial,
    });
  }

  const hasData = coveredTotal > 0;
  const p50 = hasData ? quantile(total.hist, 0.5) : null;
  const p95 = hasData ? quantile(total.hist, 0.95) : null;
  const reasons = Object.entries(total.reasons).map(([reason, count]) => ({ reason, count })).sort((a, b) => b.count - a.count || (a.reason < b.reason ? -1 : 1));
  const forwarded = total.hist.reduce((a, b) => a + b, 0);
  const rangeMinutes = (to - from) / MINUTE;

  const series = points.map((p, i) => {
    const start = from + i * step;
    const end = Math.min(start + step, to);
    const minutes = ((end - start) / MINUTE) * configured;
    const q50 = quantile(p.hist, 0.5);
    const q95 = quantile(p.hist, 0.95);
    return {
      at: iso(start),
      seconds: (end - start) / 1000,
      requests: p.covered > 0 ? p.n : null,
      ok: p.covered > 0 ? p.ok : null,
      other: p.covered > 0 ? p.n - p.ok : null,
      forwarded: p.covered > 0 ? p.hist.reduce((a, b) => a + b, 0) : null,
      p50_ms: q50 ? round1(q50.ms) : null,
      p95_ms: q95 ? round1(q95.ms) : null,
      p95_capped: q95 ? q95.capped : false,
      minutes,
      covered_minutes: p.covered,
      settled: !p.unsettled,
      partial: p.partial || (p.covered > 0 && p.covered < minutes),
    };
  });

  const backendRows = [...perBackend.values()]
    .map((r) => {
      const q = quantile(r.hist, 0.95);
      return { pool: r.pool, backend: r.backend, requests: r.n, forwarded: r.hist.reduce((a, b) => a + b, 0), outcome: outcomeOf(r), gateway_5xx: r.e5, gateway_5xx_ratio: r.n ? r.e5 / r.n : 0, p95_ms: q ? round1(q.ms) : null, p95_capped: q ? q.capped : false };
    })
    .sort((a, b) => b.requests - a.requests || (a.pool < b.pool ? -1 : a.pool > b.pool ? 1 : (a.backend ?? "") < (b.backend ?? "") ? -1 : 1));

  const callerList = [...callerRows.values()].sort((a, b) => b.requests - a.requests || (a.pool < b.pool ? -1 : a.pool > b.pool ? 1 : String(a.id) < String(b.id) ? -1 : 1));
  const items = callerList.slice(0, callersN);
  if (wantTrend)
    for (const row of items) {
      const line = () => new Array(trendLen).fill(null);
      row.trend = { requests: line(), denied: line(), gateway_5xx: line() };
      for (const { name, h, table } of hourTables) {
        if (name !== row.pool) continue;
        const c = table?.kept.find((k) => k.id === row.id);
        if (!c && table?.other) continue; // 可能并进了「其它」：不知道
        const i = Math.floor((h - hourFrom) / trendStep);
        row.trend.requests[i] = (row.trend.requests[i] ?? 0) + (c?.n ?? 0);
        row.trend.denied[i] = (row.trend.denied[i] ?? 0) + (c?.denied ?? 0);
        row.trend.gateway_5xx[i] = (row.trend.gateway_5xx[i] ?? 0) + (c?.e5xx ?? 0);
      }
    }
  const routeItems = [...routeRows.values()]
    .sort((a, b) => b.n - a.n || (a.pool < b.pool ? -1 : a.pool > b.pool ? 1 : (a.route ?? "") < (b.route ?? "") ? -1 : 1))
    .map((r) => {
      const q50 = quantile(r.hist, 0.5);
      const q95 = quantile(r.hist, 0.95);
      const line = () => new Array(trendLen).fill(null);
      const trend = { requests: line(), denied: line(), gateway_5xx: line() };
      for (const { name, h, rows } of routeHours) {
        if (name !== r.pool) continue;
        const c = rows.get(r.route);
        const i = Math.floor((h - hourFrom) / trendStep);
        trend.requests[i] = (trend.requests[i] ?? 0) + (c?.n ?? 0);
        trend.denied[i] = (trend.denied[i] ?? 0) + (c ? c.classes[1] + c.classes[3] : 0);
        trend.gateway_5xx[i] = (trend.gateway_5xx[i] ?? 0) + (c?.e5 ?? 0);
      }
      return {
        pool: r.pool, route: r.route, backend: r.backend, requests: r.n, forwarded: r.hist.reduce((a, b) => a + b, 0), outcome: outcomeOf({ ...r, backend: r.route }),
        unauthenticated: r.classes[3], upstream_errors: r.classes[2], gateway_5xx: r.e5, p50_ms: q50 ? round1(q50.ms) : null, p95_ms: q95 ? round1(q95.ms) : null, p95_capped: q95 ? q95.capped : false, trend,
      };
    });
  const outcome = backendRows.reduce((a, b) => ({ passed: a.passed + b.outcome.passed, denied: a.denied + b.outcome.denied, unrouted: a.unrouted + b.outcome.unrouted, unchecked: a.unchecked + b.outcome.unchecked }), { passed: 0, denied: 0, unrouted: 0, unchecked: 0 });
  const aliveAt = alive;
  const collectionAlive = aliveAt != null && now - aliveAt <= STALE_AFTER * 1000;
  return {
    status: 200,
    body: {
      generated_at: iso(now),
      pool: pool || null,
      from: iso(from),
      to: iso(to),
      granularity_seconds: granularity,
      histogram_edges_ms: EDGES,
      summary: {
        requests: hasData ? total.n : null,
        classes: hasData ? Object.fromEntries(CLASSES.map((c, i) => [c, total.classes[i]])) : null,
        gateway_5xx: hasData ? total.e5 : null,
        gateway_5xx_ratio: hasData ? (total.n ? total.e5 / total.n : 0) : null,
        forwarded: hasData ? forwarded : null,
        outcome: hasData ? outcome : null,
        latency: { p50_ms: p50 ? round1(p50.ms) : null, p95_ms: p95 ? round1(p95.ms) : null, p95_capped: p95 ? p95.capped : false },
        blocked_reasons: reasons,
        minutes: rangeMinutes * configured,
        covered_minutes: coveredTotal,
        partial_minutes: partialTotal,
        changing,
      },
      series,
      backends: backendRows.slice(0, 100),
      backends_truncated: backendRows.length > 100,
      callers: {
        from: iso(hourFrom),
        to: iso(hourTo),
        items,
        other: othersAgg,
        truncated: callerList.length > callersN,
        changing: callersChanging,
        trend_step_seconds: wantTrend ? trendStep / 1000 : null,
      },
      ...(wantRoutes
        ? { routes: { from: iso(hourFrom), to: iso(hourTo), items: routeItems.slice(0, 500), other: null, truncated: routeItems.length > 500, changing: routesChanging, unknown_hours: unknownHours, trend_step_seconds: trendStep / 1000 } }
        : {}),
      pools: poolInfos,
      collection: {
        alive: collectionAlive,
        alive_at: isoOrNull(aliveAt),
        started_at: aliveAt == null ? null : iso(aliveAt - 3 * 24 * HOUR),
        age_seconds: aliveAt == null ? null : Math.floor((now - aliveAt) / 1000),
        stale_after_seconds: STALE_AFTER,
      },
    },
  };
}
