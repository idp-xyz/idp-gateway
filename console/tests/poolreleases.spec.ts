// 池页的路由、发布历史与 Fabric（ADR-0032 工作包 5 的页面）：三个池、三种 Fabric 情形、历史读不到、没配、摘要对不上、展开差别。
import { expect, test } from "@playwright/test";
import { expectClean, lowContrastText, noHorizontalOverflow, shot, smallTargets, start, unnamedControls, visit, waitContent, type Scenario } from "./helpers";

// 页面上不许出现的内部码（对照表该把它们说成话）。
const INTERNAL = ["SUPERSEDED", "FAILED", "ACTIVE", "OVERTAKEN", "history_unavailable", "downstream_error", "downstream_unreachable", "release_not_found", "configured", "gateway-fabric"];

async function open(page: import("@playwright/test").Page, context: import("@playwright/test").BrowserContext, pool: string, scenario: Scenario = "normal") {
  const s = await start(page, context, scenario);
  await page.setViewportSize({ width: 1440, height: 900 });
  await visit(s, `/pool?pool=${pool}`);
  await waitContent(page, "pool");
  return s;
}
const visibleText = (page: import("@playwright/test").Page) => page.locator("main").innerText();

test("ingress (published by hand): the routes in use, with the variable noted; the history, in words", async ({ page, context }) => {
  const s = await open(page, context, "ingress");
  const routes = page.locator("[data-block=routes]");
  await expect(routes.getByRole("heading", { name: "路由" })).toBeVisible();
  await expect(routes.locator("tbody tr")).toHaveCount(12);
  await expect(routes.getByRole("columnheader")).toHaveText([/^名字/, /^方法/, /^路径/, /^后端/, /^超时/]);
  await expect(routes).toContainText("变量名没有记在快照里");
  const detail = routes.locator("[data-route=public-shipment-item-get]");
  await expect(detail).toContainText("GET");
  await expect(detail).toContainText("/v1/shipments/{*}/detail");
  await expect(detail).toContainText("模板");
  await expect(detail).toContainText("shipment-api.example:443");
  await expect(detail).toContainText("9 秒");
  await expect(routes.locator("[data-route=labels-create]")).toContainText("10 秒");
  // 历史里最后生效的与看守报的是同一份
  await expect(routes.locator("[data-snapshot=match]")).toContainText("一致");
  await expect(routes.locator("[data-snapshot=mismatch]")).toHaveCount(0);

  const history = page.locator("[data-block=history]");
  await expect(history.locator("tbody tr[data-release]")).toHaveCount(4);
  expect(await history.locator("tbody tr[data-release]").evaluateAll((rows) => rows.map((r) => r.getAttribute("data-release")))).toEqual(["21", "20", "19", "18"]);
  const row = (n: number) => history.locator(`tr[data-release="${n}"]`);
  await expect(row(21)).toContainText("生效中");
  await expect(row(21)).toContainText("发布");
  await expect(row(21)).toContainText("tops (uid 1000)");
  await expect(row(21)).toContainText("drop the slash route");
  await expect(row(21).locator(".mono")).toHaveText("96c5e8c32dec");
  await expect(row(20)).toContainText("没有生效");
  await expect(row(19)).toContainText("已被取代");
  await expect(row(18)).toContainText("—"); // 没有备注
  await expect(history).not.toContainText("Fabric 发布");
  // 回滚的按钮只在到过生效、又不是在用的两条（19、18）上；回滚的全部过程在 poolrollback.spec.ts
  await expect(page.getByRole("button", { name: /回滚/ })).toHaveCount(2);
  await expect(page.getByRole("link", { name: /回滚/ })).toHaveCount(0);
  // 入口池没有接 Fabric：照出站池那样说一句
  await expect(page.locator("[data-block=fabric] [data-fabric=none]")).toContainText("控制台没有接上这个池的 Fabric 状态。");
  // 内部码不在页面上
  const text = await visibleText(page);
  for (const code of INTERNAL) expect(text, code).not.toContain(code);
  await shot(page, "pool-ingress", "light", 1440, "normal");
  await expectClean(s);
});

