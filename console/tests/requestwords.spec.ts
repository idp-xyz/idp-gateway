// 不需要浏览器：请求页的话（src/requestwords.ts）——结果标记、一句话的结论、经过了什么、缺的日子的位置。
// 用 contracts/console/request-rules.json 的行（真的后端与替身各跑一遍的那份）当输入，所以「哪一类」与后端同一个意思。
import fs from "node:fs";
import { expect, test } from "@playwright/test";
import type { RequestRow } from "../src/api";
import { callerCell, fieldsOf, journeyOf, listItems, markOf, missingDayText, noLogsAtAll, verdictOf } from "../src/requestwords";
import table from "../src/wording.json" with { type: "json" };
import { classOf, forwardedOf } from "./stub/requests.mjs";

const rules = JSON.parse(fs.readFileSync("../contracts/console/request-rules.json", "utf8")).rows as { name: string; gateway: Record<string, unknown> | null; decisions: Record<string, unknown>[]; class: string; forwarded: string }[];
const at = "2026-12-09T08:00:00.000Z";
function row(r: { gateway: Record<string, unknown> | null; decisions: Record<string, unknown>[] }, extra: Partial<RequestRow> = {}): RequestRow {
  return { gateway: r.gateway, decisions: r.decisions, at, class: classOf(r), forwarded: forwardedOf(r), duration_ms: null, trace_id: null, ...extra } as RequestRow;
}
const gw = (status: number, extra: Record<string, unknown> = {}) => ({ source: "agentgateway", status, method: "GET", path: "/p", ...extra });
const lim = (result: string, reason: string, extra: Record<string, unknown> = {}) => ({ source: "gateway-limiter", result, reason, decision_id: "d1", ...extra });
const authz = (result: string, reason: string, extra: Record<string, unknown> = {}) => ({ source: "gateway-authz", result, reason, decision_id: "d1", ...extra });

test("every example of the rules file gets a mark, a verdict and a journey; the class decides the words", () => {
  for (const c of rules) {
    const r = row(c, { duration_ms: c.gateway ? 12 : null });
    const kind = c.decisions.some((d) => d.source === "gateway-authz") ? "egress" : "ingress";
    const m = markOf(r, kind);
    const v = verdictOf(r, kind);
    expect(m.text, c.name).toBeTruthy();
    expect(v.text, c.name).toBeTruthy();
    expect(journeyOf(r, kind).steps.length, c.name).toBeGreaterThanOrEqual(2);
    if (c.class === "ok") expect(m.label, c.name).toBe("");
    if (c.class === "upstream_error") expect(m.label, c.name).toBe("后端出错");
    if (c.class === "unauthenticated") expect(m.label, c.name).toBe("令牌没过");
    if (c.class === "other") expect(m.label, c.name).toMatch(/^(其它|没有网关的记录)$/);
    expect(m.tone, c.name).toBe({ ok: "ok", blocked: "warn", unauthenticated: "warn", upstream_error: "alarm", other: "unknown" }[c.class]);
  }
});

test("marks: status plus a short sentence from the reason code", () => {
  expect(markOf(row({ gateway: gw(200), decisions: [lim("ALLOW", "WITHIN_LIMITS")] }), "ingress").text).toBe("200");
  expect(markOf(row({ gateway: gw(429), decisions: [lim("DENY", "RATE_LIMITED")] }), "ingress").text).toBe("429 被限流");
  expect(markOf(row({ gateway: gw(403), decisions: [lim("DENY", "CALLER_BLOCKED")] }), "ingress").text).toBe("403 已封禁");
  expect(markOf(row({ gateway: gw(502), decisions: [lim("ALLOW", "WITHIN_LIMITS")] }), "ingress").text).toBe("502 后端出错");
  expect(markOf(row({ gateway: gw(401), decisions: [] }), "ingress").text).toBe("401 令牌没过");
  expect(markOf(row({ gateway: gw(403), decisions: [lim("DENY", "UNAUTHENTICATED")] }), "ingress").text).toBe("403 令牌没过");
  expect(markOf(row({ gateway: gw(403), decisions: [authz("DENY", "ACCOUNT_REVOKED")] }), "egress").text).toBe("403 账户已停用");
  expect(markOf(row({ gateway: gw(404), decisions: [] }), "ingress").text).toBe("404 其它");
  // 只有判定行：状态码是判定行的
  expect(markOf(row({ gateway: null, decisions: [authz("DENY", "OPERATION_BANNED", { status: 403 })] }), "egress").text).toBe("403 操作已停用");
  expect(markOf(row({ gateway: null, decisions: [lim("ALLOW", "WITHIN_LIMITS", { status: 200 })] }), "ingress").text).toBe("200 没有网关的记录");
  // 不认得的原因码：一句通用的话，原样的码交给页面带「未收录」
  const unknown = markOf(row({ gateway: gw(403), decisions: [lim("DENY", "BRAND_NEW_REASON")] }), "ingress");
  expect(unknown).toMatchObject({ label: "被拦下", unlisted: "BRAND_NEW_REASON", tone: "warn" });
});

