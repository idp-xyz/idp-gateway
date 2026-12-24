// 总览上那张分层图的模型（docs/adr/ADR-0036.md）。纯函数，不依赖 React：tests/mapmodel.spec.ts 直接测。
//
// 一张图两个方向：横着是一个请求依次经过的层（调用方、准入、路由、后端），竖着是池；每个池底下垫着支撑层（守护程序、证书、发布）。
// 画线只画数据里真有的：日志计数里有「每个调用方多少」「每个后端多少」，没有「哪个调用方到哪个后端多少」，
// 所以线都汇到准入和路由再分开，不画调用方直接到后端的线。
import type { AttentionItem, Block, PoolOverview, SnapshotRoute, StatsOutcome, StatsReport } from "../../../api";
import { erringBackends, errorLevel, poolState, type ErrorLevel } from "../../../wording";

export type LayerId = "callers" | "gate" | "routes" | "backends";
export const LAYERS: { id: LayerId; name: string; asks: string; about: { ingress: string; egress: string } }[] = [
  { id: "callers", name: "调用方", asks: "谁在调", about: { ingress: "令牌里的调用方，它属于一个租户。", egress: "用来调承运商的账户，和发起请求的内部服务。" } },
  { id: "gate", name: "准入", asks: "让不让过", about: { ingress: "先验令牌，再查封禁表，再扣额度。哪一步没过，请求就停在这里。", egress: "gateway-authz 查这个账户、租户、操作有没有授权，有没有被停用。没过就停在这里。" } },
  { id: "routes", name: "路由", asks: "走哪一条", about: { ingress: "来自现在在用的那一次发布。改路由要重新发布，这里只能回到以前生效过的一版；接上 API Fabric 的池，回滚在 Fabric 里做。", egress: "来自现在在用的那一次发布，可能由 API Fabric 发。由 Fabric 发的，回滚也在 Fabric 里做。" } },
  { id: "backends", name: "后端", asks: "转到哪里", about: { ingress: "我们自己的应用。", egress: "承运商。" } },
];

// ---- 选中的东西：写进地址（sel=caller:ingress:abc），所以能分享、能后退 ----
export type Sel =
  | { type: "pool"; pool: string }
  | { type: "gate"; pool: string }
  | { type: "routes"; pool: string }
  | { type: "caller"; pool: string; id: string }
  | { type: "backend"; pool: string; id: string }
  | { type: "layer"; layer: LayerId };

export function selKey(s: Sel): string {
  if (s.type === "layer") return `layer:${s.layer}`;
  return "id" in s ? `${s.type}:${s.pool}:${s.id}` : `${s.type}:${s.pool}`;
}
export function parseSel(raw: string | null): Sel | null {
  if (!raw) return null;
  const [type, a = "", ...rest] = raw.split(":");
  const id = rest.join(":"); // 编号里可以有冒号
  if (type === "layer") return LAYERS.some((l) => l.id === a) ? { type, layer: a as LayerId } : null;
  if (!a) return null;
  if (type === "pool" || type === "gate" || type === "routes") return { type, pool: a };
  if ((type === "caller" || type === "backend") && id) return { type, pool: a, id };
  return null;
}

// ---- 一个池的一行 ----
export type LaneCaller = { id: string; subject?: string; requests: number; denied: number; e5xx: number };
// passed 是放行、转给它的（页面上写的就是它）；forwarded 只用来判断样本够不够说它在出错
export type LaneBackend = { id: string; requests: number; passed: number; denied: number; forwarded: number; e5xx: number; e5xxRatio: number; p95: number | null; p95Capped: boolean; erring?: { level: Exclude<ErrorLevel, "">; ratio: number } };
export type Lane = {
  pool: PoolOverview;
  // 有没有流量数字：没有时各处写「没有数据」，不写 0
  known: boolean;
  callers: LaneCaller[];
  // 列出来之外的调用方（没有编号的、每小时并进「其它」的不在这里）
  moreCallers: number;
  moreRequests: number;
  // 令牌里没有调用方、判定行里没有账户的请求
  nameless: number;
  requests: number;
  // 请求走到了哪一步，四份加起来就是 requests；词和上面的大数是同一份（traffic.ts 的 OUTCOME）
  outcome: StatsOutcome;
  backends: LaneBackend[];
};

