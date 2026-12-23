// 非正常状态（ADR-0032 决策 17）：加载中、没有数据、后端出错、只有部分数据、只读（见 viewer.spec.ts）、登录过期与不在名单上。
// 外加：环境标识、退出登录、整个后端不应答时只说一遍。
import { expect, test } from "@playwright/test";
import { expectClean, log, noHorizontalOverflow, shot, start, unnamedControls, visit, waitContent, type PageId } from "./helpers";

test("loading: the frame and a skeleton come first, then the data replaces it", async ({ page, context }) => {
  const s = await start(page, context, "slow");
  await visit(s, "/overview");
  // /v1/me 也是慢的：先是整页的骨架，不是一片白
  await expect(page.locator("[aria-busy=true] .skeleton").first()).toBeVisible();
  await expect(page.getByRole("status").filter({ hasText: "正在读取登录信息" })).toHaveCount(1);
  await shot(page, "overview", "light", 1440, "slow-me");
  await expect(page.locator(".side-nav")).toBeVisible({ timeout: 6000 });
  await expect(page.locator("[aria-busy=true] .skeleton").first()).toBeVisible();
  await shot(page, "overview", "light", 1440, "slow-overview");
  // 池先出来，图上的细节（封禁、发布、在用的路由）再一批批到：路由要等发布列表
  await expect(page.locator("[aria-busy=true]")).toHaveCount(0, { timeout: 12_000 });
  await expect(page.getByRole("button", { name: "wanbexpress", exact: true })).toBeVisible();
  await expectClean(s);
});

test("empty: every page says there is nothing, in words", async ({ page, context }) => {
  const s = await start(page, context, "empty");
  const expectations: [string, RegExp, PageId][] = [
    ["/overview", /现在没有需要处理的事/, "overview"],
    ["/requests", /没有符合条件的请求/, "requests"],
    ["/pool?pool=ingress", /没有证书文件/, "pool"],
    ["/limits?pool=ingress&tab=blocks", /ingress 上没有封禁/, "limits-blocks"],
    ["/limits?pool=ingress&tab=rules", /ingress 上没有额度规则/, "limits-rules"],
    ["/limits?pool=wanbexpress&tab=egress", /wanbexpress 上没有停用的账户和操作/, "limits-egress"],
    ["/changes", /没有记录/, "changes"],
  ];
  for (const [hash, text, id] of expectations) {
    await visit(s, hash);
    await waitContent(page, id);
    await expect(page.getByText(text).first()).toBeVisible();
  }
  await visit(s, "/limits?pool=ingress&tab=rules");
  await waitContent(page, "limits-rules");
  await expect(page.getByText(/0 条规则/)).toBeVisible();
  await expectClean(s);
});

