// 调用方页与名字（ADR-0032 工作包 4 的页面）：对着替身后端（固定数据 callers_names、limits_usage，stats.mjs 的调用方计数）。
// 真的进程里的同一批在 tests/real/10-callers-page.real.ts。
import { expect, test, type Page } from "@playwright/test";
import { fillText, nearLimit, usedOf } from "../src/pages/callers/usage";
import { expectClean, log, lowContrastText, noHorizontalOverflow, shot, shotViewport, smallTargets, start, visit, waitContent, type Scenario } from "./helpers";

const ACME = "b41f0d2c-5e6a-4c11-8f93-0a7d6c2e9b15";
const FIRST = "3f6a1c9e-77b2-4d51-9a0e-5c2d8e41b7f0"; // 请求最多、名单里没有

async function open(page: Page, context: Parameters<typeof start>[1], scenario: Scenario, hash = "/callers?pool=ingress", width = 1440) {
  const s = await start(page, context, scenario);
  await page.setViewportSize({ width, height: 900 });
  await visit(s, hash);
  await waitContent(page, "callers");
  return s;
}
const rowOf = (page: Page, re: RegExp) => page.locator("table.callers tbody tr").filter({ hasText: re });
const nums = (t: string) => Number(t.replace(/[^\d]/g, ""));

test("normal: names, tenants, kind; the ones the list lacks keep their id and say so; counts, block, and how much of the quota is used", async ({ page, context }) => {
  const s = await open(page, context, "normal");
  await expect(page.locator("main h1")).toHaveText("调用方");
  await expect(page.locator("#names-line")).toContainText("名单正常");
  await expect(page.locator("#names-line")).toContainText("共 5 个");
  // 名字在，租户名与内部外部在第二行
  const acme = rowOf(page, /Acme 物流对账/);
  await expect(acme).toHaveCount(1);
  await expect(acme).toContainText("Acme Logistics · 外部");
  await expect(rowOf(page, /Parcel 查询服务/)).toContainText("内部应用 · 内部");
  // 名单里没有的：原样显示编号，并标出来
  const bare = rowOf(page, new RegExp(FIRST));
  await expect(bare).toContainText("没有登记名字");
  await expect(bare.locator("button.req-pick")).toHaveAttribute("title", FIRST);
  // 一个数一个数：请求、被拦下、后端出错
  const cells = await acme.locator("td.num").allInnerTexts();
  expect(cells.map(nums).every((n) => n >= 0)).toBe(true);
  // 被封禁的：来自封禁表
  await expect(rowOf(page, /压测脚本/)).toContainText("封禁中");
  await expect(acme).not.toContainText("封禁中");
  // 额度用量：条和字说的都是已用（限流服务给的是剩余 3.2 与 0），快到和已到上限有字；没有列出的写「—」
  await expect(acme.locator("meter")).toHaveAttribute("value", "96.8");
  await expect(acme).toContainText("已用 96.8 / 100");
  await expect(acme.locator(".near-near")).toHaveText("快到上限");
  await expect(rowOf(page, /压测脚本/)).toContainText("已用 100 / 100");
  await expect(rowOf(page, /压测脚本/).locator(".near-full")).toHaveText("已到上限");
  await expect(rowOf(page, /Parcel 查询服务/).locator(".near")).toHaveCount(0);
  await expect(rowOf(page, /Beta 仓储/).locator("td").last()).toHaveText("—");
  // 页面注明按整小时、只列出最接近上限的
  await expect(page.locator("main")).toContainText("按整小时统计");
  await expect(page.locator("main")).toContainText("只列得出最接近上限的");
  // 名单只读了一次，不是每个格子一次
  const reads = (await log(s)).filter((r) => r.path === "/v1/callers/names");
  expect(reads.length).toBeLessThanOrEqual(2);
  await expectClean(s);
});