test("verdicts: the sentence says what happened, in the words of the table", () => {
  const v = (r: Parameters<typeof row>[0], kind: "ingress" | "egress" = "ingress") => verdictOf(row(r), kind).text;
  expect(v({ gateway: gw(200), decisions: [lim("ALLOW", "WITHIN_LIMITS")] })).toBe("正常：请求放行并转给了后端，网关应答 200。");
  expect(v({ gateway: gw(200), decisions: [] })).toContain("没有准入检查的记录，日志里看不出有没有转给后端");
  expect(v({ gateway: gw(429), decisions: [lim("DENY", "RATE_LIMITED", { refused_by: "per-subject" })] })).toBe("被限流：超过了额度规则「per-subject」的上限，限流服务拒绝了请求（429）。请求没有转给后端。");
  expect(v({ gateway: gw(429), decisions: [lim("DENY", "RATE_LIMITED")] })).toBe("被限流：超过了额度规则的上限，限流服务拒绝了请求（429）。请求没有转给后端。");
  expect(v({ gateway: gw(403), decisions: [lim("DENY", "CALLER_BLOCKED")] })).toContain("被封禁：");
  expect(v({ gateway: gw(403), decisions: [authz("DENY", "ACCOUNT_REVOKED")] }, "egress")).toBe("出站被拒绝：账户已被停用。请求没有转给承运商。");
  expect(v({ gateway: gw(429), decisions: [authz("DENY", "RATE_LIMITED")] }, "egress")).toContain("被限流：超过了账户的出站配额");
  expect(v({ gateway: gw(401), decisions: [] })).toBe("令牌没过：网关验令牌时就拒绝了请求（401），没有走到准入检查。");
  expect(v({ gateway: gw(403), decisions: [lim("DENY", "UNAUTHENTICATED")] })).toContain("令牌没过：令牌里没有调用方");
  expect(v({ gateway: gw(404), decisions: [] })).toContain("其它：网关应答 404");
  expect(v({ gateway: null, decisions: [lim("ALLOW", "WITHIN_LIMITS", { status: 200 })] })).toBe("其它：只有准入检查的记录（准入检查放行），没有网关的记录，不知道请求后来怎样了。");
  expect(verdictOf(row({ gateway: gw(403), decisions: [lim("DENY", "BRAND_NEW_REASON")] }), "ingress")).toEqual({ text: "被拦下：准入检查拒绝了请求。请求没有转给后端。", unlisted: "BRAND_NEW_REASON" });
});

test("an upstream error on a write says the result is unknown; on a read it does not", () => {
  for (const method of ["POST", "PUT", "PATCH", "DELETE"]) {
    expect(verdictOf(row({ gateway: gw(502, { method }), decisions: [lim("ALLOW", "WITHIN_LIMITS")] }), "ingress").text, method).toContain("结果未知");
  }
  for (const method of ["GET", "HEAD", "OPTIONS"]) {
    expect(verdictOf(row({ gateway: gw(504, { method }), decisions: [lim("ALLOW", "WITHIN_LIMITS")] }), "ingress").text, method).not.toContain("结果未知");
  }
  expect(verdictOf(row({ gateway: gw(504, { method: "POST" }), decisions: [authz("ALLOW", "ACTIVE_ACCOUNT_GRANT")] }), "egress").text).toContain("承运商出错或超时");
});

