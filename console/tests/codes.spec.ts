// 请求页（入口与出站，出站审计并在里面）上的判定结果与原因码：换成对照表里的话；对照表里没有的原样显示并带「未收录」标记；原始的码在 title 里。
// 一行里是状态码加一句短话（request_mark），详情里是一句话的结论（verdict_*）和各步判定的结果与原因（limiter_*、authz_*）。
import { expect, test } from "@playwright/test";
import { expectClean, shot, start, visit, waitContent } from "./helpers";

const RAW = ["WITHIN_LIMITS", "RATE_LIMITED", "CALLER_BLOCKED", "ALLOW", "DENY", "ACTIVE_ACCOUNT_GRANT", "ACCOUNT_REVOKED", "NO_MATCHING_ALLOWLIST_OPERATION", "OPERATION_BANNED", "UNAUTHENTICATED"];

test("requests: marks and sentences are words; a code the table does not know is shown as it is with a visible mark", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await page.setViewportSize({ width: 1440, height: 900 });
  await visit(s, "/requests?pool=ingress");
  await waitContent(page, "requests");
  const table = page.locator("table.requests");
  await expect(table).toContainText("429 被限流");
  await expect(table).toContainText("403 已封禁");
  await expect(table).toContainText("403 令牌没过");
  await expect(table).toContainText("502 后端出错");
  // 认得的码不再以原样出现在页面上
  const visible = await table.innerText();
  for (const raw of RAW) expect(visible, raw).not.toContain(raw);
  // 不认得的：一句通用的话加原样的码和标记
  const unknown = table.getByRole("row", { name: /new-code-caller|BRAND_NEW_REASON/ });
  await expect(unknown).toContainText("403 被拦下");
  await expect(unknown).toContainText("BRAND_NEW_REASON");
  await expect(unknown.getByText("未收录")).toBeVisible();
  await expect(table.getByText("未收录")).toHaveCount(1);
  // 详情里：每一步的结果与原因是话，不认得的原因码带标记
  const detail = page.getByRole("complementary", { name: "请求详情" });
  await unknown.locator(".req-pick").click();
  await expect(detail.locator('[data-step="decision-0"]')).toContainText("限流检查：拒绝");
  await expect(detail.locator('[data-step="decision-0"]').getByText("未收录")).toBeVisible();
  await expect(detail.locator(".verdict")).toContainText("被拦下：准入检查拒绝了请求");
  await expect(detail.locator(".verdict").getByText("未收录")).toBeVisible();
  await page.getByRole("row", { name: /myshop-0193/ }).first().locator(".req-pick").click();
  const ok = await detail.innerText();
  for (const raw of RAW) expect(ok, raw).not.toContain(raw);
  await expect(detail.locator('[data-step="decision-0"]')).toContainText("放行");
  await expect(detail.locator('[data-step="decision-0"]')).toContainText("在额度之内");
  await expect(page.locator('[data-step="decision-0"] [title="WITHIN_LIMITS"]')).toBeVisible(); // 原始的码在 title 里
  await shot(page, "requests-codes", "light", 1440, "normal");
  await expectClean(s);
});

test("requests on an egress pool: the rows are the ones gateway-authz and the gateway really write, and their codes are words", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await page.setViewportSize({ width: 1440, height: 900 });
  await visit(s, "/requests?pool=wanbexpress");
  await waitContent(page, "requests");
  const table = page.locator("table.requests");
  await expect(table.locator("tbody tr[data-row-index]")).toHaveCount(5);
  await expect(table).toContainText("账户已停用");
  await expect(table).toContainText("不在操作清单");
  await expect(table).toContainText("操作已停用");
  await expect(table.getByText("未收录")).toHaveCount(0);
  const visible = await table.innerText();
  for (const raw of RAW) expect(visible, raw).not.toContain(raw);
  const detail = page.getByRole("complementary", { name: "请求详情" });
  const sentences: [RegExp, string, string][] = [
    [/账户已停用/, "出站被拒绝：账户已被停用。", "账户已被停用"],
    [/不在操作清单/, "出站被拒绝：请求不在登记的操作清单里。", "请求不在登记的操作清单里"],
    [/操作已停用/, "出站被拒绝：这个操作已被停用。", "这个操作已被停用"],
  ];
  for (const [row, verdict, step] of sentences) {
    await page.getByRole("row", { name: row }).locator(".req-pick").click();
    await expect(detail.locator(".verdict")).toContainText(verdict);
    await expect(detail.locator('[data-step="decision-0"]')).toContainText(step);
    await expect(detail.getByText("未收录")).toHaveCount(0);
    const text = await detail.innerText();
    for (const raw of RAW) expect(text, raw).not.toContain(raw);
  }
  await expectClean(s);
});
