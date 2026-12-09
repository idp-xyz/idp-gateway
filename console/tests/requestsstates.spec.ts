// 请求页的各种状态都要过 pages.spec.ts 的那一组通用断言（CSP、没有 style 属性、两个宽度不横向溢出、控件有名字、目标尺寸、对比度），
// 浅色与深色，1440 与 390；1280 与 1440 下表不横向滚动。pages.spec.ts 对「正常、空、几乎没有流量、查看者」的请求页列表已经跑过，
// 这里补：选中一行（入口被限流、出站被拒绝、只有判定行）、扫描上限、缺一天、没有日志、读不到、加载中、查看者选中一行。
// 截图（test-results/screenshots/requests-…）：1440 浅色、1440 深色、390 浅色、查看者。
import { expect, test, type Page } from "@playwright/test";
import { expectClean, lowContrastText, noHorizontalOverflow, shot, smallTargets, start, unnamedControls, visit, waitContent, type Scenario } from "./helpers";

type State = { id: string; scenario: Scenario; hash: string; ready: (page: Page) => Promise<void>; networkNoise?: boolean };
const pickRow = (re: RegExp) => async (page: Page) => {
  await page.getByRole("row", { name: re }).locator(".req-pick").click();
  await expect(page.getByRole("complementary", { name: "请求详情" }).locator(".verdict")).toBeVisible();
};
const none = async () => undefined;

const STATES: State[] = [
  { id: "selected-limited", scenario: "normal", hash: "/requests?pool=ingress", ready: pickRow(/429 被限流/) },
  { id: "selected-upstream", scenario: "normal", hash: "/requests?pool=ingress", ready: pickRow(/502 后端出错/) },
  { id: "selected-only-decision", scenario: "normal", hash: "/requests?pool=ingress", ready: pickRow(/只有判定行/) },
  { id: "selected-unlisted", scenario: "normal", hash: "/requests?pool=ingress", ready: pickRow(/BRAND_NEW_REASON/) },
  { id: "egress", scenario: "normal", hash: "/requests?pool=wanbexpress", ready: none },
  { id: "egress-selected", scenario: "normal", hash: "/requests?pool=wanbexpress", ready: pickRow(/403 账户已停用/) },
  { id: "egress-trace", scenario: "normal", hash: "/requests?pool=wanbexpress", ready: pickRow(/212 ms/) },
  { id: "paged", scenario: "normal", hash: "/requests?pool=ingress&page_size=5", ready: async (page) => { await page.getByRole("button", { name: "继续加载更早的" }).click(); await expect(page.locator("tr[data-row-index]")).toHaveCount(10); } },
  { id: "class-blocked", scenario: "normal", hash: "/requests?pool=ingress&class=blocked&q=myshop&range=24h", ready: none },
  { id: "custom-range", scenario: "normal", hash: "/requests?pool=ingress&range=custom&since=2026-12-08T00:00&until=2026-12-09T00:00", ready: none },
  { id: "legacy-filters", scenario: "normal", hash: "/requests?pool=ingress&subject=load-test-client&status=403", ready: none },
  { id: "scanlimit", scenario: "scanLimit", hash: "/requests?pool=ingress&q=new-code-caller", ready: async (page) => { await expect(page.getByText("还没查完")).toBeVisible(); } },
  { id: "scanlimit-rows", scenario: "scanLimit", hash: "/requests?pool=ingress&class=blocked", ready: async (page) => { await expect(page.getByText("还没查完")).toBeVisible(); } },
  { id: "missingday", scenario: "missingDay", hash: "/requests?pool=ingress&range=24h", ready: async (page) => { await expect(page.locator("tr.missing-row")).toHaveCount(1); } },
  { id: "nologs", scenario: "noLogs", hash: "/requests?pool=ingress", ready: async (page) => { await expect(page.getByRole("heading", { name: "这段时间没有日志" })).toBeVisible(); } },
  { id: "empty", scenario: "empty", hash: "/requests?pool=ingress", ready: none },
  { id: "error", scenario: "requestsDown", hash: "/requests?pool=ingress", ready: async (page) => { await expect(page.getByText("读不到请求记录。")).toBeVisible(); }, networkNoise: true },
  { id: "viewer-selected", scenario: "viewer", hash: "/requests?pool=ingress", ready: pickRow(/429 被限流/) },
];

for (const st of STATES) {
  for (const width of [1440, 390]) {
    for (const scheme of ["light", "dark"] as const) {
      test(`${st.id} at ${width} ${scheme}`, async ({ page, context }) => {
        const s = await start(page, context, st.scenario);
        await page.setViewportSize({ width, height: 900 });
        await page.emulateMedia({ colorScheme: scheme });
        await visit(s, st.hash);
        await waitContent(page, "requests");
        await st.ready(page);
        await expectClean(s, { networkNoise: st.networkNoise });
        await noHorizontalOverflow(page);
        expect(await unnamedControls(page), "controls without an accessible name").toEqual([]);
        expect(await smallTargets(page), "targets smaller than 24x24").toEqual([]);
        expect(await lowContrastText(page), "text below 4.5:1").toEqual([]);
        await shot(page, `requests-${st.id}`, scheme, width, st.scenario);
      });
    }
  }
}

// 加载中：骨架（页面在慢的后端上先出框架）也要过
test("loading: the skeleton passes the generic assertions at both widths", async ({ page, context }) => {
  const s = await start(page, context, "slow");
  await visit(s, "/requests?pool=ingress");
  await expect(page.locator("[aria-busy=true] .skeleton").first()).toBeVisible({ timeout: 6000 });
  await expect(page.getByRole("status").filter({ hasText: "正在查询" })).toBeAttached({ timeout: 8000 });
  await noHorizontalOverflow(page);
  expect(await unnamedControls(page)).toEqual([]);
  expect(await smallTargets(page)).toEqual([]);
  await shot(page, "requests-loading", "light", 1440, "slow");
  await page.setViewportSize({ width: 390, height: 900 });
  await noHorizontalOverflow(page);
});

for (const width of [1280, 1440]) {
  for (const st of ["selected-limited", "egress", "paged", "legacy-filters"]) {
    test(`the table does not scroll sideways: ${st} at ${width}`, async ({ page, context }) => {
      const def = STATES.find((x) => x.id === st)!;
      const s = await start(page, context, def.scenario);
      await page.setViewportSize({ width, height: 900 });
      await visit(s, def.hash);
      await waitContent(page, "requests");
      await def.ready(page);
      const sizes = await page.locator(".table-wrap").evaluateAll((els) => els.map((e) => ({ scroll: e.scrollWidth, client: e.clientWidth })));
      expect(sizes.length).toBeGreaterThan(0);
      for (const z of sizes) expect(z.scroll, `scrollWidth ${z.scroll} > clientWidth ${z.client}`).toBeLessThanOrEqual(z.client);
    });
  }
}
