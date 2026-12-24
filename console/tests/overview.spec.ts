// 总览：「需要处理」每一项一行（级别、标题、后果、去处），十九种各有话；池表；没有占位。
import { expect, test } from "@playwright/test";
import { expectClean, lowContrastText, noHorizontalOverflow, shot, shotViewport, smallTargets, start, visit, waitContent } from "./helpers";

const KINDS = [
  "keeper_down", "keeper_stalled", "keeper_look_failing", "pool_not_whole", "pool_not_confirmed", "pool_restart_pending", "pool_brought_back",
  "pool_snapshot_put_back", "keeper_stale", "upstream_unfollowed", "tended_service_down", "certificate_expiring", "certificates_unreadable",
  "limiter_unreachable", "limiter_limits_load_failed", "blocks_stale", "log_collection_down", "backend_errors", "docs_stale",
];

test("normal: each item is one row with a level mark, a title, a consequence and a place to go", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/overview");
  await waitContent(page, "overview");
  const rows = page.locator("li.attn");
  await expect(rows).toHaveCount(4);
  // 要处理在前
  await expect(rows.nth(0)).toHaveAttribute("data-kind", "certificate_expiring");
  await expect(rows.nth(0).locator(".badge")).toHaveText(/要处理/);
  await expect(rows.nth(0)).toContainText("ingress 的 gateway-limiter.crt 5 天后到期");
  // 入口池没有 gateway-authz；后果是限流服务的服务端证书的
  await expect(rows.nth(0).locator(".attn-consequence")).toHaveText(/^限流服务的服务端证书/);
  await expect(rows.nth(0)).not.toContainText("出站请求");
  await expect(rows.nth(0).getByRole("link", { name: "看这个池" })).toHaveAttribute("href", "#/pool?pool=ingress");
  // 几张一起：一张一行，文件名、几天后到期、后果；没有后果话的只写到期
  const watchCert = page.locator('li.attn[data-kind="certificate_expiring"]').nth(1);
  await expect(watchCert).toContainText("wanbexpress 有 2 张证书快到期");
  await expect(watchCert.locator(".attn-list-items li")).toHaveCount(2);
  await expect(watchCert.locator(".attn-list-items li").nth(1)).toContainText("gateway.crt：21 天后到期。网关向");
  await expect(watchCert.locator(".attn-detail")).toHaveCount(0);
  // 封禁超过 7 天：去封禁标签
  await expect(page.locator('li.attn[data-kind="blocks_stale"]').getByRole("link", { name: "看封禁" })).toHaveAttribute("href", "#/limits?pool=ingress&tab=blocks");
  // 「从…起」
  await expect(page.locator('li.attn[data-kind="pool_brought_back"]')).toContainText(/从 \d{4}-\d\d-\d\d .* 起/);
  // 没有占位和示例数据（流量数字有了：见 overviewstats.spec.ts）
  for (const word of ["错误率", "敬请期待", "示例数据"]) await expect(page.getByText(word)).toHaveCount(0);
  await expectClean(s);
});

test("normal: the pool table has a row per pool with state, release, nearest certificate, limiter", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/overview?view=table");
  await waitContent(page, "overview");
  const row = (n: string) => page.locator("section[aria-labelledby=pools-h]").getByRole("row", { name: new RegExp(`^${n}`) });
  await expect(row("ingress")).toContainText("要处理");
  await expect(row("ingress")).toContainText("#21");
  await expect(row("ingress")).toContainText("gateway-limiter.crt");
  await expect(row("ingress")).toContainText("5 天");
  await expect(row("ingress")).toContainText("3 条规则");
  await expect(row("ingress").getByRole("link", { name: "3 条封禁生效中" })).toHaveAttribute("href", "#/limits?pool=ingress&tab=blocks");
  await expect(row("wanbexpress")).toContainText("要留意");
  await expect(row("wanbexpress")).toContainText("#12");
  await expect(row("wanbexpress")).toContainText("21 天");
  await expect(row("sfintl")).toContainText("要留意");
  // 点池名去池页
  await expect(row("sfintl").getByRole("link", { name: "sfintl" })).toHaveAttribute("href", "#/pool?pool=sfintl");
  // 数据到什么时候为止
  await expect(page.getByText(/数据读于 \d{4}-/)).toBeVisible();
  // 旧总览里每个池的卡片（看守的各项、证书表、限流服务）搬到了池页
  await expect(page.getByRole("heading", { name: "证书" })).toHaveCount(0);
  await expect(page.getByText("守护程序的状态")).toHaveCount(0);
});

