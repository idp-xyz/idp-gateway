// LCP、CLS、INP 各量一次并打印出来（AGENTS.md：适用时要量）。对着替身后端、本机的 chromium，数字只说明没有明显的退化，不是线上的数。
// 阈值用 Web Vitals 的「好」线：LCP 2500 ms、CLS 0.1、INP 200 ms。
import { expect, test } from "@playwright/test";
import { start, visit, waitContent } from "./helpers";

// 总览与限流与封禁各量一次（ADR-0032 工作包 1 的要求）；请求页（工作包 2）量打开、点一行选中、再按一个键。
const VIEWS = [
  // 总览在四种屏幕上量：顶栏的结论、收成一行的池、图下面的流量都是读到了才有的，最容易把别的往下推
  { id: "overview", hash: "/overview", action: "立即刷新", size: [1280, 720], scenario: "normal" },
  { id: "overview", hash: "/overview", action: "立即刷新", size: [1366, 768], scenario: "lull" },
  { id: "overview", hash: "/overview", action: "立即刷新", size: [2560, 1305], scenario: "normal" },
  { id: "overview", hash: "/overview", action: "立即刷新", size: [390, 844], scenario: "lull" },
  { id: "limits-blocks", hash: "/limits?pool=ingress&tab=blocks", action: "tab:额度规则", size: [1280, 720], scenario: "normal" },
  { id: "requests", hash: "/requests?pool=ingress", action: "row:", size: [1280, 720], scenario: "normal" },
  // 行很多的表：翻一页要快，后读到的（下一批记录、名单、离限额最近）不把表往下推
  { id: "changes", hash: "/changes", action: "下一页", size: [1440, 900], scenario: "many" },
  { id: "callers", hash: "/callers?pool=ingress", action: "下一页", size: [1440, 900], scenario: "many" },
  { id: "limits-blocks", hash: "/limits?pool=ingress&tab=blocks", action: "下一页", size: [390, 844], scenario: "many" },
  // 应用读到了才有表单和右边的说明
  { id: "onboard", hash: "/callers/onboard?pool=ingress", action: "查询", size: [1366, 768], scenario: "normal" },
  // 二十个接口的勾一次全换；最近调过的次数后读到，不把表往下推
  { id: "access", hash: "/callers/access?pool=ingress&app=orders", action: "清空", size: [1440, 900], scenario: "many" },
] as const;
for (const { id, hash, action, size: [width, height], scenario } of VIEWS) {
  test(`web vitals on ${id}, ${width} wide, ${scenario}`, async ({ page, context }) => {
    await page.addInitScript(() => {
      const w = window as unknown as { __v: { lcp: number; cls: number; inp: number } };
      w.__v = { lcp: 0, cls: 0, inp: 0 };
      new PerformanceObserver((l) => l.getEntries().forEach((e) => (w.__v.lcp = e.startTime))).observe({ type: "largest-contentful-paint", buffered: true });
      new PerformanceObserver((l) => l.getEntries().forEach((e) => { const s = e as PerformanceEntry & { hadRecentInput: boolean; value: number }; if (!s.hadRecentInput) w.__v.cls += s.value; })).observe({ type: "layout-shift", buffered: true });
      new PerformanceObserver((l) => l.getEntries().forEach((e) => { if ((e as PerformanceEventTiming).interactionId) w.__v.inp = Math.max(w.__v.inp, e.duration); })).observe({ type: "event", durationThreshold: 16, buffered: true } as PerformanceObserverInit);
    });
    const s = await start(page, context, scenario);
    await page.setViewportSize({ width, height });
    await visit(s, hash);
    await waitContent(page, id);
    // 互动：点一下主要的按钮，再按一个键
    if (action.startsWith("tab:")) await page.getByRole("tab", { name: action.slice(4) }).click();
    else if (action === "row:") await page.locator(".req-pick").first().click(); // 选一行：详情出现
    else await page.getByRole("button", { name: action, exact: true }).click();
    await page.waitForLoadState("networkidle");
    await page.keyboard.press("Tab");
    await page.waitForTimeout(300);
    const v = await page.evaluate(() => (window as unknown as { __v: { lcp: number; cls: number; inp: number } }).__v);
    console.log(`vitals ${id} ${width} ${scenario}: LCP ${v.lcp.toFixed(0)} ms, CLS ${v.cls.toFixed(4)}, INP ${v.inp.toFixed(0)} ms`);
    expect(v.lcp, "LCP").toBeGreaterThan(0);
    expect(v.lcp, "LCP").toBeLessThan(2500);
    expect(v.cls, "CLS").toBeLessThan(0.1);
    expect(v.inp, "INP").toBeLessThan(200);
  });
}
