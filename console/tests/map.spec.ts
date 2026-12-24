// 总览的分层图（ADR-0036）：结构、选中与详情、拖放、菜单、键盘、只读，以及数字读不到时不说假话。
// 拖放用真的鼠标事件走浏览器的 HTML5 拖放；每一次放下都核对：确认之前一个写请求也没有发。
import { expect, test, type Locator, type Page } from "@playwright/test";
import { expectClean, focusIsVisible, log, lowContrastText, noHorizontalOverflow, posts, shot, smallTargets, start, unnamedControls, visit, waitContent, type Scenario } from "./helpers";

const ACME = "b41f0d2c-5e6a-4c11-8f93-0a7d6c2e9b15";
const lane = (page: Page, pool: string) => page.locator(`.lane[data-pool=${pool}]`);
const node = (page: Page, id: string) => page.locator(`[data-node="${id}"]`);
const detail = (page: Page) => page.getByRole("complementary", { name: "详情" });

async function open(page: Page, context: Parameters<typeof start>[1], scenario: Scenario = "normal", hash = "/overview") {
  const s = await start(page, context, scenario);
  await page.setViewportSize({ width: 1440, height: 1000 });
  await visit(s, hash);
  await waitContent(page, "overview");
  return s;
}
async function grab(page: Page, from: Locator) {
  await from.scrollIntoViewIfNeeded();
  const a = (await from.boundingBox())!;
  await page.mouse.move(a.x + 24, a.y + a.height / 2);
  await page.mouse.down();
  await page.mouse.move(a.x + 44, a.y + a.height / 2 + 6, { steps: 4 });
}
async function dropOn(page: Page, to: Locator) {
  await expect(to).toBeVisible();
  const b = (await to.boundingBox())!;
  await page.mouse.move(b.x + b.width / 2, b.y + b.height / 2, { steps: 5 });
  await expect(to).toHaveClass(/is-over/);
  await page.mouse.move(b.x + b.width / 2 + 2, b.y + b.height / 2); // 目标刚换时只有 dragenter；要有过 dragover 才算能放
  await page.mouse.up();
}
const zone = (page: Page, pool: string, title: string) => lane(page, pool).locator(`[data-drop="${title}"]`);

test("the map: ingress above egress, four layers in the order a request passes them, lines only where there are counts", async ({ page, context }) => {
  const s = await open(page, context);
  await expect(page.locator(".lane")).toHaveCount(3);
  expect(await page.locator(".lane").evaluateAll((els) => els.map((e) => (e as HTMLElement).dataset.pool))).toEqual(["ingress", "wanbexpress", "sfintl"]);
  await expect(page.locator(".layers button strong")).toHaveText(["调用方", "准入", "路由", "后端"]);
  const xs = await Promise.all(["caller:ingress:" + ACME, "gate:ingress", "routes:ingress", "backend:ingress:orders"].map(async (id) => (await node(page, id).boundingBox())!.x));
  expect([...xs].sort((a, b) => a - b)).toEqual(xs);
  // 四个调用方、一条准入到路由、三个后端
  await expect(lane(page, "ingress").locator("path.edge")).toHaveCount(8);
  // 准入那一格的几个数加起来就是池的请求数，不用另写一句解释
  const n = (t: string) => Number(t.replace(/[^\d]/g, ""));
  const gate = await node(page, "gate:ingress").locator("strong").allInnerTexts();
  expect(gate.length).toBeGreaterThanOrEqual(2);
  expect(gate.reduce((a, t) => a + n(t), 0)).toBe(n(await lane(page, "ingress").locator(".lane-rate strong").innerText()));
  // Fabric 的池列出操作；支撑层写出不好的那一项
  await expect(node(page, "routes:wanbexpress")).toContainText("由 API Fabric 发布");
  await expect(lane(page, "wanbexpress").locator(".n-op")).toHaveCount(3);
  await expect(lane(page, "ingress").locator(".lane-base")).toContainText("gateway-limiter.crt");
  await expectClean(s);
});

