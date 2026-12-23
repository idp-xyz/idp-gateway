// 池页发布历史里的回滚（ADR-0032 工作包 6 的页面）：谁看得到按钮、确认框里写什么、每一种结局怎么说、列表重新读、键盘、窄屏。
// 对着替身后端（tests/stub/rollback.mjs 的几种固定结果）；真的控制台与看守口的一整条路在 tests/real/08f-rollback-page.real.ts。
import { expect, test, type BrowserContext, type Page, type Route } from "@playwright/test";
import { expectClean, lowContrastText, noHorizontalOverflow, posts, shot, shotViewport, smallTargets, start, unnamedControls, visit, waitContent, type Scenario, type Session } from "./helpers";

const REASON = /^理由/;
const INTERNAL = ["current_changed", "not_effective", "downstream_unreachable", "downstream_error", "rollback_disabled", "ACTIVE_NOT_RECORDED", "history_complete", "pool_touched", "restart_required", "UNKNOWN"];

async function open(page: Page, context: BrowserContext, scenario: Scenario = "normal", pool = "ingress", width = 1440) {
  const s = await start(page, context, scenario);
  await page.setViewportSize({ width, height: width < 600 ? 844 : 900 });
  await visit(s, `/pool?pool=${pool}`);
  await waitContent(page, "pool");
  await expect(page.locator("[data-block=history] tbody tr[data-release]").first()).toBeVisible();
  return s;
}
const history = (page: Page) => page.locator("[data-block=history]");
const rollbackButton = (page: Page, n: number) => history(page).locator(`tr[data-release="${n}"]`).getByRole("button", { name: /回滚到这一版/ });
const sent = async (s: Session) => (await posts(s)).filter((p) => p.path === "/v1/pools/rollback");
const outcome = (page: Page) => page.locator("[data-rollback-outcome]");
const dialog = (page: Page) => page.getByRole("dialog");

// 打开 #n 的确认框，等差别读出来
async function openDialog(page: Page, n: number) {
  await rollbackButton(page, n).click();
  await expect(dialog(page)).toBeVisible();
  await expect(dialog(page).locator("[data-rollback-diff]")).toBeVisible();
}
async function confirm(page: Page, reason: string) {
  await dialog(page).getByLabel(REASON).fill(reason);
  await dialog(page).getByRole("button", { name: "确认回滚" }).click();
}
const sub = async (page: Page) => ((await (await page.request.get("/ops/v1/me")).json()) as { sub: string }).sub;
const jsonRoute = (status: number, body: unknown) => (route: Route) => route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) });

test("the button is on the releases that took effect and are not in use, only there; the note under the history says what it does", async ({ page, context }) => {
  const s = await open(page, context);
  // 21 在用，20 没有生效，19 和 18 到过生效又被取代
  await expect(history(page).getByRole("button", { name: /回滚到这一版/ })).toHaveCount(2);
  await expect(rollbackButton(page, 19)).toBeVisible();
  await expect(rollbackButton(page, 18)).toBeVisible();
  await expect(rollbackButton(page, 21)).toHaveCount(0);
  await expect(rollbackButton(page, 20)).toHaveCount(0);
  await expect(rollbackButton(page, 19)).toHaveAccessibleName("回滚到这一版… #19");
  await expect(page.locator("[data-rollback-note=ready]")).toHaveText("回滚会先列出要增、删、改的路由，填了理由、确认之后才做。");
  await expect(history(page).getByRole("columnheader")).toHaveText([/^编号/, /^状态/, /^开始/, /^命令/, /^谁/, /^备注/, /^快照/, /^改了什么/]);
  expect(await sent(s)).toHaveLength(0);
  await expectClean(s);
});

test("a viewer gets no button and no extra line", async ({ page, context }) => {
  const s = await open(page, context, "viewer");
  await expect(history(page).getByRole("button", { name: /回滚/ })).toHaveCount(0);
  await expect(page.locator("[data-rollback-note]")).toHaveCount(0);
  await expect(history(page).getByRole("columnheader")).toHaveCount(8);
  await expectClean(s);
});

