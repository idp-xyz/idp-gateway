// 总览上的流量数字（ADR-0032 工作包 3 的页面）：四个数、每分钟请求量的图、后端表、调用最多的调用方；各种状态。
// 对着替身后端（tests/stub/stats.mjs）：它的数是造的，内部自洽；真的后端的同一批在 tests/real/05d-stats-page.real.ts。
import { expect, test, type Page } from "@playwright/test";
import { expectClean, lowContrastText, noHorizontalOverflow, shot, shotViewport, smallTargets, start, visit, waitContent, type Scenario } from "./helpers";

const kpi = (page: Page, id: string) => page.locator(`[data-kpi="${id}"]`);
// 纵轴的三个（或两个）刻度：都是整数、互不相同、从大到小
async function expectTicks(page: Page) {
  const labels = (await page.locator(".chart-y").first().locator("span").allInnerTexts()).map((t) => t.trim());
  expect(labels.length).toBeGreaterThanOrEqual(2);
  for (const l of labels) expect(l, "tick label is a whole number").toMatch(/^\d[\d,]*$/);
  expect(new Set(labels).size, `ticks ${labels}`).toBe(labels.length);
  const v = labels.map((l) => Number(l.replace(/,/g, "")));
  expect(v).toEqual([...v].sort((a, b) => b - a));
  expect(v.at(-1)).toBe(0);
}

const nums = (t: string) => Number(t.replace(/[^\d]/g, ""));

async function open(page: Page, context: Parameters<typeof start>[1], scenario: Scenario, hash = "/overview") {
  const s = await start(page, context, scenario);
  await page.setViewportSize({ width: 1440, height: 900 });
  await visit(s, hash);
  await waitContent(page, "overview");
  await expect(page.getByRole("heading", { name: "流量" })).toBeVisible();
  await expect(page.locator(".kpis")).toBeVisible();
  return s;
}

