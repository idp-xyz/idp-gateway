// 页面之间来回：从一条请求看出是什么拦的它、当场处理；拿着一个编号找到它；登录过期不丢填好的东西；后端出错看得见。
import { expect, test, type Page } from "@playwright/test";
import { expectClean, log, lowContrastText, noHorizontalOverflow, posts, smallTargets, start, unnamedControls, visit, waitContent, type PageId, type Scenario } from "./helpers";

const ACME = "b41f0d2c-5e6a-4c11-8f93-0a7d6c2e9b15";
const requestDetail = (page: Page) => page.getByRole("complementary", { name: "请求详情" });
const palette = (page: Page) => page.getByRole("combobox", { name: "搜索或执行操作" });

async function open(page: Page, context: Parameters<typeof start>[1], hash: string, id: PageId, scenario: Scenario = "normal", width = 1440) {
  const s = await start(page, context, scenario);
  await page.setViewportSize({ width, height: 900 });
  await visit(s, hash);
  await waitContent(page, id);
  return s;
}
const pickRow = (page: Page, re: RegExp) => page.getByRole("row", { name: re }).first().locator(".req-pick").click();

test.describe("what refused this request, and what can be done about it here", () => {
  test("a blocked caller: which block, who and why; unblocking happens on this page and the request stays open", async ({ page, context }) => {
    const s = await open(page, context, "/requests?pool=ingress", "requests");
    await pickRow(page, /403 已封禁/);
    const d = requestDetail(page);
    const card = d.getByRole("region", { name: "拦着它的封禁" });
    await expect(card).toContainText("压测结束后忘记停");
    await expect(card).toContainText("自动解封");
    await expect(d.getByRole("button", { name: "封禁此调用方…" })).toHaveCount(0); // 已经封着，不再叫人封一次
    await card.getByRole("button", { name: "解封…" }).click();
    const dialog = page.getByRole("dialog");
    await dialog.getByLabel(/理由/).fill("压测结束了");
    expect(await posts(s)).toEqual([]);
    await dialog.getByRole("button", { name: "确认解封" }).click();
    await expect(page.getByText(/^已解封调用方/)).toBeVisible();
    await expect(page.getByRole("heading", { level: 1, name: "请求" })).toBeVisible();
    await expect(d).toBeVisible();
    expect((await posts(s)).map((r) => r.path)).toEqual(["/v1/blocks/remove"]);
    await expectClean(s);
  });

  test("the block that refused it is gone: said so, and blocking is offered again", async ({ page, context }) => {
    const s = await start(page, context, "normal");
    await page.route("**/ops/v1/blocks?*", (r) => r.fulfill({ json: { blocks: [] } }));
    await visit(s, "/requests?pool=ingress");
    await waitContent(page, "requests");
    await pickRow(page, /403 已封禁/);
    await expect(requestDetail(page).getByRole("region", { name: "现在没有封禁拦着它" })).toBeVisible();
    await expect(requestDetail(page).getByRole("button", { name: "封禁此调用方…" })).toBeVisible();
  });

  test("rate limited: the rule in words, a way to change it, and a way back", async ({ page, context }) => {
    await open(page, context, "/requests?pool=ingress", "requests");
    await pickRow(page, /429 被限流/);
    const card = requestDetail(page).getByRole("region", { name: "限流的规则" });
    await expect(card).toContainText("tenant-myshop-0193-per-backend");
    await expect(card).toContainText("每分钟");
    await card.getByRole("link", { name: "改这条规则…" }).click();
    await expect(page.getByRole("heading", { level: 1, name: "修改额度规则" })).toBeVisible();
    await page.getByRole("link", { name: "取消" }).click();
    // 回来还是那条请求
    await expect(page.getByRole("heading", { level: 1, name: "请求" })).toBeVisible();
    await expect(requestDetail(page).getByRole("region", { name: "限流的规则" })).toBeVisible();
  });

  test("a stopped account on an egress pool can be restored from the request; when it no longer is stopped, that is said", async ({ page, context }) => {
    const s = await open(page, context, "/requests?pool=wanbexpress", "requests");
    await pickRow(page, /403 账户已停用/);
    // 固定数据里停用表上是另一个账户：这个账户现在没有停用
    await expect(requestDetail(page).getByRole("region", { name: "这个账户现在没有停用" })).toBeVisible();
    await page.route("**/ops/v1/revocations?*", (r) => r.fulfill({ json: { outcome: "LISTED", http_status: 200, revoked_accounts: [{ account_id: "acct-wanb-0042", revoked_at: "2026-12-02T08:00:00Z", revoked_by: "ops-check", reason: "账户欠费，等财务确认" }] } }));
    await page.reload();
    const card = requestDetail(page).getByRole("region", { name: "停用的账户" });
    await expect(card).toContainText("账户欠费，等财务确认");
    await card.getByRole("button", { name: "恢复…" }).click();
    await page.getByRole("dialog").getByLabel(/理由/).fill("已经缴费");
    await page.getByRole("dialog").getByRole("button", { name: "确认恢复" }).click();
    await expect(page.getByText(/^已恢复账户/)).toBeVisible();
    expect((await posts(s))[0]).toMatchObject({ path: "/v1/revocations", body: { pool: "wanbexpress", revoked: false } });
  });

  test("blocking from a request and from the callers page opens the same dialog as the map and stays there", async ({ page, context }) => {
    const s = await open(page, context, "/callers?pool=ingress&range=7d", "callers");
    await page.getByRole("row", { name: /Acme 物流对账/ }).locator(".req-pick").click();
    const d = page.getByRole("complementary", { name: "调用方详情" });
    // 选的是 7 天，去看请求也是 7 天
    await expect(d.getByRole("link", { name: "看它的请求" })).toHaveAttribute("href", /range=7d/);
    await d.getByRole("button", { name: "封禁此调用方…" }).click();
    const dialog = page.getByRole("dialog", { name: "封禁 Acme 物流对账" });
    await dialog.getByLabel(/^理由/).fill("凭证泄漏");
    await dialog.getByRole("button", { name: "确认封禁" }).click();
    await expect(page.getByText(/^已封禁 Acme 物流对账/)).toBeVisible();
    await expect(d).toBeVisible();
    expect((await posts(s))[0]).toMatchObject({ path: "/v1/blocks", body: { kind: "subject", value: ACME } });
  });

  test("viewer: sees what refused it and why, with nothing to press", async ({ page, context }) => {
    await open(page, context, "/requests?pool=ingress", "requests", "viewer");
    await pickRow(page, /403 已封禁/);
    const card = requestDetail(page).getByRole("region", { name: "拦着它的封禁" });
    await expect(card).toContainText("压测结束后忘记停");
    await expect(card.getByRole("button")).toHaveCount(0);
  });
});