test("the changes of a release: against the previous one that took effect, a field at a time; the first one; one that did not take effect", async ({ page, context }) => {
  await open(page, context, "ingress");
  const history = page.locator("[data-block=history]");
  const toggle = (n: number) => history.locator(`tr[data-release="${n}"]`).locator("button[aria-expanded]");
  await toggle(21).click();
  const diff = history.locator("[data-diff=compared]");
  await expect(diff).toContainText("与前一条生效的发布 #19 比");
  await expect(diff.getByRole("heading", { name: "增了 1 条" })).toBeVisible();
  await expect(diff.locator("[data-kind=added]")).toContainText("returns-create");
  await expect(diff.locator("[data-kind=removed]")).toContainText("orders-collection-slash-get");
  await expect(diff.getByRole("heading", { name: "改了 3 条" })).toBeVisible();
  await expect(diff.locator("[data-kind=changed] > li", { hasText: "labels-create" })).toContainText("超时：15 秒 改成 10 秒");
  await expect(diff.locator("[data-kind=changed] > li", { hasText: "orders-item-get" })).toContainText("后端：orders-api.example:443 改成 orders-api-2.example:443");
  await expect(diff.locator("[data-kind=changed] > li", { hasText: "public-shipment-item-get" })).toContainText("路径：/v1/shipments/{*} 改成 /v1/shipments/{*}/detail");
  const text = await visibleText(page);
  for (const code of INTERNAL) expect(text, code).not.toContain(code);
  await toggle(21).click();
  await expect(history.locator("[data-diff]")).toHaveCount(0);
  // 第一条
  await toggle(18).click();
  await expect(history.locator("[data-diff=first]")).toContainText("这是第一条");
  // 没有生效的那一条：写明，并带原因
  await toggle(20).click();
  await expect(history.locator("tr.detail-row", { hasText: "没有生效，下面是它想做的改动" })).toContainText("没有生效的原因：");
});

test("wanbexpress (published by Fabric): every release is marked, and the Fabric block says what it last received", async ({ page, context }) => {
  const s = await open(page, context, "wanbexpress");
  const history = page.locator("[data-block=history]");
  await expect(history.locator("tbody tr[data-release]")).toHaveCount(4);
  await expect(history.locator("tbody").getByText("Fabric 发布")).toHaveCount(4);
  await expect(history.locator('tr[data-release="12"]')).toContainText("生效中");
  await expect(history.locator('tr[data-release="11"]')).toContainText("没有生效");
  const routes = page.locator("[data-block=routes]");
  await expect(routes.locator("tbody tr")).toHaveCount(3);
  await expect(routes.locator("[data-route=wanbexpress-parcels-get]")).toContainText("/providers/wanbexpress/v1/parcels/lookup");
  await expect(routes.locator("[data-route=wanbexpress-parcels-get]")).toContainText("前缀");
  await expect(routes).not.toContainText("变量名没有记在快照里"); // 这个池没有模板
  const fabric = page.locator("[data-block=fabric]");
  await expect(fabric.locator("[data-fabric=connected]")).toContainText("已连接");
  await expect(fabric.locator("[data-fabric=connected]")).toContainText("fabric-target:egress-wanbexpress");
  await expect(fabric.locator("[data-fabric=last]")).toContainText("最近一次收到的发布是");
  await expect(fabric.locator("[data-fabric=last]")).toContainText("已生效");
  await expect(fabric.locator("tbody tr")).toHaveCount(3);
  await expect(fabric.locator("tbody tr").nth(1)).toContainText("POST");
  await expect(fabric.locator("tbody tr").nth(1)).toContainText("/providers/wanbexpress/v1/parcels");
  await expect(fabric.locator("tbody tr").nth(1)).toContainText("parcels.create");
  const text = await visibleText(page);
  for (const code of INTERNAL.filter((c) => c !== "gateway-fabric")) expect(text, code).not.toContain(code);
  // 展开一条
  await history.locator('tr[data-release="12"]').locator("button[aria-expanded]").click();
  const diff = history.locator("[data-diff=compared]");
  await expect(diff).toContainText("与前一条生效的发布 #10 比");
  await expect(diff.locator("[data-kind=removed]")).toContainText("wanbexpress-parcels-delete");
  await expect(diff.locator("[data-kind=changed]")).toContainText("路径：/providers/wanbexpress/v1/parcels 改成 /providers/wanbexpress/v1/parcels/lookup");
  await shot(page, "pool-wanbexpress-expanded", "light", 1440, "normal");
  await expectClean(s);
});

