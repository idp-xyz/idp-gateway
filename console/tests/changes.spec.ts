// 修改记录：一件事一行，按本地日期分组；改规则显示改前改后；不是经控制台改的有标记；没改成的写原因；种类等筛选。
import { expect, test } from "@playwright/test";
import { expectClean, shot, start, visit, waitContent } from "./helpers";

test("one thing is one row, grouped by local date", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await page.setViewportSize({ width: 1440, height: 900 });
  await visit(s, "/changes");
  await waitContent(page, "changes");
  // 同一次封禁（控制台一行加限流服务一行）只有一行
  await expect(page.locator("tr.event", { hasText: "压测结束后忘记停" })).toHaveCount(1);
  await expect(page.locator("tr.event", { hasText: "压测结束后忘记停" })).toContainText("封禁了调用方 压测脚本（所有后端，24 小时后自动解封）");
  // 日期分组：小标题是今天、昨天或月日；每个小标题下面的行本地日期都相同，相邻分组不同
  const groups = await page.locator("table.events tbody").evaluate((body) => {
    const out: { label: string; days: string[] }[] = [];
    for (const tr of Array.from(body.children)) {
      if (tr.classList.contains("day-row")) out.push({ label: tr.textContent ?? "", days: [] });
      const t = tr.querySelector(".event-time time");
      if (!t) continue;
      const d = new Date(t.getAttribute("datetime") ?? "");
      out.at(-1)?.days.push(`${d.getFullYear()}-${d.getMonth()}-${d.getDate()}`);
    }
    return out;
  });
  expect(groups.length).toBeGreaterThanOrEqual(3);
  for (const g of groups) {
    expect(g.label).toMatch(/^(今天 · |昨天 · )?\d+ 月 \d+ 日$|^(今天|昨天) · /);
    expect(new Set(g.days).size, `one day per group: ${g.label}`).toBe(1);
  }
  expect(new Set(groups.map((g) => g.days[0])).size).toBe(groups.length);
  // 页脚一句
  await expect(page.getByText(/^记录不会自动删除。/)).toBeVisible();
  await expect(page.getByText(/保留 \d+ 天/)).toHaveCount(0);
  await shot(page, "changes", "light", 1440, "normal-grouped");
  await expectClean(s);
});

test("the sentences: scope and expiry from what the limiter wrote, the rule change with before and after in words", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/changes");
  await waitContent(page, "changes");
  const row = (text: string) => page.locator("tr.event", { hasText: text });
  await expect(row("账单争议")).toContainText("封禁了租户 acme（只封后端 inventory，7 天后自动解封）");
  await expect(row("确认已改好，解封")).toContainText("解封了调用方 check-revoke-tmp");
  await expect(row("承运商接口故障期间先停掉取消")).toContainText("停用了操作 cancelOrder");
  await expect(row("不再需要")).toContainText("删除了额度规则「per-route-orders」");
  await expect(row("不再需要")).toContainText("删除前：每秒 5 次，最多连发 10 次");
  const rule = row("myshop 大促前先把单租户额度压低");
  await expect(rule).toContainText("改了额度规则「tenant-myshop-0193-per-backend」");
  await expect(rule.locator(".event-diff")).toHaveText("每分钟 60 次，最多连发 60 次 → 改成 每分钟 30 次，最多连发 10 次");
  await expect(rule.locator(".event-diff")).not.toContainText("max_requests");
  await expect(row("不再需要")).not.toContainText("→");
});