test("a pool published by Fabric: no button, the sentence says rollback is done in Fabric", async ({ page, context }) => {
  const s = await open(page, context, "normal", "wanbexpress");
  await expect(history(page).getByRole("button", { name: /回滚/ })).toHaveCount(0);
  await expect(page.locator("[data-rollback-note=fabric]")).toHaveText("这个池由 API Fabric 发布，回滚在 Fabric 里做，这里只能看。");
  await shot(page, "pool-rollback-fabric", "light", 1440, "normal");
  await expectClean(s);
  // 查看者也看得到这句（它说的是这个池）
  const v = await open(page, context, "viewer", "wanbexpress");
  await expect(page.locator("[data-rollback-note=fabric]")).toBeVisible();
  await expectClean(v);
});

test("the keeper has the switch off: no button, one plain line that names the command", async ({ page, context }) => {
  const s = await open(page, context, "rollbackOff");
  await expect(history(page).getByRole("button", { name: /回滚/ })).toHaveCount(0);
  const line = page.locator("[data-rollback-note=off]");
  await expect(line).toContainText("没有打开回滚");
  await expect(line).toContainText("gateway-control rollback");
  await shot(page, "pool-rollback-switch-off", "light", 1440, "rollbackOff");
  await expectClean(s);
});

test("the gateway container is on the local log driver: the releases without the otlp channel get no button, only the reason; nothing can be sent for them", async ({ page, context }) => {
  const s = await open(page, context, "losesRecords");
  // 19 和 18 到过生效、不在用，但没有 otlp 通道：不给按钮，给一句原因；21 在用、20 没生效过，本来就没有
  await expect(history(page).getByRole("button", { name: /回滚到这一版/ })).toHaveCount(0);
  for (const n of [19, 18]) {
    await expect(rollbackButton(page, n)).toHaveCount(0);
    await expect(history(page).locator(`tr[data-release="${n}"] [data-rollback-blocked=would_lose_records]`)).toContainText("不能回到这一版");
  }
  const note = page.locator("[data-rollback-note=loses-records]");
  await expect(note).toContainText("local");
  await expect(note).toContainText("OTLP_STDOUT=syslog");
  await expect(note).toContainText("有 otlp 通道的发布");
  const text = await history(page).innerText();
  for (const code of INTERNAL.concat(["would_lose_records", "log_driver"])) expect(text, code).not.toContain(code);
  await shot(page, "pool-rollback-loses-records", "light", 1440, "losesRecords");
  expect(await sent(s)).toHaveLength(0);
  await expectClean(s);
});

test("the gateway container is on the syslog driver: nothing is marked, the buttons are as before", async ({ page, context }) => {
  const s = await open(page, context);
  await expect(history(page).getByRole("button", { name: /回滚到这一版/ })).toHaveCount(2);
  await expect(page.locator("[data-rollback-blocked]")).toHaveCount(0);
  await expect(page.locator("[data-rollback-note=loses-records]")).toHaveCount(0);
  await expectClean(s);
});

test("the confirmation: what is in use, the target, the routes it adds, removes and changes (target against what is in use), no restart; nothing is sent until confirmed", async ({ page, context }) => {
  const s = await open(page, context);
  await rollbackButton(page, 19).click();
  const d = dialog(page);
  await expect(d).toBeVisible();
  await expect(d.getByRole("heading", { name: "回滚到 #19" })).toBeVisible();
  await expect(d.locator("[data-rollback=releases]")).toContainText("现在在用");
  await expect(d.locator("[data-rollback=releases]")).toContainText("#21");
  await expect(d.locator("[data-rollback=releases]")).toContainText("回滚到");
  await expect(d.locator("[data-rollback=releases]")).toContainText("#19");
  await expect(d.locator("[data-rollback=releases]")).toContainText("labels and tracking"); // 目标的备注
  await expect(d.locator("[data-rollback-diff=compared]")).toBeVisible();
  // 方向：差别是「#19 对着 #21」，也就是回滚会做的：#21 里有 returns-create、#19 里没有；#19 里有 orders-collection-slash-get、#21 里没有
  const api = await (await page.request.get("/ops/v1/pools/release-diff?pool=ingress&release=19&against=21")).json();
  expect(api.diff.added.map((r: { name: string }) => r.name)).toEqual(["orders-collection-slash-get"]);
  expect(api.diff.removed.map((r: { name: string }) => r.name)).toEqual(["returns-create"]);
  expect(api.diff.changed).toHaveLength(3);
  await expect(d.locator("[data-kind=added] li")).toHaveText([/orders-collection-slash-get/]);
  await expect(d.locator("[data-kind=removed] li")).toHaveText([/returns-create/]);
  await expect(d).toContainText("回滚会增加 1 条路由，删掉 1 条，改 3 条");
  await expect(d).toContainText("会增加 1 条");
  await expect(d).toContainText("会删掉 1 条");
  await expect(d).toContainText("会改 3 条");
  await expect(d).toContainText("网关不会重启");
  // 读的请求带着正确的两个编号
  const reads = (await (await page.request.get(`/__stub/log?id=${s.id}`)).json()).filter((r: { path: string }) => r.path === "/v1/pools/release-diff");
  expect(reads.at(-1).query).toMatchObject({ pool: "ingress", release: "19", against: "21" });
  // 没有内部码
  const text = await d.innerText();
  for (const code of INTERNAL) expect(text, code).not.toContain(code);
  await shotViewport(page, "pool-rollback-confirm", "light", 1440, "normal");
  expect(await sent(s)).toHaveLength(0);
  await d.getByRole("button", { name: "取消" }).click();
  await expect(d).toBeHidden();
  expect(await sent(s)).toHaveLength(0);
  await expectClean(s);
});