test.describe("holding only an id", () => {
  test("pasting a decision id and pressing Enter at once finds the pool it is in and opens it", async ({ page, context }) => {
    const s = await open(page, context, "/overview", "overview");
    const all = await page.evaluate(async () => (await (await fetch("/ops/v1/requests?pool=wanbexpress")).json()) as { requests: { decisions: { decision_id: string }[] }[] });
    const id = all.requests.find((r) => r.decisions.length)!.decisions[0].decision_id;
    await page.keyboard.press("Control+k");
    await palette(page).fill(id);
    await page.keyboard.press("Enter");
    await expect(page.getByRole("heading", { level: 1, name: "请求" })).toBeVisible();
    await expect(page).toHaveURL(/pool=wanbexpress/);
    await expect(requestDetail(page)).toContainText(id);
    // 刷新还是它；地址里的时间是固定的，过几天也打得开
    await page.reload();
    await expect(requestDetail(page)).toContainText(id);
    await expect(page).toHaveURL(/range=custom/);
    expect(await posts(s)).toEqual([]);
  });

  test("an id nobody has: every pool was asked, and the palette says so instead of opening an empty page", async ({ page, context }) => {
    const s = await open(page, context, "/overview", "overview");
    await page.keyboard.press("Control+k");
    await palette(page).fill("dec-0000000000000000");
    await page.keyboard.press("Enter");
    await expect(page.getByText("3 个池最近 7 天的日志里都没有这个编号")).toBeVisible();
    await expect(page.getByRole("dialog")).toBeVisible();
    expect(new Set((await log(s)).filter((r) => r.path === "/v1/requests").map((r) => r.query.pool))).toEqual(new Set(["ingress", "wanbexpress", "sfintl"]));
  });

  test("searching the wrong pool for an id: the page says where it is", async ({ page, context }) => {
    await start(page, context, "normal");
    await page.goto("/ops/");
    const all = await page.evaluate(async () => (await (await fetch("/ops/v1/requests?pool=wanbexpress")).json()) as { requests: { decisions: { decision_id: string }[] }[] });
    const id = all.requests.find((r) => r.decisions.length)!.decisions[0].decision_id;
    await page.goto(`/ops/#/requests?pool=ingress&q=${id}`);
    const box = page.getByRole("region", { name: "在所有池里找这个编号" });
    await expect(box).toContainText("在别处找到了");
    await box.getByRole("link", { name: /^wanbexpress/ }).first().click();
    await expect(page).toHaveURL(/pool=wanbexpress/);
    await expect(requestDetail(page)).toContainText(id);
  });

  test("the selected request is in the address: Back from another page returns to it", async ({ page, context }) => {
    await open(page, context, "/requests?pool=ingress", "requests");
    await pickRow(page, /403 已封禁/);
    await expect(page).toHaveURL(/row=dec-/);
    await requestDetail(page).getByRole("link", { name: "在图上看" }).click();
    await expect(page.getByRole("complementary", { name: "详情" })).toBeVisible();
    await page.goBack();
    await expect(requestDetail(page).getByRole("region", { name: "拦着它的封禁" })).toBeVisible();
  });
});