test("the range is in the address: 24 hours by default, 1 hour on request; the search box filters by name, id and tenant", async ({ page, context }) => {
  const s = await open(page, context, "normal");
  const first = (await log(s)).filter((r) => r.path === "/v1/stats").at(-1)!;
  const span = Date.now() - Date.parse(first.query.since);
  expect(Math.abs(span - 24 * 3600_000)).toBeLessThan(120_000);
  await page.getByRole("radio", { name: "1 小时" }).check();
  await expect(page).toHaveURL(/range=1h/);
  // 等的是「最近一次读 stats 用的是 1 小时」这个状态，不是「读过不止一次」：第一次加载本来就可能读了不止一次，机器忙时会在换范围的那一次读之前就满足
  await expect
    .poll(async () => {
      const last = (await log(s)).filter((r) => r.path === "/v1/stats").at(-1);
      return last ? Math.abs(Date.now() - Date.parse(last.query.since) - 3600_000) < 120_000 : false;
    })
    .toBe(true);
  await expect(page.getByRole("radio", { name: "1 小时" })).toBeChecked();

  // 换了范围之后表是重读的：等表里又有行再数，不是数那一刻有几行
  await expect.poll(async () => page.locator("table.callers tbody tr").count()).toBeGreaterThan(1);
  const all = await page.locator("table.callers tbody tr").count();
  await page.getByLabel("搜索", { exact: true }).fill("acme");
  await expect(page.locator("table.callers tbody tr")).toHaveCount(1);
  await expect(rowOf(page, /Acme 物流对账/)).toHaveCount(1);
  expect(all).toBeGreaterThan(1);
  await page.getByLabel("搜索", { exact: true }).fill("内部应用");
  await expect(page.locator("table.callers tbody tr")).toHaveCount(1);
  await expect(rowOf(page, /Parcel 查询服务/)).toHaveCount(1);
  await page.getByLabel("搜索", { exact: true }).fill("没有这个东西");
  await expect(page.getByText("没有符合搜索的调用方。")).toBeVisible();
  await expectClean(s);
});

test("a row opens the detail: the numbers, tenant, kind, the backends seen in the logs (and that it is not a grant), and what you can do", async ({ page, context }) => {
  const s = await open(page, context, "normal");
  await rowOf(page, /Acme 物流对账/).locator("button.req-pick").click();
  const d = page.getByRole("complementary", { name: "调用方详情" });
  await expect(d).toBeVisible();
  await expect(d.getByRole("heading", { name: "Acme 物流对账" })).toBeVisible();
  await expect(d).toContainText(ACME);
  await expect(d).toContainText("Acme Logistics");
  await expect(d).toContainText("外部");
  await expect(d).toContainText("最近出现过的后端");
  await expect(d).toContainText("不是授权"); // 这个调用方不在请求日志的固定数据里：说「没有看到」，同样写明不是授权
  await expect(d.getByRole("link", { name: "看它的请求" })).toHaveAttribute("href", new RegExp(`#/requests\\?.*q=${ACME}`));
  await expect(d.getByRole("link", { name: "在图上看" })).toHaveAttribute("href", `#/overview?sel=${encodeURIComponent(`caller:ingress:${ACME}`)}`);
  await expect(d.getByRole("button", { name: "封禁此调用方…" })).toBeVisible();
  await expect(page).toHaveURL(/caller=b41f0d2c/);
  // 已封禁的：给的是去解封，不是再封一次
  await rowOf(page, /压测脚本/).locator("button.req-pick").click();
  await expect(d.getByRole("button", { name: "解封…" })).toBeVisible();
  await expect(d).toContainText("压测结束后忘记停"); // 为什么封的
  await expect(d).toContainText("取自最近的"); // 它有请求行：列出后端，并写明只是它调过的
  await expect(d).toContainText("不是授权");
  await expect(d.getByRole("button", { name: "封禁此调用方…" })).toHaveCount(0);
  // 没有登记名字的：标题是编号，并说名单里没有
  await rowOf(page, new RegExp(FIRST)).locator("button.req-pick").click();
  await expect(d.getByRole("heading", { level: 2 })).toContainText(FIRST);
  await expect(d).toContainText("没有登记名字");
  await expectClean(s);
});

