// 总览的版面：顶栏的一句结论、没有请求的池收成一行、流量接在图的下面并跟着选中的池、大屏上不留大块空白。
// 四条验收：不点不滚就知道有没有事、在哪个池；从看见被封的调用方到解封对话框最多点 2 次；点 1 次看一个池的流量；从笔记本到大屏中间没有空白。
import { expect, test, type Page } from "@playwright/test";
import { stats as statsReport } from "./stub/stats.mjs";
import { expectClean, lowContrastText, noHorizontalOverflow, smallTargets, start, visit, waitContent, type Scenario } from "./helpers";

const verdict = (page: Page) => page.locator(".topbar .verdict");
const lane = (page: Page, pool: string) => page.locator(`.lane[data-pool="${pool}"]`);
const node = (page: Page, id: string) => page.locator(`[data-node="${id}"]`);
const traffic = (page: Page) => page.locator("section.traffic");
const kpi = (page: Page, id: string) => page.locator(`[data-kpi="${id}"]`);
const refresh = (page: Page) => page.getByRole("button", { name: "立即刷新" }).click();

async function open(page: Page, context: Parameters<typeof start>[1], scenario: Scenario, hash = "/overview", size = { width: 1440, height: 900 }) {
  const s = await start(page, context, scenario);
  await page.setViewportSize(size);
  await page.goto("about:blank"); // 同一个测试里换情形再开一次：只换 # 后面的部分浏览器不会重新加载
  await visit(s, hash);
  await waitContent(page, "overview");
  await expect(page.locator(".lane[aria-busy], .traffic [aria-busy]")).toHaveCount(0);
  return s;
}

