// 大正文（ADR-0033 工作包 4 的控制台一半）：详情只给头一段，「加载全部正文」再取，渐进地排，复制说清楚复制的是哪一部分，放大看一样，
// 展开整份不再取更多段也只写一行审计。在替身上：顺丰池第 3 行的请求是约 330 KB 的 JSON（出货单数组，带个人信息字段），应答是约 220 KB 的文字；
// 分段由真的遮罩算好放在 fixtures 里（internal/opsconsole/application/stubfixtures_test.go 核对）。2 MiB 的真实数字在 tests/real/13-bodies-big.real.ts。
// 截图：requests-bodies-big-…（头一段、加载全部正文之后、放大看）。
import { expect, test, type Page } from "@playwright/test";
import fs from "node:fs";
import { expectClean, log, lowContrastText, noHorizontalOverflow, shot, shotViewport, smallTargets, start, unnamedControls, visit, waitContent } from "./helpers";

const detail = (page: Page) => page.getByRole("complementary", { name: "请求详情" });
const bodies = (page: Page) => detail(page).locator("section.bodies");
const block = (page: Page, side: "req" | "resp") => bodies(page).locator(`[data-block="${side}"]`);
async function open(page: Page, pool = "sfintl", index = 3) {
  if (page.viewportSize()?.width === 1280) await page.setViewportSize({ width: 1440, height: 900 });
  await visit({ page } as never, `/requests?pool=${pool}`);
  await waitContent(page, "requests");
  await page.locator(`[data-row-index="${index}"] .req-pick`).click();
  await expect(detail(page).locator(".verdict")).toBeVisible();
  await expect(bodies(page)).not.toHaveAttribute("data-state", "loading");
}
const shotBodies = async (page: Page, name: string, scheme: string, width: number) => {
  await bodies(page).evaluate((e) => e.scrollIntoView({ block: "start" }));
  await shot(page, name, scheme, width, "normal");
};

const FIX = JSON.parse(fs.readFileSync(new URL("./stub/fixtures.json", import.meta.url), "utf8")).request_bodies;
const ID = "7a1d3b2f-9e4c-4f8b-8d26-3c8e5fab0004";
const reqCase = FIX.cases[ID].req;
const reqPart = FIX.parts[`${ID}:req`];
const marks = /[]/g;

test("the default answer is the first part with the total; nothing of the rest, and the stub's numbers are the back end's", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await open(page);
  const raw = await page.evaluate(async () => (await fetch("/ops/v1/requests/detail?pool=sfintl&ts=2026-12-09T07:57:10Z&req_id=7a1d3b2f-9e4c-4f8b-8d26-3c8e5fab0004")).text());
  const side = JSON.parse(raw).req;
  expect(side.body_more).toBe(true);
  expect(side.body_shown).toBeLessThanOrEqual(102400);
  expect(side.body_total).toBeGreaterThan(300_000);
  expect(raw.length).toBeLessThan(2 * 102400 + 20_000); // 两个方向各一头段加头，不是整份
  expect(raw).not.toContain("SHP-00001049"); // 最后一个出货单不在头一段里
  await expectClean(s);
});

test("the page shows the first part, says how much there is, copies only what is shown and says so", async ({ page, context }) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await start(page, context, "normal");
  await open(page);
  const req = block(page, "req");
  const line = req.locator(".bd-partline");
  await expect(line).toContainText(/正文共 \d+(\.\d+)? KB，现在只加载了前 100 KB（仍是遮住的）/);
  await expect(line).toHaveAttribute("data-partial", "true");
  await expect(line.getByRole("button", { name: "加载全部正文" })).toBeVisible();
  await expect(req.locator(".bd-maskline")).toContainText("整份正文里有");
  await expect(req.locator("pre.bd-view")).not.toContainText("SHP-00001049");
  const shown = await req.locator("pre.bd-view").innerText();
  // 复制：只是显示的这一部分，按钮和旁边的话都这么说
  const copy = req.getByRole("button", { name: /^复制已加载的前 100 KB$/ });
  await expect(copy).toBeVisible();
  await expect(req).toContainText("复制的只是已加载的这一部分");
  await copy.click();
  const copied = await page.evaluate(() => navigator.clipboard.readText());
  expect(copied.length).toBeGreaterThan(10_000);
  expect(copied).not.toContain("SHP-00001049");
  expect(copied).not.toMatch(marks);
  expect(copied.length).toBeGreaterThanOrEqual(shown.length * 0.9); // 渐进地排：DOM 里的可能少于复制的，复制的是已取到的全部文字
  // 头的列表「可能不完整」的那一句：这个请求的头正好 500 个字符，是 syslog 一路的上限
  await expect(req.locator(".bd-headers-note")).toContainText("可能没有记下来");
  await shotBodies(page, "requests-bodies-big", "light", 1440);
});