test("poolDown: the unreachable pool says so once at the top, its cells say 'not readable', the others carry on; the raw text is in the technical details", async ({ page, context }) => {
  const s = await start(page, context, "poolDown");
  await page.setViewportSize({ width: 1440, height: 900 });
  await visit(s, "/overview?view=table");
  await waitContent(page, "overview");
  // 同一件事只说一遍：「需要处理」里有一项「看守读不到」，所以没有另一条总的提示
  await expect(page.getByText("sfintl 的守护程序读不到")).toHaveCount(1);
  await expect(page.getByText(/读不到 sfintl 的状态/)).toHaveCount(0);
  const row = page.getByRole("row", { name: /sfintl/ });
  await expect(row.getByText("读不到")).toHaveCount(2); // 状态、在用的发布
  await expect(page.getByRole("row", { name: /wanbexpress/ }).getByText("要留意")).toBeVisible();
  // 原始的错误文字（带内网地址）收在「技术细节」里，没展开就看不见
  await expect(page.getByText(/connection refused/)).toBeHidden();
  await page.getByText("技术细节").click();
  await expect(page.getByText(/connection refused/)).toBeVisible();
  await shot(page, "overview", "light", 1440, "poolDown");
  await expectClean(s, { networkNoise: true });

  // 池页：看守读不到时靠它才知道的几项写「不知道」，不显示成好
  await visit(s, "/pool?pool=sfintl");
  await waitContent(page, "pool");
  for (const id of ["reconcile", "restart", "containers", "upstream", "tended"]) {
    await expect(page.locator(`[data-check=${id}]`)).toHaveAttribute("data-state", "unknown");
  }
  await expect(page.locator("[data-check=keeper]")).toHaveAttribute("data-state", "bad");
  await expect(page.locator("[data-check=containers]")).toContainText("守护程序读不到");
  await expect(page.locator("[data-check=keeper]")).toContainText("控制台最后一次读到它是");
  await expect(page.locator(".check-row[data-state=good]")).toHaveCount(1); // 只有证书（读文件，不靠看守）
  await shot(page, "pool", "light", 1440, "poolDown");

  // 限流与封禁选这个池：两块各说一遍
  await visit(s, "/limits?pool=sfintl&tab=egress");
  await waitContent(page, "limits-egress");
  await expect(page.getByText("读不到停用的账户。")).toHaveCount(1);
  await expect(page.getByText("读不到停用的操作。")).toHaveCount(1);
  await expect(page.getByRole("button", { name: "重试" })).toHaveCount(2);
  await shot(page, "limits-egress", "light", 1440, "poolDown");
});

test("poolDown, just started: no 'keeper down' item yet, so the one sentence is a notice above the table", async ({ page, context }) => {
  const s = await start(page, context, "poolDownFresh");
  await visit(s, "/overview?view=table");
  await waitContent(page, "overview");
  await expect(page.getByText(/读不到 sfintl 的状态/)).toHaveCount(1);
  await expect(page.getByText("sfintl 的守护程序读不到")).toHaveCount(0);
  await expect(page.getByRole("row", { name: /sfintl/ }).getByText("读不到")).toHaveCount(2);
});

test("limiterDown: the limiter's pages say what is unreadable and offer a retry", async ({ page, context }) => {
  const s = await start(page, context, "limiterDown");
  await visit(s, "/overview?view=table");
  await waitContent(page, "overview");
  await expect(page.getByText("ingress 的限流服务读不到")).toHaveCount(1);
  await expect(page.getByRole("row", { name: /ingress/ }).getByText("读不到")).toHaveCount(1);
  await visit(s, "/limits?pool=ingress&tab=blocks");
  await waitContent(page, "limits-blocks");
  await expect(page.getByText("读不到封禁表。")).toHaveCount(1);
  await expect(page.getByRole("button", { name: "重试" })).toHaveCount(1);
  // 新增封禁的表单还在：读不到表不等于不能写
  await expect(page.getByRole("heading", { name: "新增封禁" })).toBeVisible();
  await visit(s, "/limits?pool=ingress&tab=rules");
  await waitContent(page, "limits-rules");
  await expect(page.getByText("读不到额度表。")).toHaveCount(1);
  await visit(s, "/changes");
  await waitContent(page, "changes");
  await expect(page.getByText(/池 ingress 的限流服务没有应答/)).toBeVisible();
  await visit(s, "/pool?pool=ingress");
  await waitContent(page, "pool");
  await expect(page.locator("[data-check=limiter]")).toHaveAttribute("data-state", "bad");
  await expectClean(s, { networkNoise: true });
});

test("backendDown: one card, one retry, the raw text collapsed", async ({ page, context }) => {
  const s = await start(page, context, "backendDown");
  await visit(s, "/overview");
  await expect(page.getByRole("heading", { name: "控制台后端没有应答" })).toBeVisible();
  await expect(page.getByRole("button", { name: "重试" })).toHaveCount(1);
  await expect(page.getByRole("alert")).toHaveCount(0);
  await expect(page.getByText(/Failed to fetch|NetworkError|Load failed/)).toBeHidden();
  await page.getByText("技术细节").click();
  await expect(page.getByText(/连不上控制台/)).toBeVisible();
  await noHorizontalOverflow(page);
  expect(await unnamedControls(page)).toEqual([]);
  await shot(page, "backend-down", "light", 1440, "backendDown");
  await expectClean(s, { networkNoise: true });
});

