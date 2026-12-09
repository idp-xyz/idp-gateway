// 只用键盘：能走到并触发每一页上的主要操作；焦点看得见；有「跳到正文」。
import { expect, test } from "@playwright/test";
import { focusIsVisible, log, posts, start, tabTo, visit, waitContent } from "./helpers";

test("skip link is the first stop and moves focus to the main region without touching the address", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/overview");
  await waitContent(page, "overview");
  await page.keyboard.press("Tab");
  await expect(page.getByRole("link", { name: "跳到正文" })).toBeFocused();
  expect(await focusIsVisible(page)).toBe(true);
  await page.keyboard.press("Enter");
  expect(await page.evaluate(() => document.activeElement?.id)).toBe("main");
  expect(new URL(page.url()).hash).toBe("#/overview");
});

test("the navigation, the user and the sign-out link are all reachable by keyboard", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/overview");
  await waitContent(page, "overview");
  await tabTo(page, page.getByRole("link", { name: "出站", exact: true }));
  expect(await focusIsVisible(page)).toBe(true);
  await tabTo(page, page.getByRole("link", { name: "退出登录" }));
  expect(await focusIsVisible(page)).toBe(true);
});

test("overview: refresh and auto-refresh by keyboard", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/overview");
  await waitContent(page, "overview");
  const before = (await log(s)).filter((r) => r.path === "/v1/overview").length;
  await tabTo(page, page.getByRole("button", { name: "立即刷新" }));
  expect(await focusIsVisible(page)).toBe(true);
  await page.keyboard.press("Enter");
  await expect.poll(async () => (await log(s)).filter((r) => r.path === "/v1/overview").length).toBeGreaterThan(before);
  await tabTo(page, page.getByRole("checkbox", { name: /自动刷新/ }));
  await page.keyboard.press("Space");
  await expect(page.getByRole("checkbox", { name: /自动刷新/ })).not.toBeChecked();
});

test("requests: segmented control by arrow keys, search by Enter", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/requests");
  await waitContent(page, "requests");
  await tabTo(page, page.getByRole("radio", { name: "1 小时" }));
  expect(await focusIsVisible(page)).toBe(true);
  await page.keyboard.press("ArrowRight");
  await expect(page.getByRole("radio", { name: "24 小时" })).toBeChecked();
  await tabTo(page, page.getByRole("button", { name: "查询", exact: true }));
  expect(await focusIsVisible(page)).toBe(true);
  await page.keyboard.press("Enter");
  await expect(page.locator("table.requests")).toBeVisible();
  const reqs = (await log(s)).filter((r) => r.path === "/v1/requests");
  expect(reqs.length).toBeGreaterThan(0);
  // 表里的复制按钮和「详情」都是键盘能到的
  await tabTo(page, page.getByRole("button", { name: /^复制路径/ }).first());
  await tabTo(page, page.getByRole("button", { name: "详情" }).first());
  await page.keyboard.press("Enter");
  await expect(page.locator(".detail-row pre")).toBeVisible();
});

test("blocks: add a block with the keyboard only, nothing is sent before the confirmation", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/blocks");
  await waitContent(page, "blocks");
  await tabTo(page, page.getByLabel("对象的值"));
  await page.keyboard.type("kbd-caller");
  await tabTo(page, page.getByLabel("理由（必填）"));
  await page.keyboard.type("keyboard test");
  await page.keyboard.press("Enter"); // 在输入框里按 Enter 提交表单：只到确认，不发
  await expect(page.getByRole("alertdialog")).toBeVisible();
  expect(await posts(s)).toHaveLength(0);
  await tabTo(page, page.getByRole("button", { name: "确认封禁" }));
  expect(await focusIsVisible(page)).toBe(true);
  await page.keyboard.press("Enter");
  await expect(page.getByText("已封禁 调用方 kbd-caller")).toBeVisible();
  const sent = await posts(s);
  expect(sent).toHaveLength(1);
  expect(sent[0].path).toBe("/v1/blocks");
  expect(sent[0].body).toMatchObject({ pool: "ingress", kind: "subject", value: "kbd-caller", reason: "keyboard test" });
});