test("the confirmation in the dark theme, and on a 390-wide screen: no sideways overflow, targets and text contrast hold", async ({ page, context }) => {
  const s = await open(page, context);
  await page.emulateMedia({ colorScheme: "dark" });
  await openDialog(page, 19);
  await shotViewport(page, "pool-rollback-confirm", "dark", 1440, "normal");
  expect(await smallTargets(page)).toEqual([]);
  expect(await lowContrastText(page)).toEqual([]);
  expect(await unnamedControls(page)).toEqual([]);
  await dialog(page).getByRole("button", { name: "取消" }).click();
  await page.emulateMedia({ colorScheme: "light" });
  await page.setViewportSize({ width: 390, height: 844 });
  await expect(rollbackButton(page, 19)).toBeVisible();
  await noHorizontalOverflow(page);
  await openDialog(page, 19);
  await noHorizontalOverflow(page);
  const box = await dialog(page).boundingBox();
  expect(box!.x).toBeGreaterThanOrEqual(0);
  expect(box!.x + box!.width).toBeLessThanOrEqual(390);
  expect(await smallTargets(page)).toEqual([]);
  expect(await lowContrastText(page)).toEqual([]);
  await shotViewport(page, "pool-rollback-confirm", "light", 390, "normal");
  await expectClean(s);
});

test("the confirm button is off while the difference is loading, and when it cannot be read; retry brings it back", async ({ page, context }) => {
  const s = await open(page, context);
  let calls = 0;
  await page.route("**/ops/v1/pools/release-diff*", async (route) => {
    calls++;
    if (calls === 1) {
      await new Promise((r) => setTimeout(r, 700));
      return jsonRoute(502, { error: "downstream_unreachable" })(route);
    }
    return route.continue();
  });
  await rollbackButton(page, 19).click();
  const d = dialog(page);
  await expect(d.getByRole("button", { name: "确认回滚" })).toBeDisabled(); // 读着
  await expect(d.getByRole("alert")).toContainText("读不到回滚会改哪些路由");
  await expect(d.getByRole("button", { name: "确认回滚" })).toBeDisabled(); // 读不到
  await d.getByLabel(REASON).fill("a reason");
  await expect(d.getByRole("button", { name: "确认回滚" })).toBeDisabled();
  await shotViewport(page, "pool-rollback-confirm-unreadable", "light", 1440, "normal");
  await d.getByRole("button", { name: "重试" }).click();
  await expect(d.locator("[data-rollback-diff=compared]")).toBeVisible();
  await expect(d.getByRole("button", { name: "确认回滚" })).toBeEnabled();
  expect(await sent(s)).toHaveLength(0);
  await expectClean(s, { networkNoise: true });
});

test("no difference in the routes is said so, and does not stop the rollback", async ({ page, context }) => {
  const s = await open(page, context);
  await page.route("**/ops/v1/pools/release-diff*", jsonRoute(200, { pool: "ingress", release: 19, against: 21, against_default: false, diff: { added: [], removed: [], changed: [] } }));
  await openDialog(page, 19);
  await expect(dialog(page).locator("[data-rollback-diff=same]")).toContainText("路由没有差别");
  await confirm(page, "same routes, different settings");
  await expect(outcome(page)).toContainText("已回滚到 #19");
  expect(await sent(s)).toHaveLength(1);
});