test("the note about headers that may be cut appears only when the stored headers sit on the limit", async ({ page, context }) => {
  await start(page, context, "normal");
  await open(page, "wanbexpress", 0);
  await expect(block(page, "req").locator('[data-header="content-type"]')).toBeVisible();
  await expect(bodies(page).locator(".bd-headers-note")).toHaveCount(0);
});

test("show all: asks for the rest once (masked), the line says it is all shown, copy then copies all of it", async ({ page, context }) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  const s = await start(page, context, "normal");
  await open(page);
  const req = block(page, "req");
  await req.getByRole("button", { name: "加载全部正文" }).click();
  await expect(req.locator(".bd-partline")).toContainText("已全部加载");
  await expect(req.locator(".bd-partline")).toHaveAttribute("data-partial", "false");
  await expect(req.getByRole("button", { name: "加载全部正文" })).toHaveCount(0);
  const calls = (await log(s)).filter((r) => r.path === "/v1/requests/body");
  expect(calls).toHaveLength(1);
  expect(calls[0].query).toMatchObject({ pool: "sfintl", req_id: ID, side: "req", offset: String(reqPart.next), limit: String(8 << 20) });
  // 没有请求展开（审计）
  expect((await log(s)).filter((r) => r.path === "/v1/requests/body/reveal")).toHaveLength(0);
  const copy = req.getByRole("button", { name: "复制请求正文" });
  await copy.click();
  const copied = await page.evaluate(() => navigator.clipboard.readText());
  expect(copied).toContain("SHP-00001049");
  expect(copied).not.toMatch(marks);
  for (const secret of ["person1049@mail-example.test", "Recipient Number 1049", "4155" + "0001049"]) expect(copied).not.toContain(secret); // 全部显示还是遮过的
  expect(copied).toContain("415****1049"); // 最后一个出货单的电话：遮过的样子
  expect(reqCase.masked_count).toBeGreaterThan(1000);
  await expect(req.getByText("复制的只是已加载的这一部分")).toHaveCount(0);
  await expect(req.locator(".bd-partline")).toContainText("已全部加载（仍是遮住的）");
  await expectClean(s);
});

test("rendering is progressive: the first lines at once, the rest as the region is scrolled; nothing is lost", async ({ page, context }) => {
  await start(page, context, "normal");
  await open(page);
  const req = block(page, "req");
  await req.getByRole("button", { name: "加载全部正文" }).click();
  await expect(req.locator(".bd-partline")).toContainText("已全部加载");
  const region = req.getByRole("region", { name: "请求正文" });
  await expect(region.locator(".bd-sentinel")).toHaveCount(1); // 还有行没排
  const domBefore = await region.locator("mark.bd-mask").count();
  expect(domBefore).toBeGreaterThan(100);
  await expect
    .poll(async () => {
      await region.evaluate((e) => (e.scrollTop = e.scrollHeight));
      return region.locator(".bd-sentinel").count();
    }, { timeout: 15000 })
    .toBe(0);
  await expect(region).toContainText("SHP-00001049");
  expect(await region.locator("mark.bd-mask").count()).toBeGreaterThan(domBefore);
});

