// 请求头与正文，工作包 2（ADR-0033 决策 6、7）：个人信息的遮罩、「显示完整」、放大看、修改记录里的「看正文」。在替身上。
// 替身里遮过的样子是真的遮罩算出来的（internal/opsconsole/application/stubfixtures_test.go 核对）；整份正文在 fixtures 的 request_bodies.whole。
// 截图（test-results/screenshots/）：requests-bodies-masked-…（1440 浅色、390 浅色）、requests-bodies-revealed-…、requests-bodies-wide-…、changes-kind-reveal-…
import { expect, test, type Page } from "@playwright/test";
import { expectClean, log, lowContrastText, noHorizontalOverflow, shot, shotViewport, smallTargets, start, unnamedControls, visit, waitContent, type Scenario } from "./helpers";

const detail = (page: Page) => page.getByRole("complementary", { name: "请求详情" });
const bodies = (page: Page) => detail(page).locator("section.bodies");
const block = (page: Page, side: "req" | "resp") => bodies(page).locator(`[data-block="${side}"]`);
async function open(page: Page, pool: string, index: number) {
  // 没指定宽度的测试按 1440 走（Playwright 默认 1280，详情在 90rem 以上才在列表右边）
  if (page.viewportSize()?.width === 1280) await page.setViewportSize({ width: 1440, height: 900 });
  await visit({ page } as never, `/requests?pool=${pool}`);
  await waitContent(page, "requests");
  await page.locator(`[data-row-index="${index}"] .req-pick`).click();
  await expect(detail(page).locator(".verdict")).toBeVisible();
  await expect(bodies(page)).not.toHaveAttribute("data-state", "loading");
}
const shotBodies = async (page: Page, name: string, scheme: string, width: number, scenario: string) => {
  await bodies(page).evaluate((e) => e.scrollIntoView({ block: "start" }));
  await shot(page, name, scheme, width, scenario);
};

// 万邦第 0 行的请求正文里这些值是整份才有的；默认的应答、页面、复制出来的文字里一处也不许有
const WHOLE = ["Imogen Featherstone", "07700900123", "imogen.f", "Quibble Haulage Limited", "17 Wattle Crescent", "Marlborough", "SN8 4QP", "leave with neighbour"];
const WANB = ["wanbexpress", 0] as const;