test("blocks: lift a block with the keyboard only", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/blocks");
  await waitContent(page, "blocks");
  await tabTo(page, page.getByRole("button", { name: "解封…" }).first());
  await page.keyboard.press("Enter");
  await tabTo(page, page.getByRole("form", { name: "解封" }).getByLabel("理由（必填）"));
  await page.keyboard.type("keyboard lift");
  await page.keyboard.press("Enter");
  expect(await posts(s)).toHaveLength(0);
  await tabTo(page, page.getByRole("button", { name: "确认解封" }));
  await page.keyboard.press("Enter");
  await expect.poll(async () => (await posts(s)).length).toBe(1);
  expect((await posts(s))[0].path).toBe("/v1/blocks/remove");
});

test("limits: open the add-rule form and save a rule with the keyboard only", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/limits");
  await waitContent(page, "limits");
  await tabTo(page, page.getByRole("button", { name: "添加规则…" }));
  await page.keyboard.press("Enter");
  await expect(page.getByRole("form", { name: "添加规则" })).toBeVisible();
  await tabTo(page, page.getByRole("textbox", { name: "规则 id", exact: true }));
  await page.keyboard.type("kbd-rule");
  await tabTo(page, page.getByRole("checkbox", { name: /调用方 subject/ }));
  await page.keyboard.press("Space");
  await tabTo(page, page.getByLabel("max_requests"));
  await page.keyboard.type("50");
  await tabTo(page, page.getByLabel("window_seconds"));
  await page.keyboard.type("60");
  await tabTo(page, page.getByRole("form", { name: "添加规则" }).getByLabel("理由（必填）"));
  await page.keyboard.type("keyboard rule");
  await page.keyboard.press("Enter");
  await expect(page.getByRole("alertdialog")).toBeVisible();
  expect(await posts(s)).toHaveLength(0);
  await tabTo(page, page.getByRole("button", { name: "确认修改" }));
  await page.keyboard.press("Enter");
  await expect.poll(async () => (await posts(s)).length).toBe(1);
  expect((await posts(s))[0].body).toMatchObject({ pool: "ingress", rule: { id: "kbd-rule", key_dimensions: ["subject"], max_requests: 50, window_seconds: 60 } });
});

test("changes: search by keyboard", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/changes");
  await waitContent(page, "changes");
  const before = (await log(s)).filter((r) => r.path === "/v1/changes").length;
  await tabTo(page, page.getByRole("button", { name: "查询", exact: true }));
  await page.keyboard.press("Enter");
  await expect.poll(async () => (await log(s)).filter((r) => r.path === "/v1/changes").length).toBeGreaterThan(before);
});

test("egress: audit search, revoke and ban by keyboard", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/egress");
  await waitContent(page, "egress");
  const before = (await log(s)).filter((r) => r.path === "/v1/audit").length;
  await tabTo(page, page.getByRole("form", { name: "审计筛选" }).getByRole("button", { name: "查询" }));
  await page.keyboard.press("Enter");
  await expect.poll(async () => (await log(s)).filter((r) => r.path === "/v1/audit").length).toBeGreaterThan(before);

  const revoke = page.getByRole("form", { name: "撤销或恢复账户" });
  await tabTo(page, revoke.getByLabel("账户"));
  await page.keyboard.type("acct-kbd");
  await tabTo(page, revoke.getByLabel("理由（必填）"));
  await page.keyboard.type("keyboard revoke");
  await tabTo(page, revoke.getByRole("button", { name: "撤销…" }));
  await page.keyboard.press("Enter");
  expect(await posts(s)).toHaveLength(0);
  await tabTo(page, page.getByRole("button", { name: "确认撤销" }));
  await page.keyboard.press("Enter");
  await expect.poll(async () => (await posts(s)).length).toBe(1);

  const ban = page.getByRole("form", { name: "封禁或解封操作" });
  await tabTo(page, ban.getByLabel("操作 id"));
  await page.keyboard.type("cancelOrder");
  await tabTo(page, ban.getByLabel("理由（必填）"));
  await page.keyboard.type("keyboard ban");
  await tabTo(page, ban.getByRole("button", { name: "封禁…" }));
  await page.keyboard.press("Enter");
  await tabTo(page, page.getByRole("button", { name: "确认封禁" }));
  await page.keyboard.press("Enter");
  await expect.poll(async () => (await posts(s)).length).toBe(2);
});
