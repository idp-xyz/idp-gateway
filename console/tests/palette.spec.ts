// 搜索或执行操作（Ctrl K）：打开、找、去；输入法选字的回车不算；查看者没有写的项；它自己从不发写请求。
import { expect, test, type Page } from "@playwright/test";
import { expectClean, lowContrastText, noHorizontalOverflow, posts, start, unnamedControls, visit, waitContent } from "./helpers";

const box = (page: Page) => page.getByRole("combobox", { name: "搜索或执行操作" });
const options = (page: Page) => page.getByRole("dialog").getByRole("option");

test("Ctrl+K from any page: type a name, Enter goes to it on the map; Escape gives the focus back", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/changes");
  await waitContent(page, "changes");
  await page.getByRole("button", { name: /搜索或执行操作/ }).focus();
  await page.keyboard.press("Control+k");
  await expect(box(page)).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(page.getByRole("dialog")).toHaveCount(0);
  await expect(page.getByRole("button", { name: /搜索或执行操作/ })).toBeFocused();
  await page.keyboard.press("Control+k");
  await page.keyboard.type("acme");
  await expect(options(page).filter({ hasText: "Acme 物流对账" }).first()).toHaveAttribute("aria-selected", "true");
  const active = await box(page).getAttribute("aria-activedescendant");
  await expect(page.locator(`#${active}`)).toHaveAttribute("aria-selected", "true");
  await page.keyboard.press("Enter");
  await expect(page.getByRole("heading", { level: 1, name: "总览" })).toBeVisible();
  await expect(page.getByRole("complementary", { name: "详情" })).toContainText("Acme 物流对账");
  await expect(page.getByRole("dialog")).toHaveCount(0);
  expect(await posts(s)).toEqual([]);
  await expectClean(s);
});

test("an action takes you to its form, filled in; anything typed can be searched in the requests", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/overview");
  await waitContent(page, "overview");
  await page.getByRole("button", { name: /搜索或执行操作/ }).click();
  await expect(page.getByRole("group", { name: "操作" }).getByRole("option")).toHaveText([/封禁调用方或租户…/, /给客户开接口、关接口…/, /添加额度规则…/, /停用承运商账户或操作…/]);
  await box(page).fill("封禁 acme");
  await options(page).filter({ hasText: "封禁 Acme 物流对账…" }).click();
  await expect(page.getByRole("heading", { level: 1, name: "限流与封禁" })).toBeVisible();
  await expect(page.getByRole("tab", { name: "封禁" })).toHaveAttribute("aria-selected", "true");
  await expect(page.locator('input[value="b41f0d2c-5e6a-4c11-8f93-0a7d6c2e9b15"]')).toHaveCount(1);
  await page.keyboard.press("Control+k");
  await box(page).fill("4bf92f3577b34da6");
  await options(page).filter({ hasText: "ingress" }).click();
  await expect(page.getByRole("heading", { level: 1, name: "请求" })).toBeVisible();
  await expect(page.getByLabel("搜索", { exact: true })).toHaveValue("4bf92f3577b34da6");
  expect(await posts(s)).toEqual([]);
});

test("Enter while an input method is composing picks the word, it does not go anywhere; arrows wrap round", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/overview");
  await waitContent(page, "overview");
  await page.keyboard.press("Control+k");
  await box(page).fill("池");
  await box(page).evaluate((el) => el.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true, isComposing: true })));
  await expect(page.getByRole("dialog")).toBeVisible();
  expect(new URL(page.url()).hash).toBe("#/overview");
  await page.keyboard.press("ArrowUp");
  await expect(options(page).last()).toHaveAttribute("aria-selected", "true");
  await page.keyboard.press("ArrowDown");
  await expect(options(page).first()).toHaveAttribute("aria-selected", "true");
});

test("viewer: no item that writes; and it does not open over another dialog", async ({ page, context }) => {
  const v = await start(page, context, "viewer");
  await visit(v, "/overview");
  await waitContent(page, "overview");
  await page.keyboard.press("Control+k");
  await expect(page.getByRole("group", { name: "操作" })).toHaveCount(0);
  await box(page).fill("acme");
  await expect(options(page).filter({ hasText: "Acme 物流对账" }).first()).toBeVisible();
  await expect(options(page).filter({ hasText: /封禁|停用|添加/ })).toHaveCount(0);
  const other = await context.newPage();
  const s = await start(other, context, "normal");
  await visit(s, "/overview");
  await waitContent(other, "overview");
  await other.locator('[data-node^="caller:ingress"]').first().focus();
  await other.keyboard.press("b");
  await expect(other.getByRole("dialog")).toHaveCount(1);
  await other.keyboard.press("Control+k");
  await expect(other.getByRole("dialog")).toHaveCount(1);
});

for (const width of [1440, 390]) {
  for (const scheme of ["light", "dark"] as const) {
    test(`palette at ${width} ${scheme}: legible, named, fits`, async ({ page, context }) => {
      const s = await start(page, context, "normal");
      await page.setViewportSize({ width, height: 800 });
      await page.emulateMedia({ colorScheme: scheme });
      await visit(s, "/overview");
      await waitContent(page, "overview");
      await page.getByRole("button", { name: /搜索或执行操作/ }).click();
      await box(page).fill("a");
      await expect(options(page).first()).toBeVisible();
      expect(await lowContrastText(page)).toEqual([]);
      expect(await unnamedControls(page)).toEqual([]);
      await noHorizontalOverflow(page);
      const d = (await page.getByRole("dialog").boundingBox())!;
      expect(d.x).toBeGreaterThanOrEqual(0);
      expect(d.x + d.width).toBeLessThanOrEqual(width);
      expect(d.y + d.height).toBeLessThanOrEqual(800);
      await expectClean(s);
    });
  }
}