test("one definition: the gate on the map, its detail and the numbers under the map say the same parts of the same requests", async ({ page, context }) => {
  const s = await open(page, context);
  await node(page, "gate:ingress").click();
  await expect(page.getByText("只算 ingress")).toBeVisible();
  const n = (t: string) => Number(t.replace(/[^\d]/g, ""));
  const gate = (await node(page, "gate:ingress").locator(".n-line").allInnerTexts()).map((t) => t.replace(/\s+/g, " ").trim()).filter((t) => / [\d,]+$/.test(t));
  expect(gate.map((t) => t.split(" ")[0])).toEqual(["放行", "被拦下", "没匹配到路由"]);
  const requests = page.locator('[data-kpi="requests"]');
  await expect(requests.locator(".kpi-sub")).toHaveText(gate.join("，"));
  await expect(page.locator('[data-kpi="blocked"] .kpi-value')).toHaveText(gate[1].split(" ")[1]);
  expect(gate.reduce((a, t) => a + n(t), 0)).toBe(n(await requests.locator(".kpi-value").innerText()));
  for (const t of gate) await expect(detail(page).locator(".fields")).toContainText(new RegExp(t.replace(" ", "\\s*")));
  await expectClean(s);
});

test("the lines start and end at the nodes they join, also after late rows moved them", async ({ page, context }) => {
  await open(page, context);
  const off = await page.locator(".lane").evaluateAll((lanes) =>
    lanes.flatMap((l) => {
      const base = l.querySelector(".lane-body")!.getBoundingClientRect();
      const boxes = Array.from(l.querySelectorAll("[data-port]")).map((e) => e.getBoundingClientRect());
      return Array.from(l.querySelectorAll<SVGPathElement>("path.edge")).filter((p) => {
        const [a, b] = [p.getPointAtLength(0), p.getPointAtLength(p.getTotalLength())];
        const on = (pt: DOMPoint, side: "left" | "right") => boxes.some((r) => Math.abs(r[side] - base.left - pt.x) < 1.5 && pt.y > r.top - base.top - 12 && pt.y < r.bottom - base.top + 12);
        return !on(a, "right") || !on(b, "left");
      }).map((p) => p.getAttribute("d"));
    }),
  );
  expect(off).toEqual([]);
});

test("selecting shows the details beside the map, is in the address, survives a reload, and goes back to the list", async ({ page, context }) => {
  const s = await open(page, context);
  await node(page, `caller:ingress:${ACME}`).click();
  await expect(detail(page).getByRole("heading", { level: 2 })).toHaveText("Acme 物流对账");
  await expect(detail(page)).toContainText("Acme Logistics");
  await expect(detail(page)).toContainText("按整小时计");
  expect(new URL(page.url()).hash).toContain(`sel=caller%3Aingress%3A${ACME}`);
  await page.reload();
  await expect(detail(page).getByRole("heading", { level: 2 })).toHaveText("Acme 物流对账");
  await expect(node(page, `caller:ingress:${ACME}`)).toHaveAttribute("aria-pressed", "true");
  await node(page, "gate:ingress").click();
  await expect(detail(page)).toContainText("先验令牌，再查封禁表，再扣额度");
  await expect(detail(page).getByRole("button", { name: /^解封/ })).toHaveCount(3);
  await page.locator(".layer", { hasText: "后端" }).click();
  await expect(detail(page).getByRole("button", { name: /^orders/ })).toBeVisible();
  await detail(page).getByRole("button", { name: /回到需要处理/ }).click();
  await expect(page.getByRole("heading", { name: "需要处理" })).toBeVisible();
  expect(new URL(page.url()).hash).toBe("#/overview");
  await expectClean(s);
});

test("drag a caller onto the gate: the dialog is filled in, nothing is sent until it is confirmed, then it is blocked everywhere", async ({ page, context }) => {
  const s = await open(page, context);
  await grab(page, node(page, `caller:ingress:${ACME}`));
  // 能放的地方只在它自己的池里
  await expect(lane(page, "ingress").locator("[data-drop]")).toHaveCount(5); // 封禁、单独限额、三个后端
  await expect(lane(page, "wanbexpress").locator("[data-drop]")).toHaveCount(0);
  await dropOn(page, zone(page, "ingress", "封禁"));
  const dialog = page.getByRole("dialog", { name: "封禁 Acme 物流对账" });
  await expect(dialog).toBeVisible();
  await expect(page.locator("[data-drop]")).toHaveCount(0);
  await expect(dialog.getByLabel("封到哪里")).toHaveValue("");
  await expect(dialog.getByRole("radio", { name: "不自动解封" })).toBeChecked();
  await expect(dialog.getByLabel(/^理由/)).toBeFocused();
  // 没有理由发不出去
  await dialog.getByRole("button", { name: "确认封禁" }).click();
  expect(await posts(s)).toEqual([]);
  await dialog.getByLabel(/^理由/).fill("凭证泄漏");
  await dialog.getByRole("button", { name: "确认封禁" }).click();
  await expect(page.getByText("已封禁 Acme 物流对账，从下一个请求起生效。")).toBeVisible();
  const sent = await posts(s);
  expect(sent).toHaveLength(1);
  expect(sent[0]).toMatchObject({ path: "/v1/blocks", body: { pool: "ingress", kind: "subject", value: ACME, reason: "凭证泄漏" } });
  expect(sent[0].body).not.toHaveProperty("backend");
  expect(sent[0].body).not.toHaveProperty("expires_at");
});