test("the reason is required and has to fit the history note together with the signed-in name", async ({ page, context }) => {
  const s = await open(page, context);
  const me = await sub(page);
  const room = 512 - new TextEncoder().encode(`ops-console (${me}): `).length;
  await openDialog(page, 19);
  const d = dialog(page);
  // 空的、只有空格的：不发，说清楚，焦点回到理由
  await d.getByRole("button", { name: "确认回滚" }).click();
  await expect(d.getByRole("alert")).toContainText("要写理由");
  await expect(d.getByLabel(REASON)).toBeFocused();
  await d.getByLabel(REASON).fill("   ");
  await d.getByRole("button", { name: "确认回滚" }).click();
  await expect(d.getByRole("alert")).toContainText("要写理由");
  // 刚好写得下：可以确认；多一个字节：说超出多少、按钮灰掉
  await d.getByLabel(REASON).fill("a".repeat(room));
  await expect(d.getByRole("alert")).toHaveCount(0);
  await expect(d.getByRole("button", { name: "确认回滚" })).toBeEnabled();
  await d.getByLabel(REASON).fill("a".repeat(room + 1));
  await expect(d.getByRole("alert")).toContainText("超出 1 个字节");
  await expect(d.getByLabel(REASON)).toHaveAttribute("aria-invalid", "true");
  await expect(d.getByRole("button", { name: "确认回滚" })).toBeDisabled();
  // 汉字按字节算：一个汉字 3 字节
  await d.getByLabel(REASON).fill("回".repeat(Math.floor(room / 3) + 1));
  await expect(d.getByRole("alert")).toContainText("太长");
  expect(await sent(s)).toHaveLength(0);
  await expectClean(s);
});

test("while it waits the controls are off, a second submit sends nothing, and the page says how long it can take; then the list shows the new row", async ({ page, context }) => {
  const s = await open(page, context);
  await openDialog(page, 19);
  const d = dialog(page);
  await d.getByLabel(REASON).fill("slow-keeper");
  const submit = d.getByRole("button", { name: "确认回滚" });
  await submit.click();
  await expect(d.locator("[data-rollback=waiting]")).toContainText("通常要几秒，最多约一分半");
  await expect(submit).toBeDisabled();
  await expect(d.getByRole("button", { name: "取消" })).toBeDisabled();
  await expect(d.getByLabel(REASON)).toBeDisabled();
  await d.getByLabel(REASON).press("Enter").catch(() => undefined);
  await submit.click({ force: true, timeout: 500 }).catch(() => undefined);
  await page.keyboard.press("Escape"); // 做的时候 Esc 关不掉
  await expect(d).toBeVisible();
  await shotViewport(page, "pool-rollback-waiting", "light", 1440, "normal");
  await expect(d).toBeHidden();
  expect(await sent(s)).toHaveLength(1);
  await expectClean(s);
});

