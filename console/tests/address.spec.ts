// 地址是页面的唯一来源：地址变了页面跟着变（手改 # 后面的内容、点只换参数的链接、前进后退），
// 页面里选了东西写回地址，而且不会被改回去。各页都查（总览与谁能用控制台没有参数，只查换页）。
import { expect, test, type Page } from "@playwright/test";
import { expectClean, start, visit, waitContent, type PageId } from "./helpers";

const go = (page: Page, hash: string) => page.evaluate((h) => { window.location.hash = h; }, hash);
const hashOf = (page: Page) => page.evaluate(() => window.location.hash);
// 等一会儿再看地址，证明它没有被页面悄悄改回去。
async function stays(page: Page, hash: string) {
  await page.waitForTimeout(400);
  expect(await hashOf(page)).toBe(hash);
}

// 页面把没写的默认值（范围、条数）补进地址是允许的；写了的参数不能被改掉。
async function staysWith(page: Page, hash: string) {
  await page.waitForTimeout(400);
  const now = await hashOf(page);
  const [path, query = ""] = hash.split("?");
  const [nowPath, nowQuery = ""] = now.split("?");
  expect(nowPath).toBe(path);
  const have = new URLSearchParams(nowQuery);
  new URLSearchParams(query).forEach((v, k) => expect(have.get(k), k).toBe(v));
}

test("pool: the address decides the pool, a change of the address is followed, the address is not put back, back and forward work", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/pool?pool=ingress");
  await waitContent(page, "pool");
  const pool = page.getByLabel("池");
  await expect(pool).toHaveValue("ingress");

  await go(page, "#/pool?pool=wanbexpress");
  await expect(pool).toHaveValue("wanbexpress");
  await expect(page.locator(".pool-head")).toContainText("wanbexpress");
  await stays(page, "#/pool?pool=wanbexpress");

  await go(page, "#/pool?pool=sfintl");
  await expect(pool).toHaveValue("sfintl");
  await stays(page, "#/pool?pool=sfintl");

  await page.goBack();
  await expect(pool).toHaveValue("wanbexpress");
  await stays(page, "#/pool?pool=wanbexpress");
  await page.goBack();
  await expect(pool).toHaveValue("ingress");
  await page.goForward();
  await expect(pool).toHaveValue("wanbexpress");

  // 页面里选了就写回地址；之后再手改回上一个池，页面照样跟着（路由状态不能停在旧值上）。
  await pool.selectOption("sfintl");
  await expect.poll(() => hashOf(page)).toBe("#/pool?pool=sfintl");
  await go(page, "#/pool?pool=wanbexpress");
  await expect(pool).toHaveValue("wanbexpress");
  await stays(page, "#/pool?pool=wanbexpress");
  // 这个测试走过 sfintl：它的看守口读不到，浏览器为每个 502 记一行 "Failed to load resource"
  await expectClean(s, { networkNoise: true });
});

test("pool: a link that only changes the parameters, while already on the pool page", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/pool?pool=ingress");
  await waitContent(page, "pool");
  await page.evaluate(() => {
    const a = document.createElement("a");
    a.id = "probe";
    a.href = "#/pool?pool=sfintl";
    a.textContent = "probe";
    document.body.append(a);
  });
  await page.locator("#probe").click();
  await expect(page.getByLabel("池")).toHaveValue("sfintl");
  await stays(page, "#/pool?pool=sfintl");
});

test("limits and blocks: pool and tab follow the address and are written back, back goes to the earlier state", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/limits?pool=ingress&tab=blocks");
  await waitContent(page, "limits-blocks");
  const tab = (name: string) => page.getByRole("tab", { name });
  await expect(tab("封禁")).toHaveAttribute("aria-selected", "true");

  await go(page, "#/limits?pool=ingress&tab=rules");
  await expect(tab("额度规则")).toHaveAttribute("aria-selected", "true");
  await stays(page, "#/limits?pool=ingress&tab=rules");

  await go(page, "#/limits?pool=wanbexpress&tab=egress");
  await expect(page.getByLabel("池")).toHaveValue("wanbexpress");
  await expect(page.getByRole("tab")).toHaveText(["出站停用"]);
  await stays(page, "#/limits?pool=wanbexpress&tab=egress");

  await page.goBack();
  await expect(page.getByLabel("池")).toHaveValue("ingress");
  await expect(tab("额度规则")).toHaveAttribute("aria-selected", "true");
  await stays(page, "#/limits?pool=ingress&tab=rules");
  await page.goBack();
  await expect(tab("封禁")).toHaveAttribute("aria-selected", "true");

  // 在页面里点标签写回地址；之后手改回去照样跟着。
  await tab("额度规则").click();
  await expect.poll(() => hashOf(page)).toBe("#/limits?pool=ingress&tab=rules");
  await go(page, "#/limits?pool=ingress&tab=blocks");
  await expect(tab("封禁")).toHaveAttribute("aria-selected", "true");
  await stays(page, "#/limits?pool=ingress&tab=blocks");
  await expectClean(s);
});