test("each caller: a trend, and what share of its own requests was stopped or failed - with the counts; the detail draws the same numbers", async ({ page, context }) => {
  const s = await open(page, context, "normal");
  expect((await log(s)).filter((r) => r.path === "/v1/stats").at(-1)!.query.caller_trend).toBe("true");
  const acme = rowOf(page, /Acme 物流对账/);
  const total = nums(await acme.locator("td.num").nth(0).innerText());
  // 比例是主要的，个数在下面一行；两个对得上
  for (const i of [1, 2]) {
    const [share, count] = (await acme.locator("td.num").nth(i).innerText()).split("\n").filter(Boolean);
    expect(share).toMatch(/^(不到 )?\d+(\.\d)?%$/);
    expect(Math.abs(parseFloat(share) - (nums(count) / total) * 100)).toBeLessThan(0.06);
  }
  // 走势是一张图，读屏念得出最多的是哪一段
  await expect(acme.locator("svg.spark")).toHaveAttribute("aria-label", /^每小时的请求数，最多的一段是 .+ 起的 [\d,]+ 个$/);
  await acme.locator("button.req-pick").click();
  const d = page.getByRole("complementary", { name: "调用方详情" });
  await expect(d.locator(".fields")).toContainText(/被拦下\s*[\d,]+\s*占 /);
  await expect(d.locator(".fields")).toContainText(/出错\s*[\d,]+\s*占 .+，网关答 5xx 的/);
  const trend = d.locator("section.trend");
  await expect(trend.getByRole("heading", { name: "走势" })).toBeVisible();
  await expect(trend.getByRole("list", { name: "走势的图例" }).getByRole("listitem")).toHaveText(["请求", "其中被拦下或出错"]);
  // 表格里每一段加起来就是上面的请求数
  await trend.getByText("用表格看").click();
  const cells = await trend.locator("tbody tr td:nth-child(2)").allInnerTexts();
  expect(cells.length).toBe(await trend.locator("svg.chart-svg g").count());
  expect(cells.reduce((a, t) => a + (/^\d/.test(t) ? nums(t) : 0), 0)).toBe(total);
  await expectClean(s);
});

test("a caller that was not counted in some hours: those are 'not known', not 0; a short range says why there is no trend", async ({ page, context }) => {
  const s = await open(page, context, "normal");
  await rowOf(page, /5d2a7f10/).locator("button.req-pick").click();
  const d = page.getByRole("complementary", { name: "调用方详情" });
  const trend = d.locator("section.trend");
  expect(await trend.locator(".bar-unknown").count()).toBeGreaterThan(10);
  await expect(trend).toContainText(/虚线的 \d+ 段不知道有多少/);
  await trend.getByText("用表格看").click();
  await expect(trend.locator("tbody tr", { hasText: "不知道" })).toHaveCount(await trend.locator(".bar-unknown").count());
  await rowOf(page, /Acme 物流对账/).locator("button.req-pick").click();
  await page.getByRole("radio", { name: "15 分钟" }).check();
  await expect(trend).toContainText("看不出走势");
  await expect(trend.locator("svg")).toHaveCount(0);
  await expect(page.locator("table.callers svg.spark")).toHaveCount(0);
  await expectClean(s);
});

test("a caller without a name: the id is the title and is not written a second time; with a name the id is under it", async ({ page, context }) => {
  const s = await open(page, context, "normal", `/callers?pool=ingress&caller=${FIRST}`);
  const d = page.getByRole("complementary", { name: "调用方详情" });
  await expect(d.getByRole("heading", { level: 2 })).toHaveText(FIRST);
  await expect(d.getByText(FIRST)).toHaveCount(1);
  await expect(d.getByRole("button", { name: new RegExp(`^复制调用方编号：${FIRST}`) })).toHaveCount(1);
  await rowOf(page, /Acme 物流对账/).locator("button.req-pick").click();
  await expect(d.getByText(ACME)).toHaveCount(1);
  await expectClean(s);
});

test("used, not left: near the limit is yellow and says so, at the limit is red and says so, and the two never disagree", () => {
  const near = (capacity: number, remaining: number) => nearLimit({ capacity, remaining }).text;
  expect(usedOf({ capacity: 100, remaining: 98.9 })).toBeCloseTo(1.1);
  expect([near(100, 98.9), near(100, 20), near(100, 19), near(100, 1), near(100, 0.9), near(100, 0)]).toEqual(["", "", "快到上限", "快到上限", "已到上限", "已到上限"]);
  // 小额度：一次只能连发一两个的，用掉一个还不算到
  expect([near(1, 1), near(1, 0.5), near(2, 1.5), near(2, 1), near(2, 0.5)]).toEqual(["", "已到上限", "", "", "已到上限"]);
  expect([fillText(0), fillText(0.2), fillText(90), fillText(5400)]).toEqual(["现在没有占用", "约 1 秒后恢复", "约 2 分钟后恢复", "约 1.5 小时后恢复"]);
});

