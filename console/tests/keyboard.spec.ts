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
  await tabTo(page, page.locator(".side-more summary"));
  expect(await focusIsVisible(page)).toBe(true);
  await page.keyboard.press("Enter");
  await tabTo(page, page.getByRole("link", { name: "修改记录", exact: true }));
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

test("requests: segmented control by arrow keys, search by Enter, the chips by keyboard", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/requests?pool=ingress");
  await waitContent(page, "requests");
  const count = async () => (await log(s)).filter((r) => r.path === "/v1/requests").length;
  const before = await count();
  await tabTo(page, page.getByRole("radio", { name: "1 小时" }));
  expect(await focusIsVisible(page)).toBe(true);
  await page.keyboard.press("ArrowRight");
  await expect(page.getByRole("radio", { name: "24 小时" })).toBeChecked();
  await expect.poll(count).toBeGreaterThan(before); // 范围一换就重新查，不用再点什么
  // 搜索框里打字、回车
  await tabTo(page, page.getByLabel("搜索", { exact: true }));
  expect(await focusIsVisible(page)).toBe(true);
  await page.keyboard.type("load-test");
  await page.keyboard.press("Enter");
  await expect(page.getByText("已显示 1 条")).toBeVisible();
  await expect(page).toHaveURL(/q=load-test/);
  // 类别的选项是按钮，空格或回车选中
  await tabTo(page, page.getByRole("button", { name: "后端出错", exact: true }));
  expect(await focusIsVisible(page)).toBe(true);
  await page.keyboard.press("Enter");
  await expect(page.getByRole("button", { name: "后端出错", exact: true })).toHaveAttribute("aria-pressed", "true");
  await expect(page).toHaveURL(/class=upstream_error/);
});

test("requests: Tab into the list, Enter selects a row, the actions in the detail are reachable", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/requests?pool=ingress");
  await waitContent(page, "requests");
  const rowButton = page.getByRole("row", { name: /压测脚本/ }).locator(".req-pick");
  await tabTo(page, rowButton);
  expect(await focusIsVisible(page)).toBe(true);
  await expect(rowButton).toHaveAttribute("aria-pressed", "false");
  await page.keyboard.press("Enter");
  await expect(rowButton).toHaveAttribute("aria-pressed", "true");
  const detail = page.getByRole("complementary", { name: "请求详情" });
  await expect(detail).toContainText("被封禁");
  // 路径的复制按钮、详情里的操作都够得到
  await tabTo(page, page.getByRole("button", { name: /^复制路径/ }).first());
  await tabTo(page, detail.getByRole("button", { name: "只看这个调用方" }));
  expect(await focusIsVisible(page)).toBe(true);
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL(/q=load-test-client/);
  await expect(page.getByText("已显示 1 条")).toBeVisible();
});

const REASON = "理由（必填，会记进修改记录）";

test("blocks: add a block with the keyboard only (an expiry preset by arrow keys), nothing is sent before the confirmation", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/limits?pool=ingress&tab=blocks");
  await waitContent(page, "limits-blocks");
  await tabTo(page, page.getByLabel("哪个调用方"));
  await page.keyboard.type("kbd-caller");
  // 到期预设：走到「不自动解封」这一组，方向键换成 7 天
  await tabTo(page, page.getByRole("radio", { name: "不自动解封" }));
  expect(await focusIsVisible(page)).toBe(true);
  await page.keyboard.press("ArrowLeft");
  await expect(page.getByRole("group", { name: "多久之后自动解封" }).getByRole("radio", { name: "7 天" })).toBeChecked();
  await tabTo(page, page.getByLabel(REASON));
  await page.keyboard.type("keyboard test");
  await page.keyboard.press("Enter"); // 在输入框里按 Enter 提交表单：只到确认，不发
  await expect(page.getByRole("dialog")).toBeVisible();
  expect(await posts(s)).toHaveLength(0);
  // 确认框里焦点在「取消」，确认在它后面
  await expect(page.getByRole("dialog").getByRole("button", { name: "取消" })).toBeFocused();
  await tabTo(page, page.getByRole("button", { name: "确认封禁" }));
  expect(await focusIsVisible(page)).toBe(true);
  await page.keyboard.press("Enter");
  await expect(page.getByText("已封禁调用方 kbd-caller")).toBeVisible();
  const sent = await posts(s);
  expect(sent).toHaveLength(1);
  expect(sent[0].path).toBe("/v1/blocks");
  expect(sent[0].body).toMatchObject({ pool: "ingress", kind: "subject", value: "kbd-caller", reason: "keyboard test" });
  const exp = new Date((sent[0].body as { expires_at: string }).expires_at).getTime();
  expect(Math.abs(exp - (Date.now() + 7 * 86400_000))).toBeLessThan(120_000);
});