test("sfintl: the keeper cannot be read, so the routes and the history say 'cannot read' with a retry; Fabric is 'not configured'", async ({ page, context }) => {
  const s = await open(page, context, "sfintl");
  for (const block of ["routes", "history"]) {
    const b = page.locator(`[data-block=${block}]`);
    await expect(b.getByRole("alert")).toContainText("读不到");
    await expect(b.getByRole("button", { name: "重试" })).toBeVisible();
  }
  await expect(page.locator("[data-block=routes] [role=alert]")).toContainText("读不到路由");
  await expect(page.locator("[data-block=history] [role=alert]")).toContainText("读不到发布历史");
  const fabric = page.locator("[data-block=fabric]");
  await expect(fabric.locator("[data-fabric=none]")).toContainText("没有配");
  await expect(fabric.locator("[data-fabric=none]")).toContainText("控制台没有接上这个池的 Fabric 状态。");
  await expect(fabric.getByRole("alert")).toHaveCount(0);
  await shot(page, "pool-sfintl-down", "light", 1440, "normal");
  await expectClean(s, { networkNoise: true });
  // 重试真的再读一次
  const before = (await page.request.get(`/__stub/log?id=${s.id}`).then((r) => r.json())).filter((r: { path: string }) => r.path === "/v1/pools/releases").length;
  await page.locator("[data-block=history]").getByRole("button", { name: "重试" }).click();
  await expect.poll(async () => (await page.request.get(`/__stub/log?id=${s.id}`).then((r) => r.json())).filter((r: { path: string }) => r.path === "/v1/pools/releases").length).toBeGreaterThan(before);
});

test("the keeper's port is not in the pool list: said plainly, not as an error", async ({ page, context }) => {
  const s = await open(page, context, "ingress", "noHistoryPort");
  for (const block of ["routes", "history"]) {
    const b = page.locator(`[data-block=${block}]`);
    await expect(b.locator("[data-state=not-configured]")).toContainText("控制台没有接上这个池的守护程序");
    await expect(b.getByRole("alert")).toHaveCount(0);
    await expect(b.locator("table")).toHaveCount(0);
  }
  await expectClean(s);
});

test("the keeper cannot read its history: it says why, in words", async ({ page, context }) => {
  const s = await open(page, context, "wanbexpress", "historyDown");
  await expect(page.locator("[data-block=history] [role=alert]")).toContainText("读不到发布历史");
  await expect(page.locator("[data-block=history]")).toContainText("守护程序说它读不到这个池的发布历史");
  await expect(page.locator("[data-block=routes] [role=alert]")).toContainText("读不到路由");
  const text = await visibleText(page);
  expect(text).not.toContain("history_unavailable");
  // 技术细节收在折叠里，不展开就看不到
  await expect(page.locator("[data-block=history] details.tech")).not.toHaveAttribute("open", "");
  await expectClean(s, { networkNoise: true });
});

test("history and keeper disagree about the snapshot: it says so, with both", async ({ page, context }) => {
  const s = await open(page, context, "wanbexpress", "historyMismatch");
  const routes = page.locator("[data-block=routes]");
  const notice = routes.locator("[data-snapshot=mismatch]");
  await expect(notice).toContainText("发布历史记的和池里正在跑的不一致");
  await expect(notice).toContainText("#12");
  await expect(notice).toContainText("0848684eff14");
  await expect(notice).toContainText("c0ffee");
  await expect(routes.locator("[data-snapshot=match]")).toHaveCount(0);
  // 别的池没受影响
  await visit(s, "/pool?pool=ingress");
  await waitContent(page, "pool");
  await expect(page.locator("[data-snapshot=match]")).toContainText("一致");
  await expectClean(s);
});

test("Fabric: connected but nothing received yet; not readable", async ({ page, context }) => {
  const idle = await open(page, context, "wanbexpress", "fabricIdle");
  await expect(page.locator("[data-fabric=connected]")).toContainText("已连接");
  await expect(page.locator("[data-fabric=idle]")).toContainText("还没有收到过发布");
  await expect(page.locator("[data-fabric=last]")).toHaveCount(0);
  await expect(page.locator("[data-block=fabric]")).toContainText("现在没有记着的目标");
  await expectClean(idle);
});

