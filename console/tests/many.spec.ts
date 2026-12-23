// 每张表都有很多行（替身的 many 情形）：翻页、排序、搜索、按时间段筛，都写在地址里；键盘能用，焦点不丢；
// 五个宽度下都不横向溢出，表头和翻页条跟着滚。短的数据下的样子由别的 spec 管。
import { expect, test, type Page } from "@playwright/test";
import { expectClean, log, lowContrastText, noHorizontalOverflow, smallTargets, start, tabTo, unnamedControls, visit, waitContent, type PageId } from "./helpers";
import { pageList } from "../src/table/Pager";

const text = (page: Page) => page.locator(".pager-text").first();
const next = (page: Page) => page.getByRole("button", { name: "下一页" }).first();
const prev = (page: Page) => page.getByRole("button", { name: "上一页" }).first();
async function open(page: Page, context: Parameters<typeof start>[1], hash: string, id: PageId, width = 1440, height = 900) {
  const s = await start(page, context, "many");
  await page.setViewportSize({ width, height });
  await visit(s, hash);
  await waitContent(page, id);
  return s;
}

test("which page numbers are written out: the ends, this one and its neighbours; a gap of one is not a gap", () => {
  expect(pageList(1, 1)).toEqual([1]);
  expect(pageList(1, 3)).toEqual([1, 2, 3]);
  expect(pageList(1, 12)).toEqual([1, 2, null, 12]);
  expect(pageList(3, 12)).toEqual([1, 2, 3, 4, null, 12]);
  expect(pageList(4, 12)).toEqual([1, 2, 3, 4, 5, null, 12]);
  expect(pageList(6, 12)).toEqual([1, null, 5, 6, 7, null, 12]);
  expect(pageList(12, 12)).toEqual([1, null, 11, 12]);
});

test("blocks: next, a page number, the page size and the end; the address keeps the page over a reload; focus stays on the button", async ({ page, context }) => {
  const s = await open(page, context, "/limits?pool=ingress&tab=blocks", "limits-blocks");
  const rows = page.locator("table.blocks tbody tr");
  await expect(rows).toHaveCount(10);
  await expect(text(page)).toHaveText("第 1–10 条，共 120 条");
  await expect(prev(page)).toHaveAttribute("aria-disabled", "true");
  const first = await rows.first().innerText();
  await next(page).focus();
  await page.keyboard.press("Enter");
  await expect(text(page)).toHaveText("第 11–20 条，共 120 条");
  await expect(next(page)).toBeFocused();
  await expect(page.getByRole("status").filter({ hasText: "第 2 页，共 12 页" })).toHaveCount(1);
  expect(await rows.first().innerText()).not.toBe(first);
  await expect(page).toHaveURL(/page=2/);
  await page.reload();
  await expect(text(page)).toHaveText("第 11–20 条，共 120 条");
  await page.getByRole("button", { name: "第 12 页" }).click();
  await expect(text(page)).toHaveText("第 111–120 条，共 120 条");
  await expect(page.getByRole("button", { name: "第 12 页" })).toHaveAttribute("aria-current", "page");
  await expect(next(page)).toHaveAttribute("aria-disabled", "true");
  await next(page).press("Enter"); // 到头了再按没有反应，也不报错
  await expect(text(page)).toHaveText("第 111–120 条，共 120 条");
  // 换每页条数：眼前的第一条还在这一页里
  await page.getByLabel("每页", { exact: true }).selectOption("50");
  await expect(text(page)).toHaveText("第 101–120 条，共 120 条");
  await expect(page).toHaveURL(/size=50/);
  await expectClean(s);
});

test("blocks: search, state and time narrow the same table, go back to page 1, and can be cleared in one click when nothing is left", async ({ page, context }) => {
  const s = await open(page, context, "/limits?pool=ingress&tab=blocks&page=5", "limits-blocks");
  await expect(text(page)).toHaveText("第 41–50 条，共 120 条");
  await page.getByRole("button", { name: "已过期", exact: true }).click();
  await expect(text(page)).toHaveText("第 1–10 条，共 24 条");
  await expect(page).not.toHaveURL(/page=/);
  await page.getByRole("button", { name: "全部", exact: true }).click();
  const at = page.getByRole("group", { name: "封禁时间", exact: true });
  await at.getByRole("radio", { name: "7 天" }).check();
  await expect(page).toHaveURL(/range=7d/);
  const count = async () => Number((await page.locator('[data-count="all"]').innerText()).replace(/\D/g, ""));
  expect(await count()).toBe(16); // 每 11 小时一条：7 天里 16 条
  // 自定义：只填开始就是从那时到现在；填反了写在那一格下面，表不动
  await at.getByRole("radio", { name: "自定义" }).check();
  const from = page.getByLabel("开始（本地时间）");
  const to = page.getByLabel("结束（本地时间）");
  await expect(from).not.toHaveValue("");
  await to.fill("2020-01-01T00:00");
  await page.getByRole("button", { name: "应用" }).click();
  await expect(page.getByRole("alert").filter({ hasText: "结束时间要晚于开始时间" })).toBeVisible();
  await expect(to).toHaveAttribute("aria-invalid", "true");
  await expect(to).toBeFocused();
  expect(await count()).toBe(16);
  await page.getByRole("button", { name: "昨天" }).click();
  await expect(from).toHaveValue(/T00:00$/);
  await expect(page).toHaveURL(/range=custom/);
  await expect.poll(count).toBeLessThan(5);
  // 一条也没有：说是筛没的，一按就回来
  await page.getByLabel("搜索", { exact: true }).fill("没有这个东西");
  await expect(page.locator("table.blocks")).toHaveCount(0);
  await page.getByRole("button", { name: "去掉筛选条件" }).click();
  await expect(text(page)).toHaveText("第 1–10 条，共 120 条");
  await expect(page.getByLabel("搜索", { exact: true })).toHaveValue("");
  await expect(page).not.toHaveURL(/range=|q=/);
  await expectClean(s);
});

