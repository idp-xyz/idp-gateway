// 每一页、每个标签、规则表单页（helpers.ts 的 PAGES）都要过的一组断言（ADR-0032 决策 13）：两个宽度 × 浅色与深色，对着「正常」情形；
// 另有「空」「几乎没有流量」「查看者」三种情形各跑一遍（宽度 1440 与 390 的溢出与 CSP 照样量）。
import { expect, test } from "@playwright/test";
import { PAGES, expectClean, lowContrastText, noHorizontalOverflow, shot, shotViewport, smallTargets, start, unnamedControls, visit, waitContent, type Scenario } from "./helpers";

const WIDTHS = [1440, 390] as const;
const SCHEMES = ["light", "dark"] as const;

for (const scenario of ["normal", "empty", "quiet", "viewer"] as Scenario[]) {
  for (const p of PAGES) {
    for (const width of WIDTHS) {
      for (const scheme of SCHEMES) {
        // 正常情形四个组合都跑，其余情形只跑浅色（深色渲染与情形无关）。
        if (scenario !== "normal" && scheme === "dark") continue;
        test(`${scenario}: ${p.id} at ${width} ${scheme}`, async ({ page, context }) => {
          const s = await start(page, context, scenario);
          await page.setViewportSize({ width, height: 900 });
          await page.emulateMedia({ colorScheme: scheme });
          await visit(s, p.hash);
          await waitContent(page, p.id);

          // 没有 CSP 违例、没有控制台报错
          await expectClean(s);
          // 整页不横向溢出
          await noHorizontalOverflow(page);
          // 每个表单控件都有可访问的名字
          expect(await unnamedControls(page), "controls without an accessible name").toEqual([]);
          // 可点目标不小于 24×24
          expect(await smallTargets(page), "targets smaller than 24x24").toEqual([]);
          // 渲染出来的文字对比度不低于 4.5
          expect(await lowContrastText(page), "text below 4.5:1").toEqual([]);
          // 当前页在导航里有 aria-current（谁能用控制台在用户那一块里）
          if ("user" in p) await expect(page.locator('.side-user a[aria-current="page"]')).toHaveText(p.title);
          else await expect(page.locator('nav[aria-label="页面"] a[aria-current="page"]')).toHaveText(p.nav);
          await expect(page.getByRole("heading", { level: 1, name: p.title })).toBeVisible();
          await shot(page, p.id, scheme, width, scenario);
          if (scenario === "normal" && scheme === "light" && width === 1440) await shotViewport(page, p.id, scheme, width, scenario);
        });
      }
    }
  }
}