test("the journey has only the steps that have a line, and only the gateway line's total carries milliseconds", () => {
  const ms = /\d[\d,]*\s*(毫秒|ms)/;
  const j = journeyOf(row({ gateway: gw(429), decisions: [lim("DENY", "RATE_LIMITED", { refused_by: "r1" })] }, { duration_ms: 3 }), "ingress");
  expect(j.steps.map((s) => s.title)).toEqual(["网关收到请求", "限流检查：拒绝", "没有转给后端", "总共 3 毫秒"]);
  expect(j.steps[1].text).toBe("拒绝的规则：r1");
  expect(j.steps[2].text).toBe("检查拒绝，网关没有转发。");
  expect(j.steps.filter((s) => ms.test(`${s.title} ${s.text ?? ""}`)).map((s) => s.key)).toEqual(["total"]);
  expect(j.note).toContain("能走到准入检查，说明令牌验过了");
  // 没有「令牌有效」这一步
  expect(JSON.stringify(j.steps)).not.toContain("令牌有效");

  // 放行并转给了后端
  const ok = journeyOf(row({ gateway: gw(200), decisions: [lim("ALLOW", "WITHIN_LIMITS")] }, { duration_ms: 42 }), "ingress");
  expect(ok.steps.map((s) => s.title)).toEqual(["网关收到请求", "限流检查：放行", "已转给后端", "总共 42 毫秒"]);

  // 出站：授权判定
  const eg = journeyOf(row({ gateway: gw(200, { method: "POST" }), decisions: [authz("ALLOW", "ACTIVE_ACCOUNT_GRANT")] }, { duration_ms: 212 }), "egress");
  expect(eg.steps.map((s) => s.title)).toEqual(["网关收到请求", "授权检查：放行", "已转给承运商", "总共 212 毫秒"]);

  // 只有网关行（没有判定行）：转没转不知道，不写判定，不写「能走到判定」
  const bare = journeyOf(row({ gateway: gw(401), decisions: [] }, { duration_ms: 1 }), "ingress");
  expect(bare.steps.map((s) => s.title)).toEqual(["网关收到请求", "有没有转给后端：不知道", "总共 1 毫秒"]);
  expect(bare.note).toBeUndefined();

  // 只有判定行：写明没有网关行，没有总耗时
  const only = journeyOf(row({ gateway: null, decisions: [authz("DENY", "OPERATION_BANNED", { status: 403 })] }), "egress");
  expect(only.steps.map((s) => s.title)).toEqual(["没有网关的记录", "授权检查：拒绝", "没有转给承运商"]);
  expect(only.steps.some((s) => ms.test(`${s.title} ${s.text ?? ""}`))).toBe(false);

  // 网关行没有耗时（不到 1 毫秒，logd 不写）：不写数，也不写 0
  const fast = journeyOf(row({ gateway: gw(200), decisions: [lim("ALLOW", "WITHIN_LIMITS")] }, { duration_ms: null }), "ingress");
  expect(fast.steps.at(-1)?.title).toBe("总耗时：日志里没有");
  expect(fast.steps.some((s) => ms.test(`${s.title} ${s.text ?? ""}`))).toBe(false);
  // 令牌里没有调用方（UNAUTHENTICATED）的判定：不写「能走到判定，说明令牌验过了」
  expect(journeyOf(row({ gateway: gw(403), decisions: [lim("DENY", "UNAUTHENTICATED")] }), "ingress").note).toBeUndefined();
  // 不认得的原因码带着原样的码
  expect(journeyOf(row({ gateway: gw(403), decisions: [lim("DENY", "BRAND_NEW_REASON")] }), "ingress").steps[1].reason).toEqual({ section: "limiter_reason", code: "BRAND_NEW_REASON" });
});

