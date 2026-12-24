// 写操作：确认之前没有发出任何 POST（在替身后端里记请求）；取消之后仍然没有；确认之后恰好一个，正文是对的。
// 三种非常规的结局（已经有了或别人刚改过、已生效但没写进文件、不知道有没有生效）各有明确的话，替身里各有一个触发（server.mjs 开头）。
import { expect, test, type Page } from "@playwright/test";
import { expectClean, log, posts, shot, shotViewport, start, visit, waitContent, type PageId, type Session } from "./helpers";

async function open(page: Page, context: Parameters<typeof start>[1], hash: string, id: PageId) {
  const s = await start(page, context, "normal");
  await page.setViewportSize({ width: 1440, height: 900 });
  await visit(s, hash);
  await waitContent(page, id);
  return s;
}
const noPosts = async (s: Session) => expect(await posts(s)).toHaveLength(0);
const gets = async (s: Session, path: string) => (await log(s)).filter((r) => r.method === "GET" && r.path === path).length;
const REASON = "理由（必填，会记进修改记录）";
const BLOCKS = "/limits?pool=ingress&tab=blocks";
const RULES = "/limits?pool=ingress&tab=rules";
const EGRESS = "/limits?pool=wanbexpress&tab=egress";

async function fillBlock(page: Page, value: string, reason: string) {
  await page.getByLabel("哪个调用方").fill(value);
  await page.getByLabel(REASON).fill(reason);
}

test("add a block: no POST before confirming, none after cancelling, one after confirming; the default is not to lift it by itself", async ({ page, context }) => {
  const s = await open(page, context, BLOCKS, "limits-blocks");
  // 默认选的是「不自动解封」（所有者 2026-12-03 定的）
  await expect(page.getByRole("radio", { name: "不自动解封" })).toBeChecked();
  await fillBlock(page, "new-caller", "test block");
  await page.getByLabel("范围").selectOption("one");
  await page.getByLabel("哪个后端").fill("inventory");
  await page.getByRole("button", { name: "封禁…" }).click();
  const dialog = page.getByRole("dialog");
  await expect(page.locator(".effects")).toContainText("调用方 new-caller 在后端 inventory 上的请求");
  await expect(dialog).toContainText("全部被拒绝（403）");
  await expect(dialog).toContainText("不会自动解封");
  await shotViewport(page, "limits-blocks-confirm", "light", 1440, "normal");
  await noPosts(s);
  await dialog.getByRole("button", { name: "取消" }).click();
  await expect(dialog).toBeHidden();
  await noPosts(s);
  await page.getByRole("button", { name: "封禁…" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "确认封禁" }).click();
  await expect(page.getByText("已封禁调用方 new-caller")).toBeVisible();
  const sent = await posts(s);
  expect(sent).toHaveLength(1);
  expect(sent[0].path).toBe("/v1/blocks");
  expect(sent[0].body).toEqual({ pool: "ingress", kind: "subject", value: "new-caller", backend: "inventory", reason: "test block" });
  await expectClean(s);
});

test("add a block with an expiry preset: expires_at is that long from now; a custom time is sent as picked", async ({ page, context }) => {
  const s = await open(page, context, BLOCKS, "limits-blocks");
  await page.getByRole("group", { name: "多久之后自动解封" }).getByRole("radio", { name: "24 小时" }).check();
  await expect(page.getByText("24 小时后自动解封。").first()).toBeVisible();
  await fillBlock(page, "caller-24h", "r24");
  const before = Date.now();
  await page.getByRole("button", { name: "封禁…" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "确认封禁" }).click();
  await expect(page.getByText("已封禁调用方 caller-24h")).toBeVisible();
  const first = (await posts(s))[0].body as { expires_at: string };
  expect(Math.abs(new Date(first.expires_at).getTime() - (before + 24 * 3600_000))).toBeLessThan(60_000);

  await page.getByRole("radio", { name: "自定义时间" }).check();
  await fillBlock(page, "caller-custom", "rc");
  // 不是未来的时间不让提交
  await page.getByLabel("解封的时间（本地时间）").fill("2020-01-01T10:00");
  await page.getByRole("button", { name: "封禁…" }).click();
  await expect(page.getByText("解封时间要晚于现在")).toBeVisible();
  expect(await posts(s)).toHaveLength(1);
  await page.getByLabel("解封的时间（本地时间）").fill("2099-01-01T10:00");
  await page.getByRole("button", { name: "封禁…" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "确认封禁" }).click();
  await expect(page.getByText("已封禁调用方 caller-custom")).toBeVisible();
  const second = (await posts(s))[1].body as { expires_at: string };
  // 浏览器的时区是 Asia/Shanghai（playwright.config.ts），选的是本地时间 10:00
  expect(new Date(second.expires_at).getTime()).toBe(Date.parse("2099-01-01T10:00:00+08:00"));
});