test("done: says which release it went back to and the number of the new history row; the history reloads and shows the rollback row; focus goes to the outcome", async ({ page, context }) => {
  const s = await open(page, context);
  await openDialog(page, 19);
  await confirm(page, "orders broke on the second backend");
  const o = outcome(page);
  await expect(o).toContainText("已回滚到 #19");
  await expect(o).toContainText("新的记录 #22");
  await expect(o).toContainText("网关没有重启");
  await expect(o.getByRole("status")).toBeVisible();
  await expect(o).toBeFocused();
  for (const code of INTERNAL) expect(await o.innerText(), code).not.toContain(code);
  // 列表重新读了：多一行 22（回滚到 #19），在用的是它，21 被取代
  const row = history(page).locator('tr[data-release="22"]');
  await expect(row).toBeVisible();
  await expect(row).toContainText("回滚到 #19");
  await expect(row).toContainText("生效中");
  await expect(row).toContainText("orders broke on the second backend");
  await expect(history(page).locator('tr[data-release="21"]')).toContainText("已被取代");
  // 在用的是 22：它没有按钮；19 与它同一份快照，也没有（只会得到 already_current）；21、18 有
  await expect(rollbackButton(page, 22)).toHaveCount(0);
  await expect(rollbackButton(page, 19)).toHaveCount(0);
  await expect(rollbackButton(page, 21)).toBeVisible();
  await expect(rollbackButton(page, 18)).toBeVisible();
  // 新的一行：备注只有理由，谁是「经控制台」加名字或编号；路由那一块不是红色的不一致，而是等看守再看
  await expect(row.locator("[data-via=console]")).toContainText("经控制台");
  await expect(row.locator("[data-via=console]")).toContainText("值班甲");
  await expect(row.locator("[data-person]")).toHaveAttribute("title", new RegExp(await sub(page)));
  await expect(row).not.toContainText("ops-console");
  await expect(page.locator("[data-snapshot=mismatch]")).toHaveCount(0);
  await expect(page.locator("[data-snapshot=pending]")).toContainText("等下一次检查");
  // 路由那一块跟着变：在用的是 22
  await expect(page.locator("[data-block=routes]")).toContainText("#22");
  const body = (await sent(s))[0].body;
  expect(body).toEqual({ pool: "ingress", to: 19, expect_current: 21, reason: "orders broke on the second backend" });
  await shot(page, "pool-rollback-done", "light", 1440, "normal");
  await expectClean(s);
});

test("done, but the last history line was not written: the pool runs the target and the history will catch up", async ({ page, context }) => {
  const s = await open(page, context);
  await page.route("**/ops/v1/pools/rollback", jsonRoute(200, { result: "done", outcome: "ACTIVE_NOT_RECORDED", release: 22, rolled_back_to: 19, snapshot: "5a3d1e7c9b20", snapshot_id: "5a3d1e7c9b20f4e8a6c1d3b5e7f90a2c4d6e8f0a1b3c5d7e9f1a2b4c6d8e0f13", observed_digest: "c4953897dd65ebf3ed5a2736517c3eb7c5711f3d01f74724ea9fccf845381d58", history_complete: false }));
  await openDialog(page, 19);
  await confirm(page, "history write fails");
  await expect(outcome(page)).toContainText("已经回滚到 #19，但发布历史的最后一行没有写进去");
  await expect(outcome(page)).toContainText("池现在跑的是 #19 的快照");
  await expect(outcome(page)).toContainText("守护程序下一次核对会补上");
  await expectClean(s);
});

// 拒绝了、池没有被动过：每个码一句话，都说「什么也没有改」
const REFUSED: [string, number, Record<string, unknown>, RegExp][] = [
  ["never_active", 422, { result: "rejected", error: "never_active", pool_touched: false }, /从来没有生效过/],
  ["already_current", 422, { result: "rejected", error: "already_current", pool_touched: false }, /没有什么可回的/],
  ["release_not_found", 404, { result: "rejected", error: "release_not_found", pool_touched: false }, /没有这个编号/],
  ["busy", 409, { result: "rejected", error: "busy", pool_touched: false }, /占着[\s\S]*过一会儿再点一次/],
  ["pool_not_ready", 422, { result: "rejected", error: "pool_not_ready", pool_touched: false }, /要先核对一次/],
  ["not_done", 422, { result: "rejected", error: "not_done", pool_touched: false }, /回滚没有开始/],
  ["refused", 422, { result: "rejected", error: "refused", pool_touched: false }, /离线加载没有通过/],
  ["history_unavailable", 422, { result: "rejected", error: "history_unavailable", pool_touched: false }, /读不了发布历史/],
  ["rollback_disabled", 404, { result: "rejected", error: "rollback_disabled", pool_touched: false }, /没有打开回滚[\s\S]*gateway-control rollback/],
  ["fabric_published", 422, { error: "fabric_published", detail: "this pool is published by Fabric: roll back in Fabric" }, /由 Fabric 发布，回滚在 Fabric 里做/],
  ["not_configured", 422, { error: "not_configured", detail: "x" }, /没有接上这个池的守护程序/],
  ["restart_required", 422, { result: "rejected", error: "restart_required", pool_touched: false, restart: ["listen_address", "tls.min_version"] }, /要重启网关[\s\S]*gateway-control rollback/],
];
for (const [code, status, body, words] of REFUSED) {
  test(`refused (${code}): says why in words, says nothing was changed, no internal code as the text`, async ({ page, context }) => {
    const s = await open(page, context);
    await page.route("**/ops/v1/pools/rollback", jsonRoute(status, body));
    await openDialog(page, 19);
    await confirm(page, `refused ${code}`);
    const o = outcome(page);
    await expect(o).toBeVisible();
    await expect(o).toContainText("没有回滚");
    await expect(o).toContainText(words);
    await expect(o).toContainText("什么也没有改");
    await expect(o).not.toContainText("未收录");
    await expect(o).not.toContainText("没有生效，已经放回"); // 不是「换上去又放回」那一种
    for (const c of INTERNAL.filter((c) => c !== "restart_required" && c !== "rollback_disabled")) expect(await o.innerText(), c).not.toContain(c);
    if (code === "restart_required") {
      await expect(o.locator("li")).toHaveText(["listen_address", "tls.min_version"]);
      await expect(o).toContainText("要重启才能生效的设置");
    }
    await expect(dialog(page)).toBeHidden();
    await expect(rollbackButton(page, 19)).toBeFocused(); // 框关了，焦点回到按钮
    await expectClean(s, { networkNoise: true });
  });
}

