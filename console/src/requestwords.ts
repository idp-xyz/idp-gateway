// 请求页的话（ADR-0032 决策 2、6）：一行的结果标记、详情顶上一句话的结论、「这个请求经过了什么」的各步、详情里的字段。
// 全是纯函数，不依赖 React 与浏览器接口：tests/requestwords.spec.ts 直接引用它。码到话的表在 wording.json 的 request_mark、
// verdict_limiter、verdict_authz 三节（tests/contracts/test_console_wording.py 核对每个能拒绝的码都有话）。
//
// 只用后端给的东西：行的 class 与 forwarded（规则在 contracts/console/openapi.yaml 的 GET /v1/requests）、网关行、判定行。
// 没有的不编：没有逐步的耗时（只有网关行有总耗时），没有「令牌有效」这一步（没有这样的行）。
import type { LogEntry, RequestRow } from "./api";
import { dayKey, dayLabel } from "./time";
import { decisionSection, lookup, type Section } from "./wording";

export type PoolKind = "ingress" | "egress" | undefined;
export type Tone = "ok" | "warn" | "alarm" | "unknown";

const WRITE_METHODS = new Set(["POST", "PUT", "PATCH", "DELETE"]);
const upper = (v: unknown) => (typeof v === "string" ? v.toUpperCase() : "");
export const isDeny = (d: LogEntry) => upper(d.result) === "DENY";
export const isAllow = (d: LogEntry) => upper(d.result) === "ALLOW";

// 一条请求要的字段：网关行没有的（入口的 backend 在限流服务的行里，出站的账户在授权服务的行里）从判定行里补。
export function pick(row: RequestRow, key: keyof LogEntry): string {
  for (const e of [row.gateway, ...row.decisions]) {
    const v = e?.[key];
    if (v !== undefined && v !== null && v !== "") return String(v);
  }
  return "";
}

// 网关答的状态码；没有网关行时是最后一条判定行的。
export function statusOf(row: RequestRow): number | undefined {
  const s = row.gateway?.status ?? row.decisions[row.decisions.length - 1]?.status;
  return typeof s === "number" && s > 0 ? s : undefined;
}

export const isWrite = (row: RequestRow) => WRITE_METHODS.has(upper(row.gateway?.method));

const who = (kind: PoolKind) => (kind === "egress" ? "承运商" : "后端");
const denyLine = (row: RequestRow) => row.decisions.find(isDeny);

// ---- 一行的结果标记：状态码加一句短话 ----
export type Mark = {
  tone: Tone;
  status?: number;
  // 状态码后面那句短话；成功的没有
  label: string;
  // 原因码对照表里没有时：原样的码，页面带「未收录」标记
  unlisted?: string;
  // 读屏和测试用的整句
  text: string;
};

export function markOf(row: RequestRow, kind: PoolKind): Mark {
  const status = statusOf(row);
  let tone: Tone;
  let label = "";
  let unlisted: string | undefined;
  switch (row.class) {
    case "ok":
      tone = "ok";
      if (status === undefined) label = "放行";
      break;
    case "upstream_error":
      tone = "alarm";
      label = "后端出错";
      break;
    case "unauthenticated":
      tone = "warn";
      label = "令牌没过";
      break;
    case "blocked": {
      tone = "warn";
      const reason = denyLine(row)?.reason;
      const l = lookup("request_mark", reason);
      if (reason && l.known) label = l.text;
      else {
        label = "被拦下";
        if (reason) unlisted = reason;
      }
      break;
    }
    default:
      tone = "unknown";
      label = row.gateway ? "其它" : "无网关行";
  }
  void kind;
  return { tone, status, label, unlisted, text: [status ?? "", label].filter((x) => x !== "").join(" ") };
}

// ---- 详情顶上的一句话 ----
export type Verdict = { text: string; unlisted?: string };