test("letting go anywhere else does nothing and puts the map back", async ({ page, context }) => {
  const s = await open(page, context);
  await grab(page, node(page, `caller:ingress:${ACME}`));
  await expect(zone(page, "ingress", "封禁")).toBeVisible();
  const sfintl = (await lane(page, "sfintl").boundingBox())!;
  await page.mouse.move(sfintl.x + 300, sfintl.y + 60, { steps: 4 });
  await page.mouse.up();
  await expect(page.locator("[data-drop]")).toHaveCount(0);
  await expect(page.locator("[data-dragging]")).toHaveCount(0);
  await expect(page.getByRole("dialog")).toHaveCount(0);
  expect(await posts(s)).toEqual([]);
});

test("drag a caller onto one backend: the block is for that backend only; cancelling sends nothing", async ({ page, context }) => {
  const s = await open(page, context);
  await grab(page, node(page, `caller:ingress:${ACME}`));
  await dropOn(page, zone(page, "ingress", "只封到 items"));
  const dialog = page.getByRole("dialog", { name: "封禁 Acme 物流对账" });
  await expect(dialog.getByLabel("封到哪里")).toHaveValue("items");
  await expect(dialog.locator(".effects")).toContainText("到后端 items 的请求");
  await dialog.getByRole("button", { name: "取消" }).click();
  expect(await posts(s)).toEqual([]);
  await grab(page, node(page, `caller:ingress:${ACME}`));
  await dropOn(page, zone(page, "ingress", "只封到 items"));
  await dialog.getByRole("radio", { name: "24 小时" }).check();
  await dialog.getByLabel(/^理由/).fill("只停这一个");
  await dialog.getByRole("button", { name: "确认封禁" }).click();
  await expect(page.getByText("（只封后端 items）")).toBeVisible();
  const [sent] = await posts(s);
  expect(sent.body).toMatchObject({ backend: "items", value: ACME });
  const left = new Date((sent.body as { expires_at: string }).expires_at).getTime() - Date.now();
  expect(left).toBeGreaterThan(23.9 * 3600_000);
  expect(left).toBeLessThan(24.1 * 3600_000);
});

test("drag a caller onto 'its own limit': a short dialog on the map; it says what it does to the shared rule and saves one rule", async ({ page, context }) => {
  const s = await open(page, context);
  await grab(page, node(page, `caller:ingress:${ACME}`));
  await dropOn(page, zone(page, "ingress", "单独限额"));
  const dialog = page.getByRole("dialog", { name: "给 Acme 物流对账 单独限额" });
  await expect(dialog.getByRole("radio", { name: "每分钟" })).toBeChecked();
  await expect(dialog.getByRole("group", { name: /default-per-subject/ })).toBeVisible();
  await expect(dialog.getByRole("radio", { name: /代替它/ })).toBeChecked();
  await expect(dialog.getByRole("link", { name: /更多选项/ })).toHaveAttribute("href", new RegExp(`#/limits/rule\\?pool=ingress&subject=${ACME}&back=`));
  await dialog.getByLabel("最多几次").fill("30");
  await expect(dialog.locator(".effects")).toContainText("Acme 物流对账：每分钟 30 次");
  await dialog.getByLabel(/理由/).fill("它在扫接口");
  expect(await posts(s)).toEqual([]);
  await dialog.getByRole("button", { name: "确认限额" }).click();
  await expect(page.getByText(/^Acme 物流对账 现在是每分钟 30 次/)).toBeVisible();
  const sent = await posts(s);
  expect(sent).toHaveLength(1);
  expect(sent[0]).toMatchObject({ path: "/v1/limits/upsert_rule", body: { pool: "ingress", reason: "它在扫接口", rule: { id: "subject-b41f0d2c", key_dimensions: ["subject"], max_requests: 30, window_seconds: 60, match: { subject: ACME }, replaces: ["default-per-subject"] } } });
  await expect(page.getByRole("heading", { level: 1, name: "总览" })).toBeVisible();
});

