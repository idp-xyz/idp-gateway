// 名单页：两个人，角色对。查看者：没有写的控件，直接 POST 得 403，限流服务那边一次也没被碰。登录过期（没有令牌）与错的 Origin。
import { expect, test } from "@playwright/test";
import { apiGet, apiPost, begin, expectClean, jsonLines, PUBLIC, visit, waitContent } from "./support";

test("the roster page: two people, the right roles; the viewer sees it too", async ({ page, context, request }) => {
  const s = await begin(page, context);
  await visit(s, "/roles");
  await waitContent(page, "roles");
  const rows = page.getByRole("table", { name: "名单上的账号和角色" }).locator("tbody tr");
  await expect(rows).toHaveCount(2);
  await expect(page.getByRole("row", { name: /op-alice/ })).toContainText("操作员");
  // 名单文件里写了名字的显示名字；写了名字、不在名单上的另列
  await expect(page.getByRole("row", { name: /op-alice/ })).toContainText("操作员甲");
  await expect(page.locator(".side-user .who")).toHaveText("操作员甲");
  await expect(page.getByRole("region", { name: "以前的人" }).getByRole("row", { name: /以前的同事/ })).toContainText("op-gone");
  await expect(page.getByRole("row", { name: /viewer-bob/ })).toContainText("查看者");
  await expect(page.getByRole("row", { name: /op-alice/ })).not.toContainText("查看者");
  await expectClean(s);
  const asViewer = await begin(page, context, "viewer");
  await visit(asViewer, "/roles");
  await waitContent(page, "roles");
  await expect(rows).toHaveCount(2);
  await expect(page.locator("#main").getByText("viewer-bob")).toBeVisible();
  await expectClean(asViewer);
  void request;
});

test("the viewer: no write controls on any page, and a direct POST is a 403 that never reaches the limiter or gateway-authz", async ({ page, context, request: operatorRequest }) => {
  const s = await begin(page, context, "viewer");
  const request = context.request; // 带着 cookie（real_user=viewer）的那一个；测试自带的 request 没有 cookie，代理当它是操作员
  const views = [
    "/overview", "/requests?pool=ingress", "/pool?pool=ingress", "/limits?pool=ingress&tab=blocks", "/limits?pool=ingress&tab=rules", "/limits?pool=wanbexpress&tab=egress",
    "/limits/rule?pool=ingress", "/limits/rule?pool=ingress&id=default-per-subject", "/changes", "/roles",
  ];
  const controls = /^(封禁…|解封…|停用…|恢复…|删除…|修改…|添加规则|保存规则…|立即停用)$/;
  for (const hash of views) {
    await visit(s, hash);
    await expect(page.locator("main h1")).toBeVisible();
    await page.waitForLoadState("networkidle");
    const names = await page.locator("main").getByRole("button").or(page.locator("main").getByRole("link")).allInnerTexts();
    expect(names.map((n) => n.trim()).filter((n) => controls.test(n)), hash).toEqual([]);
  }
  // 直接 POST（带对的 Origin）：每一个写口都是 403，限流服务的改动记录与控制台的审计没有多一行
  const before = { changes: (await jsonLines(operatorRequest, "changes")).length, audit: (await jsonLines(operatorRequest, "console-audit")).length };
  const me = await apiGet(request, "/me");
  expect(me.body.role).toBe("viewer");
  const bodies: [string, unknown][] = [
    ["/blocks", { pool: "ingress", kind: "subject", value: "viewer-try", reason: "x" }],
    ["/blocks/remove", { pool: "ingress", id: "blk_x", reason: "x" }],
    ["/limits/upsert_rule", { pool: "ingress", expected_version: "v", reason: "x", rule: { id: "viewer-rule", key_dimensions: ["subject"], max_requests: 1, window_seconds: 1 } }],
    ["/limits/remove_rule", { pool: "ingress", id: "default-per-subject", expected_version: "v", reason: "x" }],
    ["/revocations", { pool: "wanbexpress", account_id: "acct-1", revoked: true, reason: "x" }],
    ["/operation-bans", { pool: "wanbexpress", operation_id: "tracking.get", banned: true, reason: "x" }],
  ];
  for (const [path, body] of bodies) {
    const r = await apiPost(request, path, body);
    expect(r.status, path).toBe(403);
  }
  expect({ changes: (await jsonLines(operatorRequest, "changes")).length, audit: (await jsonLines(operatorRequest, "console-audit")).length }).toEqual(before);
  expect((await apiGet(operatorRequest, "/blocks?pool=ingress")).body.blocks.filter((b: any) => b.value === "viewer-try")).toHaveLength(0);
  expect((await apiGet(operatorRequest, "/revocations?pool=wanbexpress")).body.revoked_accounts).toHaveLength(0);
});

test("no token: the page says the login has expired; a wrong Origin on a write is a 403 for the operator too", async ({ page, context, request }) => {
  const s = await begin(page, context, "none");
  // 页面读到 401 就去登录代理：这里的代理对 /ops/oauth2/start 只给一页「login」
  await visit(s, "/overview");
  await expect(page).toHaveURL(/\/ops\/oauth2\/start\?rd=/);
  expect((await context.request.get(`${PUBLIC}/ops/v1/overview`)).status()).toBe(401);

  await begin(page, context, "operator");
  const bad = await apiPost(request, "/blocks", { pool: "ingress", kind: "subject", value: "origin-try", reason: "x" }, "https://evil.example");
  expect(bad.status).toBe(403);
  expect(bad.body.error).toBe("origin_not_allowed");
  const none = await apiPost(request, "/blocks", { pool: "ingress", kind: "subject", value: "origin-try", reason: "x" }, null);
  expect(none.status).toBe(403);
  void PUBLIC;
});
