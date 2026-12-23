// 时间范围：各页共用的预设、自定义起止、校验、平移与写法。纯函数，不依赖 React，tests/range.spec.ts 直接引用。
// 自定义的起止是 datetime-local 的值（本地时间、到分），地址里也这样写；读地址时也认带 Z 的（发给别的时区的人还是同一段，见 lookup.ts）。
// 预设是「到现在为止的最近一段」，每次用都按现在算；minutes 是 0 的预设是「不限」。
import { fromLocalInput, toLocalInput } from "./time";

export type Preset = { id: string; label: string; minutes: number };
export const M15: Preset = { id: "15m", label: "15 分钟", minutes: 15 };
export const H1: Preset = { id: "1h", label: "1 小时", minutes: 60 };
export const H24: Preset = { id: "24h", label: "24 小时", minutes: 1440 };
export const D7: Preset = { id: "7d", label: "7 天", minutes: 7 * 1440 };
export const D30: Preset = { id: "30d", label: "30 天", minutes: 30 * 1440 };
export const ANY: Preset = { id: "all", label: "不限", minutes: 0 };
// 日志与流量数字能查的（请求、调用方、总览共用一组，换页时范围跟着走）
export const TRAFFIC_PRESETS = [M15, H1, H24, D7];
// 翻记录的（修改记录、封禁、停用、发布）
export const RECORD_PRESETS = [ANY, H24, D7, D30];

export type Range = { id: string; from: string; to: string };
export type Window = { since?: Date; until?: Date };
// bounded：读口要求两头都有、最长 7 天；不是的话哪一头空着就是那一头不限。
export type Limits = { bounded: boolean };
export type RangeError = { field: "from" | "to"; text: string };

const MINUTE = 60_000;
const DAY = 1440 * MINUTE;
export const MAX_DAYS = 7;
export const CUSTOM = "custom";

const toLocal = (v: string) => {
  const d = /Z$/.test(v) ? fromLocalInput(v) : null;
  return d ? toLocalInput(d) : v;
};

export function readRange(params: URLSearchParams, presets: Preset[], fallback: string): Range {
  const id = params.get("range") ?? fallback;
  if (id === CUSTOM) return { id, from: toLocal(params.get("since") ?? ""), to: toLocal(params.get("until") ?? "") };
  return { id: presets.some((p) => p.id === id) ? id : fallback, from: "", to: "" };
}

// 写进地址的那几个参数：缺省的不写。
export function rangeParams(r: Range, fallback: string): Record<"range" | "since" | "until", string | undefined> {
  const custom = r.id === CUSTOM;
  return { range: r.id === fallback ? undefined : r.id, since: custom && r.from ? r.from : undefined, until: custom && r.to ? r.to : undefined };
}

// 查哪一段。预设的起点取到整分钟：流量数字（/v1/stats）的范围就是按整分钟的，两边范围一样条数才是同一个数；
// 向下取整，7 天的那个向上取整（读口最长 7 天）。
export function windowOf(r: Range, presets: Preset[], now = new Date()): Window {
  if (r.id === CUSTOM) return { since: fromLocalInput(r.from) ?? undefined, until: fromLocalInput(r.to) ?? undefined };
  const minutes = presets.find((p) => p.id === r.id)?.minutes ?? 0;
  if (!minutes) return {};
  const from = (now.getTime() - minutes * MINUTE) / MINUTE;
  return { since: new Date((minutes >= MAX_DAYS * 1440 ? Math.ceil(from) : Math.floor(from)) * MINUTE), until: now };
}

// 自定义的起止填得对不对；对的是 null。
export function checkRange(r: Range, { bounded }: Limits, now = new Date()): RangeError | null {
  if (r.id !== CUSTOM) return null;
  const f = fromLocalInput(r.from);
  const t = fromLocalInput(r.to);
  if (r.from && !f) return { field: "from", text: "开始时间写得不对" };
  if (r.to && !t) return { field: "to", text: "结束时间写得不对" };
  if (bounded && !f) return { field: "from", text: "要填开始时间" };
  if (bounded && !t) return { field: "to", text: "要填结束时间" };
  if (f && t && t <= f) return { field: "to", text: "结束时间要晚于开始时间" };
  if (f && f >= now) return { field: "from", text: "开始时间还没有到" };
  if (bounded && f && t && t.getTime() - f.getTime() > MAX_DAYS * DAY) return { field: "from", text: `时间范围最多 ${MAX_DAYS} 天` };
  return null;
}