test.describe("the session ran out while a dialog was being filled in", () => {
  test("the dialog stays with what was typed; after signing in again the same button works", async ({ page, context }) => {
    const s = await open(page, context, "/overview", "overview");
    await page.locator(`[data-node="caller:ingress:${ACME}"]`).focus();
    await page.keyboard.press("b");
    const dialog = page.getByRole("dialog");
    await page.route("**/ops/v1/blocks", (r) => (r.request().method() === "POST" ? r.fulfill({ status: 401, json: { error: "unauthenticated" } }) : r.fallback()));
    await dialog.getByLabel(/^理由/).fill("凭证泄漏，工单 4471");
    await dialog.getByRole("button", { name: "确认封禁" }).click();
    await expect(dialog.getByRole("alert")).toContainText("登录已过期");
    await expect(dialog.getByRole("link", { name: "在新标签页重新登录" })).toHaveAttribute("href", /\/ops\/oauth2\/start/);
    await expect(dialog.getByLabel(/^理由/)).toHaveValue("凭证泄漏，工单 4471");
    await page.unroute("**/ops/v1/blocks");
    await dialog.getByRole("button", { name: "确认封禁" }).click();
    await expect(dialog).toBeHidden();
    expect((await posts(s))[0]).toMatchObject({ body: { reason: "凭证泄漏，工单 4471" } });
  });
});

test.describe("a backend that is failing", () => {
  test("is marked on the map, listed under what needs handling, and one click from its failed requests", async ({ page, context }) => {
    const s = await open(page, context, "/overview", "overview", "backendErrors");
    const node = page.locator('[data-node="backend:ingress:items"]');
    await expect(node).toContainText(/最近 15 分钟 \d+% 出错/);
    await expect(node).toHaveAccessibleName(/最近 15 分钟 \d+% 出错/);
    // 不出错的没有这一行
    await expect(page.locator(".n-backend", { hasText: "最近 15 分钟" })).toHaveCount(1);
    await expect(page.locator(".lane[data-pool=ingress] .lane-head")).toContainText("要处理");
    const row = page.locator('li.attn[data-kind="backend_errors"]');
    await expect(row).toContainText(/ingress 的后端 items \d+% 的请求出错/);
    expect(await lowContrastText(page)).toEqual([]);
    expect(await unnamedControls(page)).toEqual([]);
    await row.getByRole("link", { name: "看出错的请求" }).click();
    await expect(page).toHaveURL(/class=upstream_error/);
    await expect(page).toHaveURL(/backend=items/);
    await expect(page.getByRole("button", { name: /^后端出错/ })).toHaveAttribute("aria-pressed", "true");
    await expectClean(s);
  });
});

