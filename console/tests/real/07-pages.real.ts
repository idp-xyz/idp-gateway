// 通用断言照旧，对真的后端的每一个视图（每页、每个标签、规则表单的添加与修改）：没有 CSP 违例、没有 style 属性、没有控制台报错，
// 整页不横向溢出（1440 与 390 宽）、每个控件有名字、可点目标不小于 24×24、渲染出来的文字对比度不低于 4.5。操作员与查看者各走一遍。
import { expect, test } from "@playwright/test";
import { lowContrastText, noHorizontalOverflow, PAGES, smallTargets, unnamedControls, type PageId } from "../helpers";
import { begin, expectClean, visit, waitContent } from "./support";

for (const who of ["operator", "viewer"] as const) {
  for (const p of PAGES) {
    test(`${who}: ${p.id} is clean at 1440 and 390 wide`, async ({ page, context }) => {
      const s = await begin(page, context, who);
      await visit(s, p.hash);
      await waitContent(page, p.id as PageId);
      await expect(page.locator("main h1")).toContainText(p.title);
      if (p.nav) await expect(page.getByRole("navigation", { name: "页面" }).getByRole("link", { name: p.nav, exact: true })).toHaveAttribute("aria-current", "page");
      await noHorizontalOverflow(page);
      expect(await unnamedControls(page), "controls without a name").toEqual([]);
      expect(await smallTargets(page), "targets under 24x24").toEqual([]);
      expect(await lowContrastText(page), "text under 4.5:1").toEqual([]);
      await expectClean(s);
      await page.setViewportSize({ width: 390, height: 800 });
      await noHorizontalOverflow(page);
      await expectClean(s);
    });
  }
}

test("the old bookmarks land on the new pages against the real console", async ({ page, context }) => {
  const s = await begin(page, context);
  for (const [from, to] of [["#/blocks", /#\/limits\?.*tab=blocks/], ["#/limits", /#\/limits\?.*tab=rules/], ["#/egress", /#\/requests\?pool=wanbexpress/], ["#/audit?trace_id=abc", /#\/requests\?.*pool=wanbexpress.*q=abc|#\/requests\?.*q=abc.*pool=wanbexpress/]] as const) {
    await page.goto("about:blank"); // 只改 hash 不重新挂载，页面里的标签选择不跟着走（下一个用例单独记这一点）
    await page.goto(`/ops/${from}`);
    await expect(page).toHaveURL(to);
    await expect(page.locator("main h1")).toBeVisible();
  }
  await expectClean(s);
});