test("changes: 730 things over 60 days, page by page across the reads; the custom range is asked of the server", async ({ page, context }) => {
  const s = await open(page, context, "/changes", "changes");
  await expect(text(page)).toHaveText("第 1–50 条，共 730 条");
  await page.getByRole("button", { name: "第 15 页" }).click();
  await expect(text(page)).toHaveText("第 701–730 条，共 730 条");
  // 一次读 500 条，读了两次，第二次接着第一次的那一刻
  const reads = (await log(s)).filter((r) => r.path === "/v1/changes").map((r) => r.query);
  expect(reads.map((q) => q.offset ?? "0")).toEqual(["0", "500"]);
  expect(reads[1].until).toBeTruthy();
  await page.getByRole("radio", { name: "7 天" }).check();
  await expect.poll(async () => (await log(s)).filter((r) => r.path === "/v1/changes").at(-1)?.query.since).toBeTruthy();
  await expect(text(page)).toHaveText(/^第 1–50 条，共 8[45] 条$/);
  // 往前一段：上一个 7 天，条数差不多，一件也不重
  const days = () => page.locator("tr.event time").evaluateAll((els) => els.map((e) => e.getAttribute("datetime")!));
  const recent = await days();
  await page.getByRole("button", { name: "往前一段" }).click();
  await expect(page).toHaveURL(/range=custom/);
  await expect.poll(async () => (await days())[0] !== recent[0]).toBe(true);
  const older = await days();
  expect(Date.parse(older[0])).toBeLessThan(Date.now() - 7 * 86400_000 + 60_000);
  expect(older.filter((t) => recent.includes(t))).toEqual([]);
  await expectClean(s);
});

test("sorting is said, kept in the address, and works on every table that has it", async ({ page, context }) => {
  const s = await open(page, context, "/limits?pool=wanbexpress&tab=egress", "limits-egress");
  const head = page.getByRole("columnheader", { name: "名字" });
  await head.getByRole("button").click();
  await expect(head).toHaveAttribute("aria-sort", "ascending");
  await expect(page.locator("tbody tr").first()).toContainText("acct-000");
  await expect(page.getByRole("status").filter({ hasText: "按名字排，从 A 到 Z" })).toHaveCount(1);
  await head.getByRole("button").click();
  await expect(head).toHaveAttribute("aria-sort", "descending");
  await expect(page.locator("tbody tr").first()).toContainText("operation019");
  await expect(page).toHaveURL(/sort=name/);
  await page.reload();
  await expect(head).toHaveAttribute("aria-sort", "descending");
  // 只有正在排的那一列有 aria-sort
  await expect(page.locator("th[aria-sort]")).toHaveCount(1);
  await expectClean(s);
});

test("pool: the history and the routes page on their own, and each keeps its own place in the address", async ({ page, context }) => {
  const s = await open(page, context, "/pool?pool=ingress", "pool");
  const history = page.locator("[data-block=history]");
  const routes = page.locator("[data-block=routes]");
  await expect(history.locator(".pager-text")).toContainText("共 120 条");
  await expect(routes.locator(".pager-text")).toContainText("共 80 条");
  await history.getByRole("button", { name: "下一页" }).click();
  await expect(history.locator(".pager-text")).toContainText("第 11–20 条");
  await expect(routes.locator(".pager-text")).toContainText("第 1–");
  await routes.getByRole("button", { name: "下一页" }).click();
  await expect(page).toHaveURL(/[?&]page=2/);
  await expect(page).toHaveURL(/routes_page=2/);
  await routes.getByLabel("搜索", { exact: true }).fill("route-07");
  await expect(routes.locator("tbody tr")).toHaveCount(10);
  await expect(history.locator(".pager-text")).toContainText("第 11–20 条");
  await expectClean(s);
});

test("roles: search and pages for a long list", async ({ page, context }) => {
  await open(page, context, "/roles", "roles");
  await expect(text(page)).toContainText("共 40");
  await page.getByLabel("搜索", { exact: true }).fill("person-01");
  await expect(page.locator("table.roles").first().locator("tbody tr")).toHaveCount(10);
});