test("a code the table does not know is shown as it is, with the 'not listed' mark", async ({ page, context }) => {
  const s = await open(page, context);
  await page.route("**/ops/v1/pools/rollback", jsonRoute(422, { result: "rejected", error: "brand_new_code", pool_touched: false }));
  await openDialog(page, 19);
  await confirm(page, "unknown code");
  await expect(outcome(page)).toContainText("未收录");
  await expect(outcome(page)).toContainText("brand_new_code");
  await expectClean(s, { networkNoise: true });
});

test("the release in use changed after the confirmation was opened: nothing is rolled back, the page says what it is now, the list reloads", async ({ page, context }) => {
  const s = await open(page, context);
  await openDialog(page, 19);
  // 另一个人在这期间回滚了一次（到 18）：在用的变成 22
  const other = await page.request.post("/ops/v1/pools/rollback", { headers: { Origin: "http://127.0.0.1:19290" }, data: { pool: "ingress", to: 18, expect_current: 21, reason: "someone else" } });
  expect(other.status()).toBe(200);
  await confirm(page, "my confirmation is old");
  const o = outcome(page);
  await expect(o).toContainText("池里在用的发布已经变了，这次没有回滚");
  await expect(o).toContainText("在用的发布变成了 #22");
  await expect(o).toContainText("什么也没有改");
  await expect(o).toContainText("重新选");
  await expect(o).toBeFocused();
  await expect(dialog(page)).toBeHidden();
  // 列表重新读了：别人做的那一行 22 在，在用的是它
  await expect(history(page).locator('tr[data-release="22"]')).toContainText("生效中");
  await expect(rollbackButton(page, 19)).toBeVisible();
  // 我的那一次没有做成：历史里没有 23
  await expect(history(page).locator('tr[data-release="23"]')).toHaveCount(0);
  await shot(page, "pool-rollback-current-changed", "light", 1440, "normal");
  // 按现在的样子重新来：这一次 expect_current 是 22
  await openDialog(page, 19);
  await confirm(page, "start again");
  await expect(outcome(page)).toContainText("已回滚到 #19");
  const mine = (await sent(s)).map((p) => (p.body as { expect_current: number }).expect_current);
  expect(mine).toEqual([21, 21, 22]);
  await expectClean(s, { networkNoise: true });
});

test("put in place, did not take effect, the previous one put back: not the same words as 'nothing was touched'", async ({ page, context }) => {
  const s = await open(page, context);
  await openDialog(page, 19);
  await confirm(page, "not-effective");
  const o = outcome(page);
  await expect(o).toContainText("回滚到 #19 没有生效，已经放回原来的");
  await expect(o).toContainText("换上了 #19 的快照");
  await expect(o).toContainText("上一份放了回去，并确认过");
  await expect(o).toContainText("池现在和点之前一样");
  await expect(o).toContainText("没有生效的记录 #22");
  await expect(o).not.toContainText("池没有被动过");
  await expect(o).not.toContainText("什么也没有改");
  await expectClean(s, { networkNoise: true });
});

