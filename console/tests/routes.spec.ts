// 接口页（ADR-0042）：对着替身后端（stats.mjs 的 routes、pooldetail.mjs 的发布）。
import fs from "node:fs";
import { expect, test, type Page } from "@playwright/test";
import { expectClean, log, lowContrastText, noHorizontalOverflow, posts, smallTargets, start, tabTo, unnamedControls, visit, waitContent, type Scenario } from "./helpers";

async function open(page: Page, context: Parameters<typeof start>[1], scenario: Scenario = "normal", hash = "/routes?pool=ingress", width = 1440, height = 900) {
  const s = await start(page, context, scenario);
  await page.setViewportSize({ width, height });
  await visit(s, hash);
  await waitContent(page, "routes");
  return s;
}
const row = (page: Page, name: string) => page.locator(`table.by-route tr[data-route="${name}"]`);
const rows = (page: Page) => page.locator("table.by-route tbody tr[data-route]");
const num = (t: string) => Number(t.replace(/[^\d]/g, ""));
const chip = (page: Page, name: RegExp) => page.getByRole("button", { name });

test("every route of the release is there, the busiest first; one nobody calls is a zero, not an absence; the rest say why they are there", async ({ page, context }) => {
  const s = await open(page, context);
  await expect(page.locator("main h1")).toHaveText("接口");
  await expect(rows(page)).toHaveCount(15);
  const counts = (await rows(page).locator("td:nth-child(2)").allInnerTexts()).map(num);
  expect(counts).toEqual([...counts].sort((a, b) => b - a));
  expect(counts[0]).toBeGreaterThan(0);
  await expect(row(page, "orders-collection-get")).toContainText("GET");
  await expect(row(page, "orders-collection-get")).toContainText("/v1/orders");
  await expect(row(page, "orders-collection-get").locator("td").last()).toContainText("ms");
  await expect(row(page, "returns-create")).toContainText("没人调用");
  await expect(row(page, "returns-create").locator("td:nth-child(2)")).toHaveText("0");
  await expect(row(page, "shipments-old-get")).toContainText("现在的发布里没有");
  await expect(row(page, "public-shipments-get")).toContainText("说不出是哪种方法");
  await expect(row(page, "ping")).toContainText("测试用");
  // 没匹配到路由的自成一行，不参加排序
  const foot = page.locator("tr.foot-row");
  await expect(foot).toContainText("没匹配到路由");
  await expect(foot.getByRole("link")).toHaveAttribute("href", "#/requests?pool=ingress&no_route=true&range=24h");
  await expect(page.locator("main")).toContainText("按整小时统计");
  // 只问一次统计，只问在用的那一条发布
  const asked = (await log(s)).filter((r) => r.path === "/v1/stats" && r.query.routes === "true");
  expect(asked.length).toBeLessThanOrEqual(2);
  expect(await posts(s)).toEqual([]);
  await expectClean(s);
});

test("sorting, filtering and the picked route are in the address, and survive a reload", async ({ page, context }) => {
  const s = await open(page, context);
  await page.getByRole("button", { name: "P95" }).click();
  await expect(page).toHaveURL(/sort=p95/);
  const slow = (await rows(page).locator("td:last-child").allInnerTexts()).filter((t) => t !== "—").map(num);
  expect(slow).toEqual([...slow].sort((a, b) => b - a));
  await expect(rows(page).last().locator("td").last()).toHaveText("—"); // 没有数的在最后
  await chip(page, /^没人调用/).click();
  await expect(rows(page)).toHaveCount(4);
  await expect(page.locator("tr.foot-row")).toHaveCount(0);
  await chip(page, /^全部$/).click();
  await page.getByLabel("应用").selectOption("orders");
  await expect(rows(page)).toHaveCount(4);
  await page.getByLabel("搜索", { exact: true }).fill("post");
  await expect(rows(page)).toHaveCount(1);
  await row(page, "orders-collection-post").getByRole("button").click();
  await expect(page).toHaveURL(/route=orders-collection-post/);
  await page.reload();
  await waitContent(page, "routes");
  await expect(rows(page)).toHaveCount(1);
  await expect(page.getByRole("complementary", { name: "接口详情" })).toContainText("/v1/orders");
  await page.getByLabel("搜索", { exact: true }).fill("no such thing");
  await expect(page.getByText("没有符合条件的接口。")).toBeVisible();
  await page.getByRole("button", { name: "去掉筛选条件" }).click();
  await expect(rows(page)).toHaveCount(15);
  await expectClean(s);
});

