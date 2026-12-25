// 不需要浏览器的一组：对照表和写话的纯函数（src/wording.ts、src/writes.ts、src/poolinfo.ts、src/time.ts）。
// 码有没有在对照表里，由 tests/contracts/test_console_wording.py 从 Go 源码里找出来核对；这里测表里的话怎么写。
import { expect, test } from "@playwright/test";
import table from "../src/wording.json" with { type: "json" };
import { buildChecks } from "../src/poolinfo";
import { dayLabel } from "../src/time";
import { classifyWrite } from "../src/writes";
import type { AttentionItem, ChangeEvent, Failure, PoolOverview } from "../src/api";
import { ATTENTION, attentionLink, attentionText, burstText, decisionSection, describeEvent, limitLine, limitText, lookup, poolState, rateText, whoText } from "../src/wording";

test.describe("limit wording", () => {
  test("windows of 1, 60 and 3600 seconds say per second, per minute, per hour; any other says per W seconds", () => {
    expect(rateText(10, 1)).toBe("每秒 10 次");
    expect(rateText(600, 60)).toBe("每分钟 600 次");
    expect(rateText(120, 3600)).toBe("每小时 120 次");
    expect(rateText(20, 2)).toBe("每 2 秒 20 次");
    expect(rateText(5, 30)).toBe("每 30 秒 5 次");
    expect(rateText(1, 7200)).toBe("每 7200 秒 1 次");
    // 不凑近似：600 次 / 60 秒不写成每秒 10 次
    expect(rateText(600, 60)).not.toContain("每秒");
  });
  test("the burst is the number of requests when none is written", () => {
    expect(burstText({ max_requests: 600 })).toBe("最多连发 600 次");
    expect(burstText({ max_requests: 600, burst: 100 })).toBe("最多连发 100 次");
    expect(limitText({ max_requests: 5, window_seconds: 1, burst: 10 })).toEqual({ rate: "每秒 5 次", burst: "最多连发 10 次" });
    expect(limitLine({ max_requests: 30, window_seconds: 60, burst: 10 })).toBe("每分钟 30 次，最多连发 10 次");
  });
  test("who a rule applies to, from match and key_dimensions", () => {
    expect(whoText({ key_dimensions: ["subject", "backend"] })).toBe("每个调用方，按后端分开算");
    expect(whoText({ key_dimensions: ["subject"] })).toBe("每个调用方");
    expect(whoText({ key_dimensions: ["backend"] })).toBe("每个后端");
    expect(whoText({ key_dimensions: ["subject"], match: { subject: "X" } })).toBe("只对调用方 X");
    expect(whoText({ key_dimensions: ["backend"], match: { subject: "X" } })).toBe("调用方 X 的每个后端");
    expect(whoText({ key_dimensions: ["subject"], match: { backend: "myshop" } })).toBe("后端 myshop 的每个调用方");
    expect(whoText({ key_dimensions: ["subject", "backend"], match: { backend: "myshop" } })).toBe("后端 myshop 的每个调用方");
    expect(whoText({ key_dimensions: ["subject", "tenant", "route"] })).toBe("每个调用方，按租户、路由分开算");
    expect(whoText({ key_dimensions: ["subject", "backend"], match: { tenant: "acme" } })).toBe("租户 acme 的每个调用方，按后端分开算");
    expect(whoText({ key_dimensions: ["subject"], match: { subject: "X", backend: "b" } })).toBe("只对调用方 X、后端 b");
    expect(whoText({ key_dimensions: [] })).toBe("所有请求共用一份额度");
  });
});

test.describe("the code tables", () => {
  test("a code the table does not know comes back as it is and flagged, never swallowed", () => {
    expect(lookup("limiter_reason", "WITHIN_LIMITS")).toEqual({ raw: "WITHIN_LIMITS", text: "在额度之内", known: true });
    expect(lookup("limiter_reason", "SOMETHING_NEW")).toEqual({ raw: "SOMETHING_NEW", text: "SOMETHING_NEW", known: false });
    expect(lookup("authz_reason", undefined).known).toBe(false);
  });
  test("every sentence is a non-empty string and none just repeats its code", () => {
    for (const [section, rows] of Object.entries(table)) {
      if (section.startsWith("_")) continue;
      for (const [code, text] of Object.entries(rows as Record<string, string>)) {
        expect(typeof text, `${section}.${code}`).toBe("string");
        expect(text.trim().length, `${section}.${code}`).toBeGreaterThan(1);
        expect(text, `${section}.${code}`).not.toBe(code);
      }
    }
  });
  test("a decision row is the limiter's or gateway-authz's by its source, else by the pool kind", () => {
    expect(decisionSection("gateway-limiter")).toBe("limiter");
    expect(decisionSection("gateway-authz")).toBe("authz");
    expect(decisionSection(undefined, "ingress")).toBe("limiter");
    expect(decisionSection(undefined, "egress")).toBe("authz");
  });
});

