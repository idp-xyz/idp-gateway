// 只用来测试的后端（池的 site.env 里的 TEST_BACKENDS）在名字旁边写「测试用」；别的后端没有这个标记。
// 固定数据里入口池的 billing（有流量）、standin（有请求行）、tracking（有路由和受众）是测试用的。
import { expect, test } from "@playwright/test";
import { expectClean, lowContrastText, settled, start, unnamedControls, visit } from "./helpers";

const MARK = "测试用";

test("the map, its panel and the table of backends mark the ones for testing, and only those", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/overview");
  await settled(page);
  const node = page.locator('[data-node="backend:ingress:billing"]');
  await expect(node.locator(".test-mark")).toHaveText(MARK);
  await expect(node).toHaveAccessibleName(/^后端 billing（测试用），/);
  await expect(page.locator(".n-backend .test-mark")).toHaveCount(1);
  await visit(s, "/overview?view=table");
  await settled(page);
  const row = page.locator('tr[data-backend="billing"]');
  await expect(row.locator(".test-mark")).toHaveText(MARK);
  // 标记不在链接里：链接的名字还是后端的名字
  await expect(row.getByRole("link", { name: "billing", exact: true })).toHaveAttribute("href", /backend=billing/);
  await expect(page.locator("tr[data-backend] .test-mark")).toHaveCount(1);
  await visit(s, "/overview?sel=backend:ingress:billing");
  await settled(page);
  await expect(page.getByRole("complementary", { name: "详情" }).locator(".insp-head .test-mark")).toHaveText(MARK);
  await visit(s, "/overview?sel=backend:ingress:orders");
  await settled(page);
  await expect(page.getByRole("complementary", { name: "详情" }).locator(".test-mark")).toHaveCount(0);
  expect(await lowContrastText(page)).toEqual([]);
  expect(await unnamedControls(page)).toEqual([]);
  await expectClean(s);
});

test("so do the requests, the routes, the onboarding form and the palette", async ({ page, context }) => {
  await page.setViewportSize({ width: 1920, height: 1080 });
  const s = await start(page, context, "normal");
  await visit(s, "/requests?pool=ingress&q=standin");
  await settled(page);
  const cell = page.getByRole("cell", { name: "standin（测试用）", exact: true });
  await expect(cell).toHaveCount(2);
  await page.getByRole("row").filter({ has: cell }).first().getByRole("button").first().click();
  await expect(page.locator(".fields")).toContainText("standin（测试用） · ");
  await visit(s, "/requests?pool=ingress&q=inventory");
  await settled(page);
  await expect(page.getByRole("cell", { name: "inventory", exact: true }).first()).toBeVisible();
  await visit(s, "/pool?pool=ingress&routes_q=tracking");
  await settled(page);
  const routes = page.locator("table.routes tbody tr");
  await expect(routes.locator(".test-mark")).toHaveCount(await routes.count());
  await visit(s, "/pool?pool=ingress&routes_q=orders");
  await settled(page);
  expect(await page.locator("table.routes tbody tr").count()).toBeGreaterThan(0);
  await expect(page.locator("table.routes .test-mark")).toHaveCount(0);
  await visit(s, "/callers/onboard?pool=ingress");
  await settled(page);
  await expect(page.getByRole("checkbox", { name: /^tracking 测试用/ })).toBeVisible();
  await expect(page.locator(".check-list .test-mark")).toHaveCount(1);
  await page.keyboard.press("Control+k");
  await page.getByRole("combobox", { name: "搜索或执行操作" }).fill("billing");
  await expect(page.getByRole("option", { name: /billing（测试用）/ })).toBeVisible();
  await expectClean(s);
});

test("on a phone, and with the text at twice the size, nothing is pushed out of its box", async ({ page, context }) => {
  await page.setViewportSize({ width: 320, height: 640 });
  const s = await start(page, context, "normal");
  for (const hash of ["/overview", "/callers/onboard?pool=ingress", "/pool?pool=ingress&routes_q=tracking"]) {
    await visit(s, hash);
    await settled(page);
    for (const zoom of ["", "200%"]) {
      await page.evaluate((z) => (document.documentElement.style.fontSize = z), zoom);
      const out = await page.locator(".test-mark").evaluateAll((els) => els.filter((e) => e.checkVisibility()).filter((e) => {
        const a = e.getBoundingClientRect();
        const b = e.closest(".node, td, .check, .insp-head")!.getBoundingClientRect();
        return a.right > b.right + 1 || a.left < b.left - 1;
      }).length);
      expect(out, `${hash} ${zoom}`).toBe(0);
    }
    await page.evaluate(() => (document.documentElement.style.fontSize = ""));
  }
  await expectClean(s);
});