test("fields: the caller and the ids, and trace id only when there is one", () => {
  const r = row({ gateway: gw(200, { tenant: "acme", route: "wanb-create" }), decisions: [authz("ALLOW", "ACTIVE_ACCOUNT_GRANT", { subject: "svc", account: "acct-1", operation_id: "createOrder", policy_version: "p-17", provider_id: "wanbexpress", route: "wanb-create" })] }, { trace_id: "a".repeat(32) });
  expect(fieldsOf(r, "egress").map((f) => f.label)).toEqual(["调用方", "租户", "后端与路由", "准入编号", "trace id", "账户", "操作", "策略版本"]);
  // 只用来测试的后端写明；没给名单、不在名单里的不写
  const at1 = row({ gateway: gw(200, { route: "echo" }), decisions: [lim("ALLOW", "WITHIN_LIMITS", { backend: "standin" })] });
  const where = (tests?: string[]) => fieldsOf(at1, "ingress", tests).find((f) => f.label === "后端与路由")?.value;
  expect([where(["standin"]), where(["other"]), where()]).toEqual(["standin（测试用） · echo", "standin · echo", "standin · echo"]);
  const no = row({ gateway: gw(401), decisions: [] });
  expect(fieldsOf(no, "ingress")).toEqual([{ label: "调用方", value: "—", copy: undefined, mono: true }]);
  expect(callerCell(r, "egress")).toEqual({ main: "acct-1", sub: "createOrder" });
  expect(callerCell(row({ gateway: gw(200, { subject: "u1", tenant: "t1" }), decisions: [] }), "ingress")).toEqual({ main: "u1", sub: "t1" });
});

test("missing days sit between the rows that are newer and older than them, and the list is split by day", () => {
  const mk = (iso: string) => row({ gateway: gw(200), decisions: [] }, { at: iso });
  const rows = [mk("2026-12-09T11:10:26Z"), mk("2026-12-09T11:09:02Z"), mk("2026-12-07T18:44:10Z"), mk("2026-12-05T09:12:55Z")];
  const now = new Date("2026-12-09T12:00:00Z");
  const items = listItems(rows, ["2026-12-06", "2026-12-08"], true, now);
  // 12-08 在 12-09 的行与 12-07 的行之间；12-06 在 12-07 与 12-05 之间
  expect(items.map((i) => (i.kind === "row" ? `row${i.index}` : i.kind === "day" ? "day" : `missing:${i.day}`))).toEqual(["day", "row0", "row1", "missing:2026-12-08", "day", "row2", "missing:2026-12-06", "day", "row3"]);
  const labels = items.filter((i) => i.kind === "day").map((i) => (i as { label: string }).label);
  expect(labels[0]).toBe("今天 · 12 月 9 日");
  // 比最旧的行还旧的，等没有更早的了才写
  const old = listItems(rows, ["2026-12-01"], false, now);
  expect(old.some((i) => i.kind === "missing")).toBe(false);
  expect(listItems(rows, ["2026-12-01"], true, now).at(-1)).toMatchObject({ kind: "missing", day: "2026-12-01" });
  // 比最新的行还新的缺口在最上面
  expect(listItems(rows, ["2026-12-10"], false, now)[0]).toMatchObject({ kind: "missing", day: "2026-12-10" });
  expect(missingDayText("2026-12-06")).toBe("12 月 6 日（UTC）这一天没有日志：那天日志收集停过或已经过期。这一天的请求查不到，不代表没有请求。");
});

test("a range with no log file on any of its days is 'no logs', one with a log on some day is not", () => {
  const since = new Date("2026-12-09T23:30:00Z");
  const until = new Date("2026-12-10T00:30:00Z");
  expect(noLogsAtAll(since, until, ["2026-12-09", "2026-12-10"])).toBe(true);
  expect(noLogsAtAll(since, until, ["2026-12-09"])).toBe(false);
  expect(noLogsAtAll(since, until, [])).toBe(false);
  expect(noLogsAtAll(new Date("2026-12-09T01:00:00Z"), new Date("2026-12-09T02:00:00Z"), ["2026-12-09"])).toBe(true);
});

test("the table has a mark and a verdict for every code that can deny", () => {
  const t = table as unknown as Record<string, Record<string, string>>;
  for (const code of Object.keys(t.verdict_limiter)) expect(t.request_mark[code], code).toBeTruthy();
  for (const code of Object.keys(t.verdict_authz)) expect(t.request_mark[code], code).toBeTruthy();
  expect(t.verdict_limiter.RATE_LIMITED).toContain("{rule}");
});
