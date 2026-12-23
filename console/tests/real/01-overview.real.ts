// 总览：真的 gateway-console 给出的 attention 渲染出来；把替身看守（看守自己的导出器写的指标文本）切到几种状态，
// 页面上各出现对应的那一项，话不是原始的 kind。靠时间窗口的规则（for:）在这里不等够时间，只记「刚出现时不报，或报成至少从…起」，
// 另有一条慢的（最后一个用例，约 70 秒）真的等一分钟，看「看守读不到」从不报变成报、起点不是「至少」。
import { expect, test } from "@playwright/test";
import { apiGet, begin, control, expectClean, resetKeepers, setKeeper, visit, waitContent } from "./support";

const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));
type Item = { kind: string; pool: string; severity: string; since?: string; since_is_lower_bound?: boolean; facts: Record<string, unknown> };
const attention = async (request: import("@playwright/test").APIRequestContext) => (await apiGet<{ attention: Item[] }>(request, "/overview")).body.attention;
const kinds = (items: Item[]) => items.map((i) => `${i.pool}:${i.kind}`).sort();

// 「先是好的、后来坏了」：坏之前先抓一次好的，隔开一秒，让两个样本的时刻分得开。
// （控制台以前把相隔不到 5 秒的两次抓取并成一次，起点会被推到现在；2026-12-10 改了，见 history.go 与 history_test.go。）
async function healthySampleThenWait(request: import("@playwright/test").APIRequestContext) {
  await attention(request);
  await sleep(1100);
}

test.afterEach(async ({ request }) => {
  await resetKeepers(request);
});

test("healthy: nothing to attend to, the pool table reads the real exporter's text, the shell shows the label and the sign-out link", async ({ page, context, request }) => {
  const s = await begin(page, context);
  await visit(s, "/overview?view=table");
  await waitContent(page, "overview");
  await expect(page.getByText("现在没有需要处理的事。")).toBeVisible();
  await expect(page.locator("li.attn")).toHaveCount(0);
  const row = (n: string) => page.getByRole("row", { name: new RegExp(`^${n}`) });
  await expect(row("ingress")).toContainText("正常");
  await expect(row("ingress")).toContainText("#2");
  await expect(row("ingress")).toContainText("2 条规则");
  await expect(row("ingress")).toContainText("gateway-limiter.crt");
  await expect(row("wanbexpress")).toContainText("正常");
  await expect(row("wanbexpress")).toContainText("gateway-authz.crt");
  // 侧栏：环境标识来自 --environment-label，退出登录指向登录代理的 sign_out
  await expect(page.getByText("真进程·开发机")).toBeVisible();
  await expect(page.getByRole("link", { name: "退出登录" })).toHaveAttribute("href", /\/ops\/oauth2\/sign_out\?rd=/);
  // 左下角是名单文件里的名字，提示里是令牌里的 sub
  await expect(page.locator(".side-user .who")).toHaveText("操作员甲");
  await expect(page.locator(".side-user .who")).toHaveAttribute("title", "op-alice");
  expect((await attention(request)).length).toBe(0);
  await expectClean(s);
});

test("keeper unreachable: not reported while the 1 minute has not passed; after a console restart it is reported as 'at least from'", async ({ page, context, request }) => {
  const s = await begin(page, context);
  await healthySampleThenWait(request);
  await setKeeper(request, "ingress", "unreachable");
  // 刚出现：控制台看见好的、后来坏的，不足一分钟，规则 for: 1m 还没到，不报；总览的池表已经写读不到
  expect(kinds(await attention(request))).not.toContain("ingress:keeper_down");
  await visit(s, "/overview?view=table");
  await waitContent(page, "overview");
  await expect(page.getByRole("row", { name: /^ingress/ })).toContainText("读不到");
  await expect(page.locator('li.attn[data-kind="keeper_down"]')).toHaveCount(0);

  // 控制台重启：它手里只有坏的样本，照实报出，起点标成「至少从」
  await control(request, "/console/restart", {});
  await page.reload();
  await waitContent(page, "overview");
  const item = page.locator('li.attn[data-kind="keeper_down"]');
  await expect(item).toHaveCount(1);
  await expect(item).toContainText("ingress 的守护程序读不到");
  await expect(item).toContainText(/至少从 \d{4}-\d\d-\d\d \d\d:\d\d:\d\d 起/);
  await expect(item.locator(".badge")).toContainText("要处理");
  await expect(page.locator("main")).not.toContainText("keeper_down");
  const real = (await attention(request)).find((i) => i.kind === "keeper_down")!;
  expect(real.since_is_lower_bound).toBe(true);
  expect(real.severity).toBe("action");
  await expectClean(s, { networkNoise: true });
});

