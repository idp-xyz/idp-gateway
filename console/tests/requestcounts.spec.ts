// 请求页类别按钮上的条数（ADR-0032 工作包 3 的页面）：同一个池、同一段时间，取 /v1/stats 的五类数；
// 有搜索词或旧链接的条件时不显示；日志收集有没听到的时候不显示；到现在为止的范围最近几分钟还会变，写「约」。
import { expect, test } from "@playwright/test";
import { expectClean, shot, start, visit, waitContent } from "./helpers";

const count = (page: import("@playwright/test").Page, id: string) => page.locator(`[data-count="${id}"]`);

test("counts sit on the class buttons, from the stats of the same pool and the same range, and say 'about' while the newest minutes can still change", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await page.setViewportSize({ width: 1440, height: 900 });
  await visit(s, "/requests?pool=ingress");
  await waitContent(page, "requests");
  await expect(count(page, "all")).toHaveText(/^约 [\d,]+$/);
  let sum = 0;
  for (const id of ["ok", "blocked", "upstream_error", "unauthenticated", "other"]) {
    await expect(count(page, id)).toHaveText(/^约 [\d,]+$/);
    sum += Number((await count(page, id).innerText()).replace(/[^\d]/g, ""));
  }
  expect(sum, "the five classes add up to all").toBe(Number((await count(page, "all").innerText()).replace(/[^\d]/g, "")));
  // 问的是 /v1/stats，同一个池，范围是整分钟（since 取整，列表也用这个 since）
  const reqs = await (await page.request.get(`/__stub/log?id=${s.id}`)).json();
  const stats = reqs.filter((r: { path: string }) => r.path === "/v1/stats").at(-1);
  expect(stats.query.pool).toBe("ingress");
  expect(Date.parse(stats.query.since) % 60_000).toBe(0);
  const list = reqs.filter((r: { path: string }) => r.path === "/v1/requests").at(-1);
  expect(list.query.since).toBe(stats.query.since);
  await shot(page, "requests-counts", "light", 1440, "normal");
  // 换池：条数跟着换（出站池的数小得多）
  const before = await count(page, "all").innerText();
  await page.getByRole("combobox", { name: /池/ }).selectOption("sfintl");
  await expect.poll(() => count(page, "all").innerText()).not.toBe(before);
  await expectClean(s);
});

test("a search word or a legacy condition hides the counts and says why; the list still works", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/requests?pool=ingress&q=orders");
  await waitContent(page, "requests");
  await expect(page.locator("[data-count]")).toHaveCount(0);
  await expect(page.locator('[data-counts="hidden"]')).toContainText("有搜索词或别的限定条件时");
  await expect(page.getByRole("button", { name: "成功", exact: true })).toBeVisible();
  await visit(s, "/requests?pool=ingress&backend=orders");
  await expect(page.locator("[data-count]")).toHaveCount(0);
  await expectClean(s);
});

test("statsGap still shows counts (the minutes nobody listened to have no lines in the list either)", async ({ page, context }) => {
  const s = await start(page, context, "statsGap");
  await visit(s, "/requests?pool=ingress");
  await waitContent(page, "requests");
  await expect(count(page, "all")).toBeVisible();
  await shot(page, "requests-counts", "light", 1440, "statsGap");
});

test("statsDown and statsNone: logd is not running or there is no data, so no count is shown and it says why", async ({ page, context }) => {
  for (const scenario of ["statsDown", "statsNone"] as const) {
    const s = await start(page, context, scenario);
    await visit(s, "/requests?pool=ingress");
    await waitContent(page, "requests");
    await expect(page.locator("[data-count]"), scenario).toHaveCount(0);
    await expect(page.locator('[data-counts="hidden"]')).toContainText("日志收集没在跑");
    await expect(page.locator("table.requests, p.empty").first()).toBeVisible();
    await shot(page, "requests-counts", "light", 1440, scenario);
  }
});

test("a custom range that is over shows exact counts (no 'about')", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  const t = (m: number) => new Date(Date.now() - m * 60_000).toISOString().slice(0, 16);
  // 自定义范围：一个小时之前到半小时之前，已经全部定下来
  await visit(s, `/requests?pool=ingress&range=custom&since=${t(120)}&until=${t(60)}`);
  await waitContent(page, "requests");
  await expect(count(page, "all")).toHaveText(/^[\d,]+$/);
  await expectClean(s);
});

test("the stats read path failing does not touch the list: no counts, no error", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await page.route("**/ops/v1/stats*", (r) => r.fulfill({ status: 502, contentType: "application/json", body: '{"error":"x"}' }));
  await visit(s, "/requests?pool=ingress");
  await waitContent(page, "requests");
  await expect(page.locator("[data-count]")).toHaveCount(0);
  await expect(page.getByRole("alert")).toHaveCount(0);
  await expect(page.locator("table.requests")).toBeVisible();
  await expectClean(s, { networkNoise: true });
});

test("dark and 390: the buttons with counts wrap, nothing overflows", async ({ page, context }) => {
  await page.emulateMedia({ colorScheme: "dark" });
  const s = await start(page, context, "normal");
  await page.setViewportSize({ width: 390, height: 900 });
  await visit(s, "/requests?pool=ingress");
  await waitContent(page, "requests");
  await expect(count(page, "all")).toBeVisible();
  const m = await page.evaluate(() => ({ s: document.documentElement.scrollWidth, c: document.documentElement.clientWidth }));
  expect(m.s).toBeLessThanOrEqual(m.c);
  await shot(page, "requests-counts", "dark", 390, "normal");
  await expectClean(s);
});