test("the limit dialog keeps what was typed when someone else just changed the table, or the numbers are refused", async ({ page, context }) => {
  const s = await open(page, context);
  await node(page, `caller:ingress:${ACME}`).focus();
  await page.keyboard.press("l");
  const dialog = page.getByRole("dialog");
  await dialog.getByLabel("最多几次").fill("1");
  await dialog.getByLabel(/理由/).fill("先压低");
  await dialog.getByRole("button", { name: "确认限额" }).click();
  await expect(dialog.getByRole("alert")).toContainText("没有改成");
  await dialog.getByLabel("最多几次").fill("5");
  await dialog.getByLabel(/理由/).fill("stale-test");
  await dialog.getByRole("button", { name: "确认限额" }).click();
  await expect(dialog.getByRole("alert")).toContainText("别人刚改过这份额度");
  await expect(dialog.getByLabel("最多几次")).toHaveValue("5");
  expect(await posts(s)).toHaveLength(2);
});

test("drag a block back to the callers: that is unblocking, with a reason", async ({ page, context }) => {
  const s = await open(page, context);
  await grab(page, lane(page, "ingress").locator(".n-chip .node").first());
  await expect(page.locator("[data-drop]")).toHaveCount(1);
  await dropOn(page, zone(page, "ingress", "放回来：解封"));
  const dialog = page.getByRole("dialog");
  await expect(dialog).toContainText("点「确认解封」之后");
  expect(await posts(s)).toEqual([]);
  await dialog.getByLabel(/理由/).fill("压测做完了");
  await dialog.getByRole("button", { name: "确认解封" }).click();
  await expect(dialog).toBeHidden();
  expect((await posts(s)).map((r) => r.path)).toEqual(["/v1/blocks/remove"]);
});

test("egress: an account and an operation dragged onto the gate are stopped, each by its own write", async ({ page, context }) => {
  const s = await open(page, context);
  await grab(page, node(page, "caller:wanbexpress:acct-wanb-03"));
  await dropOn(page, zone(page, "wanbexpress", "停用这个账户"));
  const dialog = page.getByRole("dialog");
  await expect(dialog.getByRole("radio", { name: /账户/ })).toBeChecked();
  await dialog.getByLabel(/理由/).fill("账户被盗");
  await dialog.getByRole("button", { name: "确认停用" }).click();
  await expect(dialog).toBeHidden();
  await grab(page, lane(page, "wanbexpress").locator(".n-op .node", { hasText: "parcels.create" }));
  await dropOn(page, zone(page, "wanbexpress", "停用这个操作"));
  await expect(dialog.getByRole("radio", { name: /操作/ })).toBeChecked();
  await dialog.getByLabel(/理由/).fill("承运商改了接口");
  await dialog.getByRole("button", { name: "确认停用" }).click();
  await expect(dialog).toBeHidden();
  const sent = await posts(s);
  expect(sent[0]).toMatchObject({ path: "/v1/revocations", body: { pool: "wanbexpress", account_id: "acct-wanb-03", revoked: true } });
  expect(sent[1]).toMatchObject({ path: "/v1/operation-bans", body: { pool: "wanbexpress", operation_id: "parcels.create", banned: true } });
});

test("routes: an earlier release dragged onto 'in use' opens the rollback dialog; a Fabric pool offers none", async ({ page, context }) => {
  const s = await open(page, context);
  await node(page, "routes:ingress").click();
  const older = detail(page).locator(".insp-releases li.can-drag").first();
  await expect(older).toContainText("#19");
  await grab(page, older);
  await dropOn(page, page.locator('[data-drop="回滚到 #19"]'));
  await expect(page.getByRole("dialog")).toContainText("#19");
  await page.keyboard.press("Escape");
  await expect(page.getByRole("dialog")).toHaveCount(0);
  expect(await posts(s)).toEqual([]);
  await node(page, "routes:wanbexpress").click();
  await expect(detail(page)).toContainText("改路由和回滚都在 Fabric 里做");
  await expect(detail(page).locator("[draggable=true]")).toHaveCount(0);
  await expect(detail(page).getByRole("button", { name: /回滚到/ })).toHaveCount(0);
});