test.describe("from the tables to the requests they stopped", () => {
  test("a block, a rule and a change each link to their requests and to the map", async ({ page, context }) => {
    const s = await open(page, context, "/limits?pool=ingress&tab=blocks", "limits-blocks");
    const row = page.getByRole("row", { name: /压测结束后忘记停/ });
    await expect(row.getByRole("link", { name: /在图上看/ })).toHaveAttribute("href", /sel=caller%3Aingress%3Aload-test-client/);
    await row.getByRole("link", { name: /^看请求/ }).click();
    await expect(page).toHaveURL(/q=load-test-client&class=blocked|class=blocked.*q=load-test-client/);
    await visit(s, "/limits?pool=ingress&tab=rules");
    await page.getByRole("link", { name: /看被它拦下的请求.*tenant-myshop-0193-per-backend/ }).click();
    await waitContent(page, "requests");
    // 搜索框也认拒绝它的规则
    await expect(page.locator("table.requests tbody tr[data-row-index]").first()).toContainText("429 被限流");
  });

  test("the changes page: names instead of ids, body views folded away but counted, search, time, links", async ({ page, context }) => {
    const s = await open(page, context, "/changes", "changes");
    await expect(page.locator('tr.event[data-operation="request.body.reveal"]')).toHaveCount(0);
    await expect(page.locator('[data-count="reveal"]')).toContainText("6");
    const all = await page.locator("tr.event").count();
    await page.getByLabel("搜索", { exact: true }).fill("压测脚本"); // 名单里 load-test-client 的名字
    await expect.poll(() => page.locator("tr.event").count()).toBeLessThan(all);
    const first = page.locator("tr.event").first();
    await expect(first).toContainText("压测脚本");
    await expect(first).toContainText("load-test-client");
    await expect(first.getByRole("link", { name: /在图上看/ })).toBeVisible();
    await expect(page).toHaveURL(/q=/);
    await page.getByLabel("搜索", { exact: true }).fill("");
    await page.getByRole("radio", { name: "24 小时" }).check();
    await expect(page).toHaveURL(/range=24h/);
    await expect.poll(() => page.locator("tr.event").count()).toBeLessThan(all);
    await page.getByRole("radio", { name: "不限" }).check();
    await page.getByRole("button", { name: "看正文", exact: true }).click();
    await expect(page.getByRole("button", { name: "看正文", exact: true })).toHaveAttribute("aria-pressed", "true");
    await expect(page.locator('tr.event[data-operation="request.body.reveal"]').first()).toBeVisible();
    await expectClean(s);
  });
});

test("what was just done is visible from far down the page, and can be put away", async ({ page, context }) => {
  await open(page, context, "/overview", "overview", "normal", 1280);
  const op = page.locator(".lane[data-pool=wanbexpress] .n-op .node").first();
  await op.scrollIntoViewIfNeeded();
  await page.evaluate(() => window.scrollTo(0, 600));
  await op.click({ button: "right" });
  await page.getByRole("menuitem", { name: /停用这个操作/ }).click();
  await page.getByRole("dialog").getByLabel(/理由/).fill("承运商改了接口");
  await page.getByRole("dialog").getByRole("button", { name: "确认停用" }).click();
  const done = page.locator(".write-result");
  await expect(done).toContainText("已停用操作");
  await expect(done).toBeInViewport({ ratio: 1 });
  await done.getByRole("button", { name: "知道了" }).click();
  await expect(done).toHaveCount(0);
});

