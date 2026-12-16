// 请求详情里的请求头与正文（ADR-0033 工作包 1）：在替身上，每一种状态、两种角色、复制、键盘、两个宽度、深色。
// 数据在 tests/stub/fixtures.json 的 request_bodies：入口池的第 0 行是被截的应答，第 2 行是被拒绝的，等等（注释里有表）。
// 截图（test-results/screenshots/requests-bodies-…）：JSON 的正文（1440 浅色、1440 深色、390 浅色）、被截的、读正文之前被拒绝的、查看者。
import { expect, test, type Page } from "@playwright/test";
import { expectClean, log, lowContrastText, noHorizontalOverflow, shot, smallTargets, start, unnamedControls, visit, waitContent, type Scenario } from "./helpers";

const detail = (page: Page) => page.getByRole("complementary", { name: "请求详情" });
const bodies = (page: Page) => detail(page).locator("section.bodies");
async function open(page: Page, pool: string, index: number) {
  // 没指定宽度的测试按 1440 走（Playwright 默认 1280，详情在 90rem 以上才在列表右边）
  if (page.viewportSize()?.width === 1280) await page.setViewportSize({ width: 1440, height: 900 });
  await visit({ page } as never, `/requests?pool=${pool}`);
  await waitContent(page, "requests");
  await page.locator(`[data-row-index="${index}"] .req-pick`).click();
  await expect(detail(page).locator(".verdict")).toBeVisible();
}
// 详情在宽屏时是一块自己滚动的面板：截图前把「请求头与正文」滚到面板的顶上，截到的才是它
const shotBodies = async (page: Page, name: string, scheme: string, width: number, scenario: string) => {
  await bodies(page).evaluate((e) => e.scrollIntoView({ block: "start" }));
  await shot(page, name, scheme, width, scenario);
};
const settledBodies = async (page: Page) => {
  await expect(bodies(page)).toBeVisible();
  await expect(bodies(page)).not.toHaveAttribute("data-state", "loading");
};

// 内容里的东西：这些字符串只在操作员的应答里，查看者的整个页面和应答里一处也不许有
const SECRETS = ["Example Trading Ltd", "Test Recipient", "ShippingAddress", "authorization", "eyJhbGci", "Hc-OweDeveloper", "x-forwarded-for", "content-type", "WH-3", "SHP-00001", "rate limit exceeded", "authorization failed"];