test("normal: four numbers, a chart with its table, the backends and the busiest callers - and they add up", async ({ page, context }) => {
  const s = await open(page, context, "normal", "/overview?view=table");
  // 请求数：有数；成功的比例注明按 HTTP 状态算；P95 只算转给后端的；被拦下的下面一行拆开
  const total = nums(await kpi(page, "requests").locator(".kpi-value").innerText());
  expect(total).toBeGreaterThan(1000);
  await expect(kpi(page, "success").locator(".kpi-value")).toHaveText(/^\d+(\.\d)?%$/);
  await expect(kpi(page, "success")).toContainText("按 HTTP 状态算");
  await expect(kpi(page, "p95").locator(".kpi-value")).toHaveText(/^\d[\d,]* ms$/);
  await expect(kpi(page, "p95")).toContainText("只算转给后端的请求");
  await expect(kpi(page, "blocked").locator(".kpi-sub").first()).toContainText("被限流");
  await expect(kpi(page, "blocked")).not.toContainText("RATE_LIMITED");
  // 几份加起来就是请求数，「被拦下」和右边那个大数是同一个数：不用另写一句为什么对不上
  await expect(kpi(page, "blocked").locator(".kpi-sub")).toHaveCount(1);
  const parts = await kpi(page, "requests").locator(".kpi-sub").innerText();
  expect(parts).toMatch(/^放行 [\d,]+，被拦下 [\d,]+，没匹配到路由 [\d,]+/);
  expect(parts.split("，").reduce((a, t) => a + nums(t), 0), parts).toBe(total);
  expect(nums(parts.split("，")[1])).toBe(nums(await kpi(page, "blocked").locator(".kpi-value").innerText()));
  // 「数据到 HH:MM，最近几分钟还会变」写一次，在标题那一行
  await expect(page.getByText(/数据到 \d\d:\d\d，最近几分钟还会变/)).toHaveCount(1);
  await expect(page.locator(".traffic-until")).toHaveText(/^数据到 \d\d:\d\d，最近几分钟还会变$/);
  // 图：每根柱有 <title>；柱子的数加起来是请求数；表格里同样的数
  const groups = page.locator("svg[data-chart=requests] g");
  // 范围向外取到整分钟：60 或 61 根
  expect([60, 61]).toContain(await groups.count());
  await expect(groups.first().locator("title")).toHaveCount(1);
  await page.locator("details.chart-table > summary").click();
  const rows = page.locator(".chart-table tbody tr");
  await expect(rows).toHaveCount(25); // 一页 25 行，每页换成 100 就一次看完
  await page.locator(".chart-table").getByLabel("每页", { exact: true }).selectOption("100");
  await expect.poll(() => rows.count()).toBeGreaterThan(25);
  expect([60, 61]).toContain(await rows.count());
  let sum = 0;
  for (const t of await rows.locator("td:nth-child(2)").allInnerTexts()) if (/^\d/.test(t)) sum += nums(t);
  expect(sum, "the table adds up to the request count").toBe(total);
  // 图例：成功、其余、还没定下来、没有数据
  const legend = page.getByRole("list", { name: "图例", exact: true });
  for (const w of ["成功", "其余", "还没定下来", "没有数据"]) await expect(legend).toContainText(w);
  // 最近几分钟用浅一号的样式
  expect(await page.locator("svg[data-chart=requests] .bar-pending").count()).toBeGreaterThan(5);
  expect(await page.locator("svg[data-chart=requests] .bar-gap").count()).toBe(0);
  // 后端表：三个池各自的后端，没走到后端的那一行用话说清楚；入口的后端名是去请求页的链接
  const backends = page.locator("section[aria-labelledby=backends-h] tbody tr");
  expect(await backends.count()).toBeGreaterThanOrEqual(5);
  await expect(page.locator('tr[data-backend=""]').first()).toContainText("没走到后端");
  await expect(page.getByRole("region", { name: "后端" }).getByText("没匹配到路由的（多半是 404）")).toHaveCount(1); // 是什么只在表上面说一遍
  await expect(page.getByRole("link", { name: "orders", exact: true })).toHaveAttribute("href", "#/requests?pool=ingress&backend=orders");
  // 调用方：前五个，按整小时统计，其余并进「其它」写一行；点一个去请求页
  await expect(page.getByRole("heading", { name: "调用最多的调用方" })).toBeVisible();
  await expect(page.locator("section[aria-labelledby=callers-h] tbody tr")).toHaveCount(5);
  await expect(page.locator("section[aria-labelledby=callers-h]")).toContainText("按整小时统计");
  await expect(page.locator(".callers-foot")).toContainText("其余调用方共");
  const first = page.locator("section[aria-labelledby=callers-h] tbody tr a").first();
  await expect(first).toHaveAttribute("href", /^#\/requests\?pool=ingress&q=/);
  await expectTicks(page);
  await expectClean(s);
});

test("latency: P95 and P50 over the same time axis, in their own plot; a stretch without data breaks the lines; the table has the numbers", async ({ page, context }) => {
  const s = await open(page, context, "statsGap");
  const plot = page.locator("svg[data-chart=latency]");
  await expect(plot).toHaveAttribute("aria-label", /的延迟折线图：P95 最高是 .+ 的 [\d,]+ ms/);
  await expect(page.getByRole("list", { name: "延迟的图例" }).getByRole("listitem")).toHaveText([/^P95/, /^P50/]);
  // 两张图一样多的格子、左右对齐
  const bars = page.locator("svg[data-chart=requests]");
  expect(await plot.locator("g").count()).toBe(await bars.locator("g").count());
  const [a, b] = [(await bars.boundingBox())!, (await plot.boundingBox())!];
  expect([Math.round(a.x), Math.round(a.width)]).toEqual([Math.round(b.x), Math.round(b.width)]);
  // 缺口：线断成两截，那几格写「没有数据」，不画成 0
  for (const line of ["line-p95", "line-p50"]) expect((await plot.locator(`path.${line}`).getAttribute("d"))!.match(/M/g)).toHaveLength(2);
  await expect(plot.locator("g:has(.bar-gap) title").first()).toHaveText(/没有数据/);
  await expect(plot.locator("g:not(:has(.bar-gap)) title").first()).toHaveText(/P95 [\d,]+ ms/);
  await page.locator("details.chart-table > summary").click();
  const row = page.locator(".chart-table tbody tr").first();
  await expect(row.locator("td").nth(4)).toHaveText(/^[\d,]+ ms$/);
  await expect(row.locator("td").nth(5)).toHaveText(/^[\d,]+ ms$/);
  await expectClean(s);
});

test("latency: nothing went to a backend - no plot at all, not a line at 0", async ({ page, context }) => {
  const s = await open(page, context, "statsNone");
  await expect(page.locator("svg[data-chart=requests]")).toHaveCount(1);
  await expect(page.locator("svg[data-chart=latency]")).toHaveCount(0);
  await expectClean(s);
});

test("the range is in the address, switches the numbers, and survives a reload", async ({ page, context }) => {
  const s = await open(page, context, "normal");
  await expect(page.getByRole("radio", { name: "1 小时" })).toBeChecked();
  await page.getByText("15 分钟", { exact: true }).click();
  await expect(page).toHaveURL(/range=15m/);
  // 新的到之前留着旧的图（变淡），所以等到根数对
  await expect.poll(async () => [15, 16].includes(await page.locator("svg[data-chart=requests] g").count())).toBe(true);
  await page.reload();
  await waitContent(page, "overview");
  await expect(page.getByRole("radio", { name: "15 分钟" })).toBeChecked();
  await page.getByText("24 小时", { exact: true }).click();
  await expect.poll(() => page.locator("svg[data-chart=requests] g").count()).toBeGreaterThanOrEqual(96);
  expect(await page.locator("svg[data-chart=requests] g").count()).toBeLessThanOrEqual(97);
  await expect(page.locator(".chart .panel-title small").first()).toContainText("每 15 分钟一根柱");
  await page.getByText("1 小时", { exact: true }).click();
  await expect(page).not.toHaveURL(/range=/);
  await expectClean(s);
});

test("statsGap: a stretch with no data is a hatched gap with a note, not a zero-high bar", async ({ page, context }) => {
  const s = await open(page, context, "statsGap");
  expect(await page.locator("svg[data-chart=requests] .bar-gap").count()).toBeGreaterThan(10);
  await expect(page.locator(".chart-gaps li")).toHaveCount(1);
  await expect(page.locator(".chart-gaps li")).toContainText("没有数据");
  await expect(page.locator(".chart-gaps li")).toContainText("不是 0");
  await expect(page.locator("svg[data-chart=requests] g").first()).toBeAttached();
  await expect(page.locator("svg[data-chart=requests] g:has(.bar-gap) title").first()).toHaveText(/没有数据/);
  await expect(page.getByText(/分钟日志收集没有在听/)).toBeVisible();
  // 数字仍是数
  await expect(kpi(page, "requests").locator(".kpi-value")).not.toHaveText("没有数据");
  await page.locator("details.chart-table > summary").click();
  await expect(page.locator(".chart-table tbody tr", { hasText: "没有数据" }).first()).toContainText("日志收集没在听");
  await shot(page, "overview-stats", "light", 1440, "statsGap");
  await expectClean(s);
});

test("statsDown: the four numbers say 'no data' and why, the attention list has one item, nothing says 0", async ({ page, context }) => {
  const s = await open(page, context, "statsDown");
  for (const id of ["requests", "success", "p95", "blocked"]) await expect(kpi(page, id).locator(".kpi-value")).toHaveText("没有数据");
  await expect(page.getByText("日志收集 45 分钟前停了").first()).toBeVisible();
  await expect(page.getByText("下面的数字不是 0，是不知道")).toBeVisible();
  // 「需要处理」里一条（一个 logd 一项），写明影响的池
  const item = page.locator('li.attn[data-kind="log_collection_down"]');
  await expect(item).toHaveCount(1);
  await expect(item.locator(".attn-title")).toContainText("ingress、sfintl、wanbexpress");
  await expect(item.getByRole("link")).toHaveAttribute("href", "#/pool?pool=ingress");
  // 图里最后一段是缺口，不是 0 高的柱
  expect(await page.locator("svg[data-chart=requests] .bar-gap").count()).toBeGreaterThan(30);
  expect(await page.locator("svg[data-chart=requests] .bar-zero").count()).toBe(0);
  await expect(page.locator("section[aria-labelledby=backends-h]")).toHaveCount(0);
  await expect(page.locator("section[aria-labelledby=callers-h]")).toContainText("没有数据");
  await shot(page, "overview-stats", "light", 1440, "statsDown");
  await expectClean(s);
});

test("statsNone: never ran - no data, and the reason says there is no marker at all", async ({ page, context }) => {
  const s = await open(page, context, "statsNone");
  for (const id of ["requests", "success", "p95", "blocked"]) await expect(kpi(page, id).locator(".kpi-value")).toHaveText("没有数据");
  await expect(page.getByText("日志收集（gateway-logd）没有运行过")).toBeVisible();
  expect(await page.locator("svg[data-chart=requests] .bar-gap").count()).toBeGreaterThanOrEqual(60);
  await expect(page.locator(".traffic-until")).toHaveText("没有记录的时刻");
  await expect(page.locator('li.attn[data-kind="log_collection_down"]')).toContainText("没有找到它的运行记录");
  await expectClean(s);
});

test("quiet: almost no traffic is real small numbers, zeros are zeros, and an old last line is not 'no data'", async ({ page, context }) => {
  const s = await open(page, context, "quiet");
  const total = nums(await kpi(page, "requests").locator(".kpi-value").innerText());
  expect(total).toBeLessThan(200);
  await expect(kpi(page, "requests").locator(".kpi-value")).not.toHaveText("没有数据");
  expect(await page.locator("svg[data-chart=requests] .bar-gap").count()).toBe(0);
  expect(await page.locator("svg[data-chart=requests] .bar-zero").count()).toBeGreaterThan(20); // 0 的分钟画成一条细线，不是缺口
  await expectTicks(page);
  // 其余的请求数是 0 时不写「其余调用方共 0 个请求」
  await expect(page.locator(".callers-foot")).not.toContainText("其余调用方共 0");
  await shot(page, "overview-stats", "light", 1440, "quiet");
  await expectClean(s);
});

test("empty: listening but nothing came is 'no requests', not 'no data' and not a row of zeros", async ({ page, context }) => {
  const s = await start(page, context, "empty");
  await visit(s, "/overview");
  await waitContent(page, "overview");
  const none = page.locator(".traffic-none");
  await expect(none).toContainText("过去 1 小时没有请求");
  await expect(none).toContainText("过去 24 小时也没有");
  await expect(page.locator(".kpis, svg.chart-svg")).toHaveCount(0);
  await expect(page.getByText("没有数据。")).toHaveCount(0);
  await page.getByText("24 小时", { exact: true }).click();
  await expect(none).toContainText("过去 24 小时没有请求");
  await expect(page.locator(".kpis, svg.chart-svg")).toHaveCount(0);
  await expectClean(s);
});

test("the stats read path answers 404 (the console was started without it): one sentence, no error, the rest of the page is as usual", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await page.route("**/ops/v1/stats*", (r) => r.fulfill({ status: 404, contentType: "application/json", body: '{"error":"not_found"}' }));
  await visit(s, "/overview?view=table");
  await waitContent(page, "overview");
  await expect(page.locator('[data-state="not-configured"]')).toContainText("没有配置流量数字");
  await expect(page.getByRole("alert")).toHaveCount(0);
  await expect(page.getByRole("heading", { name: "池", exact: true })).toBeVisible();
  await expect(page.getByRole("heading", { name: "后端" })).toHaveCount(0);
  await expectClean(s, { networkNoise: true });
});

