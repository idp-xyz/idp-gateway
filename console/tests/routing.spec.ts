// 地址：旧书签、池的选择、筛选条件都在地址里。
import { expect, test } from "@playwright/test";
import { PAGES, expectClean, log, start, visit, waitContent } from "./helpers";

// 旧的六个书签地址：每个都到得了对应的内容（不是 404，也不落到别的页）。
const MARKERS: Record<string, (p: import("@playwright/test").Page) => import("@playwright/test").Locator> = {
  overview: (p) => p.getByRole("heading", { name: "wanbexpress" }),
  requests: (p) => p.getByRole("form", { name: "请求筛选" }),
  blocks: (p) => p.getByRole("heading", { name: "当前的封禁" }),
  limits: (p) => p.getByText(/版本 .*，读于/),
  changes: (p) => p.getByRole("form", { name: "修改记录筛选" }),
  egress: (p) => p.getByRole("heading", { name: /gateway-authz 审计/ }),
};

for (const p of PAGES) {
  test(`old bookmark #/${p.id} reaches ${p.title}`, async ({ page, context }) => {
    const s = await start(page, context, "normal");
    await visit(s, `#/${p.id}`);
    await settledHeading(page, p.title);
    await expect(MARKERS[p.id](page)).toBeVisible();
    await expect(page.locator('nav[aria-label="页面"] a[aria-current="page"]')).toHaveText(p.title);
    await expect(page).toHaveTitle(new RegExp(`^${p.title} · `));
    await expectClean(s);
  });
}

async function settledHeading(page: import("@playwright/test").Page, title: string) {
  await expect(page.getByRole("heading", { level: 1, name: title })).toBeVisible();
  await expect(page.locator("[aria-busy=true]")).toHaveCount(0);
}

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
  await expect(nav.getByRole("link", { name: "出站" })).toHaveAttribute("href", "#/egress?pool=sfintl");
  await nav.getByRole("link", { name: "出站" }).click();
  await settledHeading(page, "出站");
  await expect(page.getByLabel("池", { exact: true })).toHaveValue("sfintl");
  await expect(page).toHaveURL(/#\/egress\?pool=sfintl/);
  // 入口池页面用不了出站池：落到自己的池，地址跟着改；记忆还在，回到请求页仍是 sfintl
  await nav.getByRole("link", { name: "封禁" }).click();
  await settledHeading(page, "封禁");
  await expect(page.getByLabel("池", { exact: true })).toHaveValue("ingress");
  await expect(page).toHaveURL(/#\/blocks\?pool=ingress/);
  await nav.getByRole("link", { name: "请求" }).click();
  await settledHeading(page, "请求");
  await expect(page.getByLabel("池", { exact: true })).toHaveValue("sfintl");
  // 总览的导航链接不带池
  await expect(nav.getByRole("link", { name: "总览" })).toHaveAttribute("href", "#/overview");
});

test("the requests filters are in the address: a search writes them, a reload restores them and searches again", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/requests");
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

test("changes and egress audit filters are in the address too", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/changes");
  await waitContent(page, "changes");
  await page.getByLabel("来源").selectOption("limiter");
  await page.getByRole("button", { name: "查询", exact: true }).click();
  await expect(page).toHaveURL(/source=limiter/);
  await page.reload();
  await expect(page.getByLabel("来源")).toHaveValue("limiter");

  await visit(s, "/egress");
  await waitContent(page, "egress");
  const form = page.getByRole("form", { name: "审计筛选" });
  await form.getByLabel("结果").fill("DENY");
  await form.getByRole("button", { name: "查询" }).click();
  await expect(page).toHaveURL(/outcome=DENY/);
  await page.reload();
  await expect(page.getByRole("form", { name: "审计筛选" }).getByLabel("结果")).toHaveValue("DENY");
  await expect(page.getByText("ACCOUNT_REVOKED")).toBeVisible();
  await expect(page.getByText("ACTIVE_ACCOUNT_GRANT")).toHaveCount(0);
});
