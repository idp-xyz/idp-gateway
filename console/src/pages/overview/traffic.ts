// 总览上的流量数字：由 GET /v1/stats 的应答算出页面要的东西。纯函数，不依赖 React 与浏览器接口（tests/traffic.spec.ts 直接引用）。
// 规矩（ADR-0032 决策 16 与工作包 3 的后端）：「没有数据」与 0 是两样东西；没有格子的点是 null；日志收集没在跑时，数字写「没有数据」和原因。
import type { StatsOutcome, StatsReport } from "../../api";
import { lookup } from "../../wording";
import { TRAFFIC_PRESETS, rangeText, type Range } from "../../range";
import { ago, fmtClock, fmtShort } from "../../time";

// 总览上缺省看多久；写在地址里时不写它
export const TRAFFIC_DEFAULT = "1h";
// 写成话：过去 1 小时、12-21 09:00 到 12-22 18:00。这里说「过去」，因为后面跟的是已经发生的数
export const spanText = (r: Range): string => rangeText(r, TRAFFIC_PRESETS).replace(/^最近/, "过去");

// 这些数能不能当数用。alive 为假（日志收集没在跑）或者范围里一个格子也没有，都是「没有数据」，并说为什么。
export type Availability = { ok: true } | { ok: false; reason: string };
export function availability(s: StatsReport, now = Date.now()): Availability {
  const c = s.collection;
  if (!c.alive) {
    if (!c.alive_at) return { ok: false, reason: "日志收集（gateway-logd）没有运行过，不知道这段时间有多少请求" };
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

// 请求走到了哪一步。大数、分层图、详情都用这一份的词和数：放行、被拦下总是写出来，后两份有才写，写出来的加起来就是请求数。
export const OUTCOME: { key: keyof StatsOutcome; word: string; about: string }[] = [
  { key: "passed", word: "放行", about: "准入检查放行、转给了后端的。后端自己答的出错也算在这里" },
  { key: "denied", word: "被拦下", about: "限流、封禁、停用、没有授权，和令牌没过的" },
  { key: "unrouted", word: "没匹配到路由", about: "网关没有给它找到路由（多半是 404），没有走到准入检查，也没有被谁拦下" },
  { key: "unchecked", word: "检查没做成", about: "网关自己答了 5xx：多半是连不上限流服务或授权服务，按拒绝处理" },
];
export const outcomeParts = (o: StatsOutcome) => OUTCOME.filter((p) => o[p.key] > 0 || p.key === "passed" || p.key === "denied").map((p) => ({ ...p, count: o[p.key] }));
export const outcomeLine = (o: StatsOutcome): string => outcomeParts(o).map((p) => `${p.word} ${n0(p.count)}`).join("，");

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

// 出错或被拦下占多少：不到千分之一又不是 0 的写「不到 0.1%」，不写成 0.0%。
export const share = (part: number, whole: number): string => (whole <= 0 ? "—" : part === 0 ? "0%" : part / whole < 0.001 ? "不到 0.1%" : pct(part, whole));

// 图：柱子的高度取整的上限。只取 1、2、4、6、8、10、20、30、40、60……：一半也是整数，刻度（0、一半、上限）不会重复也不会是小数；
// 上限是 1 时只有 0 和 1 两个刻度。
export function niceMax(v: number): number {
  if (v <= 1) return 1;
  const pow = 10 ** Math.floor(Math.log10(v));
  for (const m of [1, 2, 3, 4, 6, 8, 10]) if (m * pow >= v && (m * pow) % 2 === 0) return m * pow;
  return 10 * pow;
}
export const ticksOf = (max: number): number[] => (max <= 1 ? [1, 0] : [max, max / 2, 0]);

export type Bar = { at: string; seconds: number; requests: number | null; ok: number; other: number; p50: number | null; p95: number | null; p95Capped: boolean; settled: boolean; partial: boolean; gap: boolean; justNow: boolean };

// 每个点是哪一种：有数据的、没有数据的缺口（日志收集没在听）、刚刚（在最近一次算出来之后、还没有格子）。
export function barsOf(s: StatsReport): Bar[] {
  const computed = s.pools.map((p) => (p.computed_at ? Date.parse(p.computed_at) : NaN)).filter((t) => !Number.isNaN(t));
  const horizon = computed.length > 0 && s.collection.alive ? Math.min(...computed) : Infinity;
  return s.series.map((p) => {
    const none = p.requests === null;
    const justNow = none && Date.parse(p.at) >= horizon;
    return { at: p.at, seconds: p.seconds, requests: p.requests, ok: p.ok ?? 0, other: p.other ?? 0, p50: p.p50_ms, p95: p.p95_ms, p95Capped: p.p95_capped, settled: p.settled, partial: p.partial, gap: none && !justNow, justNow };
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

// 范围长过一天，钟点前面要带日期，不然分不出是哪一天的
export const longSpan = (s: StatsReport): boolean => Date.parse(s.to) - Date.parse(s.from) > 24 * 3600_000 + 120_000;

export const msText = (v: number | null, capped = false): string => (v === null ? "—" : capped ? "超过 10 秒" : `${n0(Math.round(v))} ms`);
const spanOf = (b: Bar, dated: boolean): string => `${dated ? fmtShort(b.at) : fmtClock(b.at)} 起 ${b.seconds >= 3600 ? `${b.seconds / 3600} 小时` : `${b.seconds / 60} 分钟`}`;
// 延迟图上指着一格时的话
export function latencyTitle(b: Bar, dated = false): string {
  const start = spanOf(b, dated);
  if (b.gap) return `${start}：没有数据（日志收集没在听）`;
  if (b.requests === null) return `${start}：还没有算出来`;
  if (b.p95 === null) return `${start}：没有转给后端的请求，没有延迟`;
  return `${start}：P95 ${msText(b.p95, b.p95Capped)}，P50 ${msText(b.p50)}${b.settled ? "" : "（还会变）"}`;
}
// 折线：连着的点画成一段；中间缺了数就断开，不连过去。只有一个点的一段画成一小横。x 每格 10 宽，y 朝下。
export function linePath(values: (number | null)[], max: number, height: number): string {
  const y = (v: number) => Math.round((1 - Math.min(1, v / max)) * height * 100) / 100;
  let d = "";
  values.forEach((v, i) => {
    if (v === null) return;
    const x = i * 10 + 5;
    const before = (values[i - 1] ?? null) !== null;
    const after = (values[i + 1] ?? null) !== null;
    d += before ? `L${x} ${y(v)}` : after ? `M${x} ${y(v)}` : `M${x - 4} ${y(v)}L${x + 4} ${y(v)}`;
  });
  return d;
}

export const barTitle = (b: Bar, dated = false): string => {
  const start = spanOf(b, dated);
  if (b.gap) return `${start}：没有数据（日志收集没在听）`;
  if (b.requests === null) return `${start}：还没有算出来`;
  return `${start}：请求 ${n0(b.requests)}，成功 ${n0(b.ok)}，其余 ${n0(b.other)}${b.settled ? "" : "（还会变）"}${b.partial ? "（这段里日志收集没有听满）" : ""}`;
};

// 这段时间里有多少分钟日志收集没有在听（图里的缺口加起来）
export const missingMinutes = (bars: Bar[]): number => Math.round(bars.filter((b) => b.gap).reduce((a, b) => a + b.seconds, 0) / 60);

// 确实一个请求也没有：有数据、是 0、中间没有缺口。有缺口时不能说「没有」，只能说有数据的那些分钟里没有。
export const nothingCame = (s: StatsReport): boolean => availability(s).ok && s.summary.requests === 0 && missingMinutes(barsOf(s)) === 0;

// 顶栏结论里的那半句
export function trafficLine(s: StatsReport, range: Range): string {
  if (!availability(s).ok) return "没有流量数据";
  const n = s.summary.requests as number;
  const gap = missingMinutes(barsOf(s));
  const tail = gap > 0 ? `（其中 ${n0(gap)} 分钟没有数据）` : "";
  return n === 0 ? `${spanText(range)}没有请求${tail}` : `${spanText(range)} ${n0(n)} 个请求，${pct(s.summary.classes?.ok ?? 0, n)} 成功${tail}`;
}

// 范围里每个池：一个池的数据到哪里、有没有数据。给「没有数据」的原因用。
export function granularityText(seconds: number): string {
  if (seconds === 60) return "每分钟";
  if (seconds === 3600) return "每小时";
  if (seconds < 3600) return `每 ${seconds / 60} 分钟`;
  return `每 ${seconds / 3600} 小时`;
}