// 转成自定义：两头填成现在看的那一段（到分，结束向上取整，不把最新的几十秒丢掉），所以切过去时查的还是同一段。
export function toCustom(r: Range, presets: Preset[], now = new Date()): Range {
  if (r.id === CUSTOM) return r;
  const w = windowOf(r, presets, now);
  const up = (d: Date) => new Date(Math.ceil(d.getTime() / MINUTE) * MINUTE);
  const to = w.until ? up(w.until) : undefined;
  // 结束取整之后往后挪了不到一分钟：最长的那个预设把开始也挪上，不超过 7 天
  const from = w.since && to && to.getTime() - w.since.getTime() > MAX_DAYS * DAY && r.id === D7.id ? new Date(to.getTime() - MAX_DAYS * DAY) : w.since;
  return { id: CUSTOM, from: from ? toLocalInput(from) : "", to: to ? toLocalInput(to) : "" };
}

// 往前或往后挪一段，长度不变。哪一头不限，或者往后挪就全在将来，都挪不了，是 null。
export function shiftRange(r: Range, presets: Preset[], dir: -1 | 1, now = new Date()): Range | null {
  const c = toCustom(r, presets, now);
  const f = fromLocalInput(c.from);
  const t = fromLocalInput(c.to);
  if (!f || !t || t <= f) return null;
  if (dir === 1 && t >= now) return null;
  const len = (t.getTime() - f.getTime()) * dir;
  return { id: CUSTOM, from: toLocalInput(new Date(f.getTime() + len)), to: toLocalInput(new Date(t.getTime() + len)) };
}

// 一按就填好的整段：都是本地的整日。周从星期一算。
export type Quick = "today" | "yesterday" | "week" | "month";
export const QUICK: { id: Quick; label: string }[] = [
  { id: "today", label: "今天" },
  { id: "yesterday", label: "昨天" },
  { id: "week", label: "本周" },
  { id: "month", label: "本月" },
];
export function quickRange(id: Quick, now = new Date()): Range {
  const day = (y: number, m: number, d: number) => toLocalInput(new Date(y, m, d));
  const [y, m, d] = [now.getFullYear(), now.getMonth(), now.getDate()];
  const monday = d - ((now.getDay() + 6) % 7);
  switch (id) {
    case "today": return { id: CUSTOM, from: day(y, m, d), to: day(y, m, d + 1) };
    case "yesterday": return { id: CUSTOM, from: day(y, m, d - 1), to: day(y, m, d) };
    case "week": return { id: CUSTOM, from: day(y, m, monday), to: day(y, m, monday + 7) };
    case "month": return { id: CUSTOM, from: day(y, m, 1), to: day(y, m + 1, 1) };
  }
}

const pad = (n: number) => String(n).padStart(2, "0");
const at = (d: Date, now: Date) => `${d.getFullYear() === now.getFullYear() ? "" : `${d.getFullYear()}-`}${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;

// 写成话：最近 1 小时、12-21 09:00 到 12-22 18:00、12-21 09:00 之后、不限时间。
export function rangeText(r: Range, presets: Preset[], now = new Date()): string {
  if (r.id !== CUSTOM) {
    const p = presets.find((x) => x.id === r.id);
    return p?.minutes ? `最近 ${p.label}` : "不限时间";
  }
  const f = fromLocalInput(r.from);
  const t = fromLocalInput(r.to);
  if (f && t) return `${at(f, now)} 到 ${at(t, now)}`;
  if (f) return `${at(f, now)} 之后`;
  if (t) return `${at(t, now)} 之前`;
  return "不限时间";
}

// 这一刻在不在这一段里（起点算，终点不算）；写不成时间的，只有不限时才算在里面。
export function inWindow(iso: string | undefined, w: Window): boolean {
  if (!w.since && !w.until) return true;
  const t = iso ? Date.parse(iso) : NaN;
  if (Number.isNaN(t)) return false;
  return (!w.since || t >= w.since.getTime()) && (!w.until || t < w.until.getTime());
}

// 是不是「到现在为止」的范围：自动刷新只在这种范围上有意义。
export const isLive = (r: Range) => r.id !== CUSTOM;