// 线上就是这样：回滚演练过几次之后历史有十几条，备注是控制台写的「编号加理由」。
async function longHistory(page: Page) {
  await page.route(/\/ops\/v1\/pools\/releases\?pool=ingress$/, async (route) => {
    const res = await route.fetch();
    const body = await res.json();
    const [now, old] = [body.releases[0], body.releases[1]];
    const by = ["3f6a1c9e-77b2-4d51-9a0e-5c2d8e41b7f0", "64c1f0e2-3a58-4d07-8b7e-20d95be1a4c6", "ops-check"];
    body.releases = [now, ...Array.from({ length: 15 }, (_, i) => ({ ...old, number: 20 - i, command: "rollback", rolled_back_to: 5, has_note: true, note: `ops-console (${by[i % 3]}): 装机后核对回滚：回到 #${5}（检查账号）` }))];
    body.total = body.releases.length;
    await route.fulfill({ response: res, json: body });
  });
}

test("a pool with a long history: three old releases first, who wrote the note by name, one scrolling area inside the panel's border", async ({ page, context }) => {
  await longHistory(page);
  const s = await open(page, context);
  await page.setViewportSize({ width: 1440, height: 700 });
  await node(page, "routes:ingress").click();
  const rows = detail(page).locator(".insp-releases > li");
  await expect(rows).toHaveCount(3);
  await expect(rows.nth(0)).toContainText("值班甲：装机后核对回滚");
  await expect(rows.nth(1)).toContainText("检查账号：装机后核对回滚");
  await expect(rows.nth(2)).toContainText("ops-check：装机后核对回滚");
  await expect(detail(page)).not.toContainText("ops-console (");
  await expect(rows.nth(0).locator("[data-person]")).toHaveAttribute("title", "值班甲，编号 3f6a1c9e-77b2-4d51-9a0e-5c2d8e41b7f0");
  const more = detail(page).getByRole("button", { name: "还有 12 次" });
  await expect(more).toHaveAttribute("aria-expanded", "false");
  await more.click();
  await expect(rows).toHaveCount(15);
  await expect(detail(page).getByRole("button", { name: "只看前 3 次" })).toBeFocused();
  // 会滚的只有面板自己：外面的格子不滚，里面也没有第二个
  const scrollers = await page.locator(".rail").evaluate((rail) => [rail, ...rail.querySelectorAll("*")].filter((e) => /auto|scroll/.test(getComputedStyle(e).overflowY)).map((e) => ({ cls: e.className, over: e.scrollHeight > e.clientHeight, border: getComputedStyle(e).borderRightWidth, thin: getComputedStyle(e).scrollbarWidth })));
  expect(scrollers).toEqual([{ cls: "panel inspector", over: true, border: "1px", thin: "thin" }]);
  // 滚到底：标题和「回到需要处理」还在，面板没有伸出视口
  await detail(page).evaluate((e) => e.scrollTo(0, e.scrollHeight));
  await expect(detail(page).getByRole("link", { name: "池的全部细节" })).toBeInViewport({ ratio: 1 });
  await expect(detail(page).getByRole("heading", { name: "路由和发布" })).toBeInViewport({ ratio: 1 });
  await expect(detail(page).getByRole("button", { name: /回到需要处理/ })).toBeInViewport({ ratio: 1 });
  const box = (await detail(page).boundingBox())!;
  expect(box.y).toBeGreaterThanOrEqual(0);
  expect(box.y + box.height).toBeLessThanOrEqual(700);
  // 键盘往回走：停到的按钮不被粘着的标题盖住
  for (let i = 0; i < 8; i++) {
    await page.keyboard.press("Shift+Tab");
    const covered = await page.evaluate(() => {
      const f = document.activeElement as HTMLElement;
      const list = f.closest(".insp-releases");
      const head = document.querySelector(".insp-head");
      return list && head ? f.getBoundingClientRect().top < head.getBoundingClientRect().bottom - 1 : false;
    });
    expect(covered).toBe(false);
  }
  expect(await smallTargets(page, "main")).toEqual([]);
  await expectClean(s);
});