test("add a block that already exists: the 409 is said in words, and the list is read again", async ({ page, context }) => {
  const s = await open(page, context, BLOCKS, "limits-blocks");
  const before = await gets(s, "/v1/blocks");
  await fillBlock(page, "dup", "again");
  await page.getByRole("button", { name: "封禁…" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "确认封禁" }).click();
  await expect(page.getByRole("alert").filter({ hasText: "已经有了" })).toContainText("这个对象已经被封了");
  expect(await posts(s)).toHaveLength(1);
  await expect.poll(() => gets(s, "/v1/blocks")).toBeGreaterThan(before);
});

test("lift a block: a dialog says who and what happens, nothing is sent before the confirmation", async ({ page, context }) => {
  const s = await open(page, context, BLOCKS, "limits-blocks");
  await page.getByRole("button", { name: "解封…" }).first().click();
  const dialog = page.getByRole("dialog", { name: /解封调用方 load-test-client/ });
  await expect(dialog).toContainText("从下一个请求起不再被拦截");
  await dialog.getByLabel(REASON).fill("done");
  await shotViewport(page, "limits-unblock-confirm", "light", 1440, "normal");
  await noPosts(s);
  await dialog.getByRole("button", { name: "取消" }).click();
  await noPosts(s);
  await page.getByRole("button", { name: "解封…" }).first().click();
  await page.getByRole("dialog").getByLabel(REASON).fill("done");
  await page.getByRole("dialog").getByRole("button", { name: "确认解封" }).click();
  await expect(page.getByText(/已解封调用方 load-test-client/)).toBeVisible();
  const sent = await posts(s);
  expect(sent).toHaveLength(1);
  expect(sent[0].path).toBe("/v1/blocks/remove");
  expect(sent[0].body).toEqual({ pool: "ingress", id: "blk_01HZX3Q8M2", reason: "done" });
});

test("rule page: add (confirm gate, body), a 422 stays beside the form, a 409 re-reads and says so", async ({ page, context }) => {
  const s = await open(page, context, "/limits/rule?pool=ingress", "rule-new");
  const form = page.getByRole("form", { name: "添加规则" });
  await form.getByRole("radio", { name: "只管一个调用方" }).check();
  await form.getByLabel("哪个调用方").fill("someone");
  await form.getByRole("radio", { name: "每分钟" }).check();
  await form.getByLabel("最多几次").fill("1");
  await form.getByRole("checkbox", { name: /每个调用方/ }).check();
  await form.getByLabel("规则的名字").fill("t-rule");
  await form.getByLabel(REASON).fill("t");
  // 右边随表单写出后果
  await expect(page.locator("#pv")).toBeVisible();
  await expect(page.getByRole("status").filter({ hasText: "每分钟 1 次" })).toBeVisible();
  await shot(page, "rule-form", "light", 1440, "normal");
  await form.getByRole("button", { name: "保存规则…" }).click();
  await expect(page.getByRole("dialog")).toContainText("所有计数会重新开始");
  await noPosts(s);
  await page.getByRole("dialog").getByRole("button", { name: "确认保存" }).click();
  // 替身对 max_requests 为 1 的规则答 422：校验信息写在表单旁边，表单留着
  await expect(page.getByText(/invalid_rules|rule rejected by the stub/).first()).toBeVisible();
  await expect(form).toBeVisible();
  expect(await posts(s)).toHaveLength(1);

  await form.getByLabel("最多几次").fill("50");
  await form.getByLabel(REASON).fill("stale-test");
  await form.getByRole("button", { name: "保存规则…" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "确认保存" }).click();
  await expect(page.getByRole("alert").filter({ hasText: "别人刚改过这份额度" })).toContainText("现在的版本是 9f2c4e7a1b63");
  await expect(form).toBeVisible(); // 填的留着，对照新的表再改
  expect(await posts(s)).toHaveLength(2);
  expect(await gets(s, "/v1/limits")).toBeGreaterThanOrEqual(2); // 重新读取了
});

