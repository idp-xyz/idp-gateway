// 地址：旧书签、池的选择、筛选条件都在地址里。
import { expect, test, type Page } from "@playwright/test";
import { PAGES, expectClean, log, start, visit, waitContent } from "./helpers";

async function settledHeading(page: Page, title: string) {
  await expect(page.getByRole("heading", { level: 1, name: title })).toBeVisible();
  await expect(page.locator("[aria-busy=true]")).toHaveCount(0);
}

// 导航的样子：次序固定，用户那一块里有「谁能用控制台」，没有「调用方」。
test("the navigation has the final order and the roles link sits with the user", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/overview");
  await waitContent(page, "overview");
  const nav = page.locator('nav[aria-label="页面"] a');
  await expect(nav).toHaveText(["总览", "请求", "限流与封禁", "池", "修改记录", "出站审计"]);
  await expect(page.getByRole("link", { name: "调用方", exact: true })).toHaveCount(0);
  await expect(page.locator(".side-user").getByRole("link", { name: "谁能用控制台" })).toHaveAttribute("href", "#/roles");
});

// 每个视图（页、标签、规则表单页）的地址都到得了它的内容。
for (const p of PAGES) {
  test(`#${p.hash} reaches ${p.id}`, async ({ page, context }) => {
    const s = await start(page, context, "normal");
    await visit(s, `#${p.hash}`);
    await settledHeading(page, p.title);
    await waitContent(page, p.id);
    await expect(page).toHaveTitle(new RegExp(`^${p.title} · `));
    await expectClean(s);
  });
}

// 旧书签：原样有效，落到新页对的位置，地址栏换成新的写法。
test("old bookmarks land on the right page and tab, and the address is rewritten", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  // #/blocks → 限流与封禁的封禁标签
  await visit(s, "#/blocks");
  await settledHeading(page, "限流与封禁");
  await expect(page.getByRole("tab", { name: "封禁" })).toHaveAttribute("aria-selected", "true");
  await expect(page.getByRole("heading", { name: "正在拦截的" })).toBeVisible();
  await expect(page).toHaveURL(/#\/limits\?.*tab=blocks/);
  // 带着预填的参数也一样
  await visit(s, "#/blocks?pool=ingress&kind=tenant&value=acme&backend=inventory");
  await settledHeading(page, "限流与封禁");
  await expect(page.getByRole("radio", { name: "租户" })).toBeChecked();
  await expect(page.getByLabel("租户的 id")).toHaveValue("acme");
  await expect(page.getByLabel("后端的名字")).toHaveValue("inventory");
  // #/limits → 额度规则标签（入口池）
  await visit(s, "#/limits");
  await settledHeading(page, "限流与封禁");
  await expect(page.getByRole("tab", { name: "额度规则" })).toHaveAttribute("aria-selected", "true");
  await expect(page.getByText(/现在生效的是版本/)).toBeVisible();
  await expect(page.getByLabel("池", { exact: true })).toHaveValue("ingress");
  // #/egress → 出站审计，页上有指到出站停用的链接
  await visit(s, "#/egress");
  await settledHeading(page, "出站审计");
  await expect(page).toHaveURL(/#\/audit/);
  await expect(page.getByRole("link", { name: "去出站停用" })).toHaveAttribute("href", "#/limits?tab=egress");
  // #/overview、#/requests、#/changes 照旧
  for (const [hash, title] of [["#/overview", "总览"], ["#/requests", "请求"], ["#/changes", "修改记录"]] as const) {
    await visit(s, hash);
    await settledHeading(page, title);
  }
});

test("an unknown or empty hash lands on the overview, not on a 404", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  for (const hash of ["#/nope", "#/", "#"]) {
    await visit(s, hash);
    await settledHeading(page, "总览");
  }
  await page.goto("/ops/");
  await settledHeading(page, "总览");
});