test("everything a drag does is also in the menu: right click, the button, Shift+F10; Escape gives the focus back", async ({ page, context }) => {
  const s = await open(page, context);
  const acme = node(page, `caller:ingress:${ACME}`);
  await acme.click({ button: "right" });
  const menu = page.getByRole("menu", { name: "调用方 Acme 物流对账的操作" });
  await expect(menu.getByRole("menuitem")).toHaveCount(4);
  await expect(menu.getByRole("menuitem").first()).toBeFocused();
  await page.keyboard.press("ArrowDown");
  await expect(menu.getByRole("menuitem", { name: /单独限额/ })).toBeFocused();
  expect(await focusIsVisible(page)).toBe(true);
  await page.keyboard.press("Escape");
  await expect(menu).toHaveCount(0);
  await expect(acme).toBeFocused();
  await page.keyboard.press("Shift+F10");
  await expect(menu).toBeVisible();
  await page.mouse.click(700, 980);
  await expect(menu).toHaveCount(0);
  const more = page.getByRole("button", { name: "调用方 Acme 物流对账的操作" });
  await more.click();
  await expect(more).toHaveAttribute("aria-expanded", "true");
  await menu.getByRole("menuitem", { name: /封禁/ }).click();
  await expect(page.getByRole("dialog", { name: "封禁 Acme 物流对账" })).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(acme).toBeFocused();
  await expectClean(s);
});

test("keyboard: one stop for the whole map, arrows walk between the objects, letters act on the focused one only", async ({ page, context }) => {
  const s = await open(page, context);
  await expect(page.locator('[data-node][tabindex="0"]')).toHaveCount(1);
  await page.locator('[data-node][tabindex="0"]').focus();
  expect(await focusIsVisible(page)).toBe(true);
  await page.keyboard.press("ArrowDown");
  await expect(node(page, `caller:ingress:${ACME}`)).toBeFocused();
  await expect(page.locator('[data-node][tabindex="0"]')).toHaveCount(1);
  await page.keyboard.press("ArrowRight");
  await expect(node(page, "gate:ingress")).toBeFocused();
  await page.keyboard.press("ArrowRight");
  await expect(node(page, "routes:ingress")).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(detail(page)).toContainText("路由和发布");
  await page.keyboard.press("ArrowLeft");
  await page.keyboard.press("ArrowLeft");
  expect(await page.evaluate(() => (document.activeElement as HTMLElement).dataset.node)).toMatch(/^caller:ingress:/);
  await node(page, `caller:ingress:${ACME}`).focus();
  await page.keyboard.press("b");
  const dialog = page.getByRole("dialog", { name: "封禁 Acme 物流对账" });
  await expect(dialog.getByLabel(/^理由/)).toBeFocused();
  await expect(dialog.getByLabel(/^理由/)).toHaveValue(""); // 那个 b 没有打进去
  await page.keyboard.press("Escape");
  // 焦点不在对象上时，字母不做事
  await page.getByRole("button", { name: "立即刷新" }).focus();
  await page.keyboard.press("b");
  await expect(page.getByRole("dialog")).toHaveCount(0);
  expect(await posts(s)).toEqual([]);
});

test("viewer: the map and the details are all there, nothing drags, and the menus only read", async ({ page, context }) => {
  const s = await open(page, context, "viewer");
  await expect(page.locator("[draggable=true]")).toHaveCount(0);
  for (const id of [`caller:ingress:${ACME}`, "caller:wanbexpress:acct-wanb-01"]) {
    await node(page, id).click({ button: "right" });
    await expect(page.getByRole("menuitem")).toHaveText([/看它的请求/, /复制编号/]);
    await page.keyboard.press("Escape");
  }
  for (const sel of ["gate:ingress", "routes:ingress", "gate:wanbexpress", "backend:ingress:orders"]) {
    await node(page, sel).click();
    await expect(detail(page)).toBeVisible();
    await expect(detail(page).getByRole("button", { name: /封禁|解封|停用|恢复|回滚到/ })).toHaveCount(0);
    await expect(detail(page).getByRole("link", { name: /添加规则|修改/ })).toHaveCount(0);
  }
  await node(page, `caller:ingress:${ACME}`).focus();
  await page.keyboard.press("b");
  await expect(page.getByRole("dialog")).toHaveCount(0);
  await expectClean(s);
});

