// 请求页和出站审计页上的判定结果与原因码：换成对照表里的话；对照表里没有的原样显示并带「未收录」标记；原始的码在 title 里。
import { expect, test } from "@playwright/test";
import { expectClean, shot, start, visit, waitContent } from "./helpers";

test("requests: decision codes are words; a code the table does not know is shown as it is with a visible mark", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await page.setViewportSize({ width: 1440, height: 900 });
  await visit(s, "/requests?pool=ingress");
  await waitContent(page, "requests");
  const table = page.locator("table.requests");
  await expect(table).toContainText("放行 · 在额度之内");
  await expect(table).toContainText("拒绝 · 超过额度，被限流（429）");
  await expect(table).toContainText("拒绝 · 调用方或租户被封禁（403）");
  await expect(table).toContainText("拒绝 · 令牌里没有调用方（sub），没有扣额度（403）");
  // 认得的码不再以原样出现在页面上（原始值在 title 里）
  const visible = await table.innerText();
  for (const raw of ["WITHIN_LIMITS", "RATE_LIMITED", "CALLER_BLOCKED", "ALLOW", "DENY"]) expect(visible, raw).not.toContain(raw);
  await expect(table.locator('[title="WITHIN_LIMITS"]').first()).toBeVisible();
  // 不认得的：原样 + 标记
  const unknown = table.getByRole("row", { name: /new-code-caller/ });
  await expect(unknown).toContainText("BRAND_NEW_REASON");
  await expect(unknown.getByText("未收录")).toBeVisible();
  await expect(table.getByText("未收录")).toHaveCount(1);
  await shot(page, "requests-codes", "light", 1440, "normal");
  await expectClean(s);
});

test("requests on an egress pool: the rows are the ones gateway-authz and the gateway really write, and their codes are words", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await page.setViewportSize({ width: 1440, height: 900 });
  await visit(s, "/requests?pool=wanbexpress");
  await waitContent(page, "requests");
  const table = page.locator("table.requests");
  await expect(table.locator("tbody tr")).toHaveCount(5);
  await expect(table).toContainText("放行");
  await expect(table).toContainText("账户在授权范围内");
  await expect(table).toContainText("账户已被停用");
  await expect(table).toContainText("请求不在登记的操作清单里");
  await expect(table.getByText("未收录")).toHaveCount(0);
  const visible = await table.innerText();
  for (const raw of ["ACTIVE_ACCOUNT_GRANT", "ACCOUNT_REVOKED", "NO_MATCHING_ALLOWLIST_OPERATION", "ALLOW", "DENY"]) expect(visible, raw).not.toContain(raw);
  await expectClean(s);
});

test("egress audit: outcomes and reasons are words; an unknown reason is marked; an operator's free text is not mistaken for a code", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await page.setViewportSize({ width: 1440, height: 900 });
  await visit(s, "/audit");
  await waitContent(page, "audit");
  const table = page.locator("table");
  await expect(table).toContainText("放行");
  await expect(table).toContainText("账户在授权范围内");
  await expect(table).toContainText("账户已被停用");
  await expect(table).toContainText("没能做出判定，按拒绝处理");
  await expect(table).toContainText("问不到账户的使用授权，无法判定，按拒绝处理");
  const visible = await table.innerText();
  for (const raw of ["ACTIVE_ACCOUNT_GRANT", "ACCOUNT_REVOKED", "GRANT_STATE_UNAVAILABLE", "INDETERMINATE", "ALLOW"]) expect(visible, raw).not.toContain(raw);
  const unknown = table.getByRole("row", { name: /NEW_AUTHZ_REASON/ });
  await expect(unknown.getByText("未收录")).toBeVisible();
  // 撤销的改动行：outcome 是 ok，reason 是操作员写的话，不是码，不加标记
  const change = table.getByRole("row", { name: /账户欠费，等财务确认/ });
  await expect(change).toContainText("改动成功");
  await expect(change.getByText("未收录")).toHaveCount(0);
  await expect(table.getByText("未收录")).toHaveCount(1);
  await shot(page, "audit-codes", "light", 1440, "normal");
  await expectClean(s);
});