for (const width of [1440, 390]) {
  for (const scheme of ["light", "dark"] as const) {
    test(`request detail with its remedy at ${width} ${scheme}: legible, named, big enough, no sideways scroll`, async ({ page, context }) => {
      await page.emulateMedia({ colorScheme: scheme });
      await open(page, context, "/requests?pool=ingress", "requests", "normal", width);
      await pickRow(page, /429 被限流/);
      await expect(requestDetail(page).getByRole("region", { name: "限流的规则" })).toBeVisible();
      expect(await lowContrastText(page)).toEqual([]);
      expect(await unnamedControls(page)).toEqual([]);
      expect(await smallTargets(page)).toEqual([]);
      await noHorizontalOverflow(page);
      await requestDetail(page).getByRole("button", { name: "给它单独限额…" }).click();
      await expect(page.getByRole("dialog").getByLabel("最多几次")).toBeVisible();
      expect(await lowContrastText(page)).toEqual([]);
      expect(await smallTargets(page)).toEqual([]);
      await noHorizontalOverflow(page);
    });
  }
}

test.describe("watching the request list", () => {
  test("auto refresh keeps the selected request and its place, says how many came, and stops while a search word is being typed", async ({ page, context }) => {
    await page.clock.install();
    // 替身每次按「现在」挪固定数据的时间，同一条请求两次读回来时间不同；真的日志不会。这里把第一次读到的留着，之后都从它来
    let first: { requests: { at: string; gateway: object }[] } | null = null;
    let more = false;
    await page.route("**/ops/v1/requests?*", async (r) => {
      first ??= await (await r.fetch()).json();
      const top = first!.requests[0];
      const fresh = { ...top, at: new Date(Date.parse(top.at) + 1000).toISOString(), gateway: { ...top.gateway, req_id: "fresh-1", path: "/api/v2/just-now" }, decisions: [] };
      await r.fulfill({ json: more ? { ...first, requests: [fresh, ...first!.requests] } : first! });
    });
    let asked = 0;
    page.on("request", (q) => { if (q.url().includes("/ops/v1/requests?")) asked++; });
    await open(page, context, "/requests?pool=ingress", "requests");
    await pickRow(page, /403 已封禁/);
    const box = page.getByRole("checkbox", { name: "每 30 秒自动刷新" });
    await expect(box).not.toBeChecked();
    const before = asked;
    await page.clock.runFor(31_000);
    expect(asked).toBe(before); // 没开就不刷
    await box.check();
    more = true;
    await page.clock.runFor(31_000);
    await expect(page.locator('[data-row-index="0"]')).toContainText("/api/v2/just-now");
    await expect(page.getByRole("status").filter({ hasText: "刚才又来了 1 条" })).toBeVisible();
    await expect(requestDetail(page).getByRole("region", { name: "拦着它的封禁" })).toBeVisible();
    await expect(page.getByRole("row", { name: /403 已封禁/ }).first().locator(".req-pick")).toHaveAttribute("aria-pressed", "true");
    // 正在打搜索词：不刷，也不动打了一半的字
    await page.getByLabel("搜索", { exact: true }).fill("ord");
    const n = asked;
    await page.clock.runFor(31_000);
    expect(asked).toBe(n);
    await expect(page.getByText("（正在操作，暂停刷新）")).toBeVisible();
    await expect(page.getByLabel("搜索", { exact: true })).toHaveValue("ord");
  });

  test("a refresh that fails leaves the list and says it is not the latest; a custom range has no auto refresh", async ({ page, context }) => {
    await page.clock.install();
    await open(page, context, "/requests?pool=ingress", "requests");
    const rows = page.locator("table.requests tbody tr[data-row-index]");
    const n = await rows.count();
    await page.getByRole("checkbox", { name: "每 30 秒自动刷新" }).check();
    await page.route("**/ops/v1/requests?*", (r) => r.fulfill({ status: 502, json: { error: "downstream_unreachable" } }));
    await page.clock.runFor(31_000);
    await expect(page.getByRole("status").filter({ hasText: "下面不是最新的" })).toBeVisible();
    await expect(rows).toHaveCount(n);
    await page.unroute("**/ops/v1/requests?*");
    await page.getByRole("radio", { name: "自定义" }).check();
    await expect(page.getByRole("checkbox", { name: "每 30 秒自动刷新" })).toHaveCount(0);
  });
});