test.describe("operator", () => {
  test("the list does not fetch bodies; opening the detail does, once", async ({ page, context }) => {
    const s = await start(page, context, "normal");
    await visit(s, "/requests?pool=wanbexpress");
    await waitContent(page, "requests");
    expect((await log(s)).filter((r) => r.path === "/v1/requests/detail")).toHaveLength(0);
    await page.locator('[data-row-index="0"] .req-pick').click();
    await settledBodies(page);
    const calls = (await log(s)).filter((r) => r.path === "/v1/requests/detail");
    expect(calls).toHaveLength(1);
    expect(calls[0].query.pool).toBe("wanbexpress");
    expect(calls[0].query.req_id).toBe("6f0c2a1e-8d3b-4e7a-9c15-2b7d4e9a0001");
    expect(calls[0].query.ts).toMatch(/^2\d{3}-/);
    // 换到没有 req_id 的行：也问一次（后端答 no_req_id，不去找文件）
    await page.locator('[data-row-index="3"] .req-pick').click();
    await expect(bodies(page)).toContainText("没有请求头和正文的记录");
    const second = (await log(s)).filter((r) => r.path === "/v1/requests/detail");
    expect(second).toHaveLength(2);
    expect(second[1].query.req_id).toBeUndefined();
  });

  test("JSON in, JSON out: headers, the shortened header, pretty bodies with numbers as written, sizes", async ({ page, context }) => {
    const s = await start(page, context, "normal");
    await open(page, "wanbexpress", 0);
    await settledBodies(page);
    const req = bodies(page).locator('[data-block="req"]');
    const resp = bodies(page).locator('[data-block="resp"]');
    await expect(req).toHaveJSProperty("open", true);
    await expect(req.locator('[data-header="content-type"]')).toContainText("application/json");
    const cut = req.locator('[data-header="authorization"][data-masked="true"]');
    await expect(cut).toContainText("Bearer eyJ");
    await expect(cut).toContainText(".****"); // 签名换成了 ****，照存下来的样子
    await expect(cut.getByText("已缩短")).toBeVisible();
    await expect(req).toContainText("网关在记下之前就把这个值缩短了，完整的值哪里也没有存");
    const body = req.locator("pre.bd-view");
    await expect(body).toHaveAttribute("data-kind", "json");
    const text = await body.innerText();
    expect(text).toContain('"ShippingAddress": {');
    expect(text).toContain('"Value": 5.0'); // 5.0 不变成 5
    expect(text.split("\n").length).toBeGreaterThan(30);
    await expect(req.locator(".bd-meta")).toContainText("JSON");
    await expect(req.locator(".bd-meta")).toContainText(/\d+ 字节/);
    await expect(resp.locator("pre.bd-view")).toContainText('"Succeeded": true');
    await expect(req.getByText("已截断")).toHaveCount(0);
    await shotBodies(page, "requests-bodies-json", "light", 1440, "normal");
    await expectClean(s);
  });

  test("a cut response says so, with the original size, and is still indented", async ({ page, context }) => {
    await start(page, context, "normal");
    await open(page, "ingress", 0);
    await settledBodies(page);
    const resp = bodies(page).locator('[data-block="resp"]');
    await expect(resp.getByText("已截断，原始 8225 字节")).toBeVisible();
    // 被截的 JSON 照样缩进（缩进器不要求完整），并说明断在哪里
    await expect(resp.locator("pre.bd-view")).toHaveAttribute("data-kind", "json");
    await expect(resp).toContainText("JSON 在这里断了");
    expect((await resp.locator("pre.bd-view").innerText()).split("\n").length).toBeGreaterThan(20);
    // 请求是一个 GET：没有正文；重复的头列出每一个值
    const req = bodies(page).locator('[data-block="req"]');
    await expect(req).toContainText("没有正文");
    // 重复的头网关拼成一个值（用 ", "）；真有数组的话（格式允许）列出每个值，见 ingress 第 7 行
    await expect(req.locator('[data-header="x-forwarded-for"]')).toContainText("203.0.113.7, 10.0.4.2");
    await shotBodies(page, "requests-bodies-truncated", "light", 1440, "normal");
  });

  test("rejected before the body was read: no request body, the response body is there", async ({ page, context }) => {
    await start(page, context, "normal");
    await open(page, "ingress", 2);
    await settledBodies(page);
    const req = bodies(page).locator('[data-block="req"]');
    await expect(req).toContainText("网关在读请求正文之前就拒绝或答复了这个请求，所以请求正文没有保留");
    await expect(req).toContainText("调用方发来 312 字节");
    await expect(bodies(page).locator('[data-block="resp"]')).toContainText("rate limit exceeded");
    await shotBodies(page, "requests-bodies-rejected", "light", 1440, "normal");
  });

  test("a form-encoded body is key and value rows; a non-JSON text body is text", async ({ page, context }) => {
    await start(page, context, "normal");
    await open(page, "ingress", 4);
    await settledBodies(page);
    const req = bodies(page).locator('[data-block="req"]');
    const rows = req.locator(".bd-form .bd-h");
    await expect(rows).toHaveCount(5);
    await expect(rows.nth(0)).toContainText("warehouse");
    await expect(rows.nth(0)).toContainText("WH-3");
    await expect(rows.nth(3)).toContainText("cycle count 二期"); // + 与百分号转义都还原了
    await expect(rows.nth(4)).toContainText("fragile: handle with care");
    const resp = bodies(page).locator('[data-block="resp"]');
    await expect(resp.locator("pre.bd-view")).toHaveAttribute("data-kind", "text");
    await expect(resp.locator("pre.bd-view")).toContainText("upstream connect error");
  });

  const WHY: [string, number, string][] = [
    ["too large", 5, "正文太大，超过了网关的缓冲上限"],
    ["compressed", 7, "正文是压缩的"],
    ["a header the gateway left out", 1, "头的两部分（普通的头、缩短过的凭证头）没有都在"],
  ];
  for (const [name, index, words] of WHY) {
    test(`not recorded (${name}): the plain reason`, async ({ page, context }) => {
      await start(page, context, "normal");
      await open(page, "ingress", index);
      await settledBodies(page);
      await expect(bodies(page)).toContainText(words);
      await expect(bodies(page)).not.toContainText("too_large");
      await expect(bodies(page)).not.toContainText("field_missing");
      await expect(bodies(page).getByText("原因码")).toHaveCount(0);
    });
  }
  test("compressed says the original size when the gateway gave it", async ({ page, context }) => {
    await start(page, context, "normal");
    await open(page, "ingress", 7);
    await settledBodies(page);
    await expect(bodies(page).locator('[data-block="resp"]')).toContainText("原始 1380 字节");
    // 数组形式的头（格式允许，实际不出现）：每个值一行，写明出现几次
    const xff = bodies(page).locator('[data-block="req"] [data-header="x-forwarded-for"]');
    await expect(xff).toContainText("203.0.113.7");
    await expect(xff).toContainText("10.0.4.2");
    await expect(xff).toContainText("出现 2 次");
  });

  const STATES: [string, string, number, string][] = [
    ["no req_id (before the feature, or a pool that does not record)", "ingress", 8, "没有请求头和正文的记录：它是这项记录上线之前记的"],
    ["no req_id on an egress row", "wanbexpress", 3, "没有请求头和正文的记录"],
    ["the day's file is gone (expired or never written)", "ingress", 11, "已过期：这个请求有请求头和正文的记录编号，但那一天的正文文件不在了"],
    ["the line is not in the file (lost)", "ingress", 9, "记录它的服务当时没在跑，或者这一条在路上丢了"],
    ["the file cannot be read", "ingress", 6, "文件读不了"],
  ];
  for (const [name, pool, index, words] of STATES) {
    test(`state: ${name}`, async ({ page, context }) => {
      const s = await start(page, context, "normal");
      await open(page, pool, index);
      await settledBodies(page);
      await expect(bodies(page).getByRole("status").filter({ hasText: words.slice(0, 8) })).toBeVisible();
      await expect(bodies(page)).toContainText(words);
      await expect(bodies(page).locator("details")).toHaveCount(0);
      await expect(bodies(page)).not.toContainText(/no_req_id|file_missing|not_in_file|unreadable/);
      await expectClean(s);
    });
  }

  test("a pool that does not record says so for a request without a req_id, and the file is not looked for", async ({ page, context }) => {
    const s = await start(page, context, "poolBodiesOff");
    await open(page, "ingress", 8);
    await expect(bodies(page)).toContainText("这个池没有开请求头和正文的记录");
    await expect(bodies(page)).not.toContainText("上线之前");
    await expect(bodies(page).locator("details")).toHaveCount(0);
    await expectClean(s);
    // 关掉之前记下的（有 req_id）照常取
    await open(page, "ingress", 4);
    await expect(bodies(page).locator('[data-block="req"] .bd-form')).toBeVisible();
  });

  test("expired: the day file is there, the bodies file is not; the words say both ways it can happen", async ({ page, context }) => {
    await start(page, context, "normal");
    await open(page, "ingress", 11);
    await expect(bodies(page)).toContainText("已过期");
    await expect(bodies(page)).toContainText("过了保留期");
    await expect(bodies(page)).toContainText("大小上限");
    await expect(bodies(page)).toContainText("请求的元数据还在");
  });

  test("the copy buttons copy what is shown: the pretty JSON, the headers, the form rows", async ({ page, context }) => {
    await context.grantPermissions(["clipboard-read", "clipboard-write"]);
    await start(page, context, "normal");
    await open(page, "wanbexpress", 0);
    await settledBodies(page);
    const req = bodies(page).locator('[data-block="req"]');
    const shown = await req.locator("pre.bd-view").innerText();
    await req.getByRole("button", { name: "复制请求正文" }).click();
    await expect(req.getByRole("button", { name: "已复制" })).toBeVisible();
    expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(shown);
    await req.getByRole("button", { name: "复制请求头" }).click();
    const headers = await page.evaluate(() => navigator.clipboard.readText());
    expect(headers).toContain("content-type: application/json");
    expect(headers).toMatch(/authorization: Bearer eyJ\S+\.\*\*\*\*/);
    // 表单：复制的是「键: 值」的行
    await open(page, "ingress", 4);
    await settledBodies(page);
    const form = bodies(page).locator('[data-block="req"]');
    await form.getByRole("button", { name: "复制请求正文" }).click();
    expect(await page.evaluate(() => navigator.clipboard.readText())).toBe("warehouse: WH-3\nsku: SKU-8841\nqty: 12\nreason: cycle count 二期\nnote: fragile: handle with care");
  });

  test("keyboard: a block folds with Enter, a long body is a focusable region that scrolls", async ({ page, context }) => {
    await start(page, context, "normal");
    await open(page, "ingress", 0);
    await settledBodies(page);
    const resp = bodies(page).locator('[data-block="resp"]');
    const region = resp.getByRole("region", { name: "应答正文" });
    expect(await region.evaluate((e) => e.scrollHeight > e.clientHeight)).toBe(true); // 长正文在有限的高度里滚
    expect(await region.evaluate((e) => e.clientHeight)).toBeLessThanOrEqual(18 * 16 + 2);
    await region.focus();
    await expect(region).toBeFocused();
    await page.keyboard.press("PageDown");
    await expect.poll(() => region.evaluate((e) => e.scrollTop)).toBeGreaterThan(0);
    // Tab 走过去：摘要、复制按钮、区域，都能到
    const summary = resp.locator("summary");
    await summary.focus();
    await page.keyboard.press("Enter");
    await expect(resp).toHaveJSProperty("open", false);
    await expect(region).toBeHidden();
    await page.keyboard.press("Space");
    await expect(resp).toHaveJSProperty("open", true);
    await page.keyboard.press("Tab");
    await expect(resp.getByRole("button", { name: "放大看" })).toBeFocused();
  });
});