test("rule page: add posts the rule, the version it was based on and the reason", async ({ page, context }) => {
  const s = await open(page, context, "/limits/rule?pool=ingress", "rule-new");
  const form = page.getByRole("form", { name: "添加规则" });
  await form.getByRole("radio", { name: "只管一个后端" }).check();
  await form.getByLabel("哪个后端").fill("myshop");
  await form.getByRole("radio", { name: "每秒" }).check();
  await form.getByLabel("最多几次").fill("5");
  await form.getByLabel(/一下子最多连发几次/).fill("5");
  await form.getByRole("checkbox", { name: /每个调用方/ }).check();
  await form.getByRole("checkbox", { name: /取代「default-per-subject」/ }).check();
  await form.getByLabel("规则的名字").fill("myshop-slow");
  await form.getByLabel(REASON).fill("合作方要求降速");
  await expect(page.locator("details.tech pre")).toBeHidden();
  await form.getByRole("button", { name: "保存规则…" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "确认保存" }).click();
  await expect(page.getByText(/规则 myshop-slow 已添加，新版本 b41d77c0e2a9/)).toBeVisible();
  const sent = await posts(s);
  expect(sent).toHaveLength(1);
  expect(sent[0].path).toBe("/v1/limits/upsert_rule");
  expect(sent[0].body).toEqual({
    pool: "ingress", expected_version: "9f2c4e7a1b63", reason: "合作方要求降速",
    rule: { id: "myshop-slow", key_dimensions: ["subject"], max_requests: 5, window_seconds: 1, burst: 5, match: { backend: "myshop" }, replaces: ["default-per-subject"] },
  });
});

test("rule page: edit is pre-filled, the name cannot change, the save sends the whole rule", async ({ page, context }) => {
  const s = await open(page, context, "/limits/rule?pool=ingress&id=tenant-myshop-0193-per-backend", "rule-edit");
  const form = page.getByRole("form", { name: /修改规则/ });
  await expect(form.getByLabel("规则的名字")).toHaveAttribute("readonly", "");
  await expect(form.getByLabel("规则的名字")).toHaveValue("tenant-myshop-0193-per-backend");
  await expect(form.getByRole("radio", { name: "只管一个租户" })).toBeChecked();
  await expect(form.getByLabel("哪个租户")).toHaveValue("myshop-0193");
  await expect(form.getByLabel("最多几次")).toHaveValue("30");
  await expect(form.getByRole("checkbox", { name: /取代「default-per-subject」/ })).toBeChecked();
  await form.getByLabel(REASON).fill("tune");
  await form.getByRole("button", { name: "保存规则…" }).click();
  await noPosts(s);
  await page.getByRole("dialog").getByRole("button", { name: "确认保存" }).click();
  await expect(page.getByText(/已修改/)).toBeVisible();
  const sent = await posts(s);
  expect(sent).toHaveLength(1);
  expect(sent[0].body).toEqual({
    pool: "ingress", expected_version: "9f2c4e7a1b63", reason: "tune",
    rule: {
      id: "tenant-myshop-0193-per-backend", key_dimensions: ["subject", "backend"], max_requests: 30, window_seconds: 60, burst: 10,
      match: { tenant: "myshop-0193" }, replaces: ["default-per-subject"],
    },
  });
});

test("rule page: a rule that is not there says so", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/limits/rule?pool=ingress&id=gone");
  await expect(page.getByText(/额度表里没有规则 gone/)).toBeVisible();
});

test("rules: delete is a dialog that says what happens, asks for a reason, sends nothing before the confirmation", async ({ page, context }) => {
  const s = await open(page, context, RULES, "limits-rules");
  await page.getByRole("button", { name: "删除…" }).first().click();
  const dialog = page.getByRole("dialog", { name: /删除规则/ });
  await expect(dialog).toContainText("所有计数会重新开始");
  await dialog.getByLabel(REASON).fill("obsolete");
  await shotViewport(page, "limits-rule-delete-confirm", "light", 1440, "normal");
  await noPosts(s);
  await dialog.getByRole("button", { name: "确认删除" }).click();
  await expect(page.getByText(/已删除/)).toBeVisible();
  const sent = await posts(s);
  expect(sent).toHaveLength(1);
  expect(sent[0].path).toBe("/v1/limits/remove_rule");
  expect(sent[0].body).toEqual({ pool: "ingress", id: "default-per-subject", reason: "obsolete", expected_version: "9f2c4e7a1b63" });
});

