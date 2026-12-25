// 接口权限页（docs/adr/ADR-0045.md）：看谁能调什么、勾、确认、去掉，和从别的页过来的入口。
import { expect, test, type Page } from "@playwright/test";
import { noHorizontalOverflow, posts, settled, start, tabTo, visit } from "./helpers";

const SHOP = "b0b4c5d2-6f1e-4c0a-9d3b-0123456789ab"; // MyShop 订单系统：自己单独设过 orders（查列表、查一个）
const BETA = "e07b5d93-8a21-4f4c-b6d0-2c8f1a9e4d73"; // Beta 仓储：没有单独设；shipment 按「没有单独设的客户」
const ORDERS = "/callers/access?pool=ingress&app=orders";
const list = (page: Page) => page.getByRole("region", { name: "谁", exact: true });
const box = (page: Page, name: string) => page.getByRole("checkbox", { name, exact: true });
const bar = (page: Page) => page.locator(".access-save");
const idOf = async (page: Page, method: string, path: string) =>
  page.evaluate(async ([m, p]) => {
    const r = await (await fetch("v1/pools/release-routes?pool=ingress&release=21")).json();
    return (r.routes as { method: string; path: string; route_id: string }[]).find((x) => x.method === m && x.path === p)!.route_id;
  }, [method, path]);

test("the page shows who may call what, and nothing is written by looking or ticking", async ({ page, context }) => {
  const s = await start(page, context, "access");
  await visit(s, ORDERS);
  await settled(page);
  await expect(list(page).getByRole("button")).toHaveText([/没有单独设的客户\s*全部\s*没有限制/, /MyShop 订单系统\s*2 \/ 4\s*客户/, /MyShop 商城\s*4 \/ 4\s*公司/]);
  await expect(bar(page)).toContainText("开 4 / 4 个，没有限制");
  await expect(page.getByRole("button", { name: "保存…" })).toBeDisabled();

  await list(page).getByRole("button", { name: /MyShop 订单系统/ }).click();
  await expect(page).toHaveURL(new RegExp(`kind=subject&who=${SHOP}`));
  await expect(page.getByRole("heading", { level: 2, name: "MyShop 订单系统" })).toBeVisible();
  await expect(page.getByText("只对账，不下单")).toBeVisible();
  await expect(box(page, "GET /v1/orders")).toBeChecked();
  await expect(box(page, "POST /v1/orders")).not.toBeChecked();
  // 被拒过的看得见：它想要这一个
  await expect(page.getByRole("listitem").filter({ hasText: "POST" })).toContainText("被拒 2 次");

  await box(page, "POST /v1/orders").check();
  await expect(bar(page)).toContainText("开 3 / 4 个，和现在比多 1 个，还没保存");
  // 去看别人再回来，勾的还在
  await list(page).getByRole("button", { name: /没有单独设的客户/ }).click();
  await expect(list(page).getByRole("button", { name: /MyShop 订单系统/ })).toContainText("没保存");
  await list(page).getByRole("button", { name: /MyShop 订单系统/ }).click();
  await expect(box(page, "POST /v1/orders")).toBeChecked();
  await page.getByRole("button", { name: "还原" }).click();
  await expect(box(page, "POST /v1/orders")).not.toBeChecked();
  expect(await posts(s)).toEqual([]);
});

