// 写操作：确认之前没有发出任何 POST（在替身后端里记请求）；取消之后仍然没有；确认之后恰好一个，正文是对的。
import { expect, test, type Page } from "@playwright/test";
import { expectClean, posts, shot, start, visit, waitContent, type Session } from "./helpers";

async function open(page: Page, context: Parameters<typeof start>[1], hash: string, id: Parameters<typeof waitContent>[1]) {
  const s = await start(page, context, "normal");
  await visit(s, hash);
  await waitContent(page, id);
  return s;
}
const noPosts = async (s: Session) => expect(await posts(s)).toHaveLength(0);

test("add a block: no POST before confirming, none after cancelling, one after confirming", async ({ page, context }) => {
  const s = await open(page, context, "/blocks", "blocks");
  await page.getByLabel("对象的值").fill("new-caller");
  await page.getByLabel("只封这个后端").fill("inventory");
  await page.getByLabel("理由（必填）").fill("test block");
  await page.getByRole("button", { name: "封禁…" }).click();
  await expect(page.getByRole("alertdialog")).toContainText("立即拦截");
  await shot(page, "blocks-confirm", "light", 1280, "normal");
  await noPosts(s);
  await page.getByRole("button", { name: "取消" }).click();
  await noPosts(s);
  await page.getByRole("button", { name: "封禁…" }).click();
  await page.getByRole("button", { name: "确认封禁" }).click();
  await expect(page.getByText("已封禁 调用方 new-caller")).toBeVisible();
  const sent = await posts(s);
  expect(sent).toHaveLength(1);
  expect(sent[0].path).toBe("/v1/blocks");
  expect(sent[0].body).toEqual({ pool: "ingress", kind: "subject", value: "new-caller", backend: "inventory", reason: "test block" });
  await expectClean(s);
});

test("add a block that already exists: the 409 is explained next to the form", async ({ page, context }) => {
  const s = await open(page, context, "/blocks", "blocks");
  await page.getByLabel("对象的值").fill("dup");
  await page.getByLabel("理由（必填）").fill("again");
  await page.getByRole("button", { name: "封禁…" }).click();
  await page.getByRole("button", { name: "确认封禁" }).click();
  await expect(page.getByText("这个对象已经被封了")).toBeVisible();
  expect(await posts(s)).toHaveLength(1);
});

test("the old link from the requests page pre-fills the block form", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/blocks?pool=ingress&kind=tenant&value=acme&backend=inventory");
  await waitContent(page, "blocks");
  await expect(page.getByLabel("对象种类")).toHaveValue("tenant");
  await expect(page.getByLabel("对象的值")).toHaveValue("acme");
  await expect(page.getByLabel("只封这个后端")).toHaveValue("inventory");
});

test("lift a block: nothing sent before the confirmation", async ({ page, context }) => {
  const s = await open(page, context, "/blocks", "blocks");
  await page.getByRole("button", { name: "解封…" }).first().click();
  const form = page.getByRole("form", { name: "解封" });
  await form.getByLabel("理由（必填）").fill("done");
  await form.getByRole("button", { name: "解封…" }).click();
  await expect(page.getByRole("alertdialog")).toContainText("不再被拦截");
  await noPosts(s);
  await page.getByRole("button", { name: "确认解封" }).click();
  await expect(page.getByText(/已解封 调用方 load-test-client/)).toBeVisible();
  const sent = await posts(s);
  expect(sent).toHaveLength(1);
  expect(sent[0].body).toEqual({ pool: "ingress", id: "blk_01HZX3Q8M2", reason: "done" });
});

test("limits: add a rule (confirm gate, body), a 422 stays on the form, a 409 closes it and re-reads", async ({ page, context }) => {
  const s = await open(page, context, "/limits", "limits");
  await page.getByRole("button", { name: "添加规则…" }).click();
  const form = page.getByRole("form", { name: "添加规则" });
  await form.getByRole("textbox", { name: "规则 id", exact: true }).fill("t-rule");
  await form.getByRole("checkbox", { name: /调用方 subject/ }).check();
  await form.getByLabel("max_requests").fill("1");
  await form.getByLabel("window_seconds").fill("60");
  await form.getByLabel("match 调用方").fill("someone");
  await form.getByLabel("理由（必填）").fill("t");
  await shot(page, "limits-form", "light", 1280, "normal");
  await form.getByRole("button", { name: "保存…" }).click();
  await noPosts(s);
  await page.getByRole("button", { name: "确认修改" }).click();
  // 替身对 max_requests 为 1 的规则答 422：校验信息写在表单旁边，表单留着
  await expect(page.getByText(/invalid_rules|rule rejected by the stub/)).toBeVisible();
  await expect(form).toBeVisible();
  expect(await posts(s)).toHaveLength(1);

  await form.getByLabel("max_requests").fill("50");
  await form.getByLabel("理由（必填）").fill("stale-test");
  await form.getByRole("button", { name: "保存…" }).click();
  await page.getByRole("button", { name: "确认修改" }).click();
  await expect(page.getByText(/别人刚改过这份额度/)).toBeVisible();
  await expect(form).toHaveCount(0);
  expect(await posts(s)).toHaveLength(2);
});