test.describe("viewer", () => {
  test("only the facts: sizes and states, no header, no name, no body text, in the block or in the answer", async ({ page, context }) => {
    const s = await start(page, context, "viewer");
    await open(page, "wanbexpress", 0);
    await settledBodies(page);
    await expect(bodies(page)).toContainText("请求头和正文的内容只给操作员看");
    await expect(bodies(page).locator('[data-block="req"]')).toContainText("有正文");
    await expect(bodies(page).locator('[data-block="req"]')).toContainText(/有，\d+ 字节/);
    await expect(bodies(page).locator('[data-block="req"]')).toContainText("请求头：有记录");
    await expect(bodies(page).getByRole("button", { name: /复制/ })).toHaveCount(0);
    await expect(bodies(page).locator("pre, .bd-headers, .bd-form")).toHaveCount(0);
    const html = await bodies(page).innerHTML();
    for (const x of SECRETS) expect(html, `the page has "${x}"`).not.toContain(x);
    // 应答本身（不只是页面）：没有头、没有字段、没有文字（SECRETS 里的每个字符串都不在）
    const raw = await page.evaluate(async () => {
      const r = await fetch("/ops/v1/requests/detail?pool=wanbexpress&ts=2026-12-09T07:59:30Z&req_id=6f0c2a1e-8d3b-4e7a-9c15-2b7d4e9a0001");
      return r.text();
    });
    for (const x of SECRETS) expect(raw, `the viewer's answer has "${x}"`).not.toContain(x);
    expect(Object.keys(JSON.parse(raw).req).sort()).toEqual(["body_size", "body_state", "body_truncated", "headers_state", "why"]);
    await shotBodies(page, "requests-bodies-viewer", "light", 1440, "viewer");
    await expectClean(s);
  });

  test("a truncated response, a response not recorded: facts in words", async ({ page, context }) => {
    await start(page, context, "viewer");
    await open(page, "ingress", 0);
    await settledBodies(page);
    await expect(bodies(page).locator('[data-block="resp"]')).toContainText("有，8225 字节");
    await expect(bodies(page).locator('[data-block="resp"]')).toContainText("只记了前一部分，原始 8225 字节");
    await open(page, "ingress", 5);
    await settledBodies(page);
    await expect(bodies(page).locator('[data-block="resp"]')).toContainText("正文太大，超过了网关的缓冲上限");
    await open(page, "ingress", 3);
    await settledBodies(page);
    await expect(bodies(page).locator('[data-block="req"]')).toContainText("正文：没有");
  });
});