test("the viewer sees the same page without any way to block", async ({ page, context }) => {
  const s = await open(page, context, "viewer");
  await expect(rowOf(page, /Acme 物流对账/)).toBeVisible();
  await rowOf(page, /Acme 物流对账/).locator("button.req-pick").click();
  const d = page.getByRole("complementary", { name: "调用方详情" });
  await expect(d.getByRole("link", { name: "看它的请求" })).toBeVisible();
  await expect(d.getByRole("link", { name: /封禁|解封|限额/ })).toHaveCount(0);
  await expect(d.getByRole("button", { name: /封禁|解封|限额/ })).toHaveCount(0);
  await expectClean(s);
});

test("no names list configured: only ids, the page otherwise as usual and says so", async ({ page, context }) => {
  const s = await open(page, context, "callersNone");
  await expect(page.locator("#names-line")).toContainText("没有配置名单");
  await expect(page.locator("#names-line")).toContainText("只显示编号");
  await expect(page.locator("table.callers tbody tr").first()).toBeVisible();
  await expect(page.getByText("没有登记名字")).toHaveCount(0); // 没有名单时不给每一行都标「没有登记」
  await expect(page.locator("table.callers meter").first()).toBeVisible();
  await expectClean(s);
  await shot(page, "callers", "light", 1440, "callersNone");
});

test("the list could not be read: the old one is used and the page says since when; with no old one only ids", async ({ page, context }) => {
  const s = await open(page, context, "callersStale");
  await expect(page.locator("#names-line")).toContainText("名单读不成，用的是旧的一份");
  await expect(page.locator("#names-line")).toContainText("读到的那一份");
  await expect(page.locator("#names-line")).not.toContainText("名单可能旧了");
  await expect(rowOf(page, /Acme 物流对账/)).toBeVisible(); // 旧的一份照样用
  await expectClean(s);
  await shot(page, "callers", "light", 1440, "callersStale");
});

test("a list generated more than 30 days ago is used but flagged as possibly old", async ({ page, context }) => {
  const s = await open(page, context, "callersOld");
  await expect(page.locator("#names-line")).toContainText("名单可能旧了");
  await expect(rowOf(page, /Acme 物流对账/)).toBeVisible();
  await expectClean(s);
});

test("the list could not be read at all: ids only, a sentence, no zero names", async ({ page, context }) => {
  const s = await open(page, context, "callersUnreadable");
  await expect(page.locator("#names-line")).toContainText("名单读不成，没有可用的");
  await expect(page.locator("table.callers tbody tr").first()).toBeVisible();
  await expect(page.getByText("没有登记名字")).toHaveCount(0);
  await expectClean(s);
});

test("the limiter does not answer: the block and nearest-limit columns say so, the counts stay", async ({ page, context }) => {
  const s = await open(page, context, "limiterDown");
  await expect(page.getByText("限流服务读不到")).toBeVisible();
  await expect(page.locator("table.callers tbody tr").first()).toContainText(/\d/);
  await expect(rowOf(page, /Acme 物流对账/).locator("td").last()).toContainText("读不到");
  await expect(rowOf(page, /压测脚本/)).not.toContainText("封禁中");
  await expectClean(s, { networkNoise: true });
  await shot(page, "callers", "light", 1440, "limiterDown");
});

test("only the usage read fails: the nearest-limit column says it cannot be read, the block column is fine", async ({ page, context }) => {
  const s = await open(page, context, "usageDown");
  await expect(rowOf(page, /Acme 物流对账/).locator("td").last()).toContainText("读不到");
  await expect(rowOf(page, /压测脚本/)).toContainText("封禁中");
  await expect(page.getByText("「额度用量」这一列暂时没有")).toBeVisible();
  await expectClean(s, { networkNoise: true });
});