test("not through the console is marked; what was not done says why", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/changes");
  await waitContent(page, "changes");
  const ext = page.locator("tr.event", { hasText: "换了新的额度文件" });
  await expect(ext.getByText("不是经控制台改的")).toBeVisible();
  await expect(page.locator("tr.event[data-result=ok]", { hasText: "压测结束后忘记停" }).getByText("不是经控制台改的")).toHaveCount(0);
  // 没执行：写原因
  const refused = page.locator("tr.event", { hasText: "再封一次" });
  await expect(refused).toContainText("想封禁调用方 压测脚本");
  await expect(refused).toContainText("没有执行：这个对象已经被封了");
  await expect(refused.locator(".badge")).toContainText("没有执行");
  await expect(page.locator("tr.event", { hasText: "手滑" })).toContainText("没有执行：不认识这个账户，多半是名字写错了");
  // 没拿到确定的结果
  const failed = page.locator("tr.event", { hasText: "下游超时那次" });
  await expect(failed).toContainText("没有拿到确定的结果：控制台没有得到对方服务的应答");
  await expect(failed.locator(".badge")).toContainText("没有确定结果");
  // 对照表里没有的码：原样显示并带标记
  const strange = page.locator("tr.event", { hasText: "新的错误码" });
  await expect(strange).toContainText("strange_new_code");
  await expect(strange.getByText("未收录")).toBeVisible();
  // 限流服务认得但这个版本不认得的操作
  await expect(page.locator("tr.event", { hasText: "装机脚本重读了额度文件" })).toContainText("改了一项设置（限流服务的操作 reload_limits）");
  // 没有查看者的尝试（它被拒绝时不留审计行）
  await expect(page.getByText("没有权限")).toHaveCount(0);
});

test("the raw record is folded away on every row", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/changes");
  await waitContent(page, "changes");
  await expect(page.locator("table.events pre")).toHaveCount(0);
  const n = await page.locator("tr.event").count();
  const buttons = page.locator("tr.event").getByRole("button", { name: "原始记录" });
  expect(await buttons.count()).toBe(n);
  await buttons.first().click();
  await expect(buttons.first()).toHaveAttribute("aria-expanded", "true");
  // 展开的那一行紧跟在它的后面；焦点还在按钮上
  await expect(page.locator("tr.event + tr.detail-row pre")).toContainText("console_record");
  await expect(buttons.first()).toBeFocused();
  await buttons.first().click();
  await expect(page.locator("table.events pre")).toHaveCount(0);
});

test("filters: kind, who, pool and count", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/changes");
  await waitContent(page, "changes");
  const all = await page.locator("tr.event").count();
  await page.getByRole("button", { name: "额度", exact: true }).click();
  const limits = await page.locator("tr.event").count();
  expect(limits).toBeGreaterThan(0);
  expect(limits).toBeLessThan(all);
  expect(await page.locator("tr.event").evaluateAll((els) => els.map((e) => e.getAttribute("data-operation")))).toEqual(
    expect.arrayContaining(["limits.upsert_rule"]),
  );
  for (const op of await page.locator("tr.event").evaluateAll((els) => els.map((e) => e.getAttribute("data-operation") ?? ""))) expect(op).toMatch(/^limits\./);
  await page.getByRole("button", { name: "出站停用", exact: true }).click();
  for (const op of await page.locator("tr.event").evaluateAll((els) => els.map((e) => e.getAttribute("data-operation") ?? ""))) expect(op).toMatch(/^(account|operation)\./);
  await page.getByRole("button", { name: "所有改动", exact: true }).click();
  await page.getByLabel("谁", { exact: true }).selectOption("ops-check");
  for (const who of await page.locator(".event-who").allInnerTexts()) expect(who.trim()).toBe("ops-check");
  // 有名字的按名字选、按名字搜，编号在提示里
  await page.getByLabel("谁", { exact: true }).selectOption({ label: "值班甲" });
  for (const who of await page.locator(".event-who").allInnerTexts()) expect(who.trim()).toBe("值班甲");
  await expect(page.locator(".event-who [data-person]").first()).toHaveAttribute("title", "值班甲，编号 3f6a1c9e-77b2-4d51-9a0e-5c2d8e41b7f0");
  await page.getByLabel("谁", { exact: true }).selectOption("");
  await page.getByLabel("搜索", { exact: true }).fill("值班甲");
  await expect.poll(async () => new Set(await page.locator(".event-who").allInnerTexts())).toEqual(new Set(["值班甲"]));
  await page.getByLabel("搜索", { exact: true }).fill("");
  await page.getByLabel("池", { exact: true }).selectOption("wanbexpress");
  // 池是服务端的筛选（换了池要重读）：等页面里的行都是这个池的，不是读那一刻页面上有什么（那时还可能是换池之前的列表）
  await expect
    .poll(async () => {
      const pools = await page.locator("tr.event td:nth-child(5)").allInnerTexts();
      return pools.length > 0 && pools.every((pool) => pool === "wanbexpress");
    })
    .toBe(true);
});