test("egress: stop and restore an account and an operation, each waits for its confirmation", async ({ page, context }) => {
  const s = await open(page, context, EGRESS, "limits-egress");
  // 停用账户
  await page.getByRole("button", { name: "停用…" }).click();
  let dialog = page.getByRole("dialog", { name: /停用账户或操作/ });
  await dialog.getByLabel("账户 id").fill("acct-1");
  await dialog.getByLabel(REASON).fill("r1");
  await expect(dialog).toContainText("承运商账户 acct-1");
  await shotViewport(page, "limits-egress-stop", "light", 1440, "normal");
  await noPosts(s);
  await dialog.getByRole("button", { name: "确认停用" }).click();
  await expect(page.getByText("已停用账户 acct-1")).toBeVisible();
  expect(await posts(s)).toHaveLength(1);
  // 恢复表里的那个账户（表按停用时间排，新的在前）
  await page.getByRole("row", { name: /承运商账户|账户/ }).getByRole("button", { name: "恢复…" }).first().click();
  dialog = page.getByRole("dialog", { name: /恢复账户/ });
  await expect(dialog).toContainText("不再被拒绝");
  await dialog.getByLabel(REASON).fill("r2");
  expect(await posts(s)).toHaveLength(1);
  await dialog.getByRole("button", { name: "确认恢复" }).click();
  await expect(page.getByText(/已恢复账户/)).toBeVisible();
  expect(await posts(s)).toHaveLength(2);
  // 停用操作
  await page.getByRole("button", { name: "停用…" }).click();
  dialog = page.getByRole("dialog", { name: /停用账户或操作/ });
  await dialog.getByRole("radio", { name: "操作" }).check();
  await dialog.getByLabel("操作 id").fill("cancelOrder");
  await dialog.getByLabel(REASON).fill("b1");
  expect(await posts(s)).toHaveLength(2);
  await dialog.getByRole("button", { name: "确认停用" }).click();
  await expect(page.getByText("已停用操作 cancelOrder")).toBeVisible();
  // 恢复操作（表里的操作行是第二行）
  await page.getByRole("row", { name: /操作.*cancelOrder/ }).getByRole("button", { name: "恢复…" }).click();
  dialog = page.getByRole("dialog", { name: /恢复操作 cancelOrder/ });
  await dialog.getByLabel(REASON).fill("b2");
  await dialog.getByRole("button", { name: "确认恢复" }).click();
  await expect(page.getByText("已恢复操作 cancelOrder")).toBeVisible();

  const sent = await posts(s);
  expect(sent.map((r) => [r.path, r.body])).toEqual([
    ["/v1/revocations", { pool: "wanbexpress", account_id: "acct-1", revoked: true, reason: "r1" }],
    ["/v1/revocations", { pool: "wanbexpress", account_id: "acct-wanb-0042-with-a-rather-long-identifier-0001", revoked: false, reason: "r2" }],
    ["/v1/operation-bans", { pool: "wanbexpress", operation_id: "cancelOrder", banned: true, reason: "b1" }],
    ["/v1/operation-bans", { pool: "wanbexpress", operation_id: "cancelOrder", banned: false, reason: "b2" }],
  ]);
  await expectClean(s);
});

// ---- 三种非常规的结局 ----

test("unusual outcome, in effect but not written to the file: said in words with what to do, the list is read again", async ({ page, context }) => {
  const s = await open(page, context, BLOCKS, "limits-blocks");
  const before = await gets(s, "/v1/blocks");
  await fillBlock(page, "np-caller", "not-persisted");
  await page.getByRole("button", { name: "封禁…" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "确认封禁" }).click();
  const alert = page.getByRole("alert").filter({ hasText: "已经生效，但没有写进文件" });
  await expect(alert).toContainText("限流服务");
  await expect(alert).toContainText("一重启，这次封禁就没了");
  await expect(alert).toContainText("先不要重启");
  await expect(alert).toContainText("下一次改动写成功时会把这一条一起写下去");
  await shotViewport(page, "limits-unusual-not-written", "light", 1440, "normal");
  await expect.poll(() => gets(s, "/v1/blocks")).toBeGreaterThan(before);
  expect(await posts(s)).toHaveLength(1);
  await expectClean(s, { networkNoise: true });
});