export function verdictOf(row: RequestRow, kind: PoolKind): Verdict {
  const target = who(kind);
  const status = statusOf(row);
  switch (row.class) {
    case "ok":
      return row.forwarded === "yes"
        ? { text: `正常：请求放行并转给了${target}，网关应答 ${status}。` }
        : { text: `正常：网关应答 ${status ?? "—"}。这条请求没有判定行，日志里看不出有没有转给${target}。` };
    case "upstream_error": {
      const base = `后端出错：请求放行并转给了${target}，${target}出错或超时，网关应答 ${status}。`;
      return { text: isWrite(row) ? `${base}这是写操作（${upper(row.gateway?.method)}），结果未知：${target}可能已经执行了，先别直接重试。` : base };
    }
    case "blocked":
    case "unauthenticated": {
      const deny = denyLine(row);
      if (!deny) return { text: `令牌没过：网关在判定之前就拒绝了请求（${status ?? "—"}），没有走到判定。` };
      const section: Section = decisionSection(deny.source, kind) === "limiter" ? "verdict_limiter" : "verdict_authz";
      const l = lookup(section, deny.reason);
      if (deny.reason && l.known) return { text: l.text.replace("{rule}", deny.refused_by ? `「${deny.refused_by}」` : "") };
      return { text: `被拦下：判定拒绝了请求。请求没有转给${target}。`, unlisted: deny.reason || undefined };
    }
    default: {
      if (!row.gateway) {
        const last = row.decisions[row.decisions.length - 1];
        const word = last ? `判定${lookup(decisionSection(last.source, kind) === "limiter" ? "limiter_result" : "authz_result", last.result).text}` : "判定";
        return { text: `其它：只有判定行（${word}），没有网关行，不知道请求后来怎样了。` };
      }
      if (status !== undefined && status >= 500 && row.decisions.length === 0) return { text: `其它：网关应答 ${status}，没有判定行，看不出是不是${target}出的错。` };
      if (status !== undefined && status >= 400) return { text: `其它：网关应答 ${status}，不是被限流或封禁。多半是没有匹配的路由，或${target}自己答的 ${status}。` };
      return { text: `其它：控制台不认得这条请求的结果（网关应答 ${status ?? "—"}），不在上面几类里。` };
    }
  }
}

// ---- 「这个请求经过了什么」：只由存在的行拼 ----
export type Step = {
  key: string;
  title: string;
  tone: Tone;
  // 一句说明
  text?: string;
  // 判定行的原因：认得写成话，不认得原样加标记（页面用 CodeText）
  reason?: { section: Section; code: string };
};
export type Journey = { steps: Step[]; note?: string };

const decisionTone = (d: LogEntry): Tone => (isAllow(d) ? "ok" : isDeny(d) || upper(d.result) === "INDETERMINATE" ? "warn" : "unknown");

