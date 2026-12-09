// 总览上的流量数字：由 GET /v1/stats 的应答算出页面要的东西。纯函数，不依赖 React 与浏览器接口（tests/traffic.spec.ts 直接引用）。
// 规矩（ADR-0032 决策 16 与工作包 3 的后端）：「没有数据」与 0 是两样东西；没有格子的点是 null；日志收集没在跑时，数字写「没有数据」和原因。
import type { StatsReport } from "../../api";
import { lookup } from "../../wording";
import { ago, fmtClock } from "../../time";

export type RangeId = "15m" | "1h" | "24h";
export const RANGES: { id: RangeId; label: string; ms: number }[] = [
  { id: "15m", label: "15 分钟", ms: 15 * 60_000 },
  { id: "1h", label: "1 小时", ms: 3600_000 },
  { id: "24h", label: "24 小时", ms: 24 * 3600_000 },
];
export const rangeOf = (raw: string | null): RangeId => (RANGES.some((r) => r.id === raw) ? (raw as RangeId) : "1h");

// 这些数能不能当数用。alive 为假（日志收集没在跑）或者范围里一个格子也没有，都是「没有数据」，并说为什么。
export type Availability = { ok: true } | { ok: false; reason: string };
export function availability(s: StatsReport, now = Date.now()): Availability {
  const c = s.collection;
  if (!c.alive) {
    if (!c.alive_at) return { ok: false, reason: "日志收集没有运行过：没有找到 gateway-logd 的存活标记，不知道这段时间有多少请求" };
    return { ok: false, reason: `日志收集 ${ago(c.alive_at, now).replace("前", "")}前停了（最后一次在 ${fmtClock(c.alive_at)}），之后的请求没有记录` };
  }
  if (s.summary.requests === null) return { ok: false, reason: "这段时间日志收集没有在听，没有数据" };
  return { ok: true };
}

// 数据到哪里：各池算到的时刻里最晚的；没有就取最后一个落盘分钟的终点。
export function dataUntil(s: StatsReport): string | null {
  const times = s.pools.flatMap((p) => [p.computed_at, p.data_until]).filter((t): t is string => !!t).sort();
  return times.at(-1) ?? null;
}

export function pct(part: number, whole: number): string {
  if (whole <= 0) return "—";
  const v = (part / whole) * 100;
  return `${v >= 99.95 && v < 100 ? "99.9" : v.toFixed(v === 100 || v === 0 ? 0 : 1)}%`;
}

export const n0 = (v: number) => v.toLocaleString("en-US");

// 被拦下的小字：按原因，用对照表的话（短的；没有短的用长的），最多三项再加「其它 n」。
export function blockedLine(s: StatsReport): string {
  const parts = s.summary.blocked_reasons.map((r) => {
    const mark = lookup("request_mark", r.reason);
    const text = mark.known ? mark.text : lookup("stats_reason", r.reason).text;
    return { text, count: r.count };
  });
  const shown = parts.slice(0, 3).map((p) => `${p.text} ${n0(p.count)}`);
  const rest = parts.slice(3).reduce((a, p) => a + p.count, 0);
  if (rest > 0) shown.push(`别的原因 ${n0(rest)}`);
  return shown.join(" · ");
}

// 图：柱子的高度取整的上限。只取 1、2、4、10、20、40、100……：一半也是整数，刻度（0、一半、上限）不会重复也不会是小数；
// 上限是 1 时只有 0 和 1 两个刻度。
export function niceMax(v: number): number {
  if (v <= 1) return 1;
  const pow = 10 ** Math.floor(Math.log10(v));
  for (const m of [1, 2, 4, 10]) if (m * pow >= v && m * pow >= 2) return m * pow;
  return 10 * pow;
}
export const ticksOf = (max: number): number[] => (max <= 1 ? [1, 0] : [max, max / 2, 0]);

export type Bar = { at: string; seconds: number; requests: number | null; ok: number; other: number; settled: boolean; partial: boolean; gap: boolean; justNow: boolean };

// 每个点是哪一种：有数据的、没有数据的缺口（日志收集没在听）、刚刚（在最近一次算出来之后、还没有格子）。
export function barsOf(s: StatsReport): Bar[] {
  const computed = s.pools.map((p) => (p.computed_at ? Date.parse(p.computed_at) : NaN)).filter((t) => !Number.isNaN(t));
  const horizon = computed.length > 0 && s.collection.alive ? Math.min(...computed) : Infinity;
  return s.series.map((p) => {
    const none = p.requests === null;
    const justNow = none && Date.parse(p.at) >= horizon;
    return { at: p.at, seconds: p.seconds, requests: p.requests, ok: p.ok ?? 0, other: p.other ?? 0, settled: p.settled, partial: p.partial, gap: none && !justNow, justNow };
  });
}

// 缺口：连着的没有数据的点合成一段，给图下面的标注。
export function gapRuns(bars: Bar[]): { from: string; to: string }[] {
  const runs: { from: string; to: string }[] = [];
  let open: { from: string; to: string } | null = null;
  for (const b of bars) {
    const end = new Date(Date.parse(b.at) + b.seconds * 1000).toISOString();
    if (b.gap) {
      if (open) open.to = end;
      else runs.push((open = { from: b.at, to: end }));
    } else open = null;
  }
  return runs;
}

export const barTitle = (b: Bar): string => {
  const start = fmtClock(b.at);
  const len = b.seconds >= 3600 ? `${b.seconds / 3600} 小时` : b.seconds === 60 ? "1 分钟" : `${b.seconds / 60} 分钟`;
  if (b.gap) return `${start} 起 ${len}：没有数据（日志收集没在听）`;
  if (b.requests === null) return `${start} 起 ${len}：还没有算出来`;
  return `${start} 起 ${len}：请求 ${n0(b.requests)}，成功 ${n0(b.ok)}，其余 ${n0(b.other)}${b.settled ? "" : "（还会变）"}${b.partial ? "（这段里日志收集没有听满）" : ""}`;
};

// 范围里每个池：一个池的数据到哪里、有没有数据。给「没有数据」的原因用。
export function granularityText(seconds: number): string {
  if (seconds === 60) return "每分钟";
  if (seconds < 3600) return `每 ${seconds / 60} 分钟`;
  return `每 ${seconds / 3600} 小时`;
}