test("empty and quiet: a positive sentence, not an empty box", async ({ page, context }) => {
  const s = await start(page, context, "empty");
  await visit(s, "/overview");
  await waitContent(page, "overview");
  await expect(page.getByText("现在没有需要处理的事。")).toBeVisible();
  await expect(page.locator("li.attn")).toHaveCount(0);
  await expectClean(s);
});

test("all nineteen kinds each render a title and a consequence, none shows as the raw kind", async ({ page, context }) => {
  const s = await start(page, context, "allAttention");
  await page.setViewportSize({ width: 1440, height: 900 });
  await visit(s, "/overview");
  await waitContent(page, "overview");
  for (const kind of KINDS) {
    const row = page.locator(`li.attn[data-kind="${kind}"]`);
    await expect(row, kind).toHaveCount(1);
    expect((await row.locator(".attn-title").innerText()).trim().length, `${kind} title`).toBeGreaterThan(8);
    if (kind === "certificate_expiring") await expect(row.locator(".attn-list-items li")).toHaveCount(3); // 几张一起：一张一行
    else expect((await row.locator(".attn-consequence").innerText()).trim().length, `${kind} consequence`).toBeGreaterThan(8);
    await expect(row.getByRole("link")).toHaveCount(1);
  }
  await expect(page.locator("li.attn")).toHaveCount(19);
  // 一个原始的 kind 名也没有出现在页面上
  const text = await page.locator("main").innerText();
  for (const kind of KINDS) expect(text, `raw kind ${kind} on the page`).not.toContain(kind);
  // 要处理的在前
  const levels = await page.locator("li.attn .badge").allInnerTexts();
  const firstWatch = levels.findIndex((l) => l.includes("要留意"));
  expect(levels.slice(firstWatch).every((l) => l.includes("要留意"))).toBe(true);
  // 「至少从」：控制台手里最早的样本
  await expect(page.locator('li.attn[data-kind="keeper_down"]')).toContainText("至少从");
  await expect(page.locator('li.attn[data-kind="keeper_stalled"]')).not.toContainText("从 ");
  // 核实过的后果
  await expect(page.locator('li.attn[data-kind="keeper_down"]')).toContainText("池里的容器停了没有谁拉起来，配置被改了也没有谁发现");
  await expect(page.locator('li.attn[data-kind="pool_not_whole"]')).toContainText("网关没在跑时请求得到 502");
  await expect(page.locator('li.attn[data-kind="pool_restart_pending"]')).toContainText("重启会中断这个池，什么时候做由人定");
  await expect(page.locator('li.attn[data-kind="tended_service_down"]')).toContainText("限流服务没在跑，经这个池的请求会被拒绝（503）");
  await expect(page.locator('li.attn[data-kind="certificate_expiring"] .attn-list-items li').first()).toContainText("gateway-limiter.crt：5 天后到期。限流服务的服务端证书");
  await expect(page.locator('li.attn[data-kind="certificate_expiring"]')).toContainText("gateway.crt：5 天后到期。网关向 gateway-authz");
  await expect(page.locator('li.attn[data-kind="certificate_expiring"]')).toContainText("publisher.crt：12 天后到期"); // 没核实后果的只写到期
  await shot(page, "overview", "light", 1440, "allAttention");
  await shotViewport(page, "overview", "light", 1440, "allAttention");
  await noHorizontalOverflow(page);
  expect(await smallTargets(page)).toEqual([]);
  expect(await lowContrastText(page)).toEqual([]);
  await expectClean(s);
  await page.setViewportSize({ width: 390, height: 900 });
  await noHorizontalOverflow(page);
  await shot(page, "overview", "light", 390, "allAttention");
  await page.emulateMedia({ colorScheme: "dark" });
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.waitForTimeout(400); // 换色的过渡走完再量
  expect(await lowContrastText(page)).toEqual([]);
  await shot(page, "overview", "dark", 1440, "allAttention");
});
