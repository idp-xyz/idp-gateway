// 1280 与 1440 宽下，每一页、每个标签（正常情形的固定数据）没有任何一张表需要横向滚动：内容靠少几列、并成第二行小字放下，不靠缩小字。
// 窄屏（390）允许表在自己的框里滚动，那一档由 pages.spec.ts 量整页不溢出。
import { expect, test } from "@playwright/test";
import { PAGES, start, visit, waitContent } from "./helpers";

for (const width of [1280, 1440]) {
  for (const p of PAGES) {
    test(`no table scrolls sideways: ${p.id} at ${width}`, async ({ page, context }) => {
      const s = await start(page, context, "normal");
      await page.setViewportSize({ width, height: 900 });
      await visit(s, p.hash);
      await waitContent(page, p.id);
      const sizes = await page.locator(".table-wrap").evaluateAll((els) => els.map((e) => ({ scroll: e.scrollWidth, client: e.clientWidth })));
      // 规则表单页、接入客户、一件一件带着做的三页、帮助和修改记录（一件事一行的列表）没有表
      if (!["rule-new", "rule-edit", "changes", "onboard", "trouble", "stop", "publish", "help"].includes(p.id)) expect(sizes.length, "the page has at least one table").toBeGreaterThan(0);
      console.log(`tables ${p.id} @${width}: ${sizes.map((z) => `${z.scroll}/${z.client}`).join(" ")}`);
      for (const z of sizes) expect(z.scroll, `scrollWidth ${z.scroll} > clientWidth ${z.client}`).toBeLessThanOrEqual(z.client);
    });
  }
}