test("pool not whole (a container is down): reported 'at least from' after a restart, in words", async ({ page, context, request }) => {
  const s = await begin(page, context);
  await healthySampleThenWait(request);
  await setKeeper(request, "ingress", "not_whole");
  await attention(request);
  // 刚出现、不足 2 分钟：不报（照实记下），池表里已经是要处理
  expect(kinds(await attention(request))).not.toContain("ingress:pool_not_whole");
  await control(request, "/console/restart", {});
  await visit(s, "/overview");
  await waitContent(page, "overview");
  const item = page.locator('li.attn[data-kind="pool_not_whole"]');
  await expect(item).toHaveCount(1);
  await expect(item).toContainText("ingress");
  await expect(item).toContainText("至少从");
  await expect(item.locator(".attn-consequence")).toContainText("网关没在跑时请求得到 502");
  await expect(page.locator("main")).not.toContainText("pool_not_whole");
  const real = (await attention(request)).find((i) => i.kind === "pool_not_whole")!;
  expect(real.facts).toMatchObject({ condition: "down" });
  await expectClean(s);
});

test("upstream address not followed, and a tended service not running: each its own item, from when it was first seen", async ({ page, context, request }) => {
  const s = await begin(page, context);
  await healthySampleThenWait(request);
  await setKeeper(request, "wanbexpress", "unfollowed");
  const items = await attention(request);
  const u = items.find((i) => i.kind === "upstream_unfollowed")!;
  expect(u, "upstream_unfollowed").toBeTruthy();
  expect(u.facts).toMatchObject({ count: 1 });
  expect(u.since_is_lower_bound).toBeFalsy(); // 先看到好的、后来才这样：起点是看见的
  await visit(s, "/overview");
  await waitContent(page, "overview");
  const item = page.locator('li.attn[data-kind="upstream_unfollowed"]');
  await expect(item).toHaveCount(1);
  await expect(item).toContainText("wanbexpress 有 1 个后端换了地址，网关还没有跟上");
  await expect(item).toContainText(/从 \d{4}-\d\d-\d\d \d\d:\d\d:\d\d 起/);
  await expect(item).not.toContainText("至少从");
  await expect(item.locator(".badge")).toContainText("要留意");

  await setKeeper(request, "wanbexpress", "tended_down");
  await sleep(5500);
  await page.getByRole("button", { name: "立即刷新" }).click();
  const down = page.locator('li.attn[data-kind="tended_service_down"]');
  await expect(down).toHaveCount(1);
  await expect(down).toContainText("authz-state");
  await expect(down.locator(".badge")).toContainText("要处理");
  await expect(page.locator('li.attn[data-kind="upstream_unfollowed"]')).toHaveCount(0); // 同一时刻只有一种状态
  await expect(page.locator("main")).not.toContainText("tended_service_down");
  await expect(page.locator("main")).not.toContainText("upstream_unfollowed");
  await expectClean(s);
});