for (const [reason, why] of [
  ["unknown-result", "控制台没有得到守护程序的应答"],
  ["unknown-outcome", "守护程序自己也说不清"],
] as const) {
  test(`not known whether it was done (${reason}): says so, does not say it failed, points at the history, has a reload control`, async ({ page, context }) => {
    const s = await open(page, context);
    await openDialog(page, 19);
    await confirm(page, reason);
    const o = outcome(page);
    await expect(o).toContainText("不知道回滚做成没有");
    await expect(o).toContainText(why);
    await expect(o).toContainText("去发布历史里看");
    await expect(o).toContainText("不要直接再点一次");
    await expect(o).not.toContainText("失败");
    await expect(o).not.toContainText("没有回滚");
    const before = (await (await page.request.get(`/__stub/log?id=${s.id}`)).json()).filter((r: { path: string }) => r.path === "/v1/pools/releases").length;
    await o.getByRole("button", { name: "重新读取发布历史" }).click();
    await expect.poll(async () => (await (await page.request.get(`/__stub/log?id=${s.id}`)).json()).filter((r: { path: string }) => r.path === "/v1/pools/releases").length).toBeGreaterThan(before);
    if (reason === "unknown-outcome") await expect(o).toContainText("守护程序记着这一次是发布 #22，历史里记到「结果不明，等守护程序核对」");
    for (const c of INTERNAL) expect(await o.innerText(), c).not.toContain(c);
    if (reason === "unknown-result") await shot(page, "pool-rollback-unknown", "light", 1440, "normal");
    await expectClean(s, { networkNoise: true });
  });
}

test("went through, but the console's own audit line was not written: says the rollback happened, and which release is the new one", async ({ page, context }) => {
  const s = await open(page, context);
  await openDialog(page, 19);
  await confirm(page, "record-missing");
  const o = outcome(page);
  await expect(o).toContainText("已经回滚到 #19，但控制台的记录没有写成");
  await expect(o).toContainText("新记录是 #22");
  await expect(o).toContainText("修改记录里会少这一条");
  await expect(history(page).locator('tr[data-release="22"]')).toBeVisible();
  await expectClean(s, { networkNoise: true });
});

test("the console's own 400 for a reason that is too long is worded as that", async ({ page, context }) => {
  const s = await open(page, context);
  await page.route("**/ops/v1/pools/rollback", jsonRoute(400, { error: "bad_request", detail: "bad request: the reason is too long to be written into the release history together with who gave it" }));
  await openDialog(page, 19);
  await confirm(page, "short enough here");
  await expect(outcome(page)).toContainText("理由太长，写不进发布历史的备注");
  await expect(outcome(page)).toContainText("什么也没有改");
  await expectClean(s, { networkNoise: true });
});

test("a session that ran out or a missing permission is worded as in the other writes", async ({ page, context }) => {
  const s = await open(page, context);
  await page.route("**/ops/v1/pools/rollback", jsonRoute(401, { error: "unauthenticated" }));
  await openDialog(page, 19);
  await confirm(page, "expired");
  // 框不关、理由还在：在新标签页登录回来再点一次
  const dialog = page.getByRole("dialog");
  await expect(dialog.getByRole("alert")).toContainText("登录已过期");
  await expect(dialog.getByLabel(/理由/)).toHaveValue("expired");
  await expect(dialog.getByRole("link", { name: "在新标签页重新登录" })).toHaveAttribute("target", "_blank");
  await dialog.getByRole("button", { name: "取消" }).click();
  await page.unroute("**/ops/v1/pools/rollback");
  await page.route("**/ops/v1/pools/rollback", jsonRoute(403, { error: "forbidden" }));
  await openDialog(page, 19);
  await confirm(page, "forbidden");
  await expect(outcome(page)).toContainText("没有权限");
  await expectClean(s, { networkNoise: true });
});