test("gateway-logd is not running: 'no data' with the reason, no rows and no zeros", async ({ page, context }) => {
  const s = await start(page, context, "statsDown");
  await page.setViewportSize({ width: 1440, height: 900 });
  await visit(s, "/callers?pool=ingress");
  await expect(page.getByText("没有数据：")).toBeVisible();
  await expect(page.getByText("这不等于没有调用方，也不是 0")).toBeVisible();
  await expect(page.locator("table.callers")).toHaveCount(0);
  await expectClean(s);
  await shot(page, "callers", "light", 1440, "statsDown");
});

test("an egress pool: accounts, no names and no limit column, and says why", async ({ page, context }) => {
  const s = await open(page, context, "normal", "/callers?pool=wanbexpress");
  await expect(page.locator("main")).toContainText("出站池的调用方是账户");
  await expect(page.getByRole("columnheader", { name: "账户" })).toBeVisible();
  await expect(page.getByRole("columnheader", { name: "额度用量" })).toHaveCount(0);
  await expect(page.getByRole("columnheader", { name: "封禁" })).toHaveCount(0);
  await expect(page.locator("table.callers tbody tr").first()).toContainText("acct-wanb-01");
  await expect(page.getByText("没有登记名字")).toHaveCount(0);
  // 出站池不去读限流服务的封禁表和用量
  const paths = (await log(s)).map((r) => r.path);
  expect(paths).not.toContain("/v1/blocks");
  expect(paths).not.toContain("/v1/limits/usage");
  await expectClean(s);
  await shot(page, "callers", "light", 1440, "egress");
});

test("the names show where an id was shown before: the overview, the request list and detail, the block list - the id stays copyable", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await page.setViewportSize({ width: 1440, height: 900 });
  // 总览
  await visit(s, "/overview");
  await waitContent(page, "overview");
  const callers = page.locator("#callers-h").locator("xpath=ancestor::section[1]");
  await expect(callers.getByRole("link", { name: "Acme 物流对账" })).toBeVisible();
  await expect(callers).toContainText(ACME.slice(0, 8));
  await expect(callers.getByRole("link", { name: FIRST })).toBeVisible(); // 名单里没有的照旧
  // 请求页：列表一格、详情一行名字；编号在详情里仍能复制
  await visit(s, "/requests?pool=ingress&range=24h");
  await waitContent(page, "requests");
  const row = page.locator("table.requests tbody tr").filter({ hasText: "压测脚本" });
  await expect(row).toHaveCount(1);
  await row.locator(".req-pick").click();
  const detail = page.getByRole("complementary", { name: "请求详情" });
  await expect(detail).toContainText("压测脚本");
  await expect(detail.getByRole("button", { name: /^复制调用方：load-test-client$/ })).toBeVisible();
  // 封禁表
  await visit(s, "/limits?pool=ingress&tab=blocks");
  await waitContent(page, "limits-blocks");
  const block = page.locator("table tbody tr").filter({ hasText: "压测脚本" });
  await expect(block).toHaveCount(1);
  await expect(block.getByRole("button", { name: /复制编号：load-test-client/ })).toBeVisible();
  // 名单没有配：照旧只有编号
  const s2 = await start(page, context, "callersNone");
  await visit(s2, "/limits?pool=ingress&tab=blocks");
  await page.reload();
  await waitContent(page, "limits-blocks");
  await expect(page.locator("table tbody tr").filter({ hasText: "load-test-client" })).toHaveCount(1);
  await expect(page.locator("table tbody tr").filter({ hasText: "压测脚本" })).toHaveCount(0);
});

test("rules page: beside each rule the buckets nearest their limit, with names, used/capacity and how long until it is free again; a rule with no buckets says so", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await page.setViewportSize({ width: 1440, height: 900 });
  await visit(s, "/limits?pool=ingress&tab=rules");
  await waitContent(page, "limits-rules");
  const usage = page.locator("td.usage-cell");
  await expect(usage).toHaveCount(3);
  const first = usage.first();
  await expect(page.getByRole("columnheader", { name: "现在最接近上限的" })).toBeVisible();
  await expect(first).toContainText("压测脚本");
  await expect(first).toContainText("已用 100 / 100");
  await expect(first).toContainText("约 10 秒后恢复");
  await expect(first).toContainText("Acme 物流对账");
  await expect(first).toContainText("已用 96.8 / 100");
  await expect(first.getByText(FIRST)).toHaveCount(1); // 名单里没有的：编号
  // 按后端计数的规则：键是后端
  await expect(usage.nth(1)).toContainText("后端 orders-service-prod-eu-west-1");
  const q = (await log(s)).filter((r) => r.path === "/v1/limits/usage");
  expect(q[0].query.per_rule).toBe("5");
  await expectClean(s);
  await shot(page, "limits-usage", "light", 1440, "normal");
});