const item = (kind: AttentionItem["kind"], facts: Record<string, unknown> = {}, extra: Partial<AttentionItem> = {}): AttentionItem => ({ kind, pool: "p1", severity: "watch", facts, ...extra });

test.describe("what needs attention", () => {
  test("each of the nineteen kinds has a title, and none puts the raw kind in the sentence", () => {
    expect(Object.keys(ATTENTION)).toHaveLength(19);
    for (const kind of Object.keys(ATTENTION) as AttentionItem["kind"][]) {
      const t = attentionText(item(kind));
      expect(t.title.length, kind).toBeGreaterThan(5);
      expect(t.title, kind).not.toContain(kind);
      expect(t.consequence ?? "", kind).not.toContain(kind);
    }
  });
  test("a failing backend that is for testing is said to be one; the others are not", () => {
    const one = (backend: string, test?: true) => ({ backend, forwarded: 90, errors: 25, ratio: 25 / 90, ...(test ? { test } : {}) });
    expect(attentionText(item("backend_errors", { backends: [one("standin", true)] })).title).toContain("的后端 standin（测试用） ");
    expect(attentionText(item("backend_errors", { backends: [one("shop")] })).title).not.toContain("测试用");
    expect(attentionText(item("backend_errors", { backends: [one("shop"), one("standin", true)] })).list).toEqual([expect.stringMatching(/^shop：/), expect.stringMatching(/^standin（测试用）：/)]);
  });
  test("a kind this version does not know is said as such, not hidden", () => {
    expect(attentionText(item("brand_new" as AttentionItem["kind"])).title).toContain("未收录");
  });
  test("a certificate consequence is only written for the certificates checked in the code", () => {
    const only = (file: string) => attentionText(item("certificate_expiring", { certificates: [{ file, days_left: 3, expired: false }] }));
    expect(only("gateway-authz.crt").consequence).toContain("Gatekeeper 授权服务");
    expect(only("gateway.crt").consequence).toContain("失败即拒绝");
    expect(only("gateway-limiter.crt").consequence).toContain("限流服务的服务端证书");
    expect(only("ca.crt").consequence).toBeUndefined();
    expect(only("publisher.crt").consequence).toBeUndefined();
    expect(only("publisher.crt").title).toBe("p1 的 publisher.crt 3 天后到期");
    expect(attentionText(item("certificate_expiring", { certificates: [{ file: "ca.crt", days_left: -2, expired: true }] })).title).toBe("p1 的 ca.crt 已经过期");
  });
  test("where to look", () => {
    expect(attentionLink(item("blocks_stale"))).toMatchObject({ page: "limits", params: { pool: "p1", tab: "blocks" } });
    expect(attentionLink(item("limiter_limits_load_failed"))).toMatchObject({ page: "limits", params: { tab: "rules" } });
    expect(attentionLink(item("keeper_down"))).toMatchObject({ page: "pool", params: { pool: "p1" } });
  });
  test("the state of a pool is its heaviest item, or unreadable when the keeper is", () => {
    const pool = (health: PoolOverview["keeper"]["health"]): PoolOverview => ({ name: "p1", kind: "egress", keeper: { health, release: null }, certificates: [] });
    expect(poolState(pool("healthy"), [])).toBe("ok");
    expect(poolState(pool("healthy"), [item("blocks_stale")])).toBe("watch");
    expect(poolState(pool("healthy"), [item("blocks_stale"), item("keeper_down", {}, { severity: "action" })])).toBe("action");
    expect(poolState(pool("unhealthy"), [])).toBe("action");
    expect(poolState(pool("stale"), [])).toBe("watch");
    expect(poolState(pool("unreachable"), [item("blocks_stale", {}, { severity: "action" })])).toBe("unreadable");
    expect(poolState(pool("healthy"), [item("blocks_stale", {}, { pool: "other", severity: "action" })])).toBe("ok");
  });
});