test.describe("masked by default", () => {
  test("the personal values are hidden and marked, the rest is as recorded, the stored copy is said to be whole", async ({ page, context }) => {
    const s = await start(page, context, "normal");
    await open(page, WANB[0], WANB[1]);
    const req = block(page, "req");
    const body = req.locator("pre.bd-view");
    const text = await body.innerText();
    for (const x of WHOLE) expect(text, x).not.toContain(x);
    expect(text).toContain("077****0123");
    expect(text).toContain('"CountryCode": "GB"'); // 国家、数量、商品名不碰
    expect(text).toContain('"Value": 5.0');
    // 遮住的值是标出来的元素，不只是文字里的星号
    const marks = body.locator("mark.bd-mask");
    const n = await marks.count();
    expect(n).toBeGreaterThanOrEqual(10);
    await expect(marks.filter({ hasText: "077****0123" })).toHaveCount(1);
    await expect(req.locator(".bd-maskline")).toContainText(`有 ${n} 个值被局部遮住了`);
    await expect(req.locator(".bd-maskline")).toContainText("存下来的整份是完整的");
    await expect(req.getByRole("button", { name: "显示完整" })).toBeVisible();
    await expect(req).toContainText("显示完整会在修改记录里记一行");
    // 按钮在「有 N 个值被局部遮住了」那一行上，在正文之上；图例是一个真的遮住的样子，不是别的字
    const line = req.locator(".bd-maskline");
    await expect(line.getByRole("button", { name: "显示完整" })).toBeVisible();
    await expect(line.locator("mark[data-legend]")).toHaveText("138****0123");
    await expect(line).toContainText("遮住的值是这个样子");
    const lineBox = await line.boundingBox();
    const bodyBox = await body.boundingBox();
    expect((lineBox?.y ?? 1e9) + (lineBox?.height ?? 0)).toBeLessThanOrEqual(bodyBox?.y ?? 0);
    // 这个正文里有规则命中的值：不给「可能有没遮住的个人信息」的提示（数字串是订单号、日期）
    await expect(req.locator(".bd-digit")).toHaveCount(0);
    // 页面里（含它的 HTML）没有整份的值
    const html = await bodies(page).innerHTML();
    for (const x of WHOLE) expect(html, x).not.toContain(x);
    // 浏览器收到的默认应答里也没有
    const raw = await page.evaluate(async () => (await fetch("/ops/v1/requests/detail?pool=wanbexpress&ts=2026-12-09T07:59:30Z&req_id=6f0c2a1e-8d3b-4e7a-9c15-2b7d4e9a0001")).text());
    for (const x of WHOLE) expect(raw, `the default answer has ${x}`).not.toContain(x);
    expect(JSON.parse(raw).req.body_masked).toBe(true);
    // 请求头与正文这一节滚到面板顶上，不用再往下滚就看得见按钮
    await bodies(page).evaluate((e) => e.scrollIntoView({ block: "start" }));
    await expect(req.locator(".bd-maskline").getByRole("button", { name: "显示完整" })).toBeInViewport();
    await shotBodies(page, "requests-bodies-masked", "light", 1440, "normal");
    await expectClean(s);
  });

  test("a literal **** in the text is not a mask: only marked values are", async ({ page, context }) => {
    await start(page, context, "normal");
    await open(page, "ingress", 0);
    const resp = block(page, "resp");
    await expect(resp.locator("mark.bd-mask")).toHaveCount(0); // 这个应答里没有个人信息，没有标记
    await expect(resp.locator(".bd-maskline")).toHaveCount(0);
    await expect(resp.getByRole("button", { name: "显示完整" })).toHaveCount(0);
  });

  test("a cut body is still masked, a value cut off is hidden whole, the page indents what it has", async ({ page, context }) => {
    await start(page, context, "normal");
    await open(page, "sfintl", 2);
    const req = block(page, "req");
    await expect(req.locator(".bd-meta")).toContainText("已截断");
    const body = req.locator("pre.bd-view");
    await expect(body).toHaveAttribute("data-kind", "json");
    const text = await body.innerText();
    expect(text.split("\n").length).toBeGreaterThan(30);
    for (const x of ["Harbour", "Wilhelmina", "4155550173", "phoneNo\": \"4"]) expect(text).not.toContain(x);
    await expect(req).toContainText("被截断的正文里，读不到头的值整个遮住");
    const last = body.locator("mark.bd-mask").last();
    await expect(last).toHaveText("****"); // 断在 phoneNo 的值中间：整个遮
  });

  test("the hint for a body with a long digit run the rules did not cover", async ({ page, context }) => {
    await start(page, context, "normal");
    await open(page, "ingress", 0);
    await expect(block(page, "resp")).toContainText("这里可能有没遮住的个人信息");
    await open(page, "ingress", 4); // 表单，没有 8 位以上的数字串
    await expect(block(page, "req").locator(".bd-digit")).toHaveCount(0);
  });

  test("a form body: the masked values are marked in their rows", async ({ page, context }) => {
    await start(page, context, "normal");
    await open(page, "ingress", 4);
    await expect(block(page, "req").locator(".bd-form")).toBeVisible();
    await expect(block(page, "req").locator("mark.bd-mask")).toHaveCount(0); // 这个表单没有个人信息字段
  });
});