export const CALLERS_SHOWN = 4;
export const BACKENDS_SHOWN = 4;

export function buildLanes(pools: PoolOverview[], stats: StatsReport | null, usable: boolean, attention: AttentionItem[] = []): Lane[] {
  const order = [...pools].sort((a, b) => (a.kind === b.kind ? 0 : a.kind === "ingress" ? -1 : 1));
  return order.map((pool) => {
    const s = usable ? stats : null;
    const mine = s?.backends.filter((b) => b.pool === pool.name) ?? [];
    const callers = s?.callers.items.filter((c) => c.pool === pool.name) ?? [];
    const named = callers.filter((c) => c.id !== null).map((c) => ({ id: c.id as string, subject: c.subject, requests: c.requests, denied: c.denied, e5xx: c.gateway_5xx }));
    const requests = mine.reduce((a, b) => a + b.requests, 0);
    const outcome = mine.reduce<StatsOutcome>(
      (a, { outcome: o }) => ({ passed: a.passed + o.passed, denied: a.denied + o.denied, unrouted: a.unrouted + o.unrouted, unchecked: a.unchecked + o.unchecked }),
      { passed: 0, denied: 0, unrouted: 0, unchecked: 0 },
    );
    const info = s?.pools.find((p) => p.name === pool.name);
    const bad = new Map(attention.filter((i) => i.pool === pool.name).flatMap(erringBackends).map((b) => [b.backend, b]));
    const backends = mine.filter((b) => b.backend !== null).map((b): LaneBackend => {
      const e = bad.get(b.backend as string);
      const level = e ? errorLevel(e.forwarded, e.ratio) : "";
      return { id: b.backend as string, requests: b.requests, passed: b.outcome.passed, denied: b.outcome.denied, forwarded: b.forwarded, e5xx: b.gateway_5xx, e5xxRatio: b.gateway_5xx_ratio, p95: b.p95_ms, p95Capped: b.p95_capped, ...(e && level ? { erring: { level, ratio: e.ratio } } : {}) };
    });
    return {
      pool,
      known: !!info && info.log_configured && !info.no_data,
      callers: named.slice(0, CALLERS_SHOWN),
      moreCallers: Math.max(0, named.length - CALLERS_SHOWN),
      moreRequests: named.slice(CALLERS_SHOWN).reduce((a, c) => a + c.requests, 0),
      nameless: callers.find((c) => c.id === null)?.requests ?? 0,
      requests,
      outcome,
      // 出错的排在前面：图上只画前几个，不能让它藏在「另外几个」里
      backends: [...backends.filter((b) => b.erring), ...backends.filter((b) => !b.erring)],
    };
  });
}

// 这段时间确实没有请求、又一切正常的池：展开了也只是几个 0，一开始收成一行。不知道有没有请求的不算。
export const quietPools = (lanes: Lane[], attention: AttentionItem[]): string[] => lanes.filter((l) => l.known && l.requests === 0 && poolState(l.pool, attention) === "ok").map((l) => l.pool.name);