test("an ingress pool joined to Fabric: said so, without a target that is not there; no rollback from here", async ({ page, context }) => {
  const s = await open(page, context, "ingress", "fabricIngress");
  const fabric = page.locator("[data-block=fabric]");
  await expect(fabric.locator("[data-fabric=connected]")).toContainText("交给 Fabric 的应用由它发布，没交的那些路由还是手写的。");
  await expect(fabric.locator("[data-fabric=connected]")).not.toContainText("目标");
  await expect(fabric.locator("[data-fabric=last]")).toContainText("已生效");
  await expect(page.getByRole("button", { name: /回滚/ })).toHaveCount(0);
  await expect(page.locator("[data-rollback-note=fabric]")).toBeVisible();
  await expect(page.getByRole("link", { name: "看各接口的请求和快慢" })).toHaveAttribute("href", "#/routes?pool=ingress");
  await expectClean(s);
});

test("Fabric not readable: 'cannot read the Fabric status', with a retry; the rest of the page is fine", async ({ page, context }) => {
  const s = await open(page, context, "wanbexpress", "fabricDown");
  const fabric = page.locator("[data-block=fabric]");
  await expect(fabric.locator("[data-fabric=unreadable]")).toContainText("读不到Fabric 状态");
  await expect(fabric.getByRole("button", { name: "重试" })).toBeVisible();
  await expect(fabric.locator("[data-fabric=connected]")).toHaveCount(0);
  await expect(page.locator("[data-block=history] tbody tr[data-release]")).toHaveCount(4);
  await expectClean(s, { networkNoise: true });
});

test("a viewer sees the same, and there is nothing to change", async ({ page, context }) => {
  const s = await open(page, context, "wanbexpress", "viewer");
  await expect(page.locator("[data-block=history] tbody tr[data-release]")).toHaveCount(4);
  await expect(page.locator("[data-block=fabric] [data-fabric=connected]")).toBeVisible();
  await expect(page.getByRole("button", { name: /回滚|发布|停用|封禁/ })).toHaveCount(0);
  await expectClean(s);
});

test("keyboard: the changes open and close with the keyboard, focus stays on the button", async ({ page, context }) => {
  await open(page, context, "ingress");
  const button = page.locator('tr[data-release="21"]').locator("button[aria-expanded]");
  await button.focus();
  await expect(button).toHaveAttribute("aria-expanded", "false");
  await page.keyboard.press("Enter");
  await expect(button).toHaveAttribute("aria-expanded", "true");
  await expect(page.locator("[data-diff=compared]")).toBeVisible();
  await expect(button).toBeFocused();
  await page.keyboard.press("Space");
  await expect(button).toHaveAttribute("aria-expanded", "false");
  // 复制摘要的按钮在键盘顺序里，有名字
  const copy = page.locator('tr[data-release="21"]').getByRole("button", { name: /复制快照摘要/ });
  await expect(copy).toHaveCount(1);
});

for (const [scheme, width] of [["light", 1440], ["dark", 1440], ["light", 390], ["dark", 390]] as const) {
  test(`the pool page with a release opened: ${scheme}, ${width} wide: nothing overflows, names, targets and contrast hold`, async ({ page, context }) => {
    const s = await start(page, context, "normal");
    await page.emulateMedia({ colorScheme: scheme, reducedMotion: "reduce" });
    await page.setViewportSize({ width, height: 900 });
    await visit(s, "/pool?pool=wanbexpress");
    await waitContent(page, "pool");
    await page.locator('tr[data-release="12"]').locator("button[aria-expanded]").click();
    await expect(page.locator("[data-diff=compared]")).toBeVisible();
    await waitContent(page, "pool");
    await noHorizontalOverflow(page);
    expect(await unnamedControls(page), "controls without a name").toEqual([]);
    expect(await smallTargets(page), "small targets").toEqual([]);
    expect(await lowContrastText(page), "low contrast").toEqual([]);
    if (width === 1440) {
      // 1440 下表不横向滚
      const sizes = await page.locator(".table-wrap").evaluateAll((els) => els.map((e) => e.scrollWidth - e.clientWidth));
      for (const d of sizes) expect(d).toBeLessThanOrEqual(0);
    }
    if (scheme === "dark" && width === 1440) await shot(page, "pool-wanbexpress", "dark", 1440, "normal");
    if (scheme === "light" && width === 390) await shot(page, "pool-wanbexpress", "light", 390, "normal");
    await expectClean(s);
  });
}