test("keeper stale and stalled: reported at once (no for:), the pool page says 'unknown' for what only the keeper knows", async ({ page, context, request }) => {
  const s = await begin(page, context);
  await setKeeper(request, "ingress", "stale");
  let items = await attention(request);
  expect(kinds(items)).toContain("ingress:keeper_stale");
  expect(kinds(items)).not.toContain("ingress:keeper_stalled");
  await visit(s, "/overview?view=table");
  await waitContent(page, "overview");
  await expect(page.locator('li.attn[data-kind="keeper_stale"]')).toContainText("ingress");
  await expect(page.getByRole("row", { name: /^ingress/ })).toContainText("要留意");
  await page.goto("/ops/#/pool?pool=ingress");
  await expect(page.getByRole("heading", { name: "逐项检查" })).toBeVisible();
  await expect(page.locator("main")).toContainText("不知道");

  await setKeeper(request, "ingress", "stalled");
  items = await attention(request);
  expect(kinds(items)).toContain("ingress:keeper_stalled");
  expect(items.find((i) => i.kind === "keeper_stalled")!.severity).toBe("action");
  await visit(s, "/overview?view=table");
  await waitContent(page, "overview");
  const stalled = page.locator('li.attn[data-kind="keeper_stalled"]');
  await expect(stalled).toHaveCount(1);
  await expect(stalled.locator(".badge")).toContainText("要处理");
  await expect(page.locator("main")).not.toContainText("keeper_stalled");
  await expectClean(s);
});

test("the keeper brought the pool back and put the snapshot back: counters that went up are reported", async ({ page, context, request }) => {
  const s = await begin(page, context);
  await healthySampleThenWait(request);
  await setKeeper(request, "ingress", "brought_back");
  await setKeeper(request, "wanbexpress", "snapshot_put_back");
  const items = await attention(request);
  expect(kinds(items)).toContain("ingress:pool_brought_back");
  expect(kinds(items)).toContain("wanbexpress:pool_snapshot_put_back");
  await visit(s, "/overview");
  await waitContent(page, "overview");
  await expect(page.locator('li.attn[data-kind="pool_brought_back"]')).toContainText(/从 \d{4}-/);
  await expect(page.locator('li.attn[data-kind="pool_snapshot_put_back"]')).toHaveCount(1);
  await expect(page.locator("main")).not.toContainText("pool_brought_back");
  await expect(page.locator("main")).not.toContainText("pool_snapshot_put_back");
  await expectClean(s);
});

test("a certificate about to expire (a real file in the pool's pki directory): watch at 20 days, action at 5", async ({ page, context, request }) => {
  const s = await begin(page, context);
  await control(request, "/cert", { days: 20 });
  let cert = (await attention(request)).find((i) => i.kind === "certificate_expiring")!;
  expect(cert.severity).toBe("watch");
  await visit(s, "/overview");
  await waitContent(page, "overview");
  const item = page.locator('li.attn[data-kind="certificate_expiring"]');
  await expect(item).toHaveCount(1);
  await expect(item).toContainText("gateway.crt");
  await expect(item).toContainText(/(19|20) 天/);
  await expect(item.locator(".badge")).toContainText("要留意");
  await control(request, "/cert", { days: 5 });
  cert = (await attention(request)).find((i) => i.kind === "certificate_expiring")!;
  expect(cert.severity).toBe("action");
  await page.getByRole("button", { name: "立即刷新" }).click();
  await expect(item.locator(".badge")).toContainText("要处理");
  await expectClean(s);
});

test("keeper unreachable for a full minute: reported with a seen start ('from', not 'at least from') — waits about 70 seconds", async ({ page, context, request }) => {
  test.setTimeout(150_000);
  const s = await begin(page, context);
  await healthySampleThenWait(request);
  await setKeeper(request, "ingress", "unreachable");
  const started = Date.now();
  let item: Item | undefined;
  while (Date.now() - started < 100_000) {
    item = (await attention(request)).find((i) => i.kind === "keeper_down");
    if (item) break;
    // 这一条是慢轮询（7 秒一次）；快轮询的在下一条。
    await sleep(7000);
  }
  expect(item, "keeper_down appeared").toBeTruthy();
  const waited = (Date.now() - started) / 1000;
  console.log(`keeper_down appeared after ${waited.toFixed(0)} s; since=${item!.since} lower_bound=${item!.since_is_lower_bound ?? false}`);
  expect(waited).toBeGreaterThanOrEqual(55);
  expect(item!.since_is_lower_bound).toBeFalsy();
  await visit(s, "/overview");
  await waitContent(page, "overview");
  const row = page.locator('li.attn[data-kind="keeper_down"]');
  await expect(row).toContainText(/从 \d{4}-/);
  await expect(row).not.toContainText("至少从");
  await expectClean(s, { networkNoise: true });
});