test.describe("the checks of a pool", () => {
  const base: PoolOverview = {
    name: "p1", kind: "egress",
    keeper: { health: "healthy", condition: "whole", reconcile_outcome: "IN_SYNC", last_reconcile_at: new Date(Date.now() - 60_000).toISOString(), last_look_at: new Date(Date.now() - 3000).toISOString(), last_look_failed: false, release: { id: "3", snapshot: "abc", activated_at: "2026-12-01T00:00:00Z" } },
    certificates: [{ file: "gateway.crt", days_left: 100, not_after: "2027-03-01T00:00:00Z" }],
  };
  const state = (p: PoolOverview, items: AttentionItem[], id: string) => buildChecks(p, items).find((c) => c.id === id)!.state;
  test("all good when the keeper is fine", () => {
    expect(buildChecks(base, []).map((c) => c.state)).toEqual(["good", "good", "good", "good", "good", "good", "good"]);
  });
  test("when the keeper cannot be read, what only it knows is unknown, not good", () => {
    const down: PoolOverview = { ...base, keeper: { health: "unreachable", release: null } };
    for (const id of ["reconcile", "restart", "containers", "upstream", "tended"]) expect(state(down, [], id), id).toBe("unknown");
    expect(state(down, [], "keeper")).toBe("bad");
    expect(state(down, [], "certs")).toBe("good");
  });
  test("when the keeper's data is stale, the same, and the last seen time is written", () => {
    const stale: PoolOverview = { ...base, keeper: { ...base.keeper, health: "stale", last_look_at: "2026-12-09T07:00:00Z" } };
    for (const id of ["reconcile", "restart", "containers", "upstream", "tended"]) expect(state(stale, [], id), id).toBe("unknown");
    expect(buildChecks(stale, []).find((c) => c.id === "containers")!.text).toMatch(/最后一次检查时：三个常驻容器都在跑（\d{4}-\d\d-\d\d \d\d:\d\d:\d\d）/);
  });
  test("a restart waiting, a missing container, an unfollowed address, a certificate under 30 and under 7 days", () => {
    expect(state({ ...base, keeper: { ...base.keeper, reconcile_outcome: "RESTART_PENDING" } }, [], "restart")).toBe("warn");
    expect(state({ ...base, keeper: { ...base.keeper, condition: "down" } }, [], "containers")).toBe("bad");
    expect(state(base, [item("upstream_unfollowed", { count: 2 }, { pool: "p1" })], "upstream")).toBe("warn");
    expect(state(base, [item("tended_service_down", { services: ["gateway-authz"] }, { pool: "p1" })], "tended")).toBe("bad");
    expect(state({ ...base, certificates: [{ file: "a.crt", days_left: 20 }] }, [], "certs")).toBe("warn");
    expect(state({ ...base, certificates: [{ file: "a.crt", days_left: 6 }] }, [], "certs")).toBe("bad");
    expect(state({ ...base, certificates: [{ file: "a.crt", days_left: -1 }] }, [], "certs")).toBe("bad");
    expect(state({ ...base, certificates: [], certificates_error: "denied" }, [], "certs")).toBe("unknown");
  });
  test("the raw outcome stays in raw, not in the sentence", () => {
    const c = buildChecks(base, []).find((x) => x.id === "reconcile")!;
    expect(c.raw).toBe("IN_SYNC");
    expect(c.text).not.toContain("IN_SYNC");
  });
});

const ev = (extra: Partial<ChangeEvent>): ChangeEvent => ({ time: "2026-12-09T05:00:00Z", sub: "u", operation: "block.add", reason: "r", result: "ok", via_console: true, console_record: null, limiter_record: null, ...extra });