test("rules page: usage unreadable is said once under the table and the table stays; nothing counting says so", async ({ page, context }) => {
  const s = await start(page, context, "usageDown");
  await page.setViewportSize({ width: 1440, height: 900 });
  await visit(s, "/limits?pool=ingress&tab=rules");
  await waitContent(page, "limits-rules");
  await expect(page.locator("table tbody tr").first()).toBeVisible();
  await expect(page.getByText("「现在最接近上限的」读不到：限流服务没有答用量")).toHaveCount(1);
  await shot(page, "limits-usage", "light", 1440, "usageDown");
  const e = await start(page, context, "usageIdle");
  await visit(e, "/limits?pool=ingress&tab=rules");
  await page.reload();
  await waitContent(page, "limits-rules");
  await expect(page.getByText("写“—”的规则现在没有调用方在计数")).toHaveCount(1);
  await expect(page.locator("td.usage-cell")).toHaveText(["—", "—", "—"]);
});

test("block form: presets (1 hour, 24 hours, 7 days, no automatic unblock - the default), and the confirmation says how many requests it made in the last hour", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await page.setViewportSize({ width: 1440, height: 900 });
  await visit(s, `/limits?pool=ingress&tab=blocks&kind=subject&value=${ACME}`);
  await waitContent(page, "limits-blocks");
  const form = page.getByRole("form", { name: "新增封禁" });
  await expect(form.getByRole("radio", { name: "不自动解封" })).toBeChecked();
  for (const label of ["1 小时", "24 小时", "7 天"]) await expect(form.getByRole("radio", { name: label })).toBeVisible();
  await form.getByRole("radio", { name: "24 小时" }).check();
  await form.getByLabel(/^理由/).fill("callers spec");
  await form.getByRole("button", { name: "封禁…" }).click();
  const dialog = page.getByRole("dialog");
  await expect(dialog).toContainText("名单里它叫 Acme 物流对账");
  await expect(dialog).toContainText("它最近一小时的请求：");
  await expect(dialog).toContainText("按整小时统计");
  await shot(page, "block-form", "light", 1440, "confirm");
  await dialog.getByRole("button", { name: "取消" }).click();
  // 取不到就不写，不挡提交：没有数据（statsDown）
  const s2 = await start(page, context, "statsDown");
  await visit(s2, `/limits?pool=ingress&tab=blocks&kind=subject&value=${ACME}`);
  await page.waitForLoadState("networkidle");
  const f2 = page.getByRole("form", { name: "新增封禁" });
  await f2.getByLabel(/^理由/).fill("callers spec");
  await f2.getByRole("button", { name: "封禁…" }).click();
  await expect(page.getByRole("dialog")).toContainText("确认封禁");
  await expect(page.getByRole("dialog")).not.toContainText("最近一小时的请求");
  await expect(page.getByRole("dialog").getByRole("button", { name: "确认封禁" })).toBeEnabled();
});

for (const scheme of ["light", "dark"] as const) {
  for (const width of [1440, 390]) {
    test(`${scheme} ${width}: callers page has no sideways overflow, legible text, big enough targets`, async ({ page, context }) => {
      await page.emulateMedia({ colorScheme: scheme, reducedMotion: "reduce" });
      const s = await open(page, context, "normal", "/callers?pool=ingress", width);
      if (width === 1440) await rowOf(page, /Acme 物流对账/).locator("button.req-pick").click();
      await noHorizontalOverflow(page);
      expect(await lowContrastText(page), "low contrast").toEqual([]);
      expect(await smallTargets(page), "small targets").toEqual([]);
      // 1440 宽时已经选了一行（右边是详情）：文件名带 detail，不与通用页面测试的截图重名
      const label = width === 1440 ? "detail" : "normal";
      await shot(page, "callers", scheme, width, label);
      if (width === 1440) await shotViewport(page, "callers", scheme, width, label);
      await expectClean(s);
    });
  }
}