test("backend goes away while the page is open: said once at the top, the blocks only say 'not read'", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/overview");
  await waitContent(page, "overview");
  await context.addCookies([{ name: "idp_stub", value: `backendDown.${s.id}`, url: "http://127.0.0.1:19290" }]);
  await page.getByRole("button", { name: "立即刷新" }).click();
  await expect(page.getByRole("alert")).toHaveCount(1);
  await expect(page.getByRole("alert")).toContainText("控制台后端没有应答");
  await expect(page.getByText(/总览没有读到：控制台后端没有应答（见页面上方）/)).toBeVisible();
  // 重试：后端回来之后提示自己消失
  await context.addCookies([{ name: "idp_stub", value: `normal.${s.id}`, url: "http://127.0.0.1:19290" }]);
  await page.getByRole("alert").getByRole("button", { name: "重试" }).click();
  await expect(page.getByRole("alert")).toHaveCount(0);
  await expect(page.getByRole("button", { name: "wanbexpress", exact: true })).toBeVisible();
  await expectClean(s, { networkNoise: true });
});

test("expired: the first 401 sends the browser to the login proxy with the way back", async ({ page, context }) => {
  const s = await start(page, context, "expired");
  await visit(s, "/requests?pool=ingress");
  await page.waitForURL(/\/ops\/oauth2\/start\?rd=/);
  const rd = new URL(page.url()).searchParams.get("rd");
  expect(rd).toBe("/ops/#/requests?pool=ingress");
  expect(await log(s)).toHaveLength(1); // 只有 /v1/me，后面的页面一个请求也没发
});

test("expired: a second 401 within 30 seconds stops the loop and says so on a card", async ({ page, context }) => {
  const s = await start(page, context, "expired");
  await page.addInitScript(() => sessionStorage.setItem("idp-ops-login-at", String(Date.now())));
  await visit(s, "/overview");
  await expect(page.getByRole("heading", { name: "登录已过期" })).toBeVisible();
  await expect(page.getByText(/刚登录过，控制台仍然不接受/)).toBeVisible();
  const login = page.getByRole("link", { name: "重新登录" });
  await expect(login).toHaveAttribute("href", /^\/ops\/oauth2\/start\?rd=/);
  await expect(page.getByRole("link", { name: "退出登录" })).toHaveCount(0);
  await noHorizontalOverflow(page);
  expect(await unnamedControls(page)).toEqual([]);
  await shot(page, "session-expired", "light", 1440, "expired");
  await page.setViewportSize({ width: 390, height: 800 });
  await noHorizontalOverflow(page);
  await shot(page, "session-expired", "light", 390, "expired");
  await expectClean(s, { networkNoise: true });
});

test("denied: the not-on-the-list card shows the caller's own sub with a copy button, only /v1/me was asked", async ({ page, context }) => {
  const s = await start(page, context, "denied");
  await visit(s, "/overview");
  await expect(page.getByRole("heading", { name: "这个账号不在名单上" })).toBeVisible();
  await expect(page.getByText("你的账号", { exact: true })).toBeVisible();
  await expect(page.locator(".center-card .mono")).toHaveText("3f6a1c9e-77b2-4d51-9a0e-5c2d8e41b7f0");
  await expect(page.getByRole("button", { name: /^复制账号：3f6a1c9e/ })).toBeVisible();
  await expect(page.getByText(/发给仓库所有者/)).toBeVisible();
  const asked = await log(s);
  expect(asked.map((r) => r.path)).toEqual(["/v1/me"]);
  await shot(page, "session-denied", "light", 1440, "denied");
  await page.emulateMedia({ colorScheme: "dark" });
  await shot(page, "session-denied", "dark", 1440, "denied");
  await expectClean(s, { networkNoise: true });
  // 换一个账号登录 = 退出登录
  await expect(page.getByRole("link", { name: "换一个账号登录" })).toHaveAttribute("href", "/ops/oauth2/sign_out?rd=%2Fops%2F");
});