export function journeyOf(row: RequestRow, kind: PoolKind): Journey {
  const steps: Step[] = [];
  const target = who(kind);
  const g = row.gateway;
  if (g) {
    const s = typeof g.status === "number" && g.status > 0 ? `网关应答 ${g.status}。` : undefined;
    steps.push({ key: "gateway", title: "网关收到请求", tone: "ok", text: s });
  } else {
    steps.push({ key: "gateway", title: "没有对应的网关行", tone: "unknown", text: "只有判定行：判定确实发生过，网关行不在日志文件里（可能还没写进去）。" });
  }
  row.decisions.forEach((d, i) => {
    const limiter = decisionSection(d.source, kind) === "limiter";
    const result = lookup(limiter ? "limiter_result" : "authz_result", d.result).text || "没有结果";
    steps.push({
      key: `decision-${i}`,
      title: `${limiter ? "限流判定" : "授权判定"}：${result}`,
      tone: decisionTone(d),
      text: d.refused_by ? `拒绝的规则：${d.refused_by}` : undefined,
      reason: d.reason ? { section: limiter ? "limiter_reason" : "authz_reason", code: d.reason } : undefined,
    });
  });
  // 有没有转给后端或承运商：后端按判定行算好的 forwarded
  if (row.forwarded === "yes") steps.push({ key: "forward", title: `已转给${target}`, tone: "ok", text: "判定放行，网关把请求转给了它。" });
  else if (row.forwarded === "no") steps.push({ key: "forward", title: `没有转给${target}`, tone: "unknown", text: "判定拒绝，网关没有转发。" });
  else {
    const why = !g ? "只有判定行，日志里看不出有没有转发。" : row.decisions.length === 0 ? "没有判定行，日志里看不出有没有转发。" : "日志里看不出有没有转发。";
    steps.push({ key: "forward", title: `有没有转给${target}：不知道`, tone: "unknown", text: why });
  }
  // 只有网关行有耗时，是总共的一个数，写在最后；别的步骤没有，不编
  if (g) {
    if (row.duration_ms !== null && row.duration_ms !== undefined) steps.push({ key: "total", title: `总共 ${row.duration_ms} 毫秒`, tone: "unknown", text: "网关行记的总耗时。各步没有单独的耗时。" });
    else steps.push({ key: "total", title: "总耗时：日志里没有", tone: "unknown", text: "网关行没有写耗时（太快的请求不写）。" });
  }
  // 能走到判定说明令牌验过了：这是推断，不是一步；令牌里没有调用方的（UNAUTHENTICATED）不适用
  const reached = row.decisions.length > 0 && !row.decisions.some((d) => upper(d.reason) === "UNAUTHENTICATED");
  return { steps, note: reached ? "能走到判定，说明令牌验过了（这是推断：日志里没有记令牌的这一步）。" : undefined };
}

// ---- 详情里的字段 ----
export type Field = { label: string; value: string; copy?: string; mono?: boolean };

export function fieldsOf(row: RequestRow, kind: PoolKind): Field[] {
  const out: Field[] = [];
  const subject = pick(row, "subject");
  out.push({ label: "调用方", value: subject || "—", copy: subject ? "调用方" : undefined, mono: true });
  const tenant = pick(row, "tenant");
  if (tenant) out.push({ label: "租户", value: tenant, copy: "租户", mono: true });
  const backend = pick(row, "backend") || pick(row, "provider_id");
  const route = pick(row, "route");
  if (backend || route) out.push({ label: "后端与路由", value: [backend, route].filter(Boolean).join(" · ") });
  const decision = pick(row, "decision_id");
  if (decision) out.push({ label: "判定编号", value: decision, copy: "判定编号", mono: true });
  if (row.trace_id) out.push({ label: "trace id", value: row.trace_id, copy: "trace id", mono: true });
  const account = pick(row, "account");
  if (account) out.push({ label: "账户", value: account, copy: "账户", mono: true });
  const op = pick(row, "operation_id");
  if (op) out.push({ label: "操作", value: op, copy: "操作", mono: true });
  const policy = pick(row, "policy_version");
  if (policy) out.push({ label: "策略版本", value: policy, mono: true });
  void kind;
  return out;
}

// 列表里「调用方」一格：入口池是调用方（第二行租户），出站池是账户（第二行操作）；出站行没有账户时退回调用方。
export function callerCell(row: RequestRow, kind: PoolKind): { main: string; sub: string } {
  if (kind === "egress") {
    const account = pick(row, "account");
    if (account) return { main: account, sub: pick(row, "operation_id") };
    return { main: pick(row, "subject"), sub: pick(row, "operation_id") };
  }
  return { main: pick(row, "subject"), sub: pick(row, "tenant") };
}

// 一行的身份（选中用）：判定编号加时间加路径。
export function rowKey(row: RequestRow): string {
  return [row.at, pick(row, "decision_id"), row.gateway?.path ?? ""].join("|");
}

// ---- 列表：按天分隔，缺的日子插在对的位置 ----
export type ListItem =
  | { kind: "day"; key: string; label: string }
  | { kind: "missing"; key: string; day: string }
  | { kind: "row"; key: string; row: RequestRow; index: number };