test.describe("the verdict in the top bar", () => {
  test("nothing wrong and nothing coming in: one sentence says both, without a click or a scroll", async ({ page, context }) => {
    const s = await open(page, context, "lull");
    await expect(verdict(page)).toHaveAttribute("data-verdict", "ok");
    await expect(verdict(page)).toContainText("3 个池都正常");
    await expect(verdict(page)).toContainText("过去 1 小时没有请求");
    await expect(verdict(page).getByRole("button")).toHaveCount(0);
    await expect(verdict(page)).toBeInViewport({ ratio: 1 });
    await expectClean(s);
  });

  test("something wrong: how many, in which pools, the worst pool first; it stays while scrolling, and one click shows that pool's items", async ({ page, context }) => {
    const s = await open(page, context, "normal");
    await expect(verdict(page)).toHaveAttribute("data-verdict", "action");
    await expect(verdict(page).getByRole("status")).toContainText("1 项要处理，3 项要留意");
    await expect(verdict(page)).toContainText(/过去 1 小时 [\d,]+ 个请求，\d+(\.\d)?% 成功/);
    await expect(verdict(page).getByRole("button")).toHaveText([/^ingress 2 项$/, /^(wanbexpress|sfintl) 1 项$/, /^(wanbexpress|sfintl) 1 项$/]);
    await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
    await expect(verdict(page)).toBeInViewport({ ratio: 1 });
    const pick = verdict(page).getByRole("button", { name: /^ingress/ });
    await pick.click();
    await expect(pick).toHaveAttribute("aria-pressed", "true");
    const items = page.locator(".inspector li[data-kind]");
    await expect(items).toHaveCount(2);
    await expect(items.filter({ hasText: "封禁已经超过 7 天" }).getByRole("link", { name: "看封禁" })).toHaveAttribute("href", /#\/limits\?/);
    await expectClean(s);
  });

  test("many pools with something wrong, and long names: three are named, the rest counted, and the bar never covers the details", async ({ page, context }) => {
    const s = await start(page, context, "normal");
    await page.route("**/ops/v1/overview", async (r) => {
      const d = await (await r.fetch()).json();
      const item = d.attention.find((a: { severity: string }) => a.severity === "watch");
      for (let i = 0; i < 6; i++) {
        const name = `a-pool-with-quite-a-long-name-${i}`;
        d.pools.push({ ...d.pools[1], name });
        d.attention.push({ ...item, pool: name });
      }
      await r.fulfill({ json: d });
    });
    for (const width of [1280, 1366, 1920]) {
      await page.setViewportSize({ width, height: 768 });
      await page.goto("about:blank");
      await visit(s, "/overview?sel=routes:ingress");
      await expect(page.locator(".inspector")).toBeVisible();
      await expect(verdict(page).getByRole("button")).toHaveCount(3);
      await expect(verdict(page).getByRole("button").first()).toHaveText(/^ingress 2 项$/);
      await expect(verdict(page)).toContainText("另外 6 个池");
      await page.evaluate(() => window.scrollTo(0, 600));
      const bar = (await page.locator(".topbar").boundingBox())!;
      expect((await page.locator(".inspector").boundingBox())!.y).toBeGreaterThanOrEqual(bar.y + bar.height);
      await noHorizontalOverflow(page);
    }
  });

  test("a pool that cannot be read is never called fine", async ({ page, context }) => {
    for (const scenario of ["poolDown", "poolDownFresh"] as const) {
      await open(page, context, scenario);
      await expect(verdict(page)).not.toHaveAttribute("data-verdict", "ok");
      await expect(verdict(page)).not.toContainText("都正常");
      await expect(verdict(page).getByRole("button", { name: /^sfintl/ })).toBeVisible();
    }
  });

  test("numbers that are missing or partial are said to be so, never 'no requests'", async ({ page, context }) => {
    await open(page, context, "statsNone");
    await expect(verdict(page)).toContainText("没有流量数据");
    await expect(verdict(page)).not.toContainText("没有请求");
    await open(page, context, "statsGap");
    await expect(verdict(page)).toContainText(/其中 1[4-7] 分钟没有数据/);
    // 没有配读口：不提流量，也不报错
    await page.route("**/ops/v1/stats*", (r) => r.fulfill({ status: 404, contentType: "application/json", body: '{"error":"not_found"}' }));
    await page.reload();
    await waitContent(page, "overview");
    await expect(verdict(page).locator(".verdict-traffic")).toHaveCount(0);
    await expect(page.locator(".lane-body")).toHaveCount(3); // 不知道有没有请求的池不收
  });

  test("a refresh that fails: the sentence says of when it is", async ({ page, context }) => {
    await open(page, context, "lull");
    await page.route("**/ops/v1/overview", (r) => r.fulfill({ status: 502, contentType: "application/json", body: '{"error":"downstream_unreachable"}' }));
    await refresh(page);
    await expect(verdict(page).getByRole("status")).toContainText(/\d\d:\d\d 时：3 个池都正常/);
  });
});

test.describe("pools with nothing to show", () => {
  test("they start as one line each that keeps the four layers: gate, release and state, lined up with the column heads", async ({ page, context }) => {
    const s = await open(page, context, "lull");
    await expect(page.locator(".lane")).toHaveCount(3);
    await expect(page.locator(".lane-body")).toHaveCount(0);
    await expect(page.locator(".lanes-bar")).toContainText("3 个池，展开了 0 个，没有请求又正常的收成一行");
    await expect(node(page, "gate:ingress")).toHaveText("封禁 3，额度规则 3");
    await expect(node(page, "routes:ingress")).toHaveText("发布 #2112 条");
    await expect(lane(page, "ingress").locator(".lane-now")).toHaveText(/正常\s*没有请求/);
    const x = (sel: string) => page.locator(sel).evaluate((e) => e.getBoundingClientRect().left);
    expect(Math.abs((await x('[data-node="gate:ingress"]')) - (await x(".layer:nth-child(2)")))).toBeLessThanOrEqual(1);
    expect(Math.abs((await x('[data-node="routes:sfintl"]')) - (await x(".layer:nth-child(3)")))).toBeLessThanOrEqual(1);
    for (const l of await page.locator(".lane").all()) expect((await l.boundingBox())!.height).toBeLessThan(56);
    // 键盘：一个停靠点，方向键在各行的两格之间走
    await expect(page.locator('.lanes [data-node][tabindex="0"]')).toHaveCount(1);
    await node(page, "gate:ingress").focus();
    await page.keyboard.press("ArrowRight");
    await expect(node(page, "routes:ingress")).toBeFocused();
    await page.keyboard.press("ArrowDown");
    await expect(node(page, "routes:wanbexpress")).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(page.locator(".inspector").getByRole("heading", { level: 2 })).toHaveText("路由和发布");
    await expect(page.locator(".lane-body")).toHaveCount(0); // 看详情不把行撑开
    await expectClean(s);
  });

  test("a refresh never opens or closes a pool by itself; choosing a longer range opens the ones that had requests; what the user folded stays", async ({ page, context }) => {
    let scenario = "lull";
    await page.route("**/ops/v1/stats*", (r) => {
      const q = new URL(r.request().url()).searchParams;
      return r.fulfill({ json: statsReport(q, scenario, q.get("pool") || undefined).body });
    });
    await open(page, context, "lull");
    await expect(page.locator(".lane-body")).toHaveCount(0);
    scenario = "normal";
    await refresh(page);
    await expect(lane(page, "ingress").locator(".lane-rate")).toContainText(/[\d,]+ 个请求，被拦下/); // 数字跟着变
    await expect(page.locator(".lane-body")).toHaveCount(0); // 版面不变
    await expect(page.locator(".lanes-bar")).not.toContainText("没有请求又正常的收成一行"); // 那句话不再是真的
    scenario = "lull";
    await lane(page, "sfintl").getByRole("button", { name: "sfintl 的分层图" }).click();
    await lane(page, "sfintl").getByRole("button", { name: "sfintl 的分层图" }).click();
    await page.getByText("24 小时", { exact: true }).click();
    await expect(lane(page, "ingress").locator(".lane-body")).toBeVisible();
    await expect(lane(page, "wanbexpress").locator(".lane-body")).toBeVisible();
    await expect(lane(page, "sfintl").locator(".lane-body")).toHaveCount(0);
    // 换回来也不自己收
    await page.getByText("1 小时", { exact: true }).click();
    await expect(verdict(page)).toContainText("过去 1 小时没有请求");
    await expect(page.locator(".lane-body")).toHaveCount(2);
  });

  test("slow numbers: the map does not wait for them more than a second", async ({ page, context }) => {
    const s = await start(page, context, "normal");
    await page.setViewportSize({ width: 1440, height: 900 });
    let go = () => {};
    const held = new Promise<void>((r) => (go = r));
    await page.route("**/ops/v1/stats*", async (r) => { await held; await r.fallback(); });
    await visit(s, "/overview");
    await expect(page.locator(".lane-body")).toHaveCount(3, { timeout: 4000 });
    await expect(verdict(page)).toContainText("1 项要处理");
    await expect(verdict(page).locator(".verdict-traffic")).toHaveCount(0);
    go();
    await expect(verdict(page).locator(".verdict-traffic")).toContainText("个请求");
  });
});

test.describe("traffic under the map", () => {
  test("one click shows one pool's traffic, the same number as on the map; back to all pools; the verdict keeps counting all", async ({ page, context }) => {
    const s = await open(page, context, "normal");
    await expect(traffic(page)).toHaveAttribute("data-scope", "all");
    await expect(traffic(page).locator(".traffic-head")).toContainText("3 个池合计");
    const all = await kpi(page, "requests").locator(".kpi-value").innerText();
    const said = await verdict(page).locator(".verdict-traffic").innerText();
    await node(page, "gate:wanbexpress").click();
    await expect(traffic(page)).toHaveAttribute("data-scope", "wanbexpress");
    await expect(traffic(page).locator(".traffic-head")).toContainText("只算 wanbexpress");
    await expect(kpi(page, "requests").locator(".kpi-value")).not.toHaveText(all);
    await expect(kpi(page, "requests").locator(".kpi-value")).toHaveText(await lane(page, "wanbexpress").locator(".lane-rate strong").innerText());
    await expect(page.locator("section[aria-labelledby=callers-h] tbody tr a").first()).toContainText("acct-wanb");
    expect(await verdict(page).locator(".verdict-traffic").innerText()).toBe(said);
    await traffic(page).getByRole("button", { name: "看所有池合计" }).click();
    await expect(kpi(page, "requests").locator(".kpi-value")).toHaveText(all);
    await traffic(page).getByRole("button", { name: "只看 wanbexpress" }).click();
    await expect(traffic(page)).toHaveAttribute("data-scope", "wanbexpress");
    // 关掉详情，回到合计
    await page.locator(".inspector").getByRole("button", { name: /回到需要处理/ }).click();
    await expect(traffic(page)).toHaveAttribute("data-scope", "all");
    await expectClean(s);
  });

  test("switching pools: the old numbers stay, dimmed, until the new ones are there; a late answer for the pool before is dropped", async ({ page, context }) => {
    await open(page, context, "normal");
    const height = (await traffic(page).boundingBox())!.height;
    const release: Record<string, () => void> = {};
    await page.route(/\/ops\/v1\/stats\?.*pool=(\w+)/, async (r) => {
      const pool = new URL(r.request().url()).searchParams.get("pool")!;
      await new Promise<void>((ok) => (release[pool] = ok));
      await r.fallback();
    });
    await node(page, "gate:ingress").click();
    await expect(traffic(page).locator("[aria-busy=true]")).toBeVisible();
    expect(Math.abs((await traffic(page).boundingBox())!.height - height)).toBeLessThan(40);
    await node(page, "gate:sfintl").click();
    await expect.poll(() => Object.keys(release).sort()).toEqual(["ingress", "sfintl"]);
    release.sfintl();
    const sfintl = await lane(page, "sfintl").locator(".lane-rate strong").innerText();
    await expect(kpi(page, "requests").locator(".kpi-value")).toHaveText(sfintl);
    release.ingress();
    await page.waitForTimeout(300);
    await expect(kpi(page, "requests").locator(".kpi-value")).toHaveText(sfintl);
  });

  test("no requests in the range: one sentence instead of four zeros, and the last 24 hours below, labelled", async ({ page, context }) => {
    const s = await open(page, context, "lull");
    await expect(traffic(page).locator(".traffic-none")).toContainText("过去 1 小时没有请求");
    await expect(traffic(page).locator(".traffic-none")).toContainText("下面是过去 24 小时的");
    await expect(kpi(page, "requests").locator(".kpi-value")).toHaveText(/^\d{1,3}(,\d{3})+$/);
    await expect(page.locator(".chart .panel-title small").first()).toContainText("每 15 分钟一根柱");
    await expectClean(s);
  });

  test("one pool's numbers cannot be read: said there with a retry, the map and the verdict stay", async ({ page, context }) => {
    await open(page, context, "normal");
    let fail = true;
    await page.route(/\/ops\/v1\/stats\?.*pool=/, (r) => (fail ? r.fulfill({ status: 502, contentType: "application/json", body: '{"error":"downstream_unreachable"}' }) : r.fallback()));
    await node(page, "gate:sfintl").click();
    const alert = traffic(page).getByRole("alert").filter({ hasText: "读不到流量数字" });
    await expect(alert).toBeVisible();
    await expect(verdict(page).locator(".verdict-traffic")).toContainText("个请求");
    fail = false;
    await alert.getByRole("button", { name: "重试" }).click();
    await expect(kpi(page, "requests")).toBeVisible();
    await expect(alert).toHaveCount(0);
  });
});

test("from seeing a blocked caller to the unblock dialog: two clicks, whether the pool is open or one line", async ({ page, context }) => {
  await open(page, context, "normal");
  await lane(page, "ingress").locator(".n-chip .node", { hasText: "压测脚本" }).click();
  await page.getByRole("menuitem", { name: /^解封/ }).click();
  await expect(page.getByRole("dialog", { name: /解封/ })).toBeVisible();
  await open(page, context, "lull");
  await node(page, "gate:ingress").click();
  await page.locator(".inspector").getByRole("button", { name: /^解封/ }).first().click();
  await expect(page.getByRole("dialog", { name: /解封/ })).toBeVisible();
});

// 图和流量之间的距离，不随右边多长而变；卡片不无限变宽；右栏随屏幕变宽
const SIZES = [[1366, 768], [1440, 900], [1920, 1080], [2560, 1305]] as const;
for (const [width, height] of SIZES) for (const scenario of ["lull", "normal"] as const)
  test(`${width}x${height} ${scenario}: no blank stretch between the map and the traffic, whatever is selected`, async ({ page, context }) => {
    const s = await open(page, context, scenario, "/overview", { width, height });
    for (const id of ["", "routes:ingress", "routes:wanbexpress", "gate:ingress"]) {
      if (id) await node(page, id).click();
      await expect(page.locator(".traffic [aria-busy=true]")).toHaveCount(0);
      const m = await page.evaluate(() => {
        const box = (q: string) => document.querySelector(q)!.getBoundingClientRect();
        const wide = (q: string) => Math.max(0, ...Array.from(document.querySelectorAll(q), (e) => e.getBoundingClientRect().width));
        return { gap: box(".below").top - box(".board").bottom, over: box(".rail").left - box(".below").right, rail: box(".rail").width, card: wide(".lane .node-wrap") };
      });
      expect(m.gap, `gap with ${id || "nothing"} selected`).toBeLessThanOrEqual(20);
      expect(m.over, "traffic stays in the middle column").toBeGreaterThan(0);
      expect(m.card, "cards stop growing").toBeLessThanOrEqual(340);
      if (width >= 1920) expect(m.rail, "the details use the room").toBeGreaterThan(420);
    }
    await noHorizontalOverflow(page);
    await expectClean(s);
  });

for (const scheme of ["light", "dark"] as const) for (const width of [390, 700, 1920])
  test(`${scheme} ${width}: pools as one line, legible, targets big enough, nothing sticks out`, async ({ page, context }) => {
    await page.emulateMedia({ colorScheme: scheme, reducedMotion: "reduce" });
    const s = await open(page, context, "lull", "/overview", { width, height: 900 });
    await noHorizontalOverflow(page);
    expect(await lowContrastText(page), "low contrast text").toEqual([]);
    expect(await smallTargets(page), "small targets").toEqual([]);
    // 窄屏上池都收着，不是因为没有请求
    if (width < 1000) await expect(page.locator(".lanes-bar")).toHaveText(/^3 个池，展开了 0 个\s*全部展开$/);
    await expect(page.locator('.lanes [data-node][tabindex="0"]')).toHaveCount(width < 1000 ? 0 : 1);
    await expectClean(s);
  });