test("keeper unreachable, the overview read every 3 seconds: reported after about a minute, and the start is when it really began", async ({ page, context, request }) => {
  test.setTimeout(150_000);
  const s = await begin(page, context);
  await healthySampleThenWait(request);
  const broke = Date.now();
  await setKeeper(request, "ingress", "unreachable");
  let item: Item | undefined;
  let polls = 0;
  while (Date.now() - broke < 100_000) {
    polls++;
    item = (await attention(request)).find((i) => i.kind === "keeper_down");
    if (item) break;
    await sleep(3000);
  }
  expect(item, "keeper_down appeared").toBeTruthy();
  const waited = (Date.now() - broke) / 1000;
  console.log(`keeper_down (polled every 3 s, ${polls} polls) appeared after ${waited.toFixed(0)} s; since=${item!.since} lower_bound=${item!.since_is_lower_bound ?? false}`);
  expect(waited).toBeGreaterThanOrEqual(55);
  expect(waited).toBeLessThan(75);
  expect(item!.since_is_lower_bound).toBeFalsy();
  // 起点是真正坏的那一刻（误差不超过一次轮询的间隔，加上时间戳只写到秒）
  const since = Date.parse(item!.since!);
  expect(since).toBeGreaterThanOrEqual(broke - 1000);
  expect(since).toBeLessThanOrEqual(broke + 4000);
  await visit(s, "/overview");
  await waitContent(page, "overview");
  await expect(page.locator('li.attn[data-kind="keeper_down"]')).toContainText(/从 \d{4}-/);
  await expect(page.locator('li.attn[data-kind="keeper_down"]')).not.toContainText("至少从");
  await expectClean(s, { networkNoise: true });
});

// 三种带持续时间、上一轮没有逐个走过的看守状态：检查没成功（2 分钟）、核对没确认（5 分钟）、要重启（5 分钟）。
// 不真等：刚出现不报；控制台重启之后样本只剩坏的，报成「至少从…起」。
for (const c of [
  { state: "look_failing", kind: "keeper_look_failing", severity: "watch", text: "检查都没成功" },
  { state: "not_confirmed", kind: "pool_not_confirmed", severity: "action", text: "确认" },
  { state: "restart_pending", kind: "pool_restart_pending", severity: "watch", text: "重启" },
] as const) {
  test(`${c.state}: not reported when it has just appeared; after a console restart reported as 'at least from'`, async ({ page, context, request }) => {
    const s = await begin(page, context);
    await healthySampleThenWait(request);
    await setKeeper(request, "ingress", c.state);
    await attention(request);
    await sleep(1100);
    expect(kinds(await attention(request)), "just appeared").not.toContain(`ingress:${c.kind}`);
    await control(request, "/console/restart", {});
    const item = (await attention(request)).find((i) => i.kind === c.kind && i.pool === "ingress");
    expect(item, `${c.kind} after the restart`).toBeTruthy();
    expect(item!.since_is_lower_bound).toBe(true);
    expect(item!.severity).toBe(c.severity);
    await visit(s, "/overview");
    await waitContent(page, "overview");
    const row = page.locator(`li.attn[data-kind="${c.kind}"]`);
    await expect(row).toHaveCount(1);
    await expect(row).toContainText("ingress");
    await expect(row).toContainText(/至少从 \d{4}-\d\d-\d\d \d\d:\d\d:\d\d 起/);
    await expect(row).toContainText(c.text);
    await expect(page.locator("main")).not.toContainText(c.kind);
    await expectClean(s);
  });
}