test("the details: the numbers add up, how it is matched, its trend, and its own requests over the same time", async ({ page, context }) => {
  const s = await open(page, context, "normal", "/routes?pool=ingress&range=7d&route=tracking-get");
  const box = page.getByRole("complementary", { name: "接口详情" });
  await expect(box).toContainText("GET /v1/tracking");
  await expect(box).toContainText("超时");
  await expect(box).toContainText("在发布 #21 里");
  await expect(box.getByRole("img")).toBeVisible();
  await box.getByText("用表格看").click();
  await expect(box.getByRole("table")).toContainText("这个接口每一段的请求数");
  await expect(box.getByRole("link", { name: "看出错的" })).toHaveAttribute("href", /class=upstream_error/);
  // 令牌没过的在请求列表里是单独一类：两个去处分开给，点进去都不会是空的
  await expect(box.getByRole("link", { name: "看被拦下的" })).toHaveAttribute("href", /class=blocked/);
  await expect(box.getByRole("link", { name: "看令牌没过的" })).toHaveAttribute("href", /class=unauthenticated/);
  await expect(box.getByRole("link", { name: "在池的路由表里看" })).toHaveAttribute("href", "#/pool?pool=ingress&routes_q=tracking-get");
  await box.getByRole("link", { name: "看它的请求" }).click();
  await expect(page.locator("main h1")).toHaveText("请求");
  await expect(page).toHaveURL(/route=tracking-get/);
  await expect(page.getByRole("button", { name: "接口 tracking-get（去掉）" })).toBeVisible();
  await expect.poll(async () => (await log(s)).filter((r) => r.path === "/v1/requests").at(-1)?.query.route).toBe("tracking-get");
  const asked = (await log(s)).filter((r) => r.path === "/v1/requests").at(-1)!;
  expect(Math.abs(Date.now() - Date.parse(asked.query.since) - 7 * 24 * 3600_000)).toBeLessThan(180_000);
  await page.goBack();
  await expect(page.getByRole("complementary", { name: "接口详情" })).toBeVisible();
  await expectClean(s);
});

test("the request list of one route, and of those that matched none: what is listed is what was asked, and it can be taken off", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/requests?pool=wanbexpress&range=24h&route=wanb-create");
  await waitContent(page, "requests");
  await expect(page.locator("table.requests tbody tr[data-row-index]")).toHaveCount(2); // 网关行写的是 default/wanb-create
  await page.getByRole("button", { name: "接口 wanb-create（去掉）" }).click();
  await expect(page.locator("table.requests tbody tr[data-row-index]")).toHaveCount(5);
  await visit(s, "/requests?pool=ingress&range=24h&no_route=true");
  await expect(page.getByRole("button", { name: "没匹配到路由（去掉）" })).toBeVisible();
  await expect(page.locator("table.requests")).toContainText("/api/v2/does/not/exist");
  await expect(page.locator("table.requests")).not.toContainText("SKU-1002");
  // 两个条件互斥：地址里都写了，听更具体的那一个
  await visit(s, "/requests?pool=ingress&range=24h&route=ping&no_route=true");
  await expect(page.getByRole("button", { name: "接口 ping（去掉）" })).toBeVisible();
  await expect(page.getByRole("button", { name: "没匹配到路由（去掉）" })).toHaveCount(0);
  await expectClean(s);
});