test("what is not known is not shown as nothing: no numbers, an unreadable keeper, an unreadable limiter", async ({ page, context }) => {
  const s = await open(page, context, "statsDown");
  await expect(page.locator(".board-note")).toContainText("图上只有结构");
  await expect(lane(page, "ingress").locator(".lane-rate")).toHaveText("没有流量数据");
  await expect(lane(page, "ingress").locator(".edge:not(.edge-zero)")).toHaveCount(0);
  await expect(node(page, "gate:ingress")).toContainText("封禁 3");
  await expectClean(s, { networkNoise: true });
  const down = await context.newPage();
  await open(down, context, "poolDown");
  await expect(node(down, "routes:sfintl")).toContainText("不知道发布");
  await expect(lane(down, "sfintl")).toContainText("读不到");
  const lim = await context.newPage();
  await visit(await start(lim, context, "limiterDown"), "/overview?sel=gate:ingress");
  await expect(node(lim, "gate:ingress")).toContainText("封禁 读不到，额度规则 读不到");
  await expect(detail(lim)).toContainText("读不到封禁表");
});

test("map or table: the choice is in the address, both say the same", async ({ page, context }) => {
  const s = await open(page, context);
  const requests = await lane(page, "ingress").locator(".backend-slot").count();
  await page.getByRole("radio", { name: "表格" }).check();
  expect(new URL(page.url()).hash).toBe("#/overview?view=table");
  await expect(page.locator(".lane")).toHaveCount(0);
  await expect(page.locator("section[aria-labelledby=pools-h]").getByRole("row")).toHaveCount(4);
  expect(await page.locator('section[aria-labelledby=backends-h] tbody tr:not([data-backend=""])').filter({ hasText: "ingress" }).count()).toBe(requests);
  await page.getByRole("radio", { name: "分层图" }).check();
  await expect(page.locator(".lane")).toHaveCount(3);
  await expectClean(s);
});

for (const width of [1440, 1280, 1024, 390]) {
  for (const scheme of ["light", "dark"] as const) {
    test(`map with the details and a menu open at ${width} ${scheme}: legible, named, big enough, no sideways scroll`, async ({ page, context }) => {
      const s = await start(page, context, "normal");
      await page.setViewportSize({ width, height: 900 });
      await page.emulateMedia({ colorScheme: scheme });
      for (const sel of ["gate:ingress", "routes:ingress", "pool:ingress", `caller:ingress:${ACME}`, "layer:backends"]) {
        await visit(s, `/overview?sel=${sel}`);
        await expect(detail(page)).toBeVisible();
        await expect(page.locator(".lane[aria-busy]")).toHaveCount(0);
        await noHorizontalOverflow(page);
        expect(await unnamedControls(page), sel).toEqual([]);
        expect(await smallTargets(page), sel).toEqual([]);
        expect(await lowContrastText(page), sel).toEqual([]);
        // 节点里的数字没有伸出节点
        expect(await page.locator(".node-wrap").evaluateAll((els) => els.filter((e) => e.querySelector(".node")!.scrollWidth > e.clientWidth + 1).map((e) => e.textContent)), sel).toEqual([]);
      }
      // 手机上池是收着的，展开才有里面的东西
      if (width < 1024) await page.getByRole("button", { name: "全部展开" }).click();
      // 1024 以上画四列和线；窄的时候一格一行，格名写出来
      if (width >= 1024) await expect(page.locator(".layers")).toBeVisible();
      else await expect(lane(page, "ingress").locator(".col-name").first()).toBeVisible();
      await page.locator(".n-chip .node-more").first().click();
      await noHorizontalOverflow(page);
      expect(await lowContrastText(page)).toEqual([]);
      await shot(page, "map", scheme, width, "normal");
      await expectClean(s);
    });
  }
}

// ---- 收起与展开 ----
const manyPools = async (page: Page, n: number) =>
  page.route("**/ops/v1/overview*", async (r) => {
    const d = await (await r.fetch()).json();
    const base = [...d.pools];
    for (let i = base.length; i < n; i++) d.pools.push({ ...base[i % base.length], name: `extra-${i}` });
    await r.fulfill({ json: d });
  });
const reads = async (s: Awaited<ReturnType<typeof open>>) => (await log(s)).filter((r) => /blocks|limits|revocations|operation-bans|releases|routes|fabric/.test(r.path));