test("the wide view shows the same parts, and 加载全部正文 in it fills the block behind too", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await open(page);
  await block(page, "req").getByRole("button", { name: "放大看" }).click();
  const dialog = page.getByRole("dialog", { name: "请求：请求头与正文" });
  await expect(dialog.locator(".bd-partline")).toContainText("现在只加载了前 100 KB（仍是遮住的）");
  await expect(dialog.getByRole("button", { name: "加载全部正文" })).toBeInViewport();
  await shotViewport(page, "requests-bodies-big-wide", "light", 1440, "normal");
  await dialog.getByRole("button", { name: "加载全部正文" }).click();
  await expect(dialog.locator(".bd-partline")).toContainText("已全部加载");
  await page.keyboard.press("Escape");
  await expect(block(page, "req").locator(".bd-partline")).toContainText("已全部加载"); // 同一份状态
  expect((await log(s)).filter((r) => r.path === "/v1/requests/body")).toHaveLength(1);
});

test("keyboard: the button is reachable and Enter loads the rest; the focus stays on a control", async ({ page, context }) => {
  await start(page, context, "normal");
  await open(page);
  const button = block(page, "req").getByRole("button", { name: "加载全部正文" });
  await button.focus();
  await expect(button).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(block(page, "req").locator(".bd-partline")).toContainText("已全部加载");
  // 长正文的区域可以聚焦、能用键盘滚
  const region = block(page, "req").getByRole("region", { name: "请求正文" });
  await region.focus();
  await page.keyboard.press("End");
  await expect.poll(() => region.evaluate((e) => e.scrollTop)).toBeGreaterThan(100);
});

test("reveal of a big body gives the whole text once; no part is fetched afterwards and there is one audit line", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await open(page);
  const req = block(page, "req");
  await req.getByRole("button", { name: "显示完整" }).click();
  await expect(req.getByText("已显示完整，已记入修改记录")).toBeVisible();
  await expect(req.locator(".bd-partline")).toContainText("已全部加载（整份，没遮）");
  await expect(req.getByRole("region", { name: "请求正文" })).toContainText("Recipient Number 0");
  await expect(req.getByRole("button", { name: "加载全部正文" })).toHaveCount(0);
  const l = await log(s);
  expect(l.filter((r) => r.path === "/v1/requests/body")).toHaveLength(0);
  expect(l.filter((r) => r.path === "/v1/requests/body/reveal")).toHaveLength(1);
  // 展开之后再点「放大看」、复制：不再有请求
  await req.getByRole("button", { name: "放大看" }).click();
  await page.keyboard.press("Escape");
  expect((await log(s)).filter((r) => r.path === "/v1/requests/body/reveal")).toHaveLength(1);
});

test("a viewer has no way to the parts: no button, and a hand-made request is 403", async ({ page, context }) => {
  await start(page, context, "viewer");
  await open(page);
  await expect(bodies(page).getByRole("button", { name: /加载全部正文|显示完整|放大看/ })).toHaveCount(0);
  const r = await page.evaluate(async () => {
    const x = await fetch("/ops/v1/requests/body?pool=sfintl&ts=2026-12-09T07:57:10Z&req_id=7a1d3b2f-9e4c-4f8b-8d26-3c8e5fab0004&side=req");
    return { status: x.status, text: await x.text() };
  });
  expect(r.status).toBe(403);
  expect(r.text).not.toContain("SHP-");
});

for (const width of [1440, 390]) {
  for (const scheme of ["light", "dark"] as const) {
    for (const state of ["first part", "all shown"] as const) {
      test(`big body, ${state}, at ${width} ${scheme}`, async ({ page, context }) => {
        const s = await start(page, context, "normal");
        await page.setViewportSize({ width, height: 900 });
        await page.emulateMedia({ colorScheme: scheme });
        await open(page);
        if (state === "all shown") {
          await block(page, "req").getByRole("button", { name: "加载全部正文" }).click();
          await expect(block(page, "req").locator(".bd-partline")).toContainText("已全部加载");
        }
        await expectClean(s);
        await noHorizontalOverflow(page);
        expect(await unnamedControls(page), "controls without an accessible name").toEqual([]);
        expect(await smallTargets(page), "targets smaller than 24x24").toEqual([]);
        expect(await lowContrastText(page), "text below 4.5:1").toEqual([]);
        if (state === "all shown" && scheme === "light") await shotBodies(page, "requests-bodies-big-all", scheme, width);
        if (state === "first part" && scheme === "light" && width === 390) await shotBodies(page, "requests-bodies-big", scheme, width);
      });
    }
  }
}