test.describe("change events in words", () => {
  test("a block with scope and expiry from what the limiter wrote", () => {
    const after = { id: "b", kind: "subject", value: "X", at: "2026-12-09T05:00:00Z", expires_at: "2026-12-10T05:00:00Z" };
    expect(describeEvent(ev({ after, target: "subject:X" })).what).toBe("封禁了调用方 X（所有后端，24 小时后自动解封）");
    expect(describeEvent(ev({ after: { ...after, backend: "orders", expires_at: undefined }, target: "subject:X@orders" })).what).toBe("封禁了调用方 X（只封后端 orders，不自动解封）");
    expect(describeEvent(ev({ after: { ...after, expires_at: "2026-12-09T08:00:00Z" } })).what).toMatch(/^封禁了调用方 X（所有后端，到 12 月 9 日 \d\d:\d\d 自动解封）$/);
    // 没有限流服务那一行（没改成）：范围从 target 读，到期读不出来就不写
    expect(describeEvent(ev({ result: "refused", target: "tenant:acme@inventory" })).what).toBe("想封禁租户 acme（只封后端 inventory）");
  });
  test("a rule change has before and after in the same words as the rules table", () => {
    const before = { id: "r", key_dimensions: ["subject"], max_requests: 5, window_seconds: 1 };
    const after = { id: "r", key_dimensions: ["subject"], max_requests: 2, window_seconds: 1, burst: 2 };
    const t = describeEvent(ev({ operation: "limits.upsert_rule", target: "r", before, after }));
    expect(t.what).toBe("改了额度规则「r」");
    expect(t.diff).toEqual({ before: "每秒 5 次，最多连发 5 次", after: "每秒 2 次，最多连发 2 次" });
    expect(describeEvent(ev({ operation: "limits.upsert_rule", target: "r", after })).what).toBe("添加了额度规则「r」");
  });
  test("interface permissions: whose, in which application, how many, and how many more or fewer", () => {
    const row = (routes: number, more: Record<string, unknown> = {}) => ({ kind: "subject", value: "X", backend: "shop", routes, added: {}, removed: {}, ...more });
    const set = describeEvent(ev({ operation: "grant.set", target: "subject:X@shop", before: row(5), after: row(6, { added: { a: ["GET", "POST"] }, removed: { b: ["PUT"] } }) }));
    expect(set.what).toBe("改了调用方 X 在 shop 能调的接口");
    expect(set.diff).toEqual({ before: "开 5 个接口", after: "开 6 个接口，多 2 个、少 1 个" });
    expect(describeEvent(ev({ operation: "grant.set", target: "tenant:acme@shop", after: row(3, { kind: "tenant" }) })).diff).toEqual({ before: "（没有这一项）", after: "开 3 个接口" });
    expect(describeEvent(ev({ operation: "grant.set", target: "default@shop", result: "refused", console_record: { ref: "version_conflict" } })).what).toBe("想改没有单独设的客户在 shop 能调的接口");
    expect(describeEvent(ev({ operation: "grant.remove", target: "default@shop", before: row(5) })).what).toBe("去掉了 shop 对没有单独设的客户的接口限制");
    expect(describeEvent(ev({ operation: "grant.remove", target: "tenant:acme@shop", before: row(5) })).what).toBe("去掉了租户 acme 在 shop 单独设的接口权限");
  });
  test("what was not done says so, and says why when the code is known", () => {
    expect(describeEvent(ev({ result: "refused", target: "subject:X", console_record: { ref: "already_blocked" } })).note).toEqual({ text: "没有执行：这个对象已经被封了" });
    expect(describeEvent(ev({ result: "failed", console_record: { ref: "downstream_unreachable" } })).note?.text).toBe("没有拿到确定的结果：控制台没有得到对方服务的应答");
    expect(describeEvent(ev({ result: "refused", console_record: { ref: "new_code" } })).note?.unknownCode).toBe("new_code");
    expect(describeEvent(ev({ result: "ok" })).note).toBeUndefined();
    expect(describeEvent(ev({ result: "refused", target: "a" })).what).toMatch(/^想封禁/);
  });
  test("a pool rollback: where to, and which release is the new one when it went through", () => {
    expect(describeEvent(ev({ operation: "pool.rollback", target: "19", console_record: { ref: "22" } })).what).toBe("把池回滚到了发布 #19（发布历史里新的一条是 #22）");
    expect(describeEvent(ev({ operation: "pool.rollback", target: "19", result: "refused", console_record: { ref: "busy" } })).what).toBe("想把池回滚到发布 #19");
    expect(describeEvent(ev({ operation: "pool.rollback", target: "19", result: "refused", console_record: { ref: "busy" } })).note?.text).toBe("没有执行：池正被另一次发布、回滚或守护程序的核对占着，什么也没有做");
  });
  test("the egress operations", () => {
    expect(describeEvent(ev({ operation: "account.revoke", target: "acct-1" })).what).toBe("停用了账户 acct-1");
    expect(describeEvent(ev({ operation: "operation.unban", target: "cancelOrder" })).what).toBe("恢复了操作 cancelOrder");
    expect(describeEvent(ev({ operation: "other", limiter_record: { operation: "reload_limits" }, via_console: false })).what).toBe("改了一项设置（限流服务的操作 reload_limits）");
  });
});