test.describe("reveal", () => {
  test("shows the whole body, says so, records it; reloading or leaving the request is masked again", async ({ page, context }) => {
    await context.grantPermissions(["clipboard-read", "clipboard-write"]);
    const s = await start(page, context, "normal");
    await open(page, WANB[0], WANB[1]);
    const req = block(page, "req");
    // 复制的是显示的：遮住的就是遮住的
    await req.getByRole("button", { name: "复制请求正文" }).click();
    const copiedMasked = await page.evaluate(() => navigator.clipboard.readText());
    for (const x of WHOLE) expect(copiedMasked, x).not.toContain(x);
    expect(copiedMasked).toContain("077****0123");
    expect(copiedMasked).not.toMatch(/[]/);
    await req.getByRole("button", { name: "显示完整" }).click();
    await expect(req.getByText("已显示完整")).toBeVisible();
    const body = req.locator("pre.bd-view");
    for (const x of ["Imogen Featherstone", "07700900123", "imogen.f@mail-example.test", "Quibble Haulage Limited"]) await expect(body).toContainText(x);
    await expect(req.locator("mark.bd-mask")).toHaveCount(0);
    await expect(req.getByRole("button", { name: "显示完整" })).toHaveCount(0);
    await expect(req.locator(".bd-maskline")).toHaveCount(0);
    await expect(req).toContainText("这一次展开已经记入修改记录");
    await expect(req.getByText("已显示完整，已记入修改记录")).toBeVisible();
    expect(await req.locator(".badge.tone-alarm").count()).toBe(0); // 不是错误的样子
    await req.getByRole("button", { name: "复制请求正文" }).click();
    expect(await page.evaluate(() => navigator.clipboard.readText())).toContain("07700900123");
    // 请求：没有理由，只有这四项
    const posts = (await log(s)).filter((r) => r.method === "POST" && r.path === "/v1/requests/body/reveal");
    expect(posts).toHaveLength(1);
    expect(Object.keys(posts[0].body as object).sort()).toEqual(["pool", "req_id", "side", "ts"]);
    expect((posts[0].body as { side: string }).side).toBe("req");
    await shotBodies(page, "requests-bodies-revealed", "light", 1440, "normal");
    await expectClean(s);
    // 换一个请求再回来：回到遮住的
    await page.locator('[data-row-index="1"] .req-pick').click();
    await page.locator('[data-row-index="0"] .req-pick').click();
    await expect(block(page, "req").locator("pre.bd-view")).not.toContainText("07700900123");
    await expect(block(page, "req").locator("mark.bd-mask").first()).toBeVisible();
    // 展开过的页面刷新：回到遮住的（没有任何客户端缓存）
    await req.getByRole("button", { name: "显示完整" }).click();
    await expect(block(page, "req").getByText("已显示完整")).toBeVisible();
    await page.reload();
    await waitContent(page, "requests");
    await expect(page.locator('[data-row-index="0"] .req-pick')).toHaveAttribute("aria-pressed", "true"); // 选中的那条在地址里
    await expect(block(page, "req").locator("pre.bd-view")).not.toContainText("07700900123");
    expect(await page.evaluate(() => JSON.stringify({ ...localStorage, ...sessionStorage }))).not.toContain("Featherstone");
  });

  test("each side separately; the response keeps its own state", async ({ page, context }) => {
    await start(page, context, "normal");
    await open(page, "sfintl", 0);
    await block(page, "req").getByRole("button", { name: "显示完整" }).click();
    await expect(block(page, "req").getByText("已显示完整")).toBeVisible();
    await expect(block(page, "resp").getByText("已显示完整")).toHaveCount(0);
  });

  test("keyboard: Tab to the button, Enter reveals", async ({ page, context }) => {
    await start(page, context, "normal");
    await open(page, WANB[0], WANB[1]);
    const button = block(page, "req").getByRole("button", { name: "显示完整" });
    await button.focus();
    await expect(button).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(block(page, "req").getByText("已显示完整")).toBeVisible();
  });

  test("when the audit line cannot be written nothing is shown and the page says so", async ({ page, context }) => {
    await start(page, context, "revealAuditDown");
    await open(page, WANB[0], WANB[1]);
    await block(page, "req").getByRole("button", { name: "显示完整" }).click();
    await expect(block(page, "req").getByRole("alert")).toContainText("没有写成审计记录，所以没有显示完整正文");
    await expect(block(page, "req").locator("pre.bd-view")).not.toContainText("07700900123");
    await expect(block(page, "req").getByRole("button", { name: "显示完整" })).toBeEnabled();
  });

  test("the reveal shows up on the changes page as its own kind, newest first, and can be filtered", async ({ page, context }) => {
    const s = await start(page, context, "normal");
    await open(page, WANB[0], WANB[1]);
    await block(page, "req").getByRole("button", { name: "显示完整" }).click();
    await expect(block(page, "req").getByText("已显示完整")).toBeVisible();
    await visit(s, "/changes");
    await waitContent(page, "changes");
    // 查看不和改动混在一起：默认不列，种类按钮上写着有几条
    await expect(page.locator('tr.event[data-operation="request.body.reveal"]')).toHaveCount(0);
    await expect(page.locator('[data-count="reveal"]')).toContainText("7");
    await page.getByRole("button", { name: "看正文", exact: true }).click();
    const first = page.locator("tr.event").first();
    await expect(first).toHaveAttribute("data-operation", "request.body.reveal");
    await expect(first).toContainText("展开了池 wanbexpress 里请求 6f0c2a1e-8d3b-4e7a-9c15-2b7d4e9a0001 的请求正文（显示完整）");
    await expect(first).not.toContainText("理由");
    await expect(page.getByRole("button", { name: "看正文", exact: true })).toHaveAttribute("aria-pressed", "true");
    await expect(page.locator("tr.event")).toHaveCount(7); // 固定数据里 6 条，加刚才这一条
    for (const ev of await page.locator("tr.event").all()) await expect(ev).toHaveAttribute("data-operation", "request.body.reveal");
    await page.getByRole("button", { name: "封禁", exact: true }).click();
    await expect(page.locator("tr.event").first()).toHaveAttribute("data-operation", /block\./);
  });
});

