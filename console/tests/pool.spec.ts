// 池页的「状态」：逐项检查、证书逐张、入口池的限流服务。路由、发布历史、Fabric 在 poolreleases.spec.ts。
import { expect, test } from "@playwright/test";
import { expectClean, shot, start, visit, waitContent } from "./helpers";

test("ingress: the checks, each one of good / careful / bad / don't-know with a sentence, raw values only in the title", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await page.setViewportSize({ width: 1440, height: 900 });
  await visit(s, "/pool?pool=ingress");
  await waitContent(page, "pool");
  await expect(page.locator(".pool-head")).toContainText("要处理");
  await expect(page.locator(".pool-head")).toContainText("ingress 的 gateway-limiter.crt 5 天后到期");
  const states = await page.locator(".check-row").evaluateAll((els) => els.map((e) => [e.getAttribute("data-check"), e.getAttribute("data-state")]));
  expect(states).toEqual([
    ["keeper", "good"], ["reconcile", "good"], ["restart", "good"], ["containers", "good"], ["upstream", "good"], ["tended", "good"], ["certs", "bad"], ["limiter", "good"],
  ]);
  await expect(page.locator("[data-check=keeper]")).toContainText(/秒前检查过/);
  await expect(page.locator("[data-check=reconcile]")).toContainText("网关在跑的就是确认过的发布 #21");
  await expect(page.locator("[data-check=containers]")).toContainText("三个常驻容器都在跑");
  await expect(page.locator("[data-check=certs]")).toContainText("最近到期的是 gateway-limiter.crt，5 天后");
  await expect(page.locator("[data-check=limiter]")).toContainText("版本 9f2c4e7a1b63");
  // 原始的英文值不在文字里，在 title 里
  await expect(page.locator(".checks")).not.toContainText("IN_SYNC");
  await expect(page.locator("[data-check=reconcile] .check-text")).toHaveAttribute("title", "IN_SYNC");
  await expect(page.locator("[data-check=containers] .check-text")).toHaveAttribute("title", "whole");
  // 没有数据的东西不显示，也没有「敬请期待」（路由与发布历史有数据了，见 poolreleases.spec.ts）
  await expect(page.getByRole("tab")).toHaveCount(0);
  for (const word of ["敬请期待", "请求/分", "转到哪里"]) await expect(page.getByText(word)).toHaveCount(0);
  // 原始记录收在折叠里
  await page.getByText("原始记录").click();
  await expect(page.locator("details pre")).toContainText('"reconcile_outcome": "IN_SYNC"');
  await shot(page, "pool", "light", 1440, "normal");
  await expectClean(s);
});

test("certificates: what each is for in words, an unknown file name is only its name", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/pool?pool=wanbexpress");
  await waitContent(page, "pool");
  const table = page.locator("section", { has: page.getByRole("heading", { name: "证书" }) });
  await expect(table.getByRole("row", { name: /gateway-authz\.crt/ })).toContainText("gateway-authz 对 Gatekeeper 授权服务出示的证书");
  await expect(table.getByRole("row", { name: /ca\.crt/ })).toContainText("池的根证书");
  const unknown = table.getByRole("row", { name: /audit-sink\.crt/ });
  await expect(unknown.locator("td").first()).toHaveText("audit-sink.crt");
  await expect(unknown).toContainText("296 天");
  await expect(table.getByRole("row", { name: /gateway\.crt/ }).first()).toContainText("21 天");
});

test("ingress: the limiter's version, rules, buckets and blocks moved here from the old overview card", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/pool?pool=ingress");
  await waitContent(page, "pool");
  const panel = page.locator("section", { has: page.getByRole("heading", { name: "限流服务" }) });
  await expect(panel).toContainText("9f2c4e7a1b63");
  await expect(panel).toContainText("3 条，正在分别计数的有 42 个");
  await expect(panel.getByRole("link", { name: "3 条生效中" })).toHaveAttribute("href", "#/limits?pool=ingress&tab=blocks");
  await expect(panel).toContainText("1 条超过 7 天");
  await expect(panel).toContainText("正常");
  // 出站池没有这一块
  await visit(s, "/pool?pool=wanbexpress");
  await waitContent(page, "pool");
  await expect(page.getByRole("heading", { name: "限流服务" })).toHaveCount(0);
  await expect(page.locator("[data-check=limiter]")).toHaveCount(0);
});

test("stale keeper data: what only the keeper knows is 'don't know', with the last time it was seen, never shown as good", async ({ page, context }) => {
  const s = await start(page, context, "keeperStale");
  await page.setViewportSize({ width: 1440, height: 900 });
  await visit(s, "/pool?pool=sfintl");
  await waitContent(page, "pool");
  await expect(page.locator("[data-check=keeper]")).toHaveAttribute("data-state", "warn");
  for (const id of ["reconcile", "restart", "containers", "upstream", "tended"]) {
    const row = page.locator(`[data-check=${id}]`);
    await expect(row, id).toHaveAttribute("data-state", "unknown");
    await expect(row, id).toContainText("不知道");
    await expect(row, id).toContainText(/最后一次检查时/);
    await expect(row, id).toContainText(/\d{4}-\d\d-\d\d \d\d:\d\d:\d\d/);
  }
  await expect(page.locator("[data-check=containers]")).toContainText("三个常驻容器都在跑"); // 最后一次看到的
  await expect(page.locator("[data-check=certs]")).toHaveAttribute("data-state", "good"); // 读文件，不靠看守
  await shot(page, "pool", "light", 1440, "keeperStale");
  // sfintl 的看守口读不到：路由与发布历史两块各说一遍「读不到」，浏览器为 502 记的 "Failed to load resource" 放过
  await expectClean(s, { networkNoise: true });
});
