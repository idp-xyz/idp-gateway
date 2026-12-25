// 「接入客户」页（docs/adr/ADR-0041.md）：填四样，得到命令和说明；看它接上没有。写出来的文字本身在 onboardtext.spec.ts 里测。
import fs from "node:fs";
import { expect, test, type Page } from "@playwright/test";
import { log, settled, start, visit } from "./helpers";

const PAGE = "/callers/onboard?pool=ingress";
const command = (page: Page) => page.getByRole("region", { name: "建客户端的命令" });
const note = (page: Page) => page.getByRole("region", { name: "说明的全文" });

async function fill(page: Page) {
  await page.getByLabel("客户系统的名字").fill("Acme 订单同步");
  await page.getByLabel("租户编号").fill("myshop-0193");
  await page.getByRole("checkbox", { name: /^orders/ }).check();
  await page.getByLabel("对外的地址").fill("https://api.example.com/");
}

test("from the callers page and the palette, and back", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/callers?pool=ingress");
  await settled(page);
  await page.getByRole("link", { name: "接入客户…" }).click();
  await expect(page.getByRole("heading", { level: 1, name: "接入客户" })).toBeVisible();
  await page.getByRole("navigation", { name: "位置" }).getByRole("link", { name: "调用方" }).click();
  await expect(page.getByRole("heading", { level: 1, name: "调用方" })).toBeVisible();
  await page.keyboard.press("Control+k");
  await page.getByRole("combobox", { name: "搜索或执行操作" }).fill("接入");
  await page.keyboard.press("Enter");
  await expect(page.getByRole("heading", { level: 1, name: "接入客户" })).toBeVisible();
  // 出站池没有外部客户
  await visit(s, "/callers?pool=wanbexpress");
  await settled(page);
  await expect(page.getByRole("link", { name: "接入客户…" })).toHaveCount(0);
});

test("nothing can be copied until everything is there; then the command and the note follow the form", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await visit(s, PAGE);
  await settled(page);
  await expect(page.getByText("还差：客户系统的名字、租户编号、应用、对外的地址")).toHaveCount(2);
  await expect(page.getByRole("button", { name: /^(复制|下载)/ })).toHaveCount(0);
  await fill(page);
  await expect(page.getByText(/^还差/)).toHaveCount(0);

  await expect(command(page)).toContainText("--tenant-id myshop-0193");
  await expect(command(page)).toContainText("--name 'Acme 订单同步'");
  await expect(command(page)).toContainText("--audience orders-api");
  await expect(note(page)).toContainText("https://api.example.com/orders/v1/orders");
  // 只写选中的应用；限额是对这个租户起作用的那些（它有自己的一条，取代了共用的）
  await expect(note(page)).not.toContainText("shipment");
  await expect(note(page)).toContainText("每分钟 30 次");
  await expect(note(page)).not.toContainText("每分钟 600 次");

  await page.getByRole("button", { name: "复制命令" }).click();
  await expect(page.getByRole("button", { name: "已复制" })).toBeVisible();
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(await command(page).textContent());

  const [download] = await Promise.all([page.waitForEvent("download"), page.getByRole("button", { name: "下载说明" }).click()]);
  expect(download.suggestedFilename()).toBe("acme-接入说明.txt");
  expect(fs.readFileSync((await download.path())!, "utf8")).toBe(await note(page).textContent());

  // 这一页什么也不写
  expect((await log(s)).filter((r) => r.method !== "GET")).toEqual([]);
  expect(s.collected.csp.concat(s.collected.errors, s.collected.console)).toEqual([]);
});

test("a wrong address is said next to the field and stops the copy", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, PAGE);
  await settled(page);
  await fill(page);
  const field = page.getByLabel("对外的地址");
  await field.fill("http://api.example.com");
  await expect(field).toHaveAttribute("aria-invalid", "true");
  await expect(field).toHaveAccessibleDescription(/以 https:\/\/ 开头/);
  await expect(page.getByText("还差：对外的地址")).toHaveCount(2);
});