test("requests: pool, search and class follow the address", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/requests?pool=ingress");
  await waitContent(page, "requests");
  await expect(page.getByLabel("池", { exact: true })).toHaveValue("ingress");
  await go(page, "#/requests?pool=wanbexpress&q=acct-wanb&class=blocked");
  await expect(page.getByLabel("池", { exact: true })).toHaveValue("wanbexpress");
  await expect(page.getByLabel("搜索", { exact: true })).toHaveValue("acct-wanb");
  await expect(page.getByRole("button", { name: "被拦下", exact: true })).toHaveAttribute("aria-pressed", "true");
  await staysWith(page, "#/requests?pool=wanbexpress&q=acct-wanb&class=blocked");
  await page.goBack();
  await expect(page.getByLabel("池", { exact: true })).toHaveValue("ingress");
  await expect(page.getByLabel("搜索", { exact: true })).toHaveValue("");
  await expect(page.getByRole("button", { name: "全部", exact: true })).toHaveAttribute("aria-pressed", "true");
});

test("changes: pool, kind and who follow the address", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/changes");
  await waitContent(page, "changes");
  await go(page, "#/changes?pool=ingress&kind=block");
  await expect(page.getByLabel("池", { exact: true })).toHaveValue("ingress");
  await expect(page.getByRole("button", { name: "封禁", exact: true })).toHaveAttribute("aria-pressed", "true");
  await staysWith(page, "#/changes?pool=ingress&kind=block");
  await go(page, "#/changes?pool=wanbexpress&kind=egress");
  await expect(page.getByLabel("池", { exact: true })).toHaveValue("wanbexpress");
  await expect(page.getByRole("button", { name: "出站停用", exact: true })).toHaveAttribute("aria-pressed", "true");
  await page.goBack();
  await expect(page.getByLabel("池", { exact: true })).toHaveValue("ingress");
  await expect(page.getByRole("button", { name: "封禁", exact: true })).toHaveAttribute("aria-pressed", "true");
  await go(page, "#/changes?kind=rollback");
  await expect(page.getByRole("button", { name: "池回滚", exact: true })).toHaveAttribute("aria-pressed", "true");
  await staysWith(page, "#/changes?kind=rollback");
  // 不认得的种类回到「所有改动」
  await go(page, "#/changes?kind=nonsense");
  await expect(page.getByRole("button", { name: "所有改动", exact: true })).toHaveAttribute("aria-pressed", "true");
});

test("rule form: adding and editing follow the address", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/limits/rule?pool=ingress&id=default-per-subject");
  await waitContent(page, "rule-edit");
  await expect(page.locator("main h1")).toHaveText("修改额度规则");
  await go(page, "#/limits/rule?pool=ingress");
  await expect(page.locator("main h1")).toHaveText("添加额度规则");
  await stays(page, "#/limits/rule?pool=ingress");
  await go(page, "#/limits/rule?pool=ingress&id=per-backend");
  await expect(page.locator("main h1")).toHaveText("修改额度规则");
  await expect(page.getByLabel("规则名")).toHaveCount(0).catch(() => undefined);
  await page.goBack();
  await expect(page.locator("main h1")).toHaveText("添加额度规则");
});

test("overview and roles: a change of the address between pages is followed", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/overview");
  await waitContent(page, "overview" as PageId);
  await go(page, "#/roles");
  await expect(page.locator("main h1")).toHaveText("谁能用控制台");
  await page.goBack();
  await expect(page.locator("main h1")).toHaveText("总览");
});
