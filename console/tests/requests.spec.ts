// 请求页（ADR-0032 工作包 2 的页面）：打开就查、条件在地址里、往前翻、扫描上限、缺的日子、五类、搜索、详情、键盘。
// 对着替身后端的固定数据：入口池 12 条请求，出站池 5 条（tests/stub/fixtures.json）。
import { expect, test, type Page } from "@playwright/test";
import { expectClean, log, noHorizontalOverflow, shot, shotViewport, start, visit, waitContent, type Scenario, type Session } from "./helpers";

const INGRESS = "/requests?pool=ingress";
const EGRESS = "/requests?pool=wanbexpress";
const rows = (page: Page) => page.locator("table.requests tbody tr[data-row-index]");
const rowOf = (page: Page, re: RegExp) => page.getByRole("row", { name: re });
const detail = (page: Page) => page.getByRole("complementary", { name: "请求详情" });
const queries = async (s: Session) => (await log(s)).filter((r) => r.path === "/v1/requests");

async function open(page: Page, context: Parameters<typeof start>[1], hash: string, scenario: Scenario = "normal", width = 1440) {
  const s = await start(page, context, scenario);
  await page.setViewportSize({ width, height: 900 });
  await visit(s, hash);
  await waitContent(page, "requests");
  return s;
}

test("opening the page searches by itself: the newest rows of the pool, the last hour, no button pressed", async ({ page, context }) => {
  const s = await open(page, context, INGRESS);
  await expect(rows(page)).toHaveCount(12);
  const q = await queries(s);
  expect(q).toHaveLength(1);
  // 起点向下取整到分钟（类别按钮上的条数与列表要用同一个范围），所以是一小时再多不到一分钟
  const width = Date.parse(q[0].query.until) - Date.parse(q[0].query.since);
  expect(width).toBeGreaterThanOrEqual(3600_000);
  expect(width).toBeLessThan(3660_000 + 5000);
  // 没有条件时：不带类别、搜索词
  expect(Object.keys(q[0].query).sort()).toEqual(["pool", "since", "until"]);
  await expect(page.getByRole("status").filter({ hasText: "新的在前 · 已显示 12 条" })).toBeVisible();
  // 一次没点：表头是时间、请求、结果、调用方、耗时
  await expect(page.locator("table.requests thead th")).toHaveText(["时间", "请求", "结果", "调用方", "耗时"]);
  await shot(page, "requests-list", "light", 1440, "normal");
  await expectClean(s);
});

