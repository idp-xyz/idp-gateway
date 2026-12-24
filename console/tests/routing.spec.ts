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
  await expect(nav).toHaveText(["首页", "总览", "请求", "调用方", "接口", "帮助", "限流与封禁", "池", "修改记录"]);
  // 天天看的在上面；不常用的三页收在「高级」里
  await expect(page.locator(".side-more a")).toHaveText(["限流与封禁", "池", "修改记录"]);
  await expect(page.locator(".side-user").getByRole("link", { name: "谁能用控制台" })).toHaveAttribute("href", "#/roles");
});

// 「高级」：缺省收着；打开了就记住；人在里面某一页时总是开着，离开之后回到自己选的样子。
test("the advanced group is closed until someone opens it, stays as chosen, and is open while you are on one of its pages", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/home");
  await settledHeading(page, "首页");
  const pool = page.locator('nav[aria-label="页面"]').getByRole("link", { name: "池", exact: true });
  const summary = page.locator(".side-more summary");
  await expect(pool).toBeHidden();
  await visit(s, "/pool?pool=ingress");
  await settledHeading(page, "池的状态");
  await expect(pool).toBeVisible();
  await expect(pool).toHaveAttribute("aria-current", "page");
  await visit(s, "/home");
  await settledHeading(page, "首页");
  await expect(pool).toBeHidden();
  // 键盘打开，记住
  await summary.focus();
  await page.keyboard.press("Enter");
  await expect(pool).toBeVisible();
  await page.reload();
  await settledHeading(page, "首页");
  await expect(pool).toBeVisible();
  await summary.click();
  await expect(pool).toBeHidden();
  await page.reload();
  await settledHeading(page, "首页");
  await expect(pool).toBeHidden();
  await expectClean(s);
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
  await expect(page.getByRole("heading", { name: "封禁表" })).toBeVisible();
  await expect(page).toHaveURL(/#\/limits\?.*tab=blocks/);
  // 带着预填的参数也一样
  await visit(s, "#/blocks?pool=ingress&kind=tenant&value=acme&backend=inventory");
  await settledHeading(page, "限流与封禁");
  await expect(page.getByRole("radio", { name: "租户" })).toBeChecked();
  await expect(page.getByLabel("哪个租户")).toHaveValue("acme");
  await expect(page.getByLabel("哪个后端")).toHaveValue("inventory");
  // #/limits → 额度规则标签（入口池）
  await visit(s, "#/limits");
  await settledHeading(page, "限流与封禁");
  await expect(page.getByRole("tab", { name: "额度规则" })).toHaveAttribute("aria-selected", "true");
  await expect(page.getByText(/现在生效的是版本/)).toBeVisible();
  await expect(page.getByLabel("池", { exact: true })).toHaveValue("ingress");
  // #/egress 与 #/audit → 请求页，选中第一个出站池（出站审计并进了请求页，下面单独有一条测各个旧参数）
  for (const old of ["#/egress", "#/audit"]) {
    await visit(s, old);
    await settledHeading(page, "请求");
    await expect(page).toHaveURL(/#\/requests\?pool=wanbexpress$/);
    await expect(page.getByLabel("池", { exact: true })).toHaveValue("wanbexpress");
  }
  // #/overview、#/requests、#/changes 照旧
  for (const [hash, title] of [["#/overview", "总览"], ["#/requests", "请求"], ["#/changes", "修改记录"]] as const) {
    await visit(s, hash);
    await settledHeading(page, title);
  }
});

test("an unknown or empty hash lands on the home page, not on a 404", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  for (const hash of ["#/nope", "#/", "#"]) {
    await visit(s, hash);
    await settledHeading(page, "首页");
  }
  await page.goto("/ops/");
  await settledHeading(page, "首页");
});