// 每一种状态过一遍通用断言：CSP、没有 style 属性、两个宽度不横向溢出、控件有名字、目标尺寸、对比度；浅色与深色。
type Case = { id: string; scenario: Scenario; pool: string; index: number };
const CASES: Case[] = [
  { id: "bodies-json", scenario: "normal", pool: "wanbexpress", index: 0 },
  { id: "bodies-sfintl", scenario: "normal", pool: "sfintl", index: 0 },
  { id: "bodies-truncated", scenario: "normal", pool: "ingress", index: 0 },
  { id: "bodies-rejected", scenario: "normal", pool: "ingress", index: 2 },
  { id: "bodies-form", scenario: "normal", pool: "ingress", index: 4 },
  { id: "bodies-toolarge", scenario: "normal", pool: "ingress", index: 5 },
  { id: "bodies-compressed", scenario: "normal", pool: "ingress", index: 7 },
  { id: "bodies-headers-left-out", scenario: "normal", pool: "ingress", index: 1 },
  { id: "bodies-lost", scenario: "normal", pool: "ingress", index: 9 },
  { id: "bodies-expired", scenario: "normal", pool: "ingress", index: 11 },
  { id: "bodies-unreadable", scenario: "normal", pool: "ingress", index: 6 },
  { id: "bodies-none", scenario: "normal", pool: "ingress", index: 8 },
  { id: "bodies-pool-off", scenario: "poolBodiesOff", pool: "ingress", index: 8 },
  { id: "bodies-viewer", scenario: "viewer", pool: "ingress", index: 0 },
];
for (const c of CASES) {
  for (const width of [1440, 390]) {
    for (const scheme of ["light", "dark"] as const) {
      test(`${c.id} at ${width} ${scheme}`, async ({ page, context }) => {
        const s = await start(page, context, c.scenario);
        await page.setViewportSize({ width, height: 900 });
        await page.emulateMedia({ colorScheme: scheme });
        await open(page, c.pool, c.index);
        await settledBodies(page);
        await expectClean(s);
        await noHorizontalOverflow(page);
        expect(await unnamedControls(page), "controls without an accessible name").toEqual([]);
        expect(await smallTargets(page), "targets smaller than 24x24").toEqual([]);
        expect(await lowContrastText(page), "text below 4.5:1").toEqual([]);
        if (["bodies-json", "bodies-truncated", "bodies-rejected", "bodies-viewer"].includes(c.id)) await shotBodies(page, `requests-${c.id}`, scheme, width, c.scenario);
      });
    }
  }
}

test("prefers-reduced-motion: the blocks have no animation or transition of their own", async ({ page, context }) => {
  await start(page, context, "normal");
  await page.emulateMedia({ reducedMotion: "reduce" });
  await open(page, "wanbexpress", 0);
  await settledBodies(page);
  const t = await bodies(page).locator("*").evaluateAll((els) => els.map((e) => getComputedStyle(e)).filter((c) => (c.animationName !== "none" && c.animationDuration !== "0s") || (c.transitionDuration !== "0s" && c.transitionProperty !== "none")).length);
  expect(t).toBe(0);
});