test("a page with no pool in the address opens on the pool the page chooses and writes it into the address", async ({ page, context }) => {
  const s = await open(page, context, "/requests");
  await expect(page).toHaveURL(/#\/requests\?pool=wanbexpress$/);
  await expect(rows(page)).toHaveCount(5);
  expect((await queries(s)).at(-1)?.query.pool).toBe("wanbexpress");
});

test("the filter bar: the search box, the range and the five classes (the counts are in requestcounts.spec.ts)", async ({ page, context }) => {
  await open(page, context, INGRESS);
  const search = page.getByLabel("搜索", { exact: true });
  await expect(search).toHaveAttribute("placeholder", /调用方、租户、路径、后端、准入编号、账户、操作、trace id/);
  await expect(page.getByRole("radio")).toHaveCount(5);
  await expect(page.locator('label.seg')).toHaveText(["15 分钟", "1 小时", "24 小时", "7 天", "自定义"]);
  await expect(page.getByRole("group", { name: "结果类别" }).getByRole("button")).toHaveText([/^全部/, /^成功/, /^被拦下/, /^后端出错/, /^令牌没过/, /^其它/]);
  // 每一类的条数来自 /v1/stats（tests/requestcounts.spec.ts 测它）；按钮的名字仍是类别本身
  for (const name of ["全部", "成功", "被拦下", "后端出错", "令牌没过", "其它"]) await expect(page.getByRole("button", { name, exact: true })).toBeVisible();
  // 原来分开的几个输入框没有了
  for (const label of ["调用方（subject）", "后端（backend）", "状态码", "准入编号（decision id）", "最多几条"]) await expect(page.getByLabel(label)).toHaveCount(0);
});

test("custom range: the two times are in the address and the query uses them; more than 7 days is refused", async ({ page, context }) => {
  const s = await open(page, context, INGRESS);
  await page.getByRole("radio", { name: "自定义" }).check();
  await expect(page).toHaveURL(/range=custom/);
  await expect(page).toHaveURL(/since=/);
  const since = page.getByLabel("开始（本地时间）");
  const until = page.getByLabel("结束（本地时间）");
  await since.fill("2026-12-01T00:00");
  await until.fill("2026-12-09T00:00");
  await page.getByRole("button", { name: "查询", exact: true }).click();
  await expect(page.getByText("时间范围最多 7 天")).toBeVisible();
  await since.fill("2026-12-03T00:00");
  await page.getByRole("button", { name: "查询", exact: true }).click();
  await expect(page).toHaveURL(/since=2026-12-03T00%3A00/);
  const last = (await queries(s)).at(-1)!.query;
  expect(Date.parse(last.since)).toBe(Date.parse("2026-12-03T00:00:00+08:00")); // 页面按浏览器的时区（这里是上海）读填的时间
  expect(Date.parse(last.until)).toBe(Date.parse("2026-12-09T00:00:00+08:00"));
  await page.reload();
  await expect(since).toHaveValue("2026-12-03T00:00");
  await expect(page.getByRole("radio", { name: "自定义" })).toBeChecked();
});

test("paging: one page at a time, none lost and none twice, the end is said, and going back does not read again", async ({ page, context }) => {
  const s = await open(page, context, `${INGRESS}&page_size=5`);
  await expect(rows(page)).toHaveCount(5);
  await expect(page.getByText("已经到这段时间的开头")).toHaveCount(0);
  const next = page.getByRole("button", { name: "下一页" });
  const prev = page.getByRole("button", { name: "上一页" });
  const text = page.locator(".pager-text");
  await expect(text).toContainText("第 1–5 条");
  await expect(prev).toHaveAttribute("aria-disabled", "true");
  // （时间列不比：替身每次查询把固定数据平移到「现在」，两次查询差几秒）
  const cells = (page: Page) => rows(page).evaluateAll((els) => els.map((e) => Array.from(e.querySelectorAll("td")).slice(1).map((td) => (td as HTMLElement).innerText).join("|")));
  const paged = await cells(page);
  await next.click();
  await expect(text).toContainText("第 6–10 条");
  await expect(page).toHaveURL(/page=2/);
  await expect(rows(page)).toHaveCount(5);
  await expect(next).toBeFocused(); // 焦点留在按钮上，接着按就接着翻
  paged.push(...(await cells(page)));
  await next.click();
  await expect(text).toHaveText("第 11–12 条，共 12 条");
  await expect(rows(page)).toHaveCount(2);
  paged.push(...(await cells(page)));
  await expect(next).toHaveAttribute("aria-disabled", "true");
  await expect(next).toBeFocused(); // 到头了焦点也不丢
  await expect(page.getByText("已经到这段时间的开头。")).toBeVisible();
  // 第二页与以后的带着游标，不再带时间范围
  const q = (await queries(s)).map((r) => r.query);
  expect(q).toHaveLength(3);
  expect(q[0].cursor).toBeUndefined();
  expect(q[1].cursor).toBeTruthy();
  expect(q[2].cursor).toBeTruthy();
  expect(q[1].since).toBeUndefined();
  expect(q[1].page_size).toBe("5");
  // 往回翻：手里有的，不重新读
  await page.getByRole("button", { name: "第 1 页", exact: true }).click();
  await expect(text).toHaveText("第 1–5 条，共 12 条");
  await expect(page).not.toHaveURL(/page=2|page=3/);
  expect(await queries(s)).toHaveLength(3);
  // 与一次查完（page_size=200）逐行相同，次序也相同
  await open(page, context, `${INGRESS}&page_size=200`);
  await expect(rows(page)).toHaveCount(12);
  const once = await cells(page);
  expect(paged).toEqual(once);
  expect(new Set(once).size).toBe(12);
});

test("paging: the page size is in the address and is what the read asks for", async ({ page, context }) => {
  const s = await open(page, context, `${INGRESS}&page_size=5`);
  await page.getByLabel("每页", { exact: true }).selectOption("10");
  await expect(page).toHaveURL(/page_size=10/);
  await expect(rows(page)).toHaveCount(10);
  expect((await queries(s)).at(-1)!.query.page_size).toBe("10");
  await page.getByLabel("每页", { exact: true }).selectOption("50");
  await expect(page).not.toHaveURL(/page_size/); // 缺省的不写
  await expect(rows(page)).toHaveCount(12);
});

test("paging: coming back from another page lands on the page that was open", async ({ page, context }) => {
  const s = await open(page, context, `${INGRESS}&page_size=5`);
  await page.getByRole("button", { name: "下一页" }).click();
  await expect(page.locator(".pager-text")).toContainText("第 6–10 条");
  await page.getByRole("link", { name: "调用方", exact: true }).first().click();
  await expect(page.locator("main h1")).toHaveText("调用方");
  await page.goBack();
  await expect(page.locator(".pager-text")).toContainText("第 6–10 条");
  await expectClean(s);
});

test("paging on the egress pool and with a class: the cursor keeps the condition", async ({ page, context }) => {
  const s = await open(page, context, `${EGRESS}&page_size=1&class=blocked`);
  const text = page.locator(".pager-text");
  await expect(text).toContainText("第 1–1 条");
  await page.getByRole("button", { name: "下一页" }).click();
  await expect(text).toContainText("第 2–2 条");
  await page.getByRole("button", { name: "下一页" }).click();
  await expect(text).toHaveText("第 3–3 条，共 3 条");
  await expect(rows(page)).toHaveCount(1);
  await expect(page.getByText("已经到这段时间的开头。")).toBeVisible();
  const qs = (await queries(s)).map((r) => r.query);
  for (const q of qs) expect(q.class).toBe("blocked");
});

test("scanLimit: a short page says only a part of the log was read, offers 'keep looking', and never says 'no matching requests' while unfinished", async ({ page, context }) => {
  const s = await open(page, context, `${INGRESS}&q=new-code-caller`, "scanLimit");
  // 替身每次只读 4 行：要找的在第 12 行，前两次都是空页
  await expect(rows(page)).toHaveCount(0);
  const notice = page.getByRole("alert").filter({ hasText: "这一次只查了一部分日志（4 行），还没查完。" });
  await expect(notice).toBeVisible();
  await expect(page.getByText("没有符合条件的请求")).toHaveCount(0);
  await expect(page.getByText("已经到这段时间的开头")).toHaveCount(0);
  await shot(page, "requests-scanlimit", "light", 1440, "scanLimit");
  await notice.getByRole("button", { name: "继续查" }).click();
  // 接着查的算在一起：还是这一页，一共查了 8 行
  await expect(page.getByRole("alert").filter({ hasText: "这一次只查了一部分日志（8 行），还没查完。" })).toBeVisible();
  await expect(rows(page)).toHaveCount(0);
  await page.getByRole("button", { name: "继续查" }).click();
  await expect(rows(page)).toHaveCount(1);
  await expect(page.getByText("已经到这段时间的开头。")).toBeVisible();
  await expect(page.getByText("这一次只查了一部分日志")).toHaveCount(0);
  expect((await queries(s)).length).toBe(3);
  // 带类别时有行也有话：已有的行留着，接着查
  await visit(s, `${INGRESS}&class=blocked`);
  await waitContent(page, "requests");
  await expect(rows(page)).toHaveCount(2);
  await expect(page.getByRole("alert").filter({ hasText: "还没查完" })).toBeVisible();
  await page.getByRole("button", { name: "继续查" }).click();
  await expect(page.getByRole("alert").filter({ hasText: "还没查完" })).toBeVisible();
  await page.getByRole("button", { name: "继续查" }).click();
  await expect(rows(page)).toHaveCount(3);
  await expect(page.getByText("已经到这段时间的开头。")).toBeVisible();
});

test("missingDay: a line says that day has no log, at the place between newer and older rows", async ({ page, context }) => {
  const s = await open(page, context, `${INGRESS}&range=24h`, "missingDay");
  await expectClean(s);
  const missing = page.locator("tr.missing-row");
  await expect(missing).toHaveCount(1);
  await expect(missing).toContainText("这一天没有日志：那天日志收集停过或已经过期。这一天的请求查不到，不代表没有请求。");
  // 位置：它前面的行都比它的那一天新，后面的都比它旧
  const day = (await queries(s)).at(-1)!.query;
  const missingDay = new Date(Date.parse(day.until) - 24 * 3600e3).toISOString().slice(0, 10); // 替身给的是「昨天」（UTC）
  const dayEnd = Date.parse(`${missingDay}T00:00:00Z`) + 86400000;
  const all = await page.locator("table.requests tbody tr").evaluateAll((els) => els.map((e) => ({ missing: e.classList.contains("missing-row"), t: e.querySelector("time")?.getAttribute("datetime") ?? null })));
  const at = all.findIndex((r) => r.missing);
  for (const r of all.slice(0, at)) if (r.t) expect(Date.parse(r.t)).toBeGreaterThanOrEqual(dayEnd);
  for (const r of all.slice(at + 1)) if (r.t) expect(Date.parse(r.t)).toBeLessThan(dayEnd);
  await shot(page, "requests-missingday", "light", 1440, "missingDay");
});

test("noLogs: when no day of the range has a log, it says so, and not 'no matching requests'", async ({ page, context }) => {
  const s = await open(page, context, INGRESS, "noLogs");
  await expect(page.getByRole("heading", { name: "这段时间没有日志" })).toBeVisible();
  await expect(page.getByText("没有数据不等于没有请求")).toBeVisible();
  await expect(page.getByText("没有符合条件的请求")).toHaveCount(0);
  await expect(page.locator("table.requests")).toHaveCount(0);
  await shot(page, "requests-nologs", "light", 1440, "noLogs");
  await expectClean(s);
});

test("empty: 'no matching requests' is said once, and it is not the same as unfinished or no logs", async ({ page, context }) => {
  const s = await open(page, context, INGRESS, "empty");
  await expect(page.getByText("没有符合条件的请求。")).toHaveCount(1);
  await expect(page.getByText("还没查完")).toHaveCount(0);
  await expect(page.getByText("这段时间没有日志")).toHaveCount(0);
  await shot(page, "requests-empty", "light", 1440, "empty");
  await expectClean(s);
});

test("a read that fails is said once, with a retry, and the retry works", async ({ page, context }) => {
  const s = await open(page, context, INGRESS, "requestsDown");
  await expect(page.getByText("读不到请求记录。")).toHaveCount(1);
  await expect(page.getByRole("button", { name: "重试" })).toHaveCount(1);
  await expect(page.getByText("没有符合条件的请求")).toHaveCount(0);
  await expect(page.getByText(/connection refused/)).toBeHidden();
  await shot(page, "requests-error", "light", 1440, "requestsDown");
  await context.addCookies([{ name: "idp_stub", value: `normal.${s.id}`, url: "http://127.0.0.1:19290" }]);
  await page.getByRole("button", { name: "重试" }).click();
  await expect(rows(page)).toHaveCount(12);
  await expect(page.getByText("读不到请求记录。")).toHaveCount(0);
  await expectClean(s, { networkNoise: true });
});

test("loading: a skeleton while the first page comes; the page in view stays while an older one comes", async ({ page, context }) => {
  const s = await start(page, context, "slow");
  await visit(s, `${INGRESS}&page_size=5`);
  await expect(page.locator("[aria-busy=true] .skeleton").first()).toBeVisible({ timeout: 6000 });
  await expect(page.getByRole("status").filter({ hasText: "正在查询" })).toHaveCount(1);
  await expect(rows(page)).toHaveCount(5, { timeout: 8000 });
  await page.getByRole("button", { name: "下一页" }).click();
  await expect(page.getByRole("status").filter({ hasText: "正在读更早的" })).toHaveCount(1);
  await expect(rows(page)).toHaveCount(5); // 已有的还在
  await expect(page.locator(".pager-text")).toContainText("第 6–10 条", { timeout: 8000 });
});

// ---- 五类 ----
const BY_CLASS: Record<string, number> = { ok: 4, blocked: 3, upstream_error: 1, unauthenticated: 2, other: 2 };
const CLASS_BUTTON: Record<string, string> = { ok: "成功", blocked: "被拦下", upstream_error: "后端出错", unauthenticated: "令牌没过", other: "其它" };

test("each of the five classes, one click each: every row's mark agrees with the class, and the five add up to all", async ({ page, context }) => {
  const s = await open(page, context, INGRESS);
  let total = 0;
  for (const [cls, label] of Object.entries(CLASS_BUTTON)) {
    const before = (await queries(s)).length;
    await page.getByRole("button", { name: label, exact: true }).click();
    await expect.poll(async () => (await queries(s)).length).toBe(before + 1);
    await expect(page).toHaveURL(new RegExp(`class=${cls}`));
    await expect(page.getByRole("button", { name: label, exact: true })).toHaveAttribute("aria-pressed", "true");
    const rule: Record<string, RegExp> = {
      ok: /^\d{3}$/,
      upstream_error: /^5\d\d 后端出错$/,
      unauthenticated: /^40[13] 令牌没过$/,
      other: /^\d{3} (其它|没有网关的记录)$/,
      blocked: /^\d{3} (被限流|已封禁|被拦下)$/,
    };
    const readMarks = () => rows(page).evaluateAll((els) => els.map((e) => (e.querySelector(".badge") as HTMLElement).innerText.replace(/^\S\s*/, "").trim()));
    // 换类别的瞬间屏幕上还是上一类的行：等到列表是这一类的、每一行的标记都合这一类
    await expect.poll(async () => {
      const m = await readMarks();
      return m.length === BY_CLASS[cls] && m.every((x) => rule[cls].test(x));
    }, { message: `every mark of class ${cls} agrees` }).toBe(true);
    const marks = await readMarks();
    total += marks.length;
    expect((await queries(s)).at(-1)!.query.class).toBe(cls);
  }
  expect(total).toBe(12);
  await page.getByRole("button", { name: "全部", exact: true }).click();
  await expect(rows(page)).toHaveCount(12);
  await expect(page).not.toHaveURL(/class=/);
});

// ---- 搜索 ----
test("the search box finds by caller, path, decision id and trace id, and by the rest of the fields", async ({ page, context }) => {
  const s = await open(page, context, INGRESS);
  const search = page.getByLabel("搜索", { exact: true });
  const find = async (q: string, count: number) => {
    const before = (await queries(s)).length;
    await search.fill(q);
    await search.press("Enter");
    await expect.poll(async () => (await queries(s)).length).toBeGreaterThan(before);
    if (count === 0) await expect(page.getByText("没有符合条件的请求。")).toBeVisible();
    else await expect(rows(page)).toHaveCount(count);
  };
  await find("load-test", 1); // 调用方
  await expect(rowOf(page, /压测脚本/)).toBeVisible();
  await find("SKU-1002", 1); // 路径
  await expect(rowOf(page, /SKU-1002/)).toBeVisible();
  await find("dec-5a17cc51-0003", 1); // 判定编号
  await expect(rowOf(page, /压测脚本/)).toBeVisible();
  await find("myshop-0193", 3); // 租户（两个都是 myshop 商户的请求，加一条被限流的）
  await find("orders-service-prod", 3); // 后端（只在限流服务的行里；三条 myshop 的请求走这个后端）
  await find("没有这个东西", 0);
  await expect(page.getByText("还没查完")).toHaveCount(0);
  await find("", 12);
  await expect(page).not.toHaveURL(/q=/);
  // 出站：账户、操作、trace id
  await page.goto(`/ops/#${EGRESS}`);
  await expect(rows(page)).toHaveCount(5);
  await find("acct-wanb-0042", 4);
  await find("noSuchOperation", 1);
  await find("4bf92f3577b34da6", 1); // trace id
  await expect(rowOf(page, /POST/).first()).toBeVisible();
});

// ---- 详情 ----
async function pick(page: Page, re: RegExp) {
  await rowOf(page, re).locator(".req-pick").click();
  await expect(rowOf(page, re).locator(".req-pick")).toHaveAttribute("aria-pressed", "true");
}
const stepTitles = (page: Page) => detail(page).locator(".step-title").allInnerTexts();

test("detail: a rate-limited request", async ({ page, context }) => {
  await open(page, context, INGRESS);
  await pick(page, /429 被限流/);
  const d = detail(page);
  await expect(d.locator(".verdict")).toHaveText("被限流：超过了额度规则「tenant-myshop-0193-per-backend」的上限，限流服务拒绝了请求（429）。请求没有转给后端。");
  await expect(d.locator(".req-detail-head .badge")).toContainText("429 被限流");
  expect(await stepTitles(page)).toEqual(["网关收到请求", "限流检查：拒绝", "没有转给后端", "总共 3 毫秒"]);
  await expect(d.locator('[data-step="decision-0"]')).toContainText("超过额度，被限流（429）");
  await expect(d.locator('[data-step="decision-0"]')).toContainText("拒绝的规则：tenant-myshop-0193-per-backend");
  await expect(d.locator('[data-step="forward"]')).toContainText("检查拒绝，网关没有转发。");
  await expect(d.getByText("能走到准入检查，说明令牌验过了")).toBeVisible();
  await expect(d.locator(".fields")).toContainText("orders-service-prod-eu-west-1");
  await expect(d.locator(".fields")).toContainText("dec-5a17c880-0002");
  expect(await d.locator(".fields dt").allInnerTexts()).not.toContain("trace id");
  await shotViewport(page, "requests-detail-limited", "light", 1440, "normal");
  await shot(page, "requests-selected-limited", "light", 1440, "normal");
});

test("detail: a blocked caller", async ({ page, context }) => {
  await open(page, context, INGRESS);
  await pick(page, /403 已封禁/);
  const d = detail(page);
  await expect(d.locator(".verdict")).toContainText("被封禁：这个调用方（或它的租户）在封禁名单上");
  expect(await stepTitles(page)).toEqual(["网关收到请求", "限流检查：拒绝", "没有转给后端", "总共 2 毫秒"]);
});

test("detail: an upstream error on a write says the result is unknown", async ({ page, context }) => {
  await open(page, context, INGRESS);
  await pick(page, /502 后端出错/);
  const d = detail(page);
  await expect(d.locator(".verdict")).toContainText("后端出错：请求放行并转给了后端，后端出错或超时，网关应答 502。");
  await expect(d.locator(".verdict")).toContainText("这是写操作（PUT），结果未知");
  expect(await stepTitles(page)).toEqual(["网关收到请求", "限流检查：放行", "已转给后端", "总共 5001 毫秒"]);
});

test("detail: a token that did not pass, with and without a decision line", async ({ page, context }) => {
  await open(page, context, INGRESS);
  // 没有判定行：在判定之前就被拒绝，转没转不知道，不写判定
  await pick(page, /401 令牌没过/);
  const d = detail(page);
  await expect(d.locator(".verdict")).toHaveText("令牌没过：网关验令牌时就拒绝了请求（401），没有走到准入检查。");
  expect(await stepTitles(page)).toEqual(["网关收到请求", "有没有转给后端：不知道", "总共 1 毫秒"]);
  await expect(d.getByText("能走到准入检查，说明令牌验过了")).toHaveCount(0);
  // 有判定行（令牌里没有调用方）
  await pick(page, /403 令牌没过/);
  await expect(d.locator(".verdict")).toContainText("令牌没过：令牌里没有调用方（sub）");
  expect(await stepTitles(page)).toEqual(["网关收到请求", "限流检查：拒绝", "没有转给后端", "总共 1 毫秒"]);
  await expect(d.getByText("能走到准入检查，说明令牌验过了")).toHaveCount(0);
  // 选另一行，选中的跟着换，只有一行是选中的
  await expect(page.locator('.req-pick[aria-pressed="true"]')).toHaveCount(1);
});

test("detail: a request with only a decision line says there is no gateway line, and has no total", async ({ page, context }) => {
  await open(page, context, INGRESS);
  await pick(page, /只有准入检查的记录/);
  const d = detail(page);
  expect(await stepTitles(page)).toEqual(["没有网关的记录", "限流检查：放行", "有没有转给后端：不知道"]);
  await expect(d.locator('[data-step="gateway"]')).toContainText("准入检查确实做过");
  await expect(d.locator(".verdict")).toContainText("其它：只有准入检查的记录");
  await expect(d.locator(".badge")).toContainText("200 没有网关的记录");
});

test("detail: an egress request refused by gateway-authz, with account, operation and policy version, and no trace id when there is none", async ({ page, context }) => {
  await open(page, context, EGRESS);
  await pick(page, /403 账户已停用/);
  const d = detail(page);
  await expect(d.locator(".verdict")).toHaveText("出站被拒绝：账户已被停用。请求没有转给承运商。");
  expect(await stepTitles(page)).toEqual(["网关收到请求", "授权检查：拒绝", "没有转给承运商", "总共 3 毫秒"]);
  await expect(d.locator('[data-step="decision-0"]')).toContainText("账户已被停用");
  await expect(d.locator(".fields")).toContainText("acct-wanb-0042");
  await expect(d.locator(".fields")).toContainText("queryTracking");
  await expect(d.locator(".fields")).toContainText("p-17");
  expect(await d.locator(".fields dt").allInnerTexts()).not.toContain("trace id");
  await expect(d.getByRole("button", { name: "按 trace id 找" })).toHaveCount(0);
  await expect(d.getByRole("button", { name: /封禁此调用方/ })).toHaveCount(0); // 出站池没有按调用方封禁
  await shot(page, "requests-egress-denied", "light", 1440, "normal");
});

test("detail: egress, allowed with a trace id; 'find by trace id' searches for it; a 504 on a write", async ({ page, context }) => {
  const s = await open(page, context, EGRESS);
  await pick(page, /212 ms/);
  const d = detail(page);
  await expect(d.locator(".verdict")).toContainText("正常：请求放行并转给了承运商");
  expect(await stepTitles(page)).toEqual(["网关收到请求", "授权检查：放行", "已转给承运商", "总共 212 毫秒"]);
  await expect(d.locator(".fields")).toContainText("4bf92f3577b34da6a3ce929d0e0e4736");
  await d.getByRole("button", { name: "按 trace id 找" }).click();
  await expect(page).toHaveURL(/q=4bf92f3577b34da6a3ce929d0e0e4736/);
  await expect(rows(page)).toHaveCount(1);
  expect((await queries(s)).at(-1)!.query.q).toBe("4bf92f3577b34da6a3ce929d0e0e4736");
  await expect(detail(page)).toBeVisible(); // 按编号找、只有一条：直接打开它
  // 504，写操作
  await page.getByLabel("搜索", { exact: true }).fill("");
  await page.getByLabel("搜索", { exact: true }).press("Enter");
  await expect(rows(page)).toHaveCount(5);
  await pick(page, /504 后端出错/);
  await expect(detail(page).locator(".verdict")).toContainText("承运商出错或超时，网关应答 504。这是写操作（POST），结果未知");
});

test("detail: an egress request with only the authorisation line", async ({ page, context }) => {
  await open(page, context, EGRESS);
  await pick(page, /只有准入检查的记录/);
  const d = detail(page);
  expect(await stepTitles(page)).toEqual(["没有网关的记录", "授权检查：拒绝", "没有转给承运商"]);
  await expect(d.locator(".verdict")).toHaveText("出站被拒绝：这个操作已被停用。请求没有转给承运商。");
  await expect(d.locator(".fields")).toContainText("9a0364b9e99bb480dd25e1f0284c8555");
  await expect(d.locator(".fields")).toContainText("order.cancel");
});

test("detail: no step carries an invented time; only 'total' has milliseconds, and only the gateway line's own number; there is no 'token valid' step", async ({ page, context }) => {
  await open(page, context, INGRESS);
  const ms = /\d[\d,]*\s*(毫秒|ms)/;
  const check = async () => {
    const n = await rows(page).count();
    for (let i = 0; i < n; i++) {
      await page.locator(`[data-row-index="${i}"] .req-pick`).click();
      const steps = detail(page).locator(".step");
      const texts = await steps.evaluateAll((els) => els.map((e) => ({ key: e.getAttribute("data-step"), text: (e as HTMLElement).innerText })));
      const timed = texts.filter((t) => ms.test(t.text));
      expect(timed.length, `row ${i}`).toBeLessThanOrEqual(1);
      if (timed.length === 1) expect(timed[0].key).toBe("total");
      expect(texts.map((t) => t.text).join("\n"), `row ${i}`).not.toContain("令牌有效");
      // 总共的数就是这一行列表里写的耗时
      const listed = (await page.locator(`[data-row-index="${i}"] td.num`).innerText()).trim();
      const total = texts.find((t) => t.key === "total")?.text ?? "";
      if (listed !== "—") expect(total.replace(/,/g, "")).toContain(`总共 ${listed.replace(/[ ,]ms/g, "").replace(/,/g, "")} 毫秒`);
      else expect(total).not.toContain("总共");
    }
  };
  await check();
  await page.goto(`/ops/#${EGRESS}`);
  await expect(rows(page)).toHaveCount(5);
  await check();
});

test("detail: the actions search for this caller or backend, and the raw records fold open with the real JSON", async ({ page, context }) => {
  const s = await open(page, context, INGRESS);
  await pick(page, /429 被限流/);
  const d = detail(page);
  await expect(d.getByRole("button", { name: "只看这个调用方" })).toBeVisible();
  await expect(d.getByRole("link", { name: "在图上看" })).toHaveAttribute("href", /#\/overview\?sel=caller%3Aingress%3Ab0b4c5d2/);
  // 原始记录：折叠着，展开是网关行和判定行的原样
  await expect(d.locator("details.raw pre")).toBeHidden();
  await d.getByText("原始记录（JSON）").click();
  await expect(d.locator("details.raw pre")).toContainText('"refused_by": "tenant-myshop-0193-per-backend"');
  await expect(d.locator("details.raw pre")).toContainText('"decision_id": "dec-5a17c880-0002"');
  await d.getByRole("button", { name: "只看这个后端" }).click();
  await expect(page).toHaveURL(/q=orders-service-prod-eu-west-1/);
  await expect(rows(page)).toHaveCount(3);
  expect((await queries(s)).at(-1)!.query.q).toBe("orders-service-prod-eu-west-1");
  await pick(page, /429/);
  await detail(page).getByRole("button", { name: "只看这个调用方" }).click();
  await expect(page).toHaveURL(/q=b0b4c5d2-6f1e-4c0a-9d3b-0123456789ab/);
  await expect(page.getByLabel("搜索", { exact: true })).toHaveValue("b0b4c5d2-6f1e-4c0a-9d3b-0123456789ab");
  await expect(rows(page)).toHaveCount(3); // 这个调用方的三条
});

test("the ids in the detail and the path in the list can be copied; the buttons have names", async ({ page, context }) => {
  await open(page, context, EGRESS);
  await pick(page, /212 ms/);
  const d = detail(page);
  for (const name of ["复制调用方", "复制租户", "复制准入编号", "复制trace id", "复制账户", "复制操作", "复制路径"]) {
    await expect(d.getByRole("button", { name: new RegExp(`^${name}：`) }), name).toHaveCount(1);
  }
  await expect(page.locator("table.requests").getByRole("button", { name: /^复制路径：\/v1\/orders/ }).first()).toBeAttached();
});

test("the selected row has an accessible state, and a click on it again unselects", async ({ page, context }) => {
  await open(page, context, INGRESS);
  const b = rowOf(page, /429 被限流/).locator(".req-pick");
  await expect(b).toHaveAttribute("aria-pressed", "false");
  await b.click();
  await expect(b).toHaveAttribute("aria-pressed", "true");
  await expect(rowOf(page, /429 被限流/)).toHaveClass(/is-selected/);
  await b.click();
  await expect(b).toHaveAttribute("aria-pressed", "false");
  await expect(detail(page)).toHaveCount(0);
});

test("a request row stays on one line and the path takes the room the cell has; the full path is on the button", async ({ page, context }) => {
  await open(page, context, INGRESS);
  const first = rowOf(page, /orders\/by-reference/);
  const height = await first.evaluate((e) => e.getBoundingClientRect().height);
  const other = await rowOf(page, /SKU-1002/).evaluate((e) => e.getBoundingClientRect().height);
  expect(Math.abs(height - other)).toBeLessThan(20); // 长路径没有把行撑高
  // 用足这一格：路径右边到格子右边只剩复制按钮和一点空隙（不是固定截成几个字），而且被省略号截了
  // 详情没打开：「请求」一格吃掉剩下的全部宽度，不小于表格宽度的 40%，最长那条路径显示出来的字符数明显多于以前（以前约 28 个）
  const cell = await first.locator("td").nth(1).evaluate((td) => ({ w: td.clientWidth, t: (td.closest("table") as HTMLElement).clientWidth }));
  expect(cell.w).toBeGreaterThanOrEqual(cell.t * 0.4);
  const shown = await first.locator(".req-path").evaluate((e) => {
    const r = document.createRange();
    const text = e.firstChild as Text;
    let n = text.length;
    while (n > 0) {
      r.setStart(text, 0);
      r.setEnd(text, n);
      if (r.getBoundingClientRect().width <= e.clientWidth + 0.5) break;
      n--;
    }
    return n;
  });
  expect(shown).toBeGreaterThan(40);
  const m = await first.locator(".req-path").evaluate((e) => {
    const td = e.closest("td") as HTMLElement;
    const pad = parseFloat(getComputedStyle(td).paddingRight);
    return { gap: td.getBoundingClientRect().right - pad - e.getBoundingClientRect().right, cut: e.scrollWidth > e.clientWidth };
  });
  expect(m.cut).toBe(true);
  expect(m.gap).toBeLessThan(40);
  await expect(first.locator(".req-pick")).toHaveAttribute("title", /ORD-2026-12-09-000123456789\/shipments/);
});

test("narrow: the detail comes under the list and is brought into view; the page does not overflow", async ({ page, context }) => {
  await open(page, context, INGRESS, "normal", 390);
  await pick(page, /429 被限流/);
  const d = detail(page);
  await expect(d).toBeVisible();
  const [list, det] = await Promise.all([page.locator("table.requests").boundingBox(), d.boundingBox()]);
  expect(det!.y).toBeGreaterThan(list!.y + list!.height - 1);
  const m = await page.evaluate(() => ({ scroll: document.documentElement.scrollWidth, client: document.documentElement.clientWidth }));
  expect(m.scroll).toBeLessThanOrEqual(m.client);
  await shot(page, "requests-selected", "light", 390, "normal");
});

test("wide: the detail is on the right of the list at 1440 and 1280 and under it at 1100", async ({ page, context }) => {
  await open(page, context, INGRESS, "normal", 1440);
  await pick(page, /429 被限流/);
  let [list, det] = await Promise.all([page.locator("table.requests").boundingBox(), detail(page).boundingBox()]);
  expect(det!.x).toBeGreaterThan(list!.x + list!.width - 1);
  await page.setViewportSize({ width: 1280, height: 900 });
  [list, det] = await Promise.all([page.locator("table.requests").boundingBox(), detail(page).boundingBox()]);
  expect(det!.x).toBeGreaterThan(list!.x + list!.width - 1);
  await page.setViewportSize({ width: 1100, height: 900 });
  [list, det] = await Promise.all([page.locator("table.requests").boundingBox(), detail(page).boundingBox()]);
  expect(det!.y).toBeGreaterThan(list!.y + list!.height - 1);
});

test("dark: the selected row and the detail", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await page.emulateMedia({ colorScheme: "dark" });
  await page.setViewportSize({ width: 1440, height: 900 });
  await visit(s, INGRESS);
  await waitContent(page, "requests");
  await pick(page, /429 被限流/);
  await shot(page, "requests-selected-limited", "dark", 1440, "normal");
  await expectClean(s);
});

test("a condition that has no rows after a click clears the selected row and the detail", async ({ page, context }) => {
  await open(page, context, INGRESS);
  await pick(page, /429 被限流/);
  await page.getByRole("button", { name: "成功", exact: true }).click();
  await expect(rows(page)).toHaveCount(4);
  await expect(detail(page)).toHaveCount(0);
});

test("the filter bar is one row at 1440 (search, range, query; the pool is in the top bar) and the custom range adds a row only when chosen; 1280 and an open detail do not scroll sideways", async ({ page, context }) => {
  await open(page, context, INGRESS);
  const form = page.getByRole("form", { name: "请求筛选" });
  const box = await form.boundingBox();
  expect(box!.height).toBeLessThan(140);
  const ys = await Promise.all([page.getByLabel("搜索", { exact: true }), page.getByRole("button", { name: "查询", exact: true })].map(async (l) => (await l.boundingBox())!.y));
  expect(Math.max(...ys) - Math.min(...ys)).toBeLessThan(8);
  await expect(page.locator(".topbar").getByLabel("池", { exact: true })).toBeVisible();
  await expect(page.getByLabel("开始（本地时间）")).toHaveCount(0);
  await page.getByRole("radio", { name: "自定义" }).check();
  await expect(page.getByLabel("开始（本地时间）")).toBeVisible();
  for (const width of [1280, 1440]) {
    await page.setViewportSize({ width, height: 900 });
    await page.goto(`/ops/#${INGRESS}`);
    await page.reload();
    await expect(page.getByRole("radio", { name: "1 小时" })).toBeChecked();
    await expect(rows(page)).toHaveCount(12);
    await pick(page, /429 被限流/);
    const sizes = await page.locator(".table-wrap").evaluateAll((els) => els.map((e) => ({ scroll: e.scrollWidth, client: e.clientWidth })));
    for (const z of sizes) expect(z.scroll).toBeLessThanOrEqual(z.client);
    await noHorizontalOverflow(page);
  }
});
