// 池页对着真进程（ADR-0032 工作包 5 的页面）：真的历史里的路由和差别显示在页面上，页面上没有内部码。
// 数据：架子里万邦池的历史是真历史适配器写的四条（1 发布、2 去掉 whoami 并改超时、3 没有生效、4 回滚到 1），快照是真编译器编的。
// 放在 09 之前（文件名 08c）：09 最后把口停了。
import { expect, test } from "@playwright/test";
import { apiGet, begin, expectClean, visit, waitContent } from "./support";

const INTERNAL = ["SUPERSEDED", "FAILED", "ACTIVE", "OVERTAKEN", "history_unavailable", "downstream_error", "release_not_found"];

test("ingress: the real history's routes and a difference, in words, with no internal codes", async ({ page, context }) => {
  const s = await begin(page, context, "operator");
  await visit(s, "/pool?pool=ingress");
  await expect(page.getByRole("heading", { name: "逐项检查" })).toBeVisible();
  const routes = page.locator("[data-block=routes]");
  // 真的入口快照：#2 去掉了最后一条路由，所以现在在用的是 #2，6 个业务路由对应的 8 条（多方法的路由是几条）
  await expect(routes.locator("tbody tr").first()).toBeVisible();
  const rows = await routes.locator("tbody tr").count();
  expect(rows).toBeGreaterThanOrEqual(5);
  await expect(routes).toContainText("模板");
  await expect(routes).toContainText("变量名没有记在快照里");
  await expect(routes.locator("tbody")).toContainText("{*}");
  // 看守读的是这个池的真历史，指标是真的 telemetry 写的：前 12 位对完整的 64 位，页面写「一致」，不是红色的不一致（2026-12-16 宿主机上看到的假警报）
  await expect(routes.locator("[data-snapshot=match]")).toContainText("一致");
  await expect(page.locator("[data-snapshot=mismatch]")).toHaveCount(0);
  const history = page.locator("[data-block=history]");
  await expect(history.locator("tbody tr[data-release]")).toHaveCount(2);
  await expect(history.locator('tr[data-release="2"]')).toContainText("retire the items route");
  await history.locator('tr[data-release="2"]').locator("button[aria-expanded]").click();
  const removed = history.locator("[data-kind=removed]");
  await expect(removed).toBeVisible();
  await expect(history.locator("[data-diff=compared]")).toContainText("与前一条生效的发布 #1 比");
  await history.locator('tr[data-release="1"]').locator("button[aria-expanded]").click();
  await expect(history.locator("[data-diff=first]")).toContainText("这是第一条");
  const text = await page.locator("main").innerText();
  for (const code of INTERNAL) expect(text, code).not.toContain(code);
  await expectClean(s);
});

test("a pool without a Fabric status port says that its Fabric status is not connected", async ({ page, context }) => {
  const s = await begin(page, context, "viewer");
  await visit(s, "/pool?pool=ingress");
  await waitContent(page, "pool");
  await expect(page.locator("[data-block=fabric] [data-fabric=none]")).toContainText("控制台没有接上这个池的 Fabric 状态。");
  await expect(page.locator("[data-block=history] tbody tr[data-release]")).toHaveCount(2);
});

test("wanbexpress: the real Fabric port has received nothing yet, three releases are Fabric's and the rollback is a person's", async ({ page, context }) => {
  const s = await begin(page, context, "operator");
  await visit(s, "/pool?pool=wanbexpress");
  await waitContent(page, "pool");
  const fabric = page.locator("[data-block=fabric]");
  await expect(fabric.locator("[data-fabric=connected]")).toContainText("已连接");
  await expect(fabric.locator("[data-fabric=idle]")).toContainText("还没有收到过发布");
  const history = page.locator("[data-block=history]");
  await expect(history.locator("tbody tr[data-release]")).toHaveCount(4);
  await expect(history.locator("tbody").getByText("Fabric 发布")).toHaveCount(3);
  await expect(history.locator('tr[data-release="4"]')).toContainText("回滚到 #1");
  await expect(history.locator('tr[data-release="4"]')).toContainText("back to 1");
  await expect(history.locator('tr[data-release="3"]')).toContainText("没有生效");
  await history.locator('tr[data-release="3"]').locator("button[aria-expanded]").click();
  await expect(history.locator("tr.detail-row")).toContainText("没有生效的原因：the gateway did not take it");
  await expect(history.locator("[data-kind=changed]")).toContainText("wanbexpress-parcels-get");
  await expect(history.locator("[data-kind=changed]")).toContainText("路径：/providers/wanbexpress/v1/parcels 改成 /providers/wanbexpress/v1/parcels/lookup");
  const text = await page.locator("main").innerText();
  for (const code of INTERNAL) expect(text, code).not.toContain(code);
  await expectClean(s);
});

test("the two shapes of a snapshot are the host's: the real keeper's metrics give 12 hex characters, the real history 64, one the prefix of the other", async ({ request }) => {
  for (const pool of ["ingress", "wanbexpress"]) {
    const overview = await apiGet(request, "/overview");
    const keeper = overview.body.pools.find((p: { name: string }) => p.name === pool).keeper.release;
    expect(keeper.snapshot, `${pool} keeper`).toMatch(/^[0-9a-f]{12}$/);
    expect(keeper.id, `${pool} keeper id`).toMatch(/^[1-9][0-9]*$/);
    const list = await apiGet(request, `/pools/releases?pool=${pool}`);
    const current = list.body.releases.find((r: { current: boolean }) => r.current);
    expect(current.snapshot_id, pool).toMatch(/^[0-9a-f]{64}$/);
    expect(current.snapshot, pool).toBe(current.snapshot_id.slice(0, 12));
    expect(String(current.number), pool).toBe(keeper.id);
    expect(current.snapshot_id.startsWith(keeper.snapshot), pool).toBe(true);
  }
});