test("the addresses are remembered in this browser, the customer is not", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, PAGE);
  await settled(page);
  await fill(page);
  await page.reload();
  await settled(page);
  await expect(page.getByLabel("对外的地址")).toHaveValue("https://api.example.com/");
  await expect(page.getByLabel("客户系统的名字")).toHaveValue("");
  await expect(page.getByLabel("租户编号")).toHaveValue("");
  const stored = await page.evaluate(() => JSON.stringify(localStorage));
  expect(stored).not.toMatch(/Acme|myshop-0193/);
});

test("whether the customer has arrived: not yet, asked again, and then its requests", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await page.clock.install();
  await visit(s, PAGE);
  await settled(page);
  const asked = async () => (await log(s)).filter((r) => r.path.endsWith("/requests"));
  await page.getByLabel("客户端编号").fill("not-here-yet");
  await page.getByRole("button", { name: "查询", exact: true }).click();
  await expect(page.getByText("最近 24 小时没有它的请求")).toBeVisible();
  expect((await asked()).length).toBe(1);
  await page.clock.runFor(16_000);
  await expect.poll(async () => (await asked()).length).toBe(2);
  // 第二次只看刚过去的几分钟
  const span = (q: Record<string, string>) => Date.now() - Date.parse(q.since);
  const [first, second] = await asked();
  expect(span(first.query)).toBeGreaterThan(20 * 3600_000);
  expect(span(second.query)).toBeLessThan(3600_000);

  // 已经有请求的一个：从固定数据里取
  const rows = (await (await page.request.get("/ops/v1/requests?pool=ingress&page_size=50")).json()).requests as { gateway: { subject?: string } | null; decisions: { subject?: string }[] }[];
  const subject = rows.map((r) => r.gateway?.subject || r.decisions[0]?.subject).find(Boolean)!;
  await page.getByLabel("客户端编号").fill(subject);
  await page.keyboard.press("Enter");
  await expect(page.getByText("网关认得它的令牌")).toBeVisible();
  const before = (await asked()).length;
  await page.clock.runFor(60_000);
  expect((await asked()).length).toBe(before);
  await page.locator(".seen a").first().click();
  await expect(page.getByRole("complementary", { name: "请求详情" })).toBeVisible();
});

test("a keeper from before ADR-0041: says so, and offers no half-filled command", async ({ page, context }) => {
  const s = await start(page, context, "keeperOld");
  await visit(s, PAGE);
  await settled(page);
  await expect(page.getByText("读不到 ingress 有哪些应用和受众")).toBeVisible();
  await expect(page.getByRole("region")).toHaveCount(0);
});

test("the whole form works from the keyboard, and the long texts can be scrolled with it", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, PAGE);
  await settled(page);
  await page.getByLabel("客户系统的名字").focus();
  await page.keyboard.type("Acme");
  await page.keyboard.press("Tab");
  await page.keyboard.type("t1");
  await page.keyboard.press("Tab");
  await page.keyboard.press("Space");
  await expect(page.getByRole("checkbox").first()).toBeChecked();
  // 另外四个应用、「接口权限」的链接，再到地址
  for (let i = 0; i < 6; i++) await page.keyboard.press("Tab");
  await expect(page.getByLabel("对外的地址")).toBeFocused();
  await page.keyboard.type("https://api.example.com");
  await note(page).focus();
  await page.keyboard.press("End");
  await expect.poll(() => note(page).evaluate((e) => e.scrollTop)).toBeGreaterThan(0);
});

test("the request detail shows the number the customer was given", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/requests?pool=ingress");
  await settled(page);
  const rows = (await (await page.request.get("/ops/v1/requests?pool=ingress&page_size=50")).json()).requests as { gateway: { request_id?: string } | null }[];
  const id = rows.map((r) => r.gateway?.request_id).find(Boolean)!;
  await visit(s, `/requests?pool=ingress&q=${id}`);
  await settled(page);
  await page.locator("table tbody tr").first().click();
  await expect(page.getByRole("complementary", { name: "请求详情" }).getByText(id, { exact: true })).toBeVisible();
});