test("the pool choice follows you from page to page and is in the address", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/requests");
  await waitContent(page, "requests");
  await expect(page).toHaveURL(/#\/requests\?pool=wanbexpress/);
  await page.getByLabel("池", { exact: true }).selectOption("sfintl");
  const nav = page.locator('nav[aria-label="页面"]');
  // 选了之后，导航链接带着它
  await expect(nav.getByRole("link", { name: "池", exact: true })).toHaveAttribute("href", "#/pool?pool=sfintl");
  await expect(nav.getByRole("link", { name: "限流与封禁" })).toHaveAttribute("href", "#/limits?pool=sfintl&tab=blocks");
  await nav.getByRole("link", { name: "池", exact: true }).click();
  await settledHeading(page, "池");
  await expect(page.getByLabel("池", { exact: true })).toHaveValue("sfintl");
  await expect(page).toHaveURL(/#\/pool\?pool=sfintl/);
  // 限流与封禁：出站池只有「出站停用」一个标签
  await nav.getByRole("link", { name: "限流与封禁" }).click();
  await settledHeading(page, "限流与封禁");
  await expect(page.getByLabel("池", { exact: true })).toHaveValue("sfintl");
  await expect(page.getByRole("tab")).toHaveText(["出站停用"]);
  await expect(page).toHaveURL(/#\/limits\?.*pool=sfintl/);
  await expect(page).toHaveURL(/tab=egress/);
  // 换成入口池：两个标签，地址跟着改
  await page.getByLabel("池", { exact: true }).selectOption("ingress");
  await expect(page.getByRole("tab")).toHaveText(["封禁", "额度规则"]);
  await expect(page).toHaveURL(/pool=ingress/);
  // 总览与出站审计的导航链接不带池
  await expect(nav.getByRole("link", { name: "总览" })).toHaveAttribute("href", "#/overview");
  await expect(nav.getByRole("link", { name: "出站审计" })).toHaveAttribute("href", "#/audit");
});

test("the tab of the limits page is in the address", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/limits?pool=ingress&tab=blocks");
  await waitContent(page, "limits-blocks");
  await page.getByRole("tab", { name: "额度规则" }).click();
  await expect(page).toHaveURL(/tab=rules/);
  await page.reload();
  await expect(page.getByRole("tab", { name: "额度规则" })).toHaveAttribute("aria-selected", "true");
});

test("the requests filters are in the address: a search writes them, a reload restores them and searches again", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/requests?pool=ingress"); // 出站池给出站的行（tests/real 查出替身原来对每个池都给入口的行），这条要入口池的
  await waitContent(page, "requests");
  // 导航带来的 pool 不会自己去查（和以前一样：打开是空的，等人点「查询」）
  expect((await log(s)).filter((r) => r.path === "/v1/requests")).toHaveLength(1); // 只有 waitContent 里点的那一次
  await page.getByRole("radio", { name: "24 小时" }).check();
  await page.getByLabel("调用方（subject）").fill("load-test-client");
  await page.getByLabel("状态码").fill("403");
  await page.getByRole("button", { name: "查询", exact: true }).click();
  await expect(page.getByText("1 条，新的在前")).toBeVisible();
  await expect(page).toHaveURL(/range=24h/);
  await expect(page).toHaveURL(/subject=load-test-client/);
  await expect(page).toHaveURL(/status=403/);
  await page.reload();
  await expect(page.getByLabel("调用方（subject）")).toHaveValue("load-test-client");
  await expect(page.getByLabel("状态码")).toHaveValue("403");
  await expect(page.getByRole("radio", { name: "24 小时" })).toBeChecked();
  await expect(page.getByText("1 条，新的在前")).toBeVisible();
});

test("a plain link to #/requests?pool=… does not search by itself", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/requests?pool=ingress");
  await settledHeading(page, "请求");
  await expect(page.getByRole("form", { name: "请求筛选" })).toBeVisible();
  expect((await log(s)).filter((r) => r.path === "/v1/requests")).toHaveLength(0);
});

test("the changes filters are in the address: kind, pool, who, count", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/changes");
  await waitContent(page, "changes");
  await page.getByRole("radio", { name: "封禁", exact: true }).check();
  await expect(page).toHaveURL(/kind=block/);
  await page.getByLabel("谁", { exact: true }).selectOption("ops-check");
  await expect(page).toHaveURL(/who=ops-check/);
  await page.getByLabel("池", { exact: true }).selectOption("ingress");
  await expect(page).toHaveURL(/pool=ingress/);
  await page.getByLabel("最多几条").selectOption("20");
  await expect(page).toHaveURL(/limit=20/);
  await page.reload();
  await expect(page.getByRole("radio", { name: "封禁", exact: true })).toBeChecked();
  await expect(page.getByLabel("池", { exact: true })).toHaveValue("ingress");
  await expect(page.getByLabel("谁", { exact: true })).toHaveValue("ops-check");
  await expect(page.getByLabel("最多几条")).toHaveValue("20");
});

test("the audit filters are in the address too", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/audit");
  await waitContent(page, "audit");
  const form = page.getByRole("form", { name: "审计筛选" });
  await form.getByLabel("结果").fill("DENY");
  await form.getByRole("button", { name: "查询" }).click();
  await expect(page).toHaveURL(/outcome=DENY/);
  await page.reload();
  await expect(page.getByRole("form", { name: "审计筛选" }).getByLabel("结果")).toHaveValue("DENY");
  await expect(page.getByText("账户已被停用")).toBeVisible();
  await expect(page.getByText("账户在授权范围内")).toHaveCount(0);
});

test("'block this caller' on the requests page opens the limits page with the form filled in", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/requests?pool=ingress");
  await waitContent(page, "requests");
  await page.getByRole("row", { name: /load-test-client/ }).getByRole("link", { name: "封禁此调用方" }).first().click();
  await settledHeading(page, "限流与封禁");
  await expect(page.getByRole("tab", { name: "封禁" })).toHaveAttribute("aria-selected", "true");
  await expect(page.getByLabel("调用方的 id")).toHaveValue("load-test-client");
  await expect(page.getByRole("radio", { name: "不自动解封" })).toBeChecked();
});
