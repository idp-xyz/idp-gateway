// prefers-reduced-motion：要求减少动效时没有任何过渡和动画。
import { expect, test } from "@playwright/test";
import { start, visit, waitContent } from "./helpers";

test("reduced motion: no transition on controls, no animation on the skeleton", async ({ page, context }) => {
  await page.emulateMedia({ reducedMotion: "reduce" });
  const s = await start(page, context, "slow");
  await visit(s, "/overview");
  await expect(page.locator(".skeleton").first()).toBeVisible();
  const anim = await page.locator(".skeleton").first().evaluate((el) => getComputedStyle(el).animationName);
  expect(anim).toBe("none");
  await expect(page.locator("[aria-busy=true]")).toHaveCount(0, { timeout: 12_000 }); // 图上的细节一批批到，见 states.spec.ts
  const durations = await page.evaluate(() => Array.from(document.querySelectorAll("a, button, input, select, .seg, .tab")).map((e) => getComputedStyle(e).transitionDuration));
  expect(durations.length).toBeGreaterThan(5);
  for (const d of durations) expect(d).toBe("0s");
});

test("no preference: the same controls do have a short transition (so the test above can fail)", async ({ page, context }) => {
  await page.emulateMedia({ reducedMotion: "no-preference" });
  const s = await start(page, context, "normal");
  await visit(s, "/overview");
  await waitContent(page, "overview");
  const d = await page.getByRole("button", { name: "立即刷新" }).evaluate((el) => getComputedStyle(el).transitionDuration);
  expect(d).not.toBe("0s");
});
