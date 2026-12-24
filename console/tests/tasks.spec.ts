// 按要办的事分的四个入口（docs/adr/ADR-0044.md 决定 1）：首页、客户说调不通、停掉一个客户、发布接口。接入客户在 onboard.spec.ts、onboardhere.spec.ts。
import { expect, test } from "@playwright/test";
import { noHorizontalOverflow, posts, settled, start, tabTo, visit } from "./helpers";

const SHOP = "b0b4c5d2-6f1e-4c0a-9d3b-0123456789ab"; // MyShop 订单系统：只封着一个后端
const NAMELESS = "7e2d9f10-aa31-4c55-8b0e-7c4d2e19f3a6"; // 没有登记名字，有 502
const LOAD = "load-test-client"; // 压测脚本：封着
const ACME = "b41f0d2c-5e6a-4c11-8f93-0a7d6c2e9b15"; // Acme 物流对账：没有封，最近也没有请求行

test("the console opens on what you came to do, and each entry leads to its page", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "");
  await settled(page);
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("首页");
  const tasks = page.getByRole("region", { name: "要办什么" });
  for (const [name, title] of [["接一个客户", "接入客户"], ["客户说调不通", "客户说调不通"], ["停掉一个客户", "停掉一个客户"], ["发布接口", "发布接口"]]) {
    await tasks.getByRole("link", { name, exact: true }).click();
    await expect(page.getByRole("heading", { level: 1 })).toHaveText(title);
    await page.goBack();
    await expect(page.getByRole("heading", { level: 1 })).toHaveText("首页");
  }
  expect(await posts(s)).toEqual([]);
});

test("home says what is wrong now, at most three of them, and who is failing", async ({ page, context }) => {
  const s = await start(page, context, "allAttention");
  await visit(s, "/home");
  await settled(page);
  const now = page.getByRole("region", { name: /件事要处理$/ });
  await expect(now.locator(".attn-title")).toHaveCount(3);
  await expect(now.getByRole("link", { name: /^看全部 \d+ 件$/ })).toBeVisible();
  const who = page.getByRole("region", { name: "最近 24 小时谁在调" });
  await who.getByRole("row", { name: /Acme 物流对账/ }).getByRole("link", { name: /查 Acme 物流对账 为什么调不通/ }).click();
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("客户说调不通");
  await expect(page).toHaveURL(new RegExp(ACME));

  const calm = await start(page, context, "empty");
  await visit(calm, "/home");
  await settled(page);
  await expect(page.getByText("最近 24 小时没有客户的请求。")).toBeVisible();
});

test("home keeps working when a part of it cannot be read", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await page.route("**/v1/stats?*", (r) => r.fulfill({ status: 502, contentType: "application/json", body: '{"error":"downstream_unreachable"}' }));
  await visit(s, "/home");
  await settled(page);
  await expect(page.getByRole("region", { name: "要办什么" }).getByRole("link")).toHaveCount(4);
  await expect(page.getByRole("region", { name: "最近 24 小时谁在调" }).getByRole("button", { name: /重试|再试|重新/ })).toBeVisible();
});

test("the advanced pages are folded away, and open by themselves when you are on one", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/home");
  await settled(page);
  const nav = page.getByRole("navigation", { name: "主导航" }).or(page.locator("nav").first());
  await expect(nav.getByRole("link", { name: "限流与封禁" })).toBeHidden();
  await tabTo(page, nav.getByText("高级"));
  await page.keyboard.press("Enter");
  await nav.getByRole("link", { name: "限流与封禁" }).click();
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("限流与封禁");
  await expect(nav.getByRole("link", { name: "限流与封禁" })).toHaveAttribute("aria-current", "page");
});

test("blocked: says so first, says who did it and why, unblocks on the spot", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, `/trouble?pool=ingress&who=${LOAD}`);
  await settled(page);
  await expect(page.getByRole("heading", { name: /压测脚本 现在封着，请求全部被拒绝/ })).toBeVisible();
  const now = page.getByRole("region", { name: "封着它的封禁" });
  await expect(now).toContainText("理由：");
  await expect(now.getByText("可以这样回对方")).toBeVisible();
  await now.getByRole("button", { name: "解封 压测脚本…" }).click();
  const dialog = page.getByRole("dialog");
  await dialog.getByLabel(/^理由/).fill("核对过了");
  await dialog.getByRole("button", { name: "确认解封" }).click();
  await expect(page.getByText(/已解封/).first()).toBeVisible();
  expect((await posts(s)).map((r) => r.body)).toMatchObject([{ pool: "ingress", reason: "核对过了" }]);
});