test("environment label: shown when /v1/me carries it, absent when it does not", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/overview");
  await waitContent(page, "overview");
  await expect(page.locator(".env-label")).toHaveText("沙箱环境 · gw.idp.test");

  const s2 = await start(await context.newPage(), context, "noEnv");
  await visit(s2, "/overview");
  await waitContent(s2.page, "overview");
  await expect(s2.page.locator(".env-label")).toHaveCount(0);
  // 不从域名猜：地址是 127.0.0.1，页面上也没有出现它
  await expect(s2.page.locator(".side")).not.toContainText("127.0.0.1");
});

test("environment label is shown as text, never as markup", async ({ page, context }) => {
  const s = await start(page, context, "evilEnv");
  let dialog = false;
  page.on("dialog", async (d) => {
    dialog = true;
    await d.dismiss();
  });
  await visit(s, "/overview");
  await waitContent(page, "overview");
  await expect(page.locator(".env-label")).toHaveText("<img src=x onerror=alert(1)>");
  await expect(page.locator(".side img")).toHaveCount(0);
  expect(dialog).toBe(false);
  await expectClean(s);
});

test("sign out: the link points at the login proxy's sign_out under the same prefix and comes back to the console", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/overview");
  await waitContent(page, "overview");
  const out = page.getByRole("link", { name: "退出登录" });
  await expect(out).toHaveAttribute("href", "/ops/oauth2/sign_out?rd=%2Fops%2F");
  await out.click();
  await page.waitForURL(/\/ops\/$/);
});

test("who: the name and the role are shown for the signed-in user", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/overview");
  await waitContent(page, "overview");
  // 名单里写了名字就写名字，编号在提示里
  await expect(page.locator(".side-user .who")).toHaveText("值班甲");
  await expect(page.locator(".side-user .who")).toHaveAttribute("title", "3f6a1c9e-77b2-4d51-9a0e-5c2d8e41b7f0");
  await expect(page.locator(".side-user")).toContainText("操作员");
  await expect(page.getByRole("status").filter({ hasText: "你是查看者" })).toHaveCount(0);
});

test("who may use the console: names from the list, somebody who left, two people with one name, and no names when the list cannot be read", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/roles");
  await waitContent(page, "roles");
  const list = page.getByRole("table", { name: "名单上的账号和角色" });
  await expect(list.getByRole("row", { name: /3f6a1c9e/ })).toContainText("值班甲");
  await expect(list.getByRole("row", { name: /ops-check/ })).toContainText("没有写");
  await expect(page.getByRole("region", { name: "以前的人" })).toContainText("检查账号");
  await expectClean(s);

  // 同名的两个人带上编号的开头
  await page.route("**/ops/v1/roles", async (r) => {
    const res = await r.fetch();
    const body = await res.json();
    body.former[0].name = "值班甲";
    await r.fulfill({ response: res, json: body });
  });
  await page.reload();
  await expect(page.locator(".side-user .who")).toHaveText("值班甲（3f6a1c9e）");

  // 名单读不到：照样能用，显示编号
  await page.unroute("**/ops/v1/roles");
  await page.route("**/ops/v1/roles", (r) => r.fulfill({ status: 502, json: { error: "downstream_unavailable" } }));
  await visit(s, "/changes");
  await page.reload();
  await expect(page.locator(".side-user .who")).toHaveText("3f6a1c9e-77b2-4d51-9a0e-5c2d8e41b7f0");
  await expect(page.locator(".event-who").first()).toContainText("3f6a1c9e");
});
