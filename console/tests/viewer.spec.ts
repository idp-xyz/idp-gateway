// 查看者：页面里没有任何写的控件（不是灰掉，是没有）；直接发写请求也被拒绝。
import { expect, test } from "@playwright/test";
import { PAGES, expectClean, posts, start, visit, waitContent } from "./helpers";

const READ_ONLY_BUTTONS = /^(查询|查询中…|立即刷新|重试|详情|收起|复制.+|技术细节)$/;
const READ_ONLY_FORMS = ["请求筛选", "修改记录筛选", "审计筛选"];

for (const p of PAGES) {
  test(`viewer: ${p.id} has the read-only notice and no write control`, async ({ page, context }) => {
    const s = await start(page, context, "viewer");
    await visit(s, p.hash);
    await waitContent(page, p.id);

    await expect(page.getByRole("status").filter({ hasText: "你是查看者" })).toBeVisible();
    await expect(page.locator(".side-user")).toContainText("查看者");

    // 每一个按钮都是读的：名字都在白名单里
    const names = await page.getByRole("button").evaluateAll((els) => els.map((e) => (e.getAttribute("aria-label") ?? e.textContent ?? "").trim()));
    for (const n of names) expect(n, `button "${n}"`).toMatch(READ_ONLY_BUTTONS);
    // 写的入口一个也没有
    for (const text of ["封禁…", "解封…", "添加规则", "修改…", "删除…", "停用…", "恢复…", "确认", "保存规则…"]) {
      await expect(page.getByRole("button", { name: text }), text).toHaveCount(0);
    }
    await expect(page.getByRole("link", { name: "封禁此调用方" })).toHaveCount(0);
    // 写的入口也不是链接：添加与修改规则的页面入口
    await expect(page.getByRole("link", { name: /^(添加规则|修改…)$/ })).toHaveCount(0);
    // 表单只有筛选条件
    const forms = await page.locator("form").evaluateAll((els) => els.map((e) => e.getAttribute("aria-label")));
    for (const f of forms) expect(READ_ONLY_FORMS, `form ${f}`).toContain(f);
    await expectClean(s);
  });
}

test("viewer: the request table has no 'block this caller' link either", async ({ page, context }) => {
  const s = await start(page, context, "viewer");
  await visit(s, "/requests");
  await waitContent(page, "requests");
  await expect(page.locator("table.requests")).toBeVisible();
  await expect(page.getByRole("link", { name: "封禁此调用方" })).toHaveCount(0);
});

test("viewer: a hand-made write request is refused and does nothing", async ({ page, context }) => {
  const s = await start(page, context, "viewer");
  await visit(s, "/overview");
  await waitContent(page, "overview");
  const status = await page.evaluate(async () => {
    const r = await fetch("/ops/v1/blocks", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ pool: "ingress", kind: "subject", value: "x", reason: "y" }) });
    return r.status;
  });
  expect(status).toBe(403);
  expect(await posts(s)).toHaveLength(1); // 只有这一个手发的，页面自己一个都没发
});