test("over the limit: which limit, and what to do about it", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, `/trouble?pool=ingress&who=${SHOP}`);
  await settled(page);
  await expect(page.getByRole("status").getByRole("heading", { name: /MyShop 订单系统/ })).toBeVisible();
  const limited = page.getByRole("region", { name: "超过额度，被限流（429）" });
  await expect(limited).toContainText("Retry-After");
  await expect(limited.getByRole("link", { name: /^GET |^POST / })).toBeVisible();
  await expect(limited.getByRole("button", { name: /额度|限额/ }).or(limited.getByRole("link", { name: /额度|限额/ })).first()).toBeVisible();
});

test("the application failed: not the customer's fault, and says what to answer", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, `/trouble?pool=ingress&who=${NAMELESS}`);
  await settled(page);
  const part = page.getByRole("region", { name: /出错或没有及时答（502）$/ });
  await expect(part).toContainText("可以这样回对方");
  await expect(part).toContainText("不是你们的问题");
  await expect(part.getByRole("button", { name: /复制/ })).toBeVisible();
  // 看不出是谁发的，单独说
  await expect(page.getByRole("region", { name: /看不出是谁发的失败/ }).getByText(/令牌没过：/)).toBeVisible();
});

test("a request number finds the one request and who sent it", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/trouble?pool=ingress");
  await settled(page);
  const form = page.getByRole("form", { name: "查原因" });
  await form.getByLabel(/^它给的请求编号/).fill("b50b61d4580678cfcc137197631c4039");
  await page.keyboard.press("Enter");
  const one = page.getByRole("region", { name: "这个编号的那一次" });
  await expect(one).toContainText("压测脚本 发的");
  await expect(page.getByRole("heading", { name: /压测脚本 现在封着/ })).toBeVisible();
  // 找不到就说找不到，给下一步
  await form.getByLabel(/^它给的请求编号/).fill("ffffffffffffffffffffffffffffffff");
  await form.getByRole("button", { name: "查原因" }).click();
  await expect(page.getByText(/没有这个编号|没有找到这个编号/)).toBeVisible();
  await expect(one).toHaveCount(0);
  expect(await posts(s)).toEqual([]);
});

test("never seen: how to rule things out, one by one", async ({ page, context }) => {
  const s = await start(page, context, "onboardOn");
  await visit(s, `/trouble?pool=ingress&who=${ACME}`);
  await settled(page);
  await expect(page.getByRole("heading", { name: /最近 24 小时没有 Acme 物流对账 的请求/ })).toBeVisible();
  const out = page.getByRole("region", { name: "挨个排除" });
  await expect(out).toContainText("https://api.idp.test");
  await expect(out).toContainText("X-Request-Id");
});

test("the log or the block list cannot be read: says so, never says all is well", async ({ page, context }) => {
  const s = await start(page, context, "requestsDown");
  await visit(s, `/trouble?pool=ingress&who=${ACME}`);
  await settled(page);
  await expect(page.getByText(/它最近的请求/).first()).toBeVisible();
  await expect(page.locator(".verdict-line")).toHaveCount(0);
  await expect(page.getByRole("region", { name: "挨个排除" })).toHaveCount(0);
  const s2 = await start(page, context, "limiterDown");
  await visit(s2, `/trouble?pool=ingress&who=${LOAD}`);
  await settled(page);
  await expect(page.getByText(/封禁表/).first()).toBeVisible();
});