test("dialogs: Esc closes them and focus goes back to the button that opened them", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/limits?pool=ingress&tab=blocks");
  await waitContent(page, "limits-blocks");
  // 解封的确认框
  const unblock = page.getByRole("button", { name: "解封…" }).first();
  await tabTo(page, unblock);
  await page.keyboard.press("Enter");
  await expect(page.getByRole("dialog")).toBeVisible();
  await expect(page.getByRole("dialog").getByLabel(REASON)).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(page.getByRole("dialog")).toBeHidden();
  await expect(unblock).toBeFocused();
  // 新增封禁的确认框
  await page.getByLabel("哪个调用方").fill("esc-caller");
  await page.getByLabel(REASON).fill("esc");
  const add = page.getByRole("button", { name: "封禁…" });
  await add.focus();
  await page.keyboard.press("Enter");
  await expect(page.getByRole("dialog")).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(page.getByRole("dialog")).toBeHidden();
  await expect(add).toBeFocused();
  // 背景不可点：框开着，点背景上的按钮没有反应，框仍然开着
  await add.focus();
  await page.keyboard.press("Enter");
  await expect(page.getByRole("dialog")).toBeVisible();
  await page.mouse.click(5, 5);
  await expect(page.getByRole("dialog")).toBeVisible();
  expect(await posts(s)).toHaveLength(0);
});

test("blocks: lift a block with the keyboard only (reason in the dialog)", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/limits?pool=ingress&tab=blocks");
  await waitContent(page, "limits-blocks");
  await tabTo(page, page.getByRole("button", { name: "解封…" }).first());
  await page.keyboard.press("Enter");
  await page.keyboard.type("keyboard lift"); // 焦点已经在框里的理由输入上
  await page.keyboard.press("Tab");
  expect(await posts(s)).toHaveLength(0);
  await tabTo(page, page.getByRole("button", { name: "确认解封" }));
  await page.keyboard.press("Enter");
  await expect.poll(async () => (await posts(s)).length).toBe(1);
  expect((await posts(s))[0].path).toBe("/v1/blocks/remove");
  expect((await posts(s))[0].body).toMatchObject({ reason: "keyboard lift" });
});

test("rules: add a rule with the keyboard only", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/limits?pool=ingress&tab=rules");
  await waitContent(page, "limits-rules");
  await tabTo(page, page.getByRole("link", { name: "添加规则" }));
  await page.keyboard.press("Enter");
  const form = page.getByRole("form", { name: "添加规则" });
  await expect(form).toBeVisible();
  // 缺省就是「每分钟」；方向键换单位，换过去再换回来
  await tabTo(page, form.getByRole("radio", { name: "每分钟" }));
  await page.keyboard.press("ArrowRight");
  await expect(form.getByRole("radio", { name: "每小时" })).toBeChecked();
  await page.keyboard.press("ArrowLeft");
  await tabTo(page, form.getByLabel("最多几次"));
  await page.keyboard.type("50");
  await tabTo(page, form.getByRole("checkbox", { name: /每个调用方/ }));
  await page.keyboard.press("Space");
  await tabTo(page, form.getByLabel("规则的名字"));
  await page.keyboard.type("kbd-rule");
  await tabTo(page, form.getByLabel(REASON));
  await page.keyboard.type("keyboard rule");
  await page.keyboard.press("Enter");
  await expect(page.getByRole("dialog")).toBeVisible();
  expect(await posts(s)).toHaveLength(0);
  await tabTo(page, page.getByRole("button", { name: "确认保存" }));
  await page.keyboard.press("Enter");
  await expect.poll(async () => (await posts(s)).length).toBe(1);
  expect((await posts(s))[0].body).toMatchObject({ pool: "ingress", rule: { id: "kbd-rule", key_dimensions: ["subject"], max_requests: 50, window_seconds: 60 } });
});

test("rules: edit a rule with the keyboard only", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/limits?pool=ingress&tab=rules");
  await waitContent(page, "limits-rules");
  await tabTo(page, page.getByRole("link", { name: "修改…" }).first());
  await page.keyboard.press("Enter");
  const form = page.getByRole("form", { name: /修改规则/ });
  await expect(form).toBeVisible();
  await expect(form.getByLabel("规则的名字")).toHaveValue("default-per-subject");
  await tabTo(page, form.getByLabel("最多几次"));
  await page.keyboard.press("Control+a");
  await page.keyboard.type("700");
  await tabTo(page, form.getByLabel(REASON));
  await page.keyboard.type("raise");
  await page.keyboard.press("Enter");
  await tabTo(page, page.getByRole("button", { name: "确认保存" }));
  await page.keyboard.press("Enter");
  await expect.poll(async () => (await posts(s)).length).toBe(1);
  expect((await posts(s))[0].body).toMatchObject({ rule: { id: "default-per-subject", max_requests: 700, window_seconds: 60, burst: 100 }, reason: "raise" });
});