const fail = (status: number, body: Record<string, unknown>): Failure => ({ ok: false, status, message: `HTTP ${status}`, body });

test.describe("what a failed write means", () => {
  test("409 already blocked and 409 version conflict", () => {
    expect(classifyWrite(fail(409, { error: "already_blocked" }), "封禁")).toMatchObject({ kind: "exists", reread: true });
    expect(classifyWrite(fail(409, { error: "version_conflict", current_version: "v2" }), "改额度")).toMatchObject({ kind: "conflict", currentVersion: "v2", reread: true });
  });
  test("in effect but not written to the file: block, revoke, ban, each by its own body", () => {
    const d = (downstream: Record<string, unknown>) => classifyWrite(fail(502, { error: "downstream_error", downstream_status: 500, downstream }), "封禁");
    expect(d({ in_effect: true, persisted: false, error: "block_in_effect_not_persisted" }).kind).toBe("in_effect_not_saved");
    expect(d({ in_effect: true, persisted: false, error: "block_in_effect_not_persisted" }).text).toContain("限流服务");
    expect(d({ outcome: "REVOKED_NOT_WRITTEN" }).kind).toBe("in_effect_not_saved");
    expect(d({ outcome: "BANNED_NOT_WRITTEN" }).text).toContain("gateway-authz");
  });
  test("not known whether it took effect: no answer from downstream, an answer with an unknown outcome, no answer from the console", () => {
    expect(classifyWrite(fail(502, { error: "downstream_unreachable" }), "封禁")).toMatchObject({ kind: "unknown", reread: true });
    expect(classifyWrite(fail(502, { error: "downstream_error", downstream_status: 502, downstream: { outcome: "UNKNOWN" } }), "停用").kind).toBe("unknown");
    expect(classifyWrite(fail(0, {}), "封禁")).toMatchObject({ kind: "unknown", reread: true });
    expect(classifyWrite(fail(502, { error: "downstream_unreachable" }), "封禁").todo).toContain("先去列表里确认，再决定要不要重做");
  });
  test("a restore that was not written, a 422 and the console's own record not written", () => {
    expect(classifyWrite(fail(502, { error: "downstream_error", downstream: { outcome: "LIFT_NOT_WRITTEN" } }), "恢复").kind).toBe("not_changed");
    expect(classifyWrite(fail(422, { error: "invalid_rules", detail: "max_requests 1" }), "改额度")).toMatchObject({ kind: "invalid" });
    expect(classifyWrite(fail(422, { outcome: "UNKNOWN_ACCOUNT" }), "停用").text).toContain("不认识这个账户");
    expect(classifyWrite(fail(500, { error: "change_in_effect_console_audit_not_written", downstream: {} }), "封禁").kind).toBe("record_missing");
  });
  test("a code nobody knows is shown as it is and flagged", () => {
    const p = classifyWrite(fail(502, { error: "downstream_error", downstream: { error: "brand_new_failure" } }), "封禁");
    expect(p.unknownCode).toBe("brand_new_failure");
  });
});

test("day labels: today, yesterday, then month and day", () => {
  const now = new Date(2026, 11, 9, 15, 0, 0);
  expect(dayLabel(new Date(2026, 11, 9, 1, 0).toISOString(), now)).toBe("今天 · 12 月 9 日");
  expect(dayLabel(new Date(2026, 11, 8, 23, 59).toISOString(), now)).toBe("昨天 · 12 月 8 日");
  expect(dayLabel(new Date(2026, 11, 7, 12, 0).toISOString(), now)).toBe("12 月 7 日");
  expect(dayLabel(new Date(2025, 10, 29, 12, 0).toISOString(), now)).toBe("2025 年 11 月 29 日");
});

test("certificate files: the six that had only a file name now have a description; an unknown name has none (the page then writes only the file name)", async () => {
  const { CERT_USE } = await import("../src/wording");
  for (const f of ["backend-bridge.crt", "keeper-ops.crt", "ops-ca.crt", "gateway-fabric.crt", "pdp.crt", "provider-signer.crt"]) expect(CERT_USE[f], f).toMatch(/\S{6,}/);
  expect(CERT_USE["audit-sink.crt"]).toBeUndefined();
});