// rows 是新的在前。missing 是后端给的缺日志的日子（YYYY-MM-DD，UTC，整个范围的）：那一天的整段时间里没有行，所以它在列表里的位置是
// 第一条比它旧的行之前。比最旧的已加载的行还旧的，等没有更早的了（exhausted）才写出来：还有更早的没加载时，它们后面可能还有行。
export function listItems(rows: RequestRow[], missing: string[], exhausted: boolean, now = new Date()): ListItem[] {
  const days = [...missing].sort().reverse();
  const end = (day: string) => Date.parse(`${day}T00:00:00Z`) + 86400000;
  const out: ListItem[] = [];
  let p = 0;
  let lastDay = "";
  rows.forEach((row, index) => {
    const t = Date.parse(row.at);
    while (p < days.length && !Number.isNaN(t) && t < end(days[p])) out.push({ kind: "missing", key: `missing-${days[p]}`, day: days[p++] });
    const key = dayKey(row.at);
    if (key !== lastDay) {
      out.push({ kind: "day", key: `day-${index}-${key}`, label: dayLabel(row.at, now) });
      lastDay = key;
    }
    out.push({ kind: "row", key: `row-${index}`, row, index });
  });
  if (exhausted) while (p < days.length) out.push({ kind: "missing", key: `missing-${days[p]}`, day: days[p++] });
  return out;
}

// 「某月某日这一天没有日志」里的日期：文件是按 UTC 日分的，所以按 UTC 写，并写明。
export function missingDayText(day: string): string {
  const [, m, d] = day.split("-").map(Number);
  return `${m} 月 ${d} 日（UTC）这一天没有日志：那天日志收集停过或已经过期。这一天的请求查不到，不代表没有请求。`;
}

// 查的范围里每一个 UTC 日都没有日志文件：这段时间没有任何数据，不能写成「没有符合条件的请求」。
export function noLogsAtAll(since: Date, until: Date, missing: string[]): boolean {
  if (missing.length === 0) return false;
  const have = new Set(missing);
  for (let t = Date.UTC(since.getUTCFullYear(), since.getUTCMonth(), since.getUTCDate()); t < until.getTime(); t += 86400000) {
    if (!have.has(new Date(t).toISOString().slice(0, 10))) return false;
  }
  return true;
}

// 自动刷新读回来的第一页接到已有的列表上：新的放上面，更早翻出来的留着（游标也还是原来那个）。
// 新的一页和已有的接不上（这一会儿来的比一页还多）就整个换掉，不在中间留一个看不出来的缺口。
export function mergeRows(old: RequestRow[], page: RequestRow[], more: boolean): { rows: RequestRow[]; fresh: number; replaced: boolean } {
  const had = new Set(old.map(rowKey));
  const fresh = page.filter((r) => !had.has(rowKey(r))).length;
  if (old.length === 0 || page.length === 0) return { rows: page, fresh, replaced: true };
  if (more && fresh === page.length) return { rows: page, fresh, replaced: true };
  const got = new Set(page.map(rowKey));
  const last = page[page.length - 1].at;
  return { rows: more ? [...page, ...old.filter((r) => !got.has(rowKey(r)) && r.at <= last)] : page, fresh, replaced: !more };
}

// 粘进来的是不是一个编号；是就给出要搜的那一段（traceparent 只取中间的 trace id），不是给 null。
export function idOf(raw: string): string | null {
  const s = raw.trim().replace(/^["'`]+|["'`,;]+$/g, "");
  const tp = /^[0-9a-f]{2}-([0-9a-f]{32})-[0-9a-f]{16}-[0-9a-f]{2}$/i.exec(s);
  if (tp) return tp[1];
  if (/^dec-[0-9a-z-]{8,}$/i.test(s) || /^[0-9a-f]{32}$/i.test(s) || /^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$/i.test(s)) return s;
  return null;
}