test("stop a customer: pick by name, see whether it is in use, reason, done", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/stop?pool=ingress");
  await settled(page);
  await expect(page.getByRole("button", { name: /^停掉/ })).toHaveCount(0);
  await page.getByRole("combobox").fill("Acme");
  await page.getByRole("option", { name: /Acme 物流对账/ }).click();
  const target = page.getByRole("region", { name: "停谁" });
  await expect(target.getByText("能调")).toBeVisible();
  await expect(target.getByText("Acme Logistics")).toBeVisible();
  await expect(target.getByText(/[\d,]+ 个请求/)).toBeVisible();
  await target.getByRole("button", { name: "停掉 Acme 物流对账…" }).click();
  const dialog = page.getByRole("dialog");
  await dialog.getByRole("button", { name: "确认封禁" }).click();
  expect(await posts(s)).toEqual([]);
  await dialog.getByLabel(/^理由/).fill("合同到期");
  await dialog.getByRole("button", { name: "确认封禁" }).click();
  await expect(page.getByText(/已封禁 Acme 物流对账/)).toBeVisible();
  const [one] = await posts(s);
  expect(one.body).toMatchObject({ pool: "ingress", kind: "subject", value: ACME, reason: "合同到期" });
  expect(one.body).not.toHaveProperty("backend");
});

test("stop: already stopped offers to resume; our own system gets a warning; half a word picks nobody", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, `/stop?pool=ingress&who=${LOAD}`);
  await settled(page);
  const target = page.getByRole("region", { name: "停谁" });
  await expect(target.getByText("停着")).toBeVisible();
  await expect(target.getByRole("button", { name: "恢复 压测脚本…" })).toBeVisible();
  await expect(target.getByRole("button", { name: /^停掉/ })).toHaveCount(0);
  await expect(target.getByText("这是我们自己的系统，不是外部客户。")).toBeVisible();
  // 删客户端的命令：没配 Gatekeeper 的地址，照实说还差什么
  await page.getByText("以后不再合作：连客户端一起删掉").click();
  await expect(page.getByRole("region", { name: "删掉客户端的命令" })).toContainText(LOAD);
  await expect(page.getByText(/还差：Gatekeeper 的地址/)).toBeVisible();
  await page.getByRole("combobox").fill("Ac");
  await expect(target.getByRole("button", { name: /^停掉/ })).toHaveCount(0);
});

test("a viewer sees the answers but no buttons that change anything", async ({ page, context }) => {
  const s = await start(page, context, "viewer");
  await visit(s, `/stop?pool=ingress&who=${ACME}`);
  await settled(page);
  await expect(page.getByText("要停掉它，找操作员。")).toBeVisible();
  await expect(page.getByRole("button", { name: /^停掉|^恢复/ })).toHaveCount(0);
  await visit(s, `/trouble?pool=ingress&who=${LOAD}`);
  await settled(page);
  await expect(page.getByRole("region", { name: "封着它的封禁" })).toBeVisible();
  await expect(page.getByRole("button", { name: /^解封/ })).toHaveCount(0);
});

test("publish: links to Fabric, what is live, and whether the customers' page has followed", async ({ page, context }) => {
  const s = await start(page, context, "onboardOn");
  await visit(s, "/publish?pool=ingress");
  await settled(page);
  await expect(page.getByText(/现在在用的是发布 #\d+/)).toBeVisible();
  const docs = page.getByRole("listitem").filter({ has: page.getByRole("heading", { name: /客户文档跟着换/ }) });
  await expect(docs).toContainText("已经换好");
  for (const [scenario, text] of [["docsBehind", "正在换"], ["docsFailed", "没换成"], ["docsNever", "还没写过"], ["noEnv", "没有接上自动更新"]] as const) {
    const again = await start(page, context, scenario);
    await visit(again, "/publish?pool=ingress");
    await page.reload();
    await settled(page);
    await expect(docs, scenario).toContainText(text);
  }
  // 出站池没有客户文档
  await visit(s, "/publish?pool=wanbexpress");
  await settled(page);
  await expect(docs).toHaveCount(0);
});

for (const width of [320, 390, 1440, 2560]) {
  test(`${width}: nothing runs off the side on the task pages`, async ({ page, context }) => {
    await page.setViewportSize({ width, height: 900 });
    const s = await start(page, context, "onboardOn");
    for (const hash of ["/home", `/trouble?pool=ingress&who=${SHOP}`, `/trouble?pool=ingress&who=${ACME}`, `/stop?pool=ingress&who=${SHOP}`, "/publish?pool=ingress", "/callers/onboard?pool=ingress"]) {
      await visit(s, hash);
      await settled(page);
      await noHorizontalOverflow(page);
    }
  });
}