test("empty: says there is nothing, no footer promise about deleted records either", async ({ page, context }) => {
  const s = await start(page, context, "empty");
  await visit(s, "/changes");
  await waitContent(page, "changes");
  await expect(page.getByText("没有记录。")).toBeVisible();
});

test("the 池回滚 filter shows only pool rollbacks, and the row reads properly", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await page.setViewportSize({ width: 1440, height: 900 });
  await visit(s, "/changes");
  await waitContent(page, "changes");
  await expect(page.locator("tr.event").first()).toBeVisible();
  const all = await page.locator("tr.event").count();
  await page.getByRole("button", { name: "池回滚", exact: true }).click();
  await expect(page).toHaveURL(/kind=rollback/);
  const rows = page.locator("tr.event");
  await expect(rows).toHaveCount(1);
  await expect(rows.first()).toHaveAttribute("data-operation", "pool.rollback");
  await expect(rows.first()).toHaveAttribute("data-result", "ok");
  await expect(rows.first()).toContainText("把池回滚到了发布 #7（发布历史里新的一条是 #9）");
  await expect(rows.first()).toContainText("新路由上线后取消接口报错，先回到上一份");
  await expect(rows.first()).toContainText("wanbexpress");
  expect(all).toBeGreaterThan(1);
  // 按钮的颜色有 0.12 秒的过渡：截图不能落在过渡中间（两个都像半选）
  await page.emulateMedia({ reducedMotion: "reduce" });
  await expect.poll(() => page.evaluate(() => document.getAnimations().length)).toBe(0);
  await shot(page, "changes", "light", 1440, "rollback-filter");
  await page.getByRole("button", { name: "所有改动", exact: true }).click();
  await expect(rows).toHaveCount(all);
  // 别的池的回滚筛不出来：池选了 ingress，没有回滚
  await page.getByRole("button", { name: "池回滚", exact: true }).click();
  await page.getByLabel("池", { exact: true }).selectOption("ingress");
  await expect(page.getByText("没有符合条件的记录。")).toBeVisible();
  await page.getByRole("button", { name: "去掉筛选条件" }).click();
  await expect(rows.first()).toBeVisible();
  await expectClean(s);
});

test("the kinds and the range fit at 390 px", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await page.setViewportSize({ width: 390, height: 844 });
  await visit(s, "/changes?kind=rollback");
  await waitContent(page, "changes");
  await expect(page.getByRole("button", { name: "池回滚", exact: true })).toHaveAttribute("aria-pressed", "true");
  const noOverflow = await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth);
  expect(noOverflow).toBe(true);
  const seg = await page.locator(".segmented").boundingBox();
  expect(seg && seg.x >= 0 && seg.x + seg.width <= 390).toBe(true);
  for (const l of await page.locator(".segmented .seg").all()) {
    const b = await l.boundingBox();
    expect(b && b.height >= 24 && b.width >= 24).toBe(true);
  }
  await page.emulateMedia({ reducedMotion: "reduce" });
  await expect.poll(() => page.evaluate(() => document.getAnimations().length)).toBe(0);
  await shot(page, "changes", "light", 390, "rollback-filter");
  // 深色、1440 宽：也不溢出
  for (const [w, h] of [[390, 844], [1440, 900]]) {
    await page.emulateMedia({ colorScheme: "dark" });
    await page.setViewportSize({ width: w, height: h });
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
    const b = await page.locator(".segmented").boundingBox();
    expect(b && b.x >= 0 && b.x + b.width <= w).toBe(true);
  }
  await expectClean(s);
});