test("the pool choice follows you from page to page and is in the address", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/requests");
  await waitContent(page, "requests");
  await expect(page).toHaveURL(/#\/requests\?pool=wanbexpress/);
  await page.getByLabel("池", { exact: true }).selectOption("sfintl");
  const nav = page.locator('nav[aria-label="页面"]');
  await nav.getByText("高级", { exact: true }).click();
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
  // 总览的导航链接不带池；导航里没有出站审计
  await expect(nav.getByRole("link", { name: "总览" })).toHaveAttribute("href", "#/overview");
  await expect(nav.getByRole("link", { name: "出站审计" })).toHaveCount(0);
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

test("the requests conditions are in the address: a change writes them, a reload restores them and searches again; back goes to the earlier condition", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/requests?pool=ingress"); // 出站池给出站的行，这条要入口池的
  await waitContent(page, "requests");
  // 打开就查了，没有点任何按钮
  expect((await log(s)).filter((r) => r.path === "/v1/requests")).toHaveLength(1);
  await page.getByRole("radio", { name: "24 小时" }).check();
  await expect(page).toHaveURL(/range=24h/);
  await page.getByRole("button", { name: "被拦下", exact: true }).click();
  await expect(page).toHaveURL(/class=blocked/);
  await page.getByLabel("搜索", { exact: true }).fill("load-test-client");
  await page.getByRole("button", { name: "查询", exact: true }).click();
  await expect(page).toHaveURL(/q=load-test-client/);
  await expect(page.getByText("已显示 1 条")).toBeVisible();
  await page.reload();
  await expect(page.getByLabel("搜索", { exact: true })).toHaveValue("load-test-client");
  await expect(page.getByRole("radio", { name: "24 小时" })).toBeChecked();
  await expect(page.getByRole("button", { name: "被拦下", exact: true })).toHaveAttribute("aria-pressed", "true");
  await expect(page.getByText("已显示 1 条")).toBeVisible();
  // 后退：回到上一个条件（没有搜索词），并重新查
  await page.goBack();
  await expect(page.getByLabel("搜索", { exact: true })).toHaveValue("");
  await expect(page.getByRole("button", { name: "被拦下", exact: true })).toHaveAttribute("aria-pressed", "true");
  await expect(page.getByText(/已显示 [2-9] 条/)).toBeVisible();
  await page.goForward();
  await expect(page.getByLabel("搜索", { exact: true })).toHaveValue("load-test-client");
  await expect(page.getByText("已显示 1 条")).toBeVisible();
});

test("a plain link to #/requests?pool=… searches by itself, the latest hour of that pool", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/requests?pool=ingress");
  await settledHeading(page, "请求");
  await expect(page.getByRole("form", { name: "请求筛选" })).toBeVisible();
  await expect(page.locator("table.requests")).toBeVisible();
  const reqs = (await log(s)).filter((r) => r.path === "/v1/requests");
  expect(reqs).toHaveLength(1);
  const span = Date.parse(reqs[0].query.until) - Date.parse(reqs[0].query.since);
  expect(span).toBeGreaterThanOrEqual(3600_000); // 起点取整到分钟
  expect(span).toBeLessThan(3660_000 + 5000);
});

test("the changes filters are in the address: kind, pool, who, page size", async ({ page, context }) => {
  const s = await start(page, context, "many");
  await visit(s, "/changes");
  await waitContent(page, "changes");
  await page.getByRole("button", { name: "封禁", exact: true }).click();
  await expect(page).toHaveURL(/kind=block/);
  await page.getByLabel("谁", { exact: true }).selectOption("ops-check");
  await expect(page).toHaveURL(/who=ops-check/);
  await page.getByLabel("池", { exact: true }).selectOption("ingress");
  await expect(page).toHaveURL(/pool=ingress/);
  await expect(page.locator(".pager-text")).toBeVisible();
  await page.getByLabel("每页", { exact: true }).selectOption("25");
  await expect(page).toHaveURL(/size=25/);
  await page.reload();
  await expect(page.getByRole("button", { name: "封禁", exact: true })).toHaveAttribute("aria-pressed", "true");
  await expect(page.getByLabel("池", { exact: true })).toHaveValue("ingress");
  await expect(page.getByLabel("谁", { exact: true })).toHaveValue("ops-check");
  await expect(page.getByLabel("每页", { exact: true })).toHaveValue("25");
});