test("saving says what opens and what closes, warns about what is in use, and sends the whole set with the version it saw", async ({ page, context }) => {
  const s = await start(page, context, "access");
  await visit(s, `${ORDERS}&kind=subject&who=${SHOP}`);
  await settled(page);
  await expect(page.getByRole("listitem").filter({ hasText: "POST" })).toContainText("被拒 2 次");
  await box(page, "GET /v1/orders/{…}").uncheck();
  await box(page, "POST /v1/orders").check();
  await page.getByRole("button", { name: "保存…" }).click();
  const d = page.getByRole("dialog");
  await expect(d.getByRole("heading", { name: "关掉 1 个" })).toBeVisible();
  await expect(d.getByRole("heading", { name: "新开 1 个" })).toBeVisible();
  await expect(d).toContainText("关掉的里面有 1 个它最近还在调");
  await expect(d.getByLabel(/^理由/)).toBeFocused();
  await d.getByLabel(/^理由/).fill("要下单了");
  await d.getByRole("button", { name: "确认保存" }).click();
  await expect(page.getByRole("status").filter({ hasText: "已保存" })).toContainText("MyShop 订单系统在 orders 能调 2 个接口，从下一个请求起生效");
  const orders = await idOf(page, "GET", "/v1/orders");
  expect((await posts(s)).map((r) => [r.path.replace(/^.*\/v1/, "/v1"), r.body])).toEqual([
    ["/v1/grants/set", { pool: "ingress", kind: "subject", value: SHOP, backend: "orders", routes: { [orders]: ["GET", "POST"] }, expected_version: "4", reason: "要下单了" }],
  ]);
});

test("a whole group is opened or closed with one tick, and the box says when only some are", async ({ page, context }) => {
  const s = await start(page, context, "access");
  await visit(s, `${ORDERS}&kind=subject&who=${SHOP}`);
  await settled(page);
  const reads = page.getByRole("checkbox", { name: /^orders 的读接口/ });
  await expect(reads).toHaveAccessibleName("orders 的读接口，开了 2 个，一共 3 个");
  expect(await reads.evaluate((el: HTMLInputElement) => el.indeterminate)).toBe(true);
  await reads.click();
  await expect(bar(page)).toContainText("开 3 / 4 个");
  await reads.click();
  await expect(bar(page)).toContainText("开 0 / 4 个");
  await page.getByRole("button", { name: "保存…" }).click();
  await expect(page.getByRole("dialog")).toContainText("一个也没有勾：MyShop 订单系统调 orders 的任何接口都会得到 403");
  await page.getByRole("button", { name: "取消" }).click();
  await page.getByRole("button", { name: "只选最近调过的" }).click();
  await expect(bar(page)).toContainText("开 2 / 4 个");
  await page.getByLabel("勾得和谁一样").selectOption({ label: "MyShop 商城（4 个）" });
  await expect(bar(page)).toContainText("开 4 / 4 个");
  await page.getByRole("button", { name: "只选读的" }).click();
  await expect(bar(page)).toContainText("开 3 / 4 个");
});

test("a customer that has no entry yet starts from what it can call now", async ({ page, context }) => {
  const s = await start(page, context, "access");
  await visit(s, "/callers/access?pool=ingress&app=shipment");
  await settled(page);
  await page.getByRole("button", { name: "给客户单独设…" }).click();
  const d = page.getByRole("dialog");
  await d.getByRole("combobox").fill("Beta");
  await d.getByRole("option", { name: /Beta 仓储/ }).click();
  await d.getByRole("button", { name: "看它能调哪些" }).click();
  await expect(page.getByRole("heading", { level: 2, name: "Beta 仓储" })).toBeVisible();
  await expect(page.getByText("现在按「没有单独设的客户」那一项")).toBeVisible();
  await expect(bar(page)).toContainText("开 1 / 3 个，还没有单独设");
  // 一样的也能存：从此只按它自己的
  await page.getByRole("button", { name: "保存…" }).click();
  await expect(d).toContainText("能调的和现在一样，只是从此按它自己的这一项");
  await d.getByLabel(/^理由/).fill("合同");
  await d.getByRole("button", { name: "确认保存" }).click();
  await expect(page.getByRole("status").filter({ hasText: "已保存" })).toBeVisible();
  expect((await posts(s))[0].body).toMatchObject({ kind: "subject", value: BETA, backend: "shipment", expected_version: "4" });
});