test("ten pools: only the ones that need handling start open, a folded one says what is wrong, and only open pools are read", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await page.setViewportSize({ width: 1440, height: 900 });
  await manyPools(page, 10);
  await visit(s, "/overview");
  await waitContent(page, "overview");
  await expect(page.locator(".lane")).toHaveCount(10);
  await expect(page.locator(".lane-body")).toHaveCount(1);
  await expect(page.getByText("10 个池，展开了 1 个")).toBeVisible();
  const sfintl = lane(page, "sfintl");
  await expect(sfintl).toContainText("守护程序拉起过 sfintl 里的容器");
  await expect(sfintl.locator(".lane-rate")).toContainText(/个请求，被拦下 \d+/);
  await expect(lane(page, "ingress").locator(".lane-body .n-chip").first()).toBeVisible();
  expect(new Set((await reads(s)).map((r) => r.query.pool))).toEqual(new Set(["ingress"]));
  // 展开一个，才读那一个；已经读过的不重读
  const before = (await reads(s)).length;
  const toggle = sfintl.getByRole("button", { name: "sfintl 的分层图" });
  await expect(toggle).toHaveAttribute("aria-expanded", "false");
  await toggle.focus();
  await page.keyboard.press("Enter");
  await expect(toggle).toHaveAttribute("aria-expanded", "true");
  await expect(toggle).toBeFocused();
  await expect(sfintl.locator(".n-gate")).toBeVisible();
  await expect(sfintl.locator("..").locator(".lane[data-pool=sfintl][aria-busy]")).toHaveCount(0);
  const added = (await reads(s)).slice(before);
  expect(added.length).toBeGreaterThan(0);
  expect(new Set(added.map((r) => r.query.pool))).toEqual(new Set(["sfintl"]));
  // 去别的页再回来，还是人自己留下的样子
  await visit(s, "/changes");
  await waitContent(page, "changes");
  await visit(s, "/overview");
  await waitContent(page, "overview");
  await expect(page.locator(".lane-body")).toHaveCount(2);
  await page.getByRole("button", { name: "全部收起" }).click();
  await expect(page.locator(".lane-body")).toHaveCount(0);
  await expectClean(s, { networkNoise: true });
});

test("an address that points at something in a folded pool opens that pool", async ({ page, context }) => {
  await start(page, context, "normal");
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto("/ops/#/overview?sel=caller:wanbexpress:acct-wanb-01");
  await expect(detail(page)).toContainText("acct-wanb-01");
  await expect(lane(page, "wanbexpress").locator(".lane-body")).toBeVisible();
  await expect(lane(page, "ingress").locator(".lane-body")).toHaveCount(0);
});

test("on a phone: the pools are folded, the first three things to handle come first, and the first pool is on the second screen at most", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await page.setViewportSize({ width: 390, height: 844 });
  await visit(s, "/overview");
  await waitContent(page, "overview");
  await expect(page.locator(".lane")).toHaveCount(3);
  await expect(page.locator(".lane-body")).toHaveCount(0);
  await expect(page.locator("li.attn")).toHaveCount(3);
  await page.getByRole("button", { name: "还有 1 项" }).click();
  await expect(page.locator("li.attn")).toHaveCount(4);
  await page.reload();
  await waitContent(page, "overview");
  expect((await lane(page, "ingress").boundingBox())!.y).toBeLessThan(1000);
  // 导航、标题、搜索都在头一小块里
  expect((await page.locator(".topbar").boundingBox())!.y).toBeLessThan(140);
  await expect(page.getByRole("button", { name: /搜索或执行操作/ })).toBeVisible();
  expect(await smallTargets(page)).toEqual([]);
  await noHorizontalOverflow(page);
});

test("an ingress pool joined to Fabric says so on the map; its operations are not something to stop, and rollback is not offered", async ({ page, context }) => {
  const s = await start(page, context, "fabricIngress");
  await page.setViewportSize({ width: 1440, height: 1000 });
  await visit(s, "/overview?sel=routes:ingress");
  await expect(node(page, "routes:ingress")).toContainText("接上了 API Fabric");
  await expect(lane(page, "ingress").locator(".n-op")).toHaveCount(0);
  await expect(detail(page)).toContainText("没交的还是手写的。回滚都在 Fabric 里做。");
  await expect(detail(page).getByRole("button", { name: /回滚到这一版/ })).toHaveCount(0);
  await expectClean(s);
});

test("from an application on the map to its interfaces, over the same time", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/overview?sel=backend:ingress:orders&range=1h");
  await detail(page).getByRole("link", { name: /看它各接口的快慢/ }).click();
  await expect(page.locator("main h1")).toHaveText("接口");
  await expect(page.getByLabel("应用")).toHaveValue("orders");
  await expect(page.locator("table.by-route tbody tr[data-route]")).toHaveCount(4);
});