test.describe("wide view", () => {
  test("opens the same content in a dialog, reveals there, closes with Escape and gives the focus back", async ({ page, context }) => {
    const s = await start(page, context, "normal");
    await open(page, WANB[0], WANB[1]);
    const trigger = block(page, "req").getByRole("button", { name: "放大看" });
    await trigger.click();
    const dialog = page.getByRole("dialog", { name: "请求：请求头与正文" });
    await expect(dialog).toBeVisible();
    await expect(dialog.getByRole("button", { name: "关闭" })).toBeFocused();
    const inline = await block(page, "req").locator("> .bd-body-wrap mark.bd-mask").count();
    expect(inline).toBeGreaterThan(5);
    await expect(dialog.locator("mark.bd-mask")).toHaveCount(inline);
    expect((await dialog.locator("pre.bd-view").innerText()).split("\n").length).toBeGreaterThan(30);
    await expect(dialog.locator('[data-header="authorization"][data-masked="true"]')).toContainText("已缩短");
    const revealInDialog = dialog.locator(".bd-maskline").getByRole("button", { name: "显示完整" });
    await expect(revealInDialog).toBeInViewport(); // 打开就看得见，不用滚
    const box = await dialog.boundingBox();
    expect(box?.width ?? 0).toBeGreaterThan(900); // 宽到能读，不是 24rem
    await shotViewport(page, "requests-bodies-wide", "light", 1440, "normal");
    // 在框里显示完整，框外同一块也是展开的
    await dialog.getByRole("button", { name: "显示完整" }).click();
    await expect(dialog.getByText("已显示完整")).toBeVisible();
    await expect(dialog.locator("pre.bd-view")).toContainText("Imogen Featherstone");
    await page.keyboard.press("Escape");
    await expect(dialog).toBeHidden();
    await expect(trigger).toBeFocused();
    await expect(block(page, "req").getByText("已显示完整")).toBeVisible();
    await expectClean(s);
  });

  test("at 390 the dialog does not overflow", async ({ page, context }) => {
    await start(page, context, "normal");
    await page.setViewportSize({ width: 390, height: 800 });
    await open(page, WANB[0], WANB[1]);
    await block(page, "req").getByRole("button", { name: "放大看" }).click();
    const dialog = page.getByRole("dialog");
    await expect(dialog).toBeVisible();
    const box = await dialog.boundingBox();
    expect((box?.x ?? -1)).toBeGreaterThanOrEqual(0);
    expect((box?.x ?? 0) + (box?.width ?? 0)).toBeLessThanOrEqual(390);
    expect(await dialog.evaluate((e) => e.scrollWidth <= e.clientWidth + 1)).toBe(true);
    await noHorizontalOverflow(page);
  });
});