// 出站审计并进了请求页：旧书签落到第一个出站池，旧参数变成搜索词和结果类别，对不上的丢掉。
test("old #/audit and #/egress bookmarks: the first egress pool, trace_id and decision_id become the search, outcome becomes the class", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "#/audit?trace_id=4bf92f3577b34da6a3ce929d0e0e4736");
  await settledHeading(page, "请求");
  await expect(page).toHaveURL(/#\/requests\?/);
  await expect(page).toHaveURL(/pool=wanbexpress/);
  await expect(page).toHaveURL(/q=4bf92f3577b34da6a3ce929d0e0e4736/);
  await expect(page).not.toHaveURL(/trace_id|kind=/);
  await expect(page.getByLabel("搜索", { exact: true })).toHaveValue("4bf92f3577b34da6a3ce929d0e0e4736");
  await expect(page.getByText("已显示 1 条")).toBeVisible();

  await visit(s, "#/audit?decision_id=dec-da4b9237bacc&outcome=DENY");
  await expect(page).toHaveURL(/q=dec-da4b9237bacc/);
  await expect(page).toHaveURL(/class=blocked/);
  await expect(page.getByLabel("搜索", { exact: true })).toHaveValue("dec-da4b9237bacc");
  await expect(page.getByRole("button", { name: "被拦下", exact: true })).toHaveAttribute("aria-pressed", "true");
  await expect(page.getByText("已显示 1 条")).toBeVisible();

  // 对不上的结果值丢掉，不报错
  await visit(s, "#/egress?outcome=INDETERMINATE");
  await settledHeading(page, "请求");
  await expect(page).not.toHaveURL(/class=|outcome/);
  await expect(page.getByRole("button", { name: "全部", exact: true })).toHaveAttribute("aria-pressed", "true");
  await expect(page.getByRole("alert")).toHaveCount(0);
  await expectClean(s);
});

test("old #/requests bookmarks with subject, backend, decision_id and status still find the right rows, and say what they limit", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "#/requests?pool=ingress&subject=load-test-client&status=403");
  await waitContent(page, "requests");
  await expect(page.getByText("已显示 1 条")).toBeVisible();
  await expect(page.getByRole("button", { name: /调用方 load-test-client（去掉）/ })).toBeVisible();
  await expect(page.getByRole("button", { name: /状态码 403（去掉）/ })).toBeVisible();
  const q = (await log(s)).filter((r) => r.path === "/v1/requests").at(-1)!.query;
  expect(q).toMatchObject({ subject: "load-test-client", status: "403" });
  // 去掉一个条件：地址跟着变，查询跟着变
  await page.getByRole("button", { name: /状态码 403（去掉）/ }).click();
  await expect(page).not.toHaveURL(/status=/);
  await expect(page).toHaveURL(/subject=load-test-client/);
  // 旧的 limit 是 page_size
  await visit(s, "#/requests?pool=ingress&limit=2");
  await waitContent(page, "requests");
  await expect(page.getByText("已显示 2 条")).toBeVisible();
  await expect(page.getByRole("button", { name: "下一页" })).toBeEnabled();
});

test("a link to the block form fills it in, and says so when the caller is already blocked", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/limits?pool=ingress&tab=blocks&kind=subject&value=load-test-client");
  await settledHeading(page, "限流与封禁");
  await expect(page.getByRole("tab", { name: "封禁" })).toHaveAttribute("aria-selected", "true");
  await expect(page.getByLabel("哪个调用方")).toHaveValue("load-test-client");
  await expect(page.getByRole("radio", { name: "不自动解封" })).toBeChecked();
  await expect(page.getByRole("alert")).toContainText("调用方 压测脚本 已经封着了");
  await expect(page.getByRole("alert")).toContainText("压测结束后忘记停");
  // 只封一个后端的那条，不算「已经全封了」
  await page.getByLabel("哪个调用方").fill("b0b4c5d2-6f1e-4c0a-9d3b-0123456789ab");
  await expect(page.getByRole("alert")).toHaveCount(0);
});