test("keyboard only: the button opens the confirmation with focus on the reason, Esc closes it and focus goes back, Enter in the reason confirms, the outcome gets the focus", async ({ page, context }) => {
  const s = await open(page, context);
  const button = rollbackButton(page, 18);
  await button.focus();
  await page.keyboard.press("Enter");
  await expect(dialog(page).locator("[data-rollback-diff]")).toBeVisible();
  await expect(dialog(page).getByLabel(REASON)).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(dialog(page)).toBeHidden();
  await expect(button).toBeFocused();
  await page.keyboard.press("Space");
  await expect(dialog(page).getByLabel(REASON)).toBeFocused();
  await expect(dialog(page).locator("[data-rollback-diff]")).toBeVisible();
  // Tab 顺序：理由、取消、确认；框里转圈（原生 dialog），不出到页面上
  await page.keyboard.press("Tab");
  await expect(dialog(page).getByRole("button", { name: "取消" })).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(dialog(page).getByRole("button", { name: "确认回滚" })).toBeFocused();
  await page.keyboard.press("Shift+Tab");
  await page.keyboard.press("Shift+Tab");
  await expect(dialog(page).getByLabel(REASON)).toBeFocused();
  await page.keyboard.type("by keyboard");
  await page.keyboard.press("Enter");
  await expect(outcome(page)).toContainText("已回滚到 #18");
  await expect(outcome(page)).toBeFocused();
  expect(await sent(s)).toHaveLength(1);
  await expectClean(s);
});

test("with reduced motion, nothing in the confirmation animates", async ({ page, context }) => {
  const s = await open(page, context);
  await page.emulateMedia({ reducedMotion: "reduce" });
  await openDialog(page, 19);
  const running = await page.evaluate(() => document.getAnimations().filter((a) => a.playState === "running" && !(a.effect as KeyframeEffect | null)?.target?.closest?.(".skeleton")).length);
  expect(running).toBe(0);
  await expectClean(s);
});

test("the change record of a rollback reads properly on the changes page", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.route("**/ops/v1/changes*", async (route) => {
    const r = await route.fetch();
    const body = await r.json();
    const record = { source: "console", time: "2026-12-10T07:00:00Z", pool: "ingress", operation: "pool.rollback", reason: "orders broke", sub: "op-alice", role: "operator", target: "19", result: "ok", ref: "22", downstream_status: 200 };
    body.events.unshift({ time: record.time, sub: "op-alice", role: "operator", pool: "ingress", operation: "pool.rollback", target: "19", reason: "orders broke", result: "ok", via_console: true, console_record: record, limiter_record: null });
    body.events.unshift({ ...body.events[0], time: "2026-12-10T06:00:00Z", reason: "not sure", result: "failed", console_record: { ...record, result: "failed", ref: "downstream_unreachable" } });
    await route.fulfill({ response: r, json: body });
  });
  await visit(s, "/changes");
  await waitContent(page, "changes");
  const ok = page.locator('.event[data-operation="pool.rollback"][data-result=ok]', { hasText: "op-alice" });
  await expect(ok).toContainText("op-alice");
  await expect(ok).toContainText("把池回滚到了发布 #19（发布历史里新的一条是 #22）");
  await expect(ok).toContainText("orders broke");
  await expect(ok).toContainText("已生效");
  await expect(ok).toContainText("ingress");
  await expect(ok).not.toContainText("改了一项设置");
  const failed = page.locator('.event[data-operation="pool.rollback"][data-result=failed]');
  await expect(failed).toContainText("想把池回滚到发布 #19");
  await expect(failed).toContainText("没有拿到确定的结果");
  await expect(failed).toContainText("没有确定结果");
  await expect(ok.locator(".event-what")).not.toContainText("pool.rollback");
  await expectClean(s, { networkNoise: true });
});

test("a history row the console wrote shows the reason alone, whole, and the person as 'via the console'; one that does not have the form is shown as it is", async ({ page, context }) => {
  const s = await open(page, context);
  await openDialog(page, 19);
  await confirm(page, "orders broke (see ticket): third backend is slow");
  const row = history(page).locator('tr[data-release="22"]');
  await expect(row.locator("[data-via=console]")).toBeVisible();
  await expect(row.locator("td").nth(5).locator(".trunc")).toHaveAttribute("title", "orders broke (see ticket): third backend is slow");
  await expect(row).not.toContainText("ops-console");
  // 别的行不变：人手发布的还是发布器账号和原来的备注
  await expect(history(page).locator('tr[data-release="21"]')).toContainText("tops (uid 1000)");
  await expect(history(page).locator('tr[data-release="21"]')).toContainText("drop the slash route");
  await expect(history(page).locator('tr[data-release="21"] [data-via=console]')).toHaveCount(0);
  await expectClean(s);
});