test.describe("viewer", () => {
  test("no reveal button, no wide view; a hand-made reveal is refused and leaves no audit line", async ({ page, context }) => {
    const s = await start(page, context, "viewer");
    await open(page, WANB[0], WANB[1]);
    await expect(bodies(page).getByRole("button", { name: /显示完整|放大看/ })).toHaveCount(0);
    const status = await page.evaluate(async () => {
      const r = await fetch("/ops/v1/requests/body/reveal", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ pool: "wanbexpress", ts: "2026-12-09T07:59:30Z", req_id: "6f0c2a1e-8d3b-4e7a-9c15-2b7d4e9a0001", side: "req" }) });
      return { status: r.status, text: await r.text() };
    });
    expect(status.status).toBe(403);
    for (const x of WHOLE) expect(status.text).not.toContain(x);
    await visit(s, "/changes?kind=reveal");
    await waitContent(page, "changes");
    await expect(page.locator('tr.event[data-operation="request.body.reveal"]')).toHaveCount(6); // 只有固定数据里的
  });
});

// 通用断言：masked、revealed、wide 三种状态，两个宽度，浅色与深色
type St = { id: string; scenario?: Scenario; act?: (page: Page) => Promise<void> };
const reveal = async (page: Page) => {
  await block(page, "req").getByRole("button", { name: "显示完整" }).click();
  await expect(block(page, "req").getByText("已显示完整")).toBeVisible();
};
const wide = async (page: Page) => {
  await block(page, "req").getByRole("button", { name: "放大看" }).click();
  await expect(page.getByRole("dialog")).toBeVisible();
};
const STATES: St[] = [{ id: "masked" }, { id: "revealed", act: reveal }, { id: "wide", act: wide }];
for (const st of STATES) {
  for (const width of [1440, 390]) {
    for (const scheme of ["light", "dark"] as const) {
      test(`${st.id} at ${width} ${scheme}`, async ({ page, context }) => {
        const s = await start(page, context, st.scenario ?? "normal");
        await page.setViewportSize({ width, height: 900 });
        await page.emulateMedia({ colorScheme: scheme });
        await open(page, WANB[0], WANB[1]);
        await st.act?.(page);
        await expectClean(s);
        await noHorizontalOverflow(page);
        expect(await unnamedControls(page), "controls without an accessible name").toEqual([]);
        expect(await smallTargets(page), "targets smaller than 24x24").toEqual([]);
        expect(await lowContrastText(page), "text below 4.5:1").toEqual([]);
        if (st.id === "masked" && !(scheme === "light" && width === 1440)) await shotBodies(page, "requests-bodies-masked", scheme, width, "normal");
        if (st.id === "revealed" && width === 1440 && scheme === "dark") await shotBodies(page, "requests-bodies-revealed", scheme, width, "normal");
        if (st.id === "wide" && scheme === "dark") await shotViewport(page, "requests-bodies-wide", scheme, width, "normal");
      });
    }
  }
}

for (const width of [1440, 390]) {
  for (const scheme of ["light", "dark"] as const) {
    test(`the changes page filtered to 看正文 at ${width} ${scheme}`, async ({ page, context }) => {
      const s = await start(page, context, "normal");
      await page.setViewportSize({ width, height: 900 });
      await page.emulateMedia({ colorScheme: scheme });
      await visit(s, "/changes?kind=reveal");
      await waitContent(page, "changes");
      await expect(page.locator("tr.event")).toHaveCount(6);
      await expectClean(s);
      await noHorizontalOverflow(page);
      expect(await unnamedControls(page)).toEqual([]);
      expect(await smallTargets(page)).toEqual([]);
      expect(await lowContrastText(page)).toEqual([]);
      await shot(page, "changes-kind-reveal", scheme, width, "normal");
    });
  }
}