test("limits: edit and delete a rule", async ({ page, context }) => {
  const s = await open(page, context, "/limits", "limits");
  await page.getByRole("button", { name: "修改…" }).first().click();
  const edit = page.getByRole("form", { name: /修改规则/ });
  await expect(edit.getByRole("textbox", { name: "规则 id", exact: true })).toHaveAttribute("readonly", "");
  await edit.getByLabel("理由（必填）").fill("tune");
  await edit.getByRole("button", { name: "保存…" }).click();
  await noPosts(s);
  await page.getByRole("button", { name: "确认修改" }).click();
  await expect(page.getByText(/已修改/)).toBeVisible();
  expect(await posts(s)).toHaveLength(1);

  await page.getByRole("button", { name: "删除…" }).first().click();
  const del = page.getByRole("form", { name: /删除规则/ });
  await del.getByLabel("理由（必填）").fill("obsolete");
  await del.getByRole("button", { name: "删除…" }).click();
  expect(await posts(s)).toHaveLength(1);
  await page.getByRole("button", { name: "确认删除" }).click();
  await expect(page.getByText(/已删除/)).toBeVisible();
  const sent = await posts(s);
  expect(sent).toHaveLength(2);
  expect(sent[1].path).toBe("/v1/limits/remove_rule");
  expect(sent[1].body).toMatchObject({ pool: "ingress", id: "default-per-subject", reason: "obsolete", expected_version: "9f2c4e7a1b63" });
});

test("egress: revoke, restore, ban, unban each wait for the confirmation", async ({ page, context }) => {
  const s = await open(page, context, "/egress", "egress");
  const revoke = page.getByRole("form", { name: "撤销或恢复账户" });
  const ban = page.getByRole("form", { name: "封禁或解封操作" });

  // 缺理由：不进确认，也不发
  await revoke.getByLabel("账户").fill("acct-1");
  await revoke.getByRole("button", { name: "撤销…" }).click();
  await expect(page.getByText("账户和理由都要填")).toBeVisible();
  await noPosts(s);

  await revoke.getByLabel("理由（必填）").fill("r1");
  await revoke.getByRole("button", { name: "撤销…" }).click();
  await expect(page.getByRole("alertdialog")).toContainText("立即撤销账户");
  await noPosts(s);
  await page.getByRole("button", { name: "确认撤销" }).click();
  await expect(page.getByText("REVOKED，已改变")).toBeVisible();
  expect(await posts(s)).toHaveLength(1);

  // 撤销成功之后页面把理由清空了（原来就是这样）：恢复要再写一个理由
  await revoke.getByLabel("理由（必填）").fill("r2");
  await revoke.getByRole("button", { name: "恢复…" }).click();
  await expect(page.getByRole("alertdialog")).toContainText("恢复账户");
  expect(await posts(s)).toHaveLength(1);
  await page.getByRole("button", { name: "确认恢复" }).click();
  await expect(page.getByText("LIFTED，已改变")).toBeVisible();
  expect(await posts(s)).toHaveLength(2);

  await ban.getByLabel("操作 id").fill("cancelOrder");
  await ban.getByLabel("理由（必填）").fill("b1");
  await ban.getByRole("button", { name: "封禁…" }).click();
  expect(await posts(s)).toHaveLength(2);
  await page.getByRole("button", { name: "确认封禁" }).click();
  await expect(page.getByText("cancelOrder：BANNED，已改变")).toBeVisible();
  expect(await posts(s)).toHaveLength(3);
  await ban.getByLabel("理由（必填）").fill("b2");
  await ban.getByRole("button", { name: "解封…" }).click();
  expect(await posts(s)).toHaveLength(3);
  await page.getByRole("button", { name: "确认解封" }).click();
  await expect(page.getByText("cancelOrder：LIFTED，已改变")).toBeVisible();
  expect(await posts(s)).toHaveLength(4);

  const sent = await posts(s);
  expect(sent.map((r) => [r.path, r.body])).toEqual([
    ["/v1/revocations", { pool: "wanbexpress", account_id: "acct-1", revoked: true, reason: "r1" }],
    ["/v1/revocations", { pool: "wanbexpress", account_id: "acct-1", revoked: false, reason: "r2" }],
    ["/v1/operation-bans", { pool: "wanbexpress", operation_id: "cancelOrder", banned: true, reason: "b1" }],
    ["/v1/operation-bans", { pool: "wanbexpress", operation_id: "cancelOrder", banned: false, reason: "b2" }],
  ]);
  await expectClean(s);
});

test("egress: 'fill into the form' from a table row", async ({ page, context }) => {
  const s = await open(page, context, "/egress", "egress");
  await page.getByRole("button", { name: "填入下面的表单" }).first().click();
  await expect(page.getByRole("form", { name: "撤销或恢复账户" }).getByLabel("账户")).toHaveValue(/acct-wanb-0042/);
  await noPosts(s);
});
