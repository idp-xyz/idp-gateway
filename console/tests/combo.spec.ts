// 按名字选调用方、租户、后端（封禁表单、额度规则表单）：发出去的永远是编号；名单里没有的编号照样能填，但写明。
import { expect, test, type Page } from "@playwright/test";
import { expectClean, lowContrastText, posts, start, visit, waitContent, type Scenario } from "./helpers";

const ACME = "b41f0d2c-5e6a-4c11-8f93-0a7d6c2e9b15";
const REASON = "理由（必填，会记进修改记录）";
const who = (page: Page) => page.getByRole("combobox", { name: "哪个调用方" });
const options = (page: Page) => page.getByRole("listbox").getByRole("option");
const line = (page: Page) => page.locator(".combo-line").first();

async function blocks(page: Page, context: Parameters<typeof start>[1], scenario: Scenario = "normal") {
  const s = await start(page, context, scenario);
  await visit(s, "/limits?pool=ingress&tab=blocks");
  await waitContent(page, "limits-blocks");
  return s;
}

test("type part of a name, arrow, Enter: the name is in the box, the id under it, and the id is what is sent", async ({ page, context }) => {
  const s = await blocks(page, context);
  await who(page).click();
  // 点开就列着，来得多的在前；没有登记名字的也在
  await expect(options(page).first()).toBeVisible();
  expect(await options(page).count()).toBeGreaterThan(4);
  await expect(who(page)).toHaveAttribute("aria-expanded", "true");
  await who(page).pressSequentially("acme");
  await page.keyboard.press("ArrowDown");
  const active = await who(page).getAttribute("aria-activedescendant");
  await expect(page.locator(`[id="${active}"]`)).toContainText("Acme 物流对账");
  expect(await lowContrastText(page)).toEqual([]);
  await page.keyboard.press("Enter");
  await expect(who(page)).toHaveValue("Acme 物流对账");
  await expect(who(page)).toBeFocused();
  await expect(page.getByRole("listbox")).toHaveCount(0);
  await expect(line(page)).toHaveText(`编号 ${ACME}`);
  await expect(page.locator(".effects")).toContainText("调用方 Acme 物流对账");
  await page.getByLabel(REASON).fill("t");
  await page.getByRole("button", { name: "封禁…" }).click();
  await expect(page.getByRole("dialog")).toContainText(ACME);
  await expect(page.getByRole("dialog")).not.toContainText("请核对编号");
  await page.getByRole("button", { name: "确认封禁" }).click();
  await expect.poll(async () => (await posts(s)).length).toBe(1);
  expect((await posts(s))[0].body).toMatchObject({ kind: "subject", value: ACME });
  await expect(who(page)).toHaveValue(""); // 发完就清空
  await expectClean(s);
});

test("an id nobody knows can still be used, and the form and the confirmation both say so; a full name typed out counts as chosen", async ({ page, context }) => {
  const s = await blocks(page, context);
  await who(page).fill("b41f0d2c-typo");
  await expect(line(page)).toContainText("没有这个调用方，会原样当编号用");
  await page.getByLabel(REASON).fill("t");
  await page.getByRole("button", { name: "封禁…" }).click();
  await expect(page.getByRole("dialog")).toContainText("请核对编号");
  await page.getByRole("button", { name: "取消" }).click();
  await who(page).fill("acme 物流对账");
  await expect(line(page)).toHaveText(`编号 ${ACME}`);
  await page.keyboard.press("Escape"); // 收起列表，不清掉写的
  await expect(page.getByRole("listbox")).toHaveCount(0);
  await expect(who(page)).toHaveValue("acme 物流对账");
  expect(await posts(s)).toEqual([]);
});

test("two callers with one name: it does not guess, and does not send the name as an id", async ({ page, context }) => {
  await context.route("**/ops/v1/callers/names", async (route) => {
    const r = await route.fetch();
    const body = await r.json();
    body.callers.push({ ...body.callers.find((c: { subject: string }) => c.subject === ACME), subject: "another-acme" });
    await route.fulfill({ response: r, json: { ...body, count: body.callers.length } });
  });
  const s = await blocks(page, context);
  await who(page).fill("Acme 物流对账");
  await expect(line(page)).toContainText("有 2 个叫这个名字的");
  await page.getByLabel(REASON).fill("t");
  await page.getByRole("button", { name: "封禁…" }).click();
  await expect(page.getByRole("dialog")).toHaveCount(0);
  await who(page).click();
  await options(page).filter({ hasText: "another-acme" }).click();
  await expect(who(page)).toHaveValue("another-acme"); // 名字分不出是谁，框里就写编号
  await page.getByRole("button", { name: "封禁…" }).click();
  await expect(page.getByRole("dialog")).toBeVisible();
  expect(await posts(s)).toEqual([]);
});

test("tenants and backends are picked the same way; a backend without traffic is there too", async ({ page, context }) => {
  await blocks(page, context);
  await page.getByRole("radio", { name: "租户" }).check();
  await page.getByRole("combobox", { name: "哪个租户" }).click();
  await expect(options(page).first()).toContainText("24 小时内来过");
  await options(page).first().click();
  await page.getByLabel("范围").selectOption("one");
  await page.getByRole("combobox", { name: "哪个后端" }).click();
  await expect(options(page).filter({ hasText: "orders" })).toContainText("个请求");
  await expect(options(page).filter({ hasText: "returns" })).toContainText("24 小时没有请求");
});

test("the names cannot be read: the ids with traffic are still offered, and any id can be typed", async ({ page, context }) => {
  await blocks(page, context, "callersNone");
  await who(page).click();
  await expect(options(page).first()).toContainText("没有登记名字");
  await page.keyboard.type("whoever");
  await expect(who(page)).toHaveValue("whoever");
});

test("rule form: the time is in the words of the list, any other length in seconds; an old rule opens as it was", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/limits/rule?pool=ingress");
  await waitContent(page, "rule-new");
  const form = page.getByRole("form", { name: "添加规则" });
  await expect(form.getByRole("radio", { name: "每分钟" })).toBeChecked();
  await expect(form.getByLabel("每几秒")).toHaveCount(0);
  await form.getByLabel("最多几次").fill("60");
  await expect(form).toContainText("写成：每分钟 60 次");
  await form.getByRole("radio", { name: "每小时" }).check();
  await expect(form).toContainText("写成：每小时 60 次");
  await form.getByRole("radio", { name: "别的长度" }).check();
  await form.getByLabel("每几秒").fill("90");
  await expect(form).toContainText(/写成：.*90 秒.*60 次/);
  await visit(s, "/limits/rule?pool=ingress&id=default-per-subject");
  await expect(page.getByRole("form", { name: /修改规则/ }).getByRole("radio", { name: "每分钟" })).toBeChecked();
  await expectClean(s);
});