test("the stats read path fails: one sentence with a retry, the rest of the page is as usual, retry works", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  let fail = true;
  await page.route("**/ops/v1/stats*", (r) => (fail ? r.fulfill({ status: 502, contentType: "application/json", body: '{"error":"downstream_unreachable"}' }) : r.fallback()));
  await visit(s, "/overview?view=table");
  await waitContent(page, "overview");
  const alert = page.getByRole("alert").filter({ hasText: "读不到流量数字" });
  await expect(alert).toBeVisible();
  await expect(page.getByRole("heading", { name: "池", exact: true })).toBeVisible();
  await expect(page.locator(".kpis")).toHaveCount(0);
  fail = false;
  await alert.getByRole("button", { name: "重试" }).click();
  await expect(page.locator(".kpis")).toBeVisible();
  await expect(alert).toHaveCount(0);
  await expectClean(s, { networkNoise: true });
});

test("viewers see the same numbers", async ({ page, context }) => {
  const s = await open(page, context, "viewer");
  await expect(kpi(page, "requests").locator(".kpi-value")).not.toHaveText("没有数据");
  await expectClean(s);
});

for (const scheme of ["light", "dark"] as const) {
  for (const width of [1440, 390]) {
    test(`${scheme} ${width}: no horizontal overflow, legible, targets big enough, screenshots`, async ({ page, context }) => {
      await page.emulateMedia({ colorScheme: scheme, reducedMotion: "reduce" });
      const s = await start(page, context, "normal");
      await page.setViewportSize({ width, height: 900 });
      await visit(s, "/overview");
      await waitContent(page, "overview");
      await expect(page.locator(".kpis")).toBeVisible();
      await noHorizontalOverflow(page);
      expect(await lowContrastText(page), "low contrast text").toEqual([]);
      expect(await smallTargets(page), "small targets").toEqual([]);
      await shot(page, "overview-stats", scheme, width, "normal");
      if (width === 1440) await shotViewport(page, "overview-stats", scheme, width, "normal");
      await expectClean(s);
    });
  }
}

test("the chart table is reachable by keyboard and reads the same numbers", async ({ page, context }) => {
  const s = await open(page, context, "normal");
  const summary = page.locator("details.chart-table > summary");
  await summary.focus();
  await page.keyboard.press("Enter");
  await expect(page.locator(".chart-table table")).toBeVisible();
  await expect(page.locator(".chart-table caption")).toHaveText("每分钟的请求量和延迟");
  await expectClean(s);
});