test("what is not known is said: no release to read", async ({ page, context }) => {
  const s = await open(page, context, "normal", "/routes?pool=sfintl");
  await expect(page.getByRole("alert").first()).toContainText("读不到现在的发布里有哪些接口");
  await expect(page.locator("[data-routes=unknown]")).toContainText("只有来过请求的接口");
  await expect(rows(page)).toHaveCount(2);
  await expect(rows(page).first()).not.toContainText("现在的发布里没有");
  await expect(chip(page, /^没人调用/)).toHaveCount(0);
  await expectClean(s, { networkNoise: true });
});

const SAID: [Scenario, string, (page: Page) => Promise<void>][] = [
  ["routesPartial", "hours that were counted before routes were", async (page) => {
    await expect(page.locator("main")).toContainText(/有 1[1-4] 个小时只记了总数，没有按接口数/);
    await expect(rows(page)).toHaveCount(15);
  }],
  ["statsNone", "no collection at all", async (page) => {
    await expect(page.getByText("没有数据：")).toBeVisible();
    await expect(page.locator("table.by-route")).toHaveCount(0);
  }],
  ["noHistoryPort", "the console has no way to the releases", async (page) => {
    await expect(page.locator("[data-routes=unknown]")).toContainText("控制台没有接上这个池的守护程序");
  }],
  ["empty", "nobody called anything", async (page) => {
    await expect(rows(page)).toHaveCount(12);
    await expect(rows(page).first()).toContainText("没人调用");
  }],
];
for (const [scenario, what, check] of SAID)
  test(`what is not known is said: ${what}`, async ({ page, context }) => {
    const s = await open(page, context, scenario);
    await check(page);
    await expectClean(s);
  });

test("exports what the filters leave, all pages of it, as a CSV", async ({ page, context }) => {
  await open(page, context, "many");
  await expect(rows(page)).toHaveCount(25);
  const [file] = await Promise.all([page.waitForEvent("download"), page.getByRole("button", { name: "导出 CSV" }).click()]);
  expect(file.suggestedFilename()).toMatch(/^接口-ingress-\d{8}-\d{4}\.csv$/);
  const lines = fs.readFileSync((await file.path())!, "utf8").replace("\ufeff", "").trim().split("\r\n");
  expect(lines[0]).toBe("方法,路径,名字,应用,后端,请求,被拦下,其中令牌没过,出错,其中应用自己出错,P50 毫秒,P95 毫秒,说明");
  expect(lines).toHaveLength(81);
  await page.getByLabel("搜索", { exact: true }).fill("no such thing");
  await expect(page.getByRole("button", { name: "导出 CSV" })).toBeDisabled();
});

test("keyboard only: reach a route, open it, close it", async ({ page, context }) => {
  await open(page, context);
  const pick = row(page, "orders-collection-get").getByRole("button");
  await tabTo(page, pick);
  await page.keyboard.press("Enter");
  await expect(pick).toHaveAttribute("aria-pressed", "true");
  await expect(pick).toBeFocused();
  await expect(page.getByRole("complementary", { name: "接口详情" })).toBeVisible();
  await page.keyboard.press("Enter");
  await expect(page.getByRole("complementary", { name: "接口详情" })).toHaveCount(0);
});

for (const scheme of ["light", "dark"] as const)
  test(`with the details open, ${scheme}: nothing overflows from 320 to 2560, names, targets and contrast hold`, async ({ page, context }) => {
    await page.emulateMedia({ colorScheme: scheme });
    await open(page, context, "normal", "/routes?pool=ingress&route=public-shipments-get");
    for (const width of [320, 390, 768, 1280, 1440, 1920, 2560]) {
      await page.setViewportSize({ width, height: 900 });
      await expect(page.getByRole("complementary", { name: "接口详情" })).toBeVisible();
      await noHorizontalOverflow(page);
    }
    await page.setViewportSize({ width: 1440, height: 900 });
    expect(await unnamedControls(page)).toEqual([]);
    expect(await smallTargets(page)).toEqual([]);
    expect(await lowContrastText(page)).toEqual([]);
  });
