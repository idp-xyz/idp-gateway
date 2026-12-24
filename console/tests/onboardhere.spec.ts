// 在页面上建客户账号（docs/adr/ADR-0044.md 决定 3）：选公司、写理由、建、密钥只来一次。缺省没有这个功能，那时的样子在 onboard.spec.ts。
import { expect, test, type Page } from "@playwright/test";
import { log, settled, start, visit } from "./helpers";

const PAGE = "/callers/onboard?pool=ingress";
const SECRET = "stub-only-not-a-real-secret";
const step2 = (page: Page) => page.getByRole("region", { name: "2　建账号" });
const posts = async (s: Awaited<ReturnType<typeof start>>) => (await log(s)).filter((r) => r.method === "POST");

async function fill(page: Page, name = "Acme 订单同步") {
  await page.getByLabel("客户系统的名字").fill(name);
  await page.getByLabel("哪家公司").selectOption("My Shop");
  await page.getByRole("checkbox", { name: /^orders/ }).check();
}
async function create(page: Page, reason = "新客户上线") {
  await step2(page).getByRole("button", { name: "建账号…" }).click();
  const dialog = page.getByRole("alertdialog").or(page.getByRole("dialog"));
  await dialog.getByLabel(/^理由/).fill(reason);
  await dialog.getByRole("button", { name: "建账号", exact: true }).click();
}

test("choose, confirm, and the secret is there once, never stored", async ({ page, context }) => {
  const s = await start(page, context, "onboardOn");
  await visit(s, PAGE);
  await settled(page);
  // 不用再登录服务器：没有命令，也不问 Gatekeeper 的地址；两个地址配好了
  await expect(page.getByRole("region", { name: "建客户端的命令" })).toHaveCount(0);
  await expect(page.getByLabel("Gatekeeper 的地址")).toHaveCount(0);
  await expect(page.getByLabel("对外的地址")).toHaveValue("https://api.idp.test");
  await expect(step2(page).getByText("还差：客户系统的名字、公司、应用")).toBeVisible();
  await expect(step2(page).getByRole("button")).toHaveCount(0);
  await fill(page);

  await step2(page).getByRole("button", { name: "建账号…" }).click();
  const dialog = page.getByRole("alertdialog").or(page.getByRole("dialog"));
  await expect(dialog).toContainText("My Shop");
  await expect(dialog.getByLabel(/^理由/)).toBeFocused();
  await dialog.getByRole("button", { name: "建账号", exact: true }).click();
  await expect(dialog.getByText("要写理由")).toBeVisible();
  expect(await posts(s)).toEqual([]);
  await dialog.getByLabel(/^理由/).fill("新客户上线");
  await page.keyboard.press("Enter");

  await expect(step2(page).getByText("账号建好了")).toBeVisible();
  await expect(step2(page).getByText(SECRET)).toBeVisible();
  const sent = await posts(s);
  expect(sent.map((r) => [r.path.replace(/^.*\/v1/, "/v1"), r.body])).toEqual([["/v1/onboarding/clients", { pool: "ingress", tenant: "myshop-0193", name: "Acme 订单同步", apps: ["orders"], reason: "新客户上线" }]]);
  // 第 4 步接着看它接上没有，不用再抄编号；说明里没有密钥
  await expect(page.getByLabel("客户端编号")).toHaveValue(/^5d0e7a52/);
  await expect(page.getByText("最近 24 小时没有它的请求")).toBeVisible();
  await expect(page.getByRole("region", { name: "说明的全文" })).not.toContainText(SECRET);

  // 换到别的页再回来还在；收好之后清掉就没有了；哪里也没有存
  await page.getByRole("navigation", { name: "位置" }).getByRole("link", { name: "调用方" }).click();
  await expect(page.getByRole("heading", { level: 1, name: "调用方" })).toBeVisible();
  await page.goBack();
  await expect(step2(page).getByText(SECRET)).toBeVisible();
  expect(await page.evaluate(() => JSON.stringify(localStorage) + JSON.stringify(sessionStorage) + location.href)).not.toContain(SECRET);
  await step2(page).getByRole("button", { name: /从这里清掉/ }).click();
  await expect(page.getByText(SECRET)).toHaveCount(0);
  expect((await posts(s)).length).toBe(1);
  expect(s.collected.csp.concat(s.collected.errors, s.collected.console)).toEqual([]);
});

