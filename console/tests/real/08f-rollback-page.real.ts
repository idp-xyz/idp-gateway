// 池回滚，经页面走一遍（ADR-0032 工作包 6 的页面）：一个操作员在池页上点「回滚到这一版…」，确认框里是真的看守读出的差别，
// 填理由、确认，发布历史里多一条 rollback，修改记录里一件事一条；查看者没有按钮；万邦池（Fabric 发布）没有按钮。
// 接着 08e（它把入口池的历史做成 1、2、3：3 是回滚到 1）；放在 09 之前：09 把口停掉。
import { expect, test } from "@playwright/test";
import { apiGet, begin, eventsWith, expectClean, info, jsonLines, visit, waitContent } from "./support";

const REASON_TEXT = "real page: take the items route back";
const reasonField = /^理由/;

test("an operator rolls back through the page: the difference comes from the real history, the history shows the new row, the console records it once", async ({ page, context, request }) => {
  const s = await begin(page, context, "operator");
  const me = (await info(request)).operator_sub;
  await visit(s, "/pool?pool=ingress");
  await waitContent(page, "pool");
  const history = page.locator("[data-block=history]");
  await expect(history.locator("tbody tr[data-release]")).toHaveCount(3);
  // 3（在用，是回滚到 1 的那一条）没有按钮；1 与它是同一份快照，也没有；只有 2 有
  await expect(history.locator('tr[data-release="3"]').getByRole("button", { name: /回滚到这一版/ })).toHaveCount(0);
  await expect(history.getByRole("button", { name: /回滚到这一版/ })).toHaveCount(1);
  await expect(page.locator("[data-rollback-note=ready]")).toBeVisible();

  await history.locator('tr[data-release="2"]').getByRole("button", { name: /回滚到这一版/ }).click();
  const dialog = page.getByRole("dialog");
  await expect(dialog.getByRole("heading", { name: "回滚到 #2" })).toBeVisible();
  // 现在在用的是 3（它的快照就是 1 的，多一条路由）；回到 2 要删掉这一条
  await expect(dialog.locator("[data-rollback=releases]")).toContainText("#3");
  await expect(dialog.locator("[data-rollback=releases]")).toContainText("retire the items route");
  const diff = (await apiGet(request, "/pools/release-diff?pool=ingress&release=2&against=3")).body;
  expect(diff.diff.removed).toHaveLength(1);
  expect(diff.diff.added).toEqual([]);
  await expect(dialog.locator("[data-rollback-diff=compared]")).toContainText("删掉 1 条");
  await expect(dialog.locator("[data-kind=removed] li")).toContainText(diff.diff.removed[0].name);
  await expect(dialog).toContainText("网关不会重启");
  await dialog.getByLabel(reasonField).fill(REASON_TEXT);
  await dialog.getByRole("button", { name: "确认回滚" }).click();

  const outcome = page.locator("[data-rollback-outcome=done]");
  await expect(outcome).toContainText("已回滚到 #2");
  await expect(outcome).toContainText("新的记录 #4");
  const row = history.locator('tr[data-release="4"]');
  await expect(row).toContainText("回滚到 #2");
  await expect(row).toContainText("生效中");
  await expect(row).toContainText(REASON_TEXT);
  await expect(row.locator("[data-via=console]")).toContainText("经控制台");
  await expect(row).not.toContainText("ops-console");
  await expect(history.locator('tr[data-release="3"]')).toContainText("已被取代");
  const list = (await apiGet(request, "/pools/releases?pool=ingress")).body;
  expect(list.current).toBe(4);
  expect(list.releases[0]).toMatchObject({ number: 4, command: "rollback", rolled_back_to: 2, note: `ops-console (${me}): ${REASON_TEXT}` });
  await expect(page.locator("[data-block=routes]")).toContainText("#4");

  // 控制台的审计与修改记录：一件事一条，页面上读得懂
  const audited = (await jsonLines(request, "console-audit")).filter((l) => l.operation === "pool.rollback" && l.reason === REASON_TEXT);
  expect(audited).toHaveLength(1);
  expect(audited[0]).toMatchObject({ pool: "ingress", target: "2", ref: "4", result: "ok", sub: me, role: "operator" });
  expect(await eventsWith(request, REASON_TEXT)).toHaveLength(1);
  await visit(s, "/changes");
  await waitContent(page, "changes");
  const event = page.locator('.event[data-operation="pool.rollback"]', { hasText: REASON_TEXT });
  await expect(event).toContainText("把池回滚到了发布 #2（发布历史里新的一条是 #4）");
  await expect(event.locator("td", { hasText: REASON_TEXT })).toHaveCount(1); // 理由自成一列
  await expect(event).toContainText("已生效");
  await expectClean(s);
});

test("a viewer sees the history and no rollback button, and the Fabric pool has none for an operator either", async ({ page, context }) => {
  const viewer = await begin(page, context, "viewer");
  await visit(viewer, "/pool?pool=ingress");
  await waitContent(page, "pool");
  await expect(page.locator("[data-block=history] tbody tr[data-release]")).toHaveCount(4);
  await expect(page.getByRole("button", { name: /回滚/ })).toHaveCount(0);
  await expect(page.locator("[data-rollback-note]")).toHaveCount(0);
  await expectClean(viewer);

  await context.addCookies([{ name: "real_user", value: "operator", url: new URL(page.url()).origin }]);
  await visit(viewer, "/pool?pool=wanbexpress");
  await waitContent(page, "pool");
  await expect(page.locator("[data-block=history] tbody tr[data-release]")).toHaveCount(4);
  await expect(page.getByRole("button", { name: /回滚/ })).toHaveCount(0);
  await expect(page.locator("[data-rollback-note=fabric]")).toContainText("回滚在 Fabric 里做");
  await expectClean(viewer);
});