test("closing the door for everybody else says so, and removing an entry says what applies afterwards", async ({ page, context }) => {
  const s = await start(page, context, "access");
  await visit(s, ORDERS);
  await settled(page);
  await page.getByRole("checkbox", { name: /^orders 的写接口/ }).uncheck();
  await page.getByRole("button", { name: "保存…" }).click();
  const d = page.getByRole("dialog");
  await expect(d).toContainText("管所有没有单独设过的客户，包括以后新接的");
  await expect(d).toContainText("以后新发布的接口不会自动开给他们");
  await expect(d).toContainText("最近 7 天有人在调");
  await d.getByLabel(/^理由/).fill("先收紧");
  await d.getByRole("button", { name: "确认保存" }).click();
  await expect(page.getByRole("status").filter({ hasText: "已保存" })).toBeVisible();
  const sent = (await posts(s))[0].body as Record<string, unknown>;
  expect(sent).toMatchObject({ kind: "default", backend: "orders" });
  expect(sent).not.toHaveProperty("value");

  await list(page).getByRole("button", { name: /MyShop 订单系统/ }).click();
  await expect(page.getByRole("listitem").filter({ hasText: "POST" })).toContainText("被拒 2 次");
  await page.getByRole("button", { name: "不再单独设…" }).click();
  await expect(d).toContainText("之后按它公司（MyShop 商城）的那一项：能调 4 / 4 个");
  await expect(d.getByRole("heading", { name: "多能调 2 个" })).toBeVisible();
  await d.getByLabel(/^理由/).fill("和公司一样");
  await d.getByRole("button", { name: "确认去掉" }).click();
  await expect(page.getByRole("status").filter({ hasText: "已去掉" })).toContainText("以后按它公司（MyShop 商城）的那一项");
  expect((await posts(s))[1].body).toEqual({ pool: "ingress", kind: "subject", value: SHOP, backend: "orders", expected_version: "4", reason: "和公司一样" });
});

test("somebody else changed the table meanwhile: nothing is lost, the ticks stay", async ({ page, context }) => {
  const s = await start(page, context, "access");
  await visit(s, `${ORDERS}&kind=subject&who=${SHOP}`);
  await settled(page);
  await box(page, "POST /v1/orders").check();
  await page.getByRole("button", { name: "保存…" }).click();
  await page.getByRole("dialog").getByLabel(/^理由/).fill("stale-test");
  await page.getByRole("dialog").getByRole("button", { name: "确认保存" }).click();
  await expect(page.getByText("别人刚改过这份表")).toBeVisible();
  await expect(box(page, "POST /v1/orders")).toBeChecked();
  await expect(bar(page)).toContainText("还没保存");
});

test("search narrows the list, and what the release no longer has is shown apart", async ({ page, context }) => {
  const s = await start(page, context, "access");
  await visit(s, "/callers/access?pool=ingress&app=tracking&kind=subject&who=9c0e8a47-13d5-4b6f-a2e8-71f4d0c35e69");
  await settled(page);
  await expect(page.getByText("还有 1 个开着的，现在的发布里已经没有了")).toBeVisible();
  await expect(bar(page)).toContainText("开 1 / 2 个");
  await page.getByRole("combobox", { name: "应用" }).selectOption("orders");
  await page.getByRole("searchbox", { name: "搜索" }).fill("get items");
  await expect(page.getByRole("table").getByRole("row")).toHaveCount(2);
  await expect(page.getByRole("table")).toContainText("GET /v1/orders/{…}/items");
  await page.getByRole("searchbox", { name: "搜索" }).fill("没有这个");
  await expect(page.getByText("没有找到，换个词试试。")).toBeVisible();
});

test("the whole job with the keyboard", async ({ page, context }) => {
  const s = await start(page, context, "access");
  await visit(s, `${ORDERS}&kind=subject&who=${SHOP}`);
  await settled(page);
  const group = page.getByRole("button", { name: "orders", exact: true });
  await tabTo(page, group);
  await expect(group).toHaveAttribute("aria-expanded", "true");
  await page.keyboard.press("Enter");
  await expect(box(page, "POST /v1/orders")).toHaveCount(0);
  await page.keyboard.press("Enter");
  await tabTo(page, box(page, "POST /v1/orders"));
  await page.keyboard.press("Space");
  await tabTo(page, page.getByRole("button", { name: "保存…" }));
  await page.keyboard.press("Enter");
  await page.keyboard.type("开下单");
  await page.keyboard.press("Enter");
  await expect(page.getByRole("status").filter({ hasText: "已保存" })).toBeVisible();
  expect(await posts(s)).toHaveLength(1);
});