test("a new company is created together with the account", async ({ page, context }) => {
  const s = await start(page, context, "onboardOn");
  await visit(s, PAGE);
  await settled(page);
  await fill(page);
  await page.getByLabel("哪家公司").selectOption("新公司…");
  await expect(step2(page).getByText("还差：公司")).toBeVisible();
  await page.getByLabel("新公司的名字").fill("北风物流");
  await create(page);
  await expect(step2(page).getByText("北风物流")).toBeVisible();
  const [one] = await posts(s);
  expect(one.body).toMatchObject({ new_tenant: "北风物流" });
  expect(one.body).not.toHaveProperty("tenant");
});

test("what went wrong, and what to do about it", async ({ page, context }) => {
  const s = await start(page, context, "onboardOn");
  await visit(s, PAGE);
  await settled(page);
  await fill(page, "Taken");
  await create(page);
  await expect(step2(page).getByText("没有建。")).toBeVisible();
  await expect(step2(page).getByText(/已经有同名的客户系统/)).toBeVisible();
  await page.getByLabel("客户系统的名字").fill("Another");
  await create(page, "half-made");
  await expect(step2(page).getByText("不知道建没建成。")).toBeVisible();
  await expect(step2(page).getByText(/c-left/)).toHaveCount(1);
  await create(page, "unknown-result");
  await expect(step2(page).getByText(/没有得到对方服务的应答/)).toBeVisible();
  // 建成了，可是名单和修改记录没写成：照实说
  await create(page, "unlogged");
  await expect(step2(page).getByText(SECRET)).toBeVisible();
  await expect(step2(page).getByText(/修改记录没有写成/)).toBeVisible();
  await expect(step2(page).getByText(/名单没有更新成/)).toBeVisible();
});

test("while it is being made nothing can be pressed twice", async ({ page, context }) => {
  const s = await start(page, context, "onboardOn");
  await visit(s, PAGE);
  await settled(page);
  await fill(page);
  await create(page, "slow-create");
  await expect(page.getByText(/^正在建/)).toBeVisible();
  await expect(page.getByRole("button", { name: "建账号", exact: true })).toBeDisabled();
  await expect(page.getByRole("button", { name: "取消" })).toBeDisabled();
  await expect(step2(page).getByText(SECRET)).toBeVisible();
  expect((await posts(s)).length).toBe(1);
});

test("the helper does not answer: says so, and gives the command for the server instead", async ({ page, context }) => {
  const s = await start(page, context, "onboardDown");
  await visit(s, PAGE);
  await settled(page);
  await expect(page.getByText(/可以建在哪些公司下面/).first()).toBeVisible();
  await expect(page.getByRole("region", { name: "建客户端的命令" })).toBeVisible();
  await expect(page.getByLabel("租户编号")).toBeVisible();
});

test("the change log can be narrowed to new customers, only where the console can create them", async ({ page, context }) => {
  const s = await start(page, context, "onboardOn");
  await visit(s, "/changes");
  await settled(page);
  await expect(page.getByRole("button", { name: /^接入客户/ })).toBeVisible();
  const plain = await start(page, context, "normal");
  await visit(plain, "/home");
  await visit(plain, "/changes");
  await page.reload();
  await settled(page);
  await expect(page.getByRole("button", { name: /^所有改动/ })).toBeVisible();
  await expect(page.getByRole("button", { name: /^接入客户/ })).toHaveCount(0);
});