test("rules: delete a rule with the keyboard only", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/limits?pool=ingress&tab=rules");
  await waitContent(page, "limits-rules");
  await tabTo(page, page.getByRole("button", { name: "删除…" }).first());
  await page.keyboard.press("Enter");
  await page.keyboard.type("obsolete");
  await page.keyboard.press("Enter"); // 在理由里按 Enter 提交框里的表单（就是确认）
  await expect.poll(async () => (await posts(s)).length).toBe(1);
  expect((await posts(s))[0].path).toBe("/v1/limits/remove_rule");
});

test("egress: stop and restore with the keyboard only", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/limits?pool=wanbexpress&tab=egress");
  await waitContent(page, "limits-egress");
  const stop = page.getByRole("button", { name: "停用…" });
  await tabTo(page, stop);
  await page.keyboard.press("Enter");
  const dialog = page.getByRole("dialog");
  await expect(dialog.getByLabel("账户 id")).toBeFocused();
  await page.keyboard.type("acct-kbd");
  await tabTo(page, dialog.getByLabel(REASON));
  await page.keyboard.type("keyboard stop");
  expect(await posts(s)).toHaveLength(0);
  await tabTo(page, dialog.getByRole("button", { name: "确认停用" }));
  await page.keyboard.press("Enter");
  await expect.poll(async () => (await posts(s)).length).toBe(1);
  await expect(dialog).toBeHidden();

  const restore = page.getByRole("row", { name: /账户/ }).getByRole("button", { name: "恢复…" }).first();
  await tabTo(page, restore);
  await page.keyboard.press("Enter");
  await page.keyboard.type("keyboard restore");
  await page.keyboard.press("Enter");
  await expect.poll(async () => (await posts(s)).length).toBe(2);
  expect((await posts(s))[1].body).toMatchObject({ revoked: false, reason: "keyboard restore" });
});

test("tabs on the limits page: arrow keys change the tab", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/limits?pool=ingress&tab=blocks");
  await waitContent(page, "limits-blocks");
  await page.getByRole("tab", { name: "封禁" }).focus();
  await page.keyboard.press("ArrowRight");
  await expect(page.getByRole("tab", { name: "额度规则" })).toHaveAttribute("aria-selected", "true");
  await expect(page.getByRole("tabpanel")).toBeVisible();
});

test("changes: the filters work by keyboard", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/changes");
  await waitContent(page, "changes");
  // 时间范围是一组单选：方向键换，换了就重读
  await tabTo(page, page.getByRole("radio", { name: "不限" }));
  const before = (await log(s)).filter((r) => r.path === "/v1/changes").length;
  await page.keyboard.press("ArrowRight");
  await expect(page.getByRole("radio", { name: "24 小时" })).toBeChecked();
  await expect(page).toHaveURL(/range=24h/);
  // 种类是按钮
  const kind = page.getByRole("button", { name: "封禁", exact: true });
  await tabTo(page, kind);
  expect(await focusIsVisible(page)).toBe(true);
  await page.keyboard.press("Enter");
  await expect(kind).toHaveAttribute("aria-pressed", "true");
  await expect(kind).toBeFocused();
  await expect(page).toHaveURL(/kind=block/);
  await expect.poll(async () => (await log(s)).filter((r) => r.path === "/v1/changes").length).toBeGreaterThan(before);
});

test("the other dialogs close with Esc too, and focus goes back to the opener", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  const openAndEsc = async (opener: import("@playwright/test").Locator) => {
    await opener.focus();
    await page.keyboard.press("Enter");
    await expect(page.getByRole("dialog")).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(page.getByRole("dialog")).toBeHidden();
    await expect(opener).toBeFocused();
  };
  await visit(s, "/limits?pool=ingress&tab=rules");
  await waitContent(page, "limits-rules");
  await openAndEsc(page.getByRole("button", { name: "删除…" }).first());
  await visit(s, "/limits?pool=wanbexpress&tab=egress");
  await waitContent(page, "limits-egress");
  await openAndEsc(page.getByRole("button", { name: "停用…" }));
  await openAndEsc(page.getByRole("button", { name: "恢复…" }).first());
  await visit(s, "/limits/rule?pool=ingress&id=default-per-subject");
  await waitContent(page, "rule-edit");
  await page.getByLabel(REASON).fill("esc");
  await openAndEsc(page.getByRole("button", { name: "保存规则…" }));
  expect(await posts(s)).toHaveLength(0);
});