// 一开始展开哪几个池，别的收成一行：
// 不超过 4 个池又不是窄屏，展开有请求的和不正常的；窄屏都收着（一个池时不收）；池多时展开要处理的和读不到的，最多 3 个，都好就展开第一个有请求的。
export const LANES_OPEN_ALL = 4;
const LANES_OPEN_MOST = 3;
export function openAtFirst(pools: PoolOverview[], attention: AttentionItem[], narrow: boolean, quiet: string[] = []): string[] {
  const order = [...pools].sort((a, b) => (a.kind === b.kind ? 0 : a.kind === "ingress" ? -1 : 1));
  if (order.length <= 1) return order.map((p) => p.name);
  if (narrow) return [];
  const busy = order.filter((p) => !quiet.includes(p.name));
  if (order.length <= LANES_OPEN_ALL) return busy.map((p) => p.name);
  const bad = order.filter((p) => ["action", "unreadable"].includes(poolState(p, attention)));
  return (bad.length ? bad.slice(0, LANES_OPEN_MOST) : (busy.length ? busy : order).slice(0, 1)).map((p) => p.name);
}

// 路由按「转到哪里」分组，多的在前
export function routeGroups(routes: SnapshotRoute[]): { target: string; count: number }[] {
  const m = new Map<string, number>();
  for (const r of routes) {
    // 入口按应用数：经桥的几个应用，后端地址是同一个桥
    const to = r.app || r.backend || "没有写后端";
    m.set(to, (m.get(to) ?? 0) + 1);
  }
  return [...m].map(([target, count]) => ({ target, count })).sort((a, b) => b.count - a.count || (a.target < b.target ? -1 : 1));
}

// ---- 线 ----
export type Flow = { from: string; to: string; value: number; owner?: string };
export function laneFlows(lane: Lane): Flow[] {
  const out: Flow[] = [];
  const p = lane.pool.name;
  // 调用方的数按整小时计，时间比后端的长：线宽按比例缩回池的总数，进准入的线才不会比出去的粗
  const all = lane.callers.reduce((a, c) => a + c.requests, 0) + lane.nameless + lane.moreRequests;
  const scale = all > lane.requests && all > 0 ? lane.requests / all : 1;
  for (const c of lane.callers) out.push({ from: `caller:${p}:${c.id}`, to: `gate:${p}`, value: c.requests * scale, owner: `caller:${p}:${c.id}` });
  out.push({ from: `gate:${p}`, to: `routes:${p}`, value: lane.outcome.passed });
  for (const b of lane.backends.slice(0, BACKENDS_SHOWN)) out.push({ from: `routes:${p}`, to: `backend:${p}:${b.id}`, value: b.passed, owner: `backend:${p}:${b.id}` });
  return out;
}
// 线宽按开方：差两个数量级的池放在一张图上，小的也看得见；大小的次序不变。0 是一条细线。
export const MAX_WIDTH = 14;
export function flowWidth(value: number, max: number): number {
  if (value <= 0 || max <= 0) return 1;
  return Math.round((1.5 + (MAX_WIDTH - 1.5) * Math.sqrt(Math.min(1, value / max))) * 10) / 10;
}
// 几条线汇到同一边时，一条挨一条排开，整体居中
export function stack(widths: number[], center: number, gap = 1.5): number[] {
  const total = widths.reduce((a, b) => a + b, 0) + gap * Math.max(0, widths.length - 1);
  let y = center - total / 2;
  return widths.map((w) => {
    const at = y + w / 2;
    y += w + gap;
    return at;
  });
}

// ---- 拖放：拖的是什么、能放到哪里。放下之后只开确认框，不直接改 ----
export type Drag =
  | { type: "caller"; pool: string; id: string; name: string; egress: boolean }
  | { type: "block"; pool: string; block: Block }
  | { type: "operation"; pool: string; id: string };
export type Zone = "block" | "limit" | "stop" | "backend" | "unblock";

export function accepts(drag: Drag | null, zone: Zone, pool: string): boolean {
  if (!drag || drag.pool !== pool) return false; // 封禁、限额、停用都只管一个池
  switch (zone) {
    case "block":
    case "limit":
    case "backend":
      return drag.type === "caller" && !drag.egress;
    case "stop":
      return (drag.type === "caller" && drag.egress) || drag.type === "operation";
    case "unblock":
      return drag.type === "block";
  }
}