test("wide: the column heads and the pager stay in view while the rows scroll; narrow: neither covers the rows", async ({ page, context }) => {
  await open(page, context, "/changes", "changes");
  const pager = page.locator(".pager");
  await expect(pager).toBeInViewport({ ratio: 1 });
  await page.evaluate(() => window.scrollTo(0, 1200));
  await expect(pager).toBeInViewport({ ratio: 1 });
  const top = await page.locator("table.events thead th").first().evaluate((e) => e.getBoundingClientRect().top);
  const bar = await page.locator(".topbar").evaluate((e) => e.getBoundingClientRect().bottom);
  expect(Math.abs(top - bar)).toBeLessThan(2);
  // 键盘走到的那个控件不会藏在表头或翻页条后面
  const links = page.locator("tr.event").nth(30).getByRole("button", { name: "原始记录" });
  await links.focus();
  const [l, p] = [(await links.boundingBox())!, (await pager.boundingBox())!];
  expect(l.y + l.height).toBeLessThanOrEqual(p.y + 1);
  // 翻页之后从表头开始看
  await next(page).click();
  await expect(text(page)).toHaveText("第 51–100 条，共 730 条");
  await expect(page.locator("tr.event").first()).toBeInViewport();
  await page.setViewportSize({ width: 390, height: 844 });
  await expect(pager).not.toBeInViewport();
});

test("phone: columns fold under the first one with their names, sorting is a select, and the pager says the page", async ({ page, context }) => {
  const s = await open(page, context, "/callers?pool=ingress", "callers", 390, 844);
  const row = page.locator("table.callers tbody tr").first();
  await expect(row.locator("td")).toHaveCount(2);
  await expect(row.locator(".folded")).toContainText("被拦下");
  await page.getByLabel("调用方的排序").selectOption({ label: "出错，比例低的在前" });
  await expect(page).toHaveURL(/sort=errors&dir=up/);
  const n = (await page.locator("table.callers .folded-item", { hasText: "出错" }).allInnerTexts()).map((t) => parseFloat(t.replace(/^\D+/, "")));
  expect(n.length).toBeGreaterThan(5);
  expect(n).toEqual([...n].sort((a, b) => a - b));
  await expect(page.locator(".pager-now")).toBeVisible();
  await expect(page.locator(".pager-pages")).toBeHidden();
  await expectClean(s);
});

test("keyboard only: from the search box through the range to the pager, and the page turns", async ({ page, context }) => {
  await open(page, context, "/limits?pool=ingress&tab=blocks", "limits-blocks");
  await tabTo(page, page.getByLabel("搜索", { exact: true }));
  await page.keyboard.type("caller");
  await expect(text(page)).toContainText("共 90 条");
  await tabTo(page, page.getByRole("group", { name: "封禁时间", exact: true }).getByRole("radio", { name: "不限" }));
  await page.keyboard.press("ArrowRight");
  await page.keyboard.press("ArrowRight");
  await page.keyboard.press("ArrowRight");
  await expect(page).toHaveURL(/range=30d/);
  await tabTo(page, next(page));
  await page.keyboard.press("Space");
  await expect(text(page)).toContainText("第 11–20 条");
});

const VIEWS: { id: PageId; hash: string }[] = [
  { id: "limits-blocks", hash: "/limits?pool=ingress&tab=blocks&range=custom&since=2026-01-01T00:00" },
  { id: "limits-rules", hash: "/limits?pool=ingress&tab=rules" },
  { id: "limits-egress", hash: "/limits?pool=wanbexpress&tab=egress" },
  { id: "changes", hash: "/changes?range=custom&since=2026-01-01T00:00" },
  { id: "requests", hash: "/requests?pool=ingress" },
  { id: "callers", hash: "/callers?pool=ingress" },
  { id: "pool", hash: "/pool?pool=ingress" },
  { id: "roles", hash: "/roles" },
  { id: "overview", hash: "/overview?view=table" },
];
for (const v of VIEWS) {
  for (const scheme of ["light", "dark"] as const) {
    test(`${v.id} with many rows, ${scheme}: nothing overflows from 390 to 2560, names, targets and contrast hold`, async ({ page, context }) => {
      await page.emulateMedia({ colorScheme: scheme, reducedMotion: "reduce" });
      const s = await open(page, context, v.hash, v.id, 390, 844);
      for (const [width, height] of [[390, 844], [1280, 800], [1440, 900], [1920, 1080], [2560, 1305]]) {
        await page.setViewportSize({ width, height });
        await page.evaluate(() => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done))));
        await noHorizontalOverflow(page);
        for (const z of await page.locator(".table-wrap").evaluateAll((els) => els.map((e) => e.scrollWidth - e.clientWidth))) expect(z, `a table is wider than its frame at ${width}`).toBeLessThanOrEqual(0);
        expect(await smallTargets(page), `at ${width}`).toEqual([]);
        expect(await lowContrastText(page), `at ${width}`).toEqual([]);
      }
      expect(await unnamedControls(page)).toEqual([]);
      await expectClean(s);
    });
  }
}