test("a viewer sees the ticks and cannot change them", async ({ page, context }) => {
  const s = await start(page, context, "viewer");
  await visit(s, `${ORDERS}&kind=subject&who=${SHOP}&add=x`);
  await settled(page);
  await expect(box(page, "GET /v1/orders")).toBeDisabled();
  for (const name of ["给客户单独设…", "保存…", "全选", "不再单独设…"]) await expect(page.getByRole("button", { name })).toHaveCount(0);
});

for (const [scenario, says] of [["grantsOff", "ingress 还不能按接口设权限。"], ["keeperOld", "ingress 的守护程序还是旧版本，不给接口编号。"], ["limiterDown", "读不到接口权限"], ["historyDown", "读不到这个池开放了哪些接口"]] as const)
  test(`${scenario}: the page says what is missing and shows no ticks`, async ({ page, context }) => {
    const s = await start(page, context, scenario);
    await visit(s, ORDERS);
    await settled(page);
    await expect(page.getByText(says)).toBeVisible();
    await expect(page.getByRole("checkbox")).toHaveCount(0);
  });

test("a customer who was refused leads straight to the tick that is missing", async ({ page, context }) => {
  const s = await start(page, context, "access");
  await visit(s, `/trouble?pool=ingress&who=${BETA}`);
  await settled(page);
  const cause = page.getByRole("region", { name: "没有对它开通这个接口" });
  await expect(cause).toContainText("按「没有单独设的客户」那一项，里面没有这一个");
  await expect(cause.getByRole("link", { name: "给没有单独设的客户都开通…" })).toBeVisible();
  await expect(page.getByText("你们调的 GET /v1/shipments/991/detail 没有对你们开通")).toBeVisible();
  await cause.getByRole("link", { name: "只给它开通…" }).click();
  await expect(page.getByRole("heading", { level: 2, name: "Beta 仓储" })).toBeVisible();
  await expect(box(page, "GET /v1/shipments/{…}/detail")).toBeChecked();
  await expect(bar(page)).toContainText("开 2 / 3 个，和现在比多 1 个，还没保存");
  // 刷新不会再勾一次
  await expect(page).not.toHaveURL(/add=/);
  expect(await posts(s)).toEqual([]);
});

test("the caller, the interface and the hand-out say what a customer may call", async ({ page, context }) => {
  const s = await start(page, context, "access");
  await visit(s, `/callers?pool=ingress&who=${SHOP}`);
  await settled(page);
  await page.getByRole("link", { name: "接口权限" }).click();
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("接口权限");

  await visit(s, "/callers/onboard?pool=ingress");
  await settled(page);
  await page.getByRole("checkbox", { name: /^shipment/ }).check();
  await expect(page.getByRole("checkbox", { name: /^shipment/ })).toHaveAccessibleName(/3 个接口里能调 1 个/);
  const note = page.getByRole("region", { name: "说明的全文" });
  await expect(note).toContainText("/v1/shipments");
  await expect(note).not.toContainText("/v1/shipments/{…}/detail");
  await expect(page.getByText("shipment 不是全部接口都开，第 3 步的说明只写它能调的")).toBeVisible();

  await visit(s, "/routes?pool=ingress&q=orders");
  await settled(page);
  await page.getByRole("button", { name: /POST \/v1\/orders/ }).first().click();
  const d = page.getByRole("complementary", { name: "接口详情" });
  await expect(d).toContainText("没有单独设的客户都能调");
  await expect(d).toContainText("单独设过的 2 个里，1 个能调");
  await d.getByRole("link", { name: "看接口权限" }).click();
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("接口权限");
});

for (const width of [320, 390, 768, 1280, 1920, 2560])
  test(`nothing runs off the page at ${width}`, async ({ page, context }) => {
    await page.setViewportSize({ width, height: 900 });
    const s = await start(page, context, "access");
    await visit(s, `${ORDERS}&kind=subject&who=${SHOP}`);
    await settled(page);
    await expect(box(page, "POST /v1/orders")).toBeVisible();
    await noHorizontalOverflow(page);
  });