test("callers: the column heads sort, the address keeps it, and the ones without a number stay last", async ({ page, context }) => {
  const s = await open(page, context, "/callers?pool=ingress", "callers");
  const col = async (i: number) => (await page.locator("table.callers tbody tr:has(.req-pick)").locator(`td:nth-child(${i})`).allInnerTexts()).map((t) => t.trim());
  const head = (name: string) => page.getByRole("columnheader", { name });
  await expect(head("请求")).toHaveAttribute("aria-sort", "descending");
  const nums = (t: string[]) => t.map((x) => Number(x.replace(/,/g, "")));
  await head("后端出错").getByRole("button").focus();
  await page.keyboard.press("Enter");
  await expect(head("后端出错")).toHaveAttribute("aria-sort", "descending");
  await expect(head("请求")).not.toHaveAttribute("aria-sort");
  await expect(head("后端出错").getByRole("button")).toBeFocused();
  const down = nums(await col(4));
  expect(down).toEqual([...down].sort((a, b) => b - a));
  await page.keyboard.press("Enter");
  await expect(head("后端出错")).toHaveAttribute("aria-sort", "ascending");
  const up = nums(await col(4));
  expect(up).toEqual([...up].sort((a, b) => a - b));
  await expect(page).toHaveURL(/sort=errors&dir=up/);
  await expect(page.getByRole("status").filter({ hasText: "按后端出错排，从少到多" })).toBeVisible();
  await page.reload();
  await expect(head("后端出错")).toHaveAttribute("aria-sort", "ascending");
  // 离限额最近：没有数的在最后，两个方向都是
  for (let i = 0; i < 2; i++) {
    await head("离限额最近").getByRole("button").click();
    const cells = await col(6);
    const first = cells.indexOf("—");
    expect(first).toBeGreaterThan(0);
    expect(cells.slice(first).every((c) => c === "—")).toBe(true);
  }
  await expectClean(s);
});

test("the pool page: the release history comes before the routes, a link can land on it, and certificates say who renews them", async ({ page, context }) => {
  const s = await open(page, context, "/pool?pool=ingress", "pool");
  const top = async (sel: string) => (await page.locator(sel).boundingBox())!.y;
  await expect(page.locator("[data-block=history] tr[data-release]").first()).toBeVisible();
  expect(await top("[data-block=history]")).toBeLessThan(await top("[data-block=routes]"));
  // 这个池有一张证书快到期：证书排在发布历史前面，并写怎么重签
  expect(await top("#cert-h")).toBeLessThan(await top("[data-block=history]"));
  await expect(page.locator("[data-block=renew]")).toContainText("没有东西会自动去续");
  await page.getByText("怎么重签", { exact: true }).click();
  await expect(page.locator("[data-block=renew]")).toContainText("certs-renew");
  await expect(page.locator("[data-block=renew]")).toContainText("还没有在真机上做过");
  await page.goto("about:blank");
  await visit(s, "/pool?pool=ingress&at=history");
  await expect(page.locator("#history-h")).toBeInViewport();
  await visit(s, "/pool?pool=sfintl");
  await expect(page.locator("[data-block=history]")).toBeVisible();
  expect(await top("[data-block=history]")).toBeLessThan(await top("#cert-h"));
  await expect(page.getByText("怎么重签", { exact: true })).toHaveCount(0);
});

test("on a phone the request list shows the result without scrolling sideways, and the first request is on the first screen", async ({ page, context }) => {
  const s = await open(page, context, "/requests?pool=ingress", "requests", "normal", 390);
  const wrap = page.locator(".table-wrap").first();
  expect(await wrap.evaluate((e) => e.scrollWidth <= e.clientWidth)).toBe(true);
  const row = page.locator('[data-row-index="0"]');
  expect((await row.boundingBox())!.y).toBeLessThan(844 - 60);
  await expect(row.locator(".badge").first()).toBeInViewport({ ratio: 1 });
  await expect(row).toContainText("MyShop 订单系统");
  await expect(row).toContainText(/\d\d:\d\d:\d\d/);
  expect(await smallTargets(page)).toEqual([]);
  await noHorizontalOverflow(page);
  // 转成横屏：列又回来了
  await page.setViewportSize({ width: 900, height: 420 });
  await expect(page.getByRole("columnheader", { name: "耗时" })).toBeVisible();
  await expectClean(s);
});