test("unusual outcome, in effect but not written, on the egress side: it is gateway-authz that says so", async ({ page, context }) => {
  const s = await open(page, context, EGRESS, "limits-egress");
  await page.getByRole("button", { name: "停用…" }).click();
  const dialog = page.getByRole("dialog");
  await dialog.getByRole("radio", { name: "操作" }).check();
  await dialog.getByLabel("操作 id").fill("createOrder");
  await dialog.getByLabel(REASON).fill("not-persisted");
  await dialog.getByRole("button", { name: "确认停用" }).click();
  const alert = page.getByRole("alert").filter({ hasText: "已经生效，但没有写进文件" });
  await expect(alert).toContainText("gateway-authz");
  await expect(alert).toContainText("一重启，这次停用就没了");
  expect(await posts(s)).toHaveLength(1);
});

test("unusual outcome, a restore that was not written: nothing changed, and it says so", async ({ page, context }) => {
  const s = await open(page, context, EGRESS, "limits-egress");
  await page.getByRole("button", { name: "恢复…" }).first().click();
  await page.getByRole("dialog").getByLabel(REASON).fill("not-persisted");
  await page.getByRole("dialog").getByRole("button", { name: "确认恢复" }).click();
  const alert = page.getByRole("alert").filter({ hasText: "没有改成" });
  await expect(alert).toContainText("恢复没有写下去，仍然是停用的");
  await expect(alert).toContainText("什么也没有改");
  expect(await posts(s)).toHaveLength(1);
});

test("unusual outcome, not known whether it took effect: says so, reads the list again, tells you to look before redoing", async ({ page, context }) => {
  const s = await open(page, context, BLOCKS, "limits-blocks");
  const before = await gets(s, "/v1/blocks");
  await fillBlock(page, "unknown-caller", "unknown-result");
  await page.getByRole("button", { name: "封禁…" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "确认封禁" }).click();
  const alert = page.getByRole("alert").filter({ hasText: "不知道有没有生效" });
  await expect(alert).toContainText("可能已经生效，也可能没有");
  await expect(alert).toContainText("先去列表里确认，再决定要不要重做");
  await shotViewport(page, "limits-unusual-unknown", "light", 1440, "normal");
  await expect.poll(() => gets(s, "/v1/blocks")).toBeGreaterThan(before);
  expect(await posts(s)).toHaveLength(1);
});

test("unusual outcome, not known, on the egress side and on the rules", async ({ page, context }) => {
  const s = await open(page, context, EGRESS, "limits-egress");
  const before = await gets(s, "/v1/revocations");
  await page.getByRole("button", { name: "停用…" }).click();
  const dialog = page.getByRole("dialog");
  await dialog.getByLabel("账户 id").fill("acct-x");
  await dialog.getByLabel(REASON).fill("unknown-result");
  await dialog.getByRole("button", { name: "确认停用" }).click();
  await expect(page.getByRole("alert").filter({ hasText: "不知道有没有生效" })).toContainText("先去列表里确认，再决定要不要重做");
  await expect.poll(() => gets(s, "/v1/revocations")).toBeGreaterThan(before);

  await visit(s, RULES);
  await waitContent(page, "limits-rules");
  await page.getByRole("button", { name: "删除…" }).first().click();
  await page.getByRole("dialog").getByLabel(REASON).fill("unknown-result");
  await page.getByRole("dialog").getByRole("button", { name: "确认删除" }).click();
  await expect(page.getByRole("alert").filter({ hasText: "不知道有没有生效" })).toBeVisible();
});

test("unusual outcome, the console's own record was not written: in effect, said in words", async ({ page, context }) => {
  const s = await open(page, context, BLOCKS, "limits-blocks");
  await fillBlock(page, "rec-caller", "record-missing");
  await page.getByRole("button", { name: "封禁…" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "确认封禁" }).click();
  await expect(page.getByRole("alert").filter({ hasText: "控制台的记录没有写成" })).toContainText("已经生效");
  expect(await posts(s)).toHaveLength(1);
});
