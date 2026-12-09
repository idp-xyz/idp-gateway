// 出站停用：停用一个账户、恢复；停用一个操作、恢复。gateway-authz 是真的：停用之后它下一个判定就拒绝，恢复之后放行；
// 修改记录里各一条（出站的改动只有控制台这一侧的记录）。
import { expect, test } from "@playwright/test";
import { apiGet, begin, eventsWith, expectClean, fileText, REASON, traffic, visit, waitContent } from "./support";

const EGRESS = "/limits?pool=wanbexpress&tab=egress";

async function stop(page: import("@playwright/test").Page, kind: "account" | "operation", id: string, reason: string) {
  await page.getByRole("button", { name: "停用…" }).click();
  const dialog = page.getByRole("dialog", { name: /停用账户或操作/ });
  if (kind === "operation") await dialog.getByRole("radio", { name: "操作" }).check();
  await dialog.getByLabel(kind === "account" ? "账户 id" : "操作 id").fill(id);
  await dialog.getByLabel(REASON).fill(reason);
  await dialog.getByRole("button", { name: "确认停用" }).click();
  await expect(page.getByText(`已停用${kind === "account" ? "账户" : "操作"} ${id}`)).toBeVisible();
}
async function restore(page: import("@playwright/test").Page, kind: "account" | "operation", id: string, reason: string) {
  await page.getByRole("row", { name: new RegExp(`${kind === "account" ? "账户" : "操作"}.*${id.replace(".", "\\.")}`) }).getByRole("button", { name: "恢复…" }).click();
  const dialog = page.getByRole("dialog", { name: /恢复/ });
  await dialog.getByLabel(REASON).fill(reason);
  await dialog.getByRole("button", { name: "确认恢复" }).click();
  await expect(page.getByText(`已恢复${kind === "account" ? "账户" : "操作"} ${id}`)).toBeVisible();
}

test("stop and restore an account: the real gateway-authz refuses at once and lets it through again; one history event each", async ({ page, context, request }) => {
  const s = await begin(page, context);
  await visit(s, EGRESS);
  await waitContent(page, "limits-egress");
  const call = { pool: "wanbexpress", tenant: "t1", operation: "tracking.get" };
  expect((await traffic(request, [call]))[0].status).toBe(200);

  await stop(page, "account", "acct-1", "real: stop account");
  const [refused] = await traffic(request, [call]);
  expect(refused.status).toBe(403);
  console.log(`revoked account decision: ${refused.status} ${refused.reason}`);
  const other = await traffic(request, [{ ...call, tenant: "t2" }]); // 另一个租户的账户 acct-2 不受影响
  expect(other[0].status).toBe(200);
  const row = page.getByRole("row", { name: /账户.*acct-1/ });
  await expect(row).toContainText("real: stop account");
  await expect(row).toContainText("spiffe://idp.xyz/ops-console");
  expect((await apiGet(request, "/revocations?pool=wanbexpress")).body.revoked_accounts).toHaveLength(1);
  expect(JSON.parse(await fileText(request, "revocations")).revoked_accounts["acct-1"]).toBeTruthy();

  await restore(page, "account", "acct-1", "real: restore account");
  expect((await traffic(request, [call]))[0].status).toBe(200);

  for (const [reason, op] of [["real: stop account", "account.revoke"], ["real: restore account", "account.restore"]]) {
    const events = await eventsWith(request, reason);
    expect(events, reason).toHaveLength(1);
    expect(events[0].operation).toBe(op);
    expect(events[0].target).toBe("acct-1");
    expect(events[0].console_record).toBeTruthy();
    expect(events[0].via_console).toBe(true);
  }
  await page.goto("/ops/#/changes?kind=egress");
  await waitContent(page, "changes");
  await expect(page.locator("li.event", { hasText: "real: stop account" })).toHaveCount(1);
  await expect(page.locator("li.event", { hasText: "real: stop account" })).toContainText("acct-1");
  await expect(page.locator("li.event", { hasText: "real: restore account" })).toHaveCount(1);
  await expectClean(s);
});

test("stop and restore an operation: the real gateway-authz refuses that operation only; one history event each", async ({ page, context, request }) => {
  const s = await begin(page, context);
  await visit(s, EGRESS);
  await waitContent(page, "limits-egress");
  await stop(page, "operation", "tracking.get", "real: stop operation");
  const [banned, cancel] = await traffic(request, [{ pool: "wanbexpress", operation: "tracking.get" }, { pool: "wanbexpress", operation: "order.cancel" }]);
  expect(banned.status).toBe(403);
  console.log(`banned operation decision: ${banned.status} ${banned.reason}`);
  expect(cancel.status).toBe(200);
  expect((await apiGet(request, "/operation-bans?pool=wanbexpress")).body.banned_operations).toHaveLength(1);
  await restore(page, "operation", "tracking.get", "real: restore operation");
  expect((await traffic(request, [{ pool: "wanbexpress", operation: "tracking.get" }]))[0].status).toBe(200);
  for (const [reason, op] of [["real: stop operation", "operation.ban"], ["real: restore operation", "operation.unban"]]) {
    const events = await eventsWith(request, reason);
    expect(events, reason).toHaveLength(1);
    expect(events[0].operation, reason).toBe(op);
    expect(events[0].target).toBe("tracking.get");
  }
  await page.goto("/ops/#/changes?kind=egress");
  await waitContent(page, "changes");
  await expect(page.locator("li.event", { hasText: "real: stop operation" })).toHaveCount(1);
  await expect(page.locator("li.event", { hasText: "real: restore operation" })).toHaveCount(1);
  await expectClean(s);
});

test("an account gateway-authz does not know: the refusal is said in words and the history says it was not done", async ({ page, context, request }) => {
  const s = await begin(page, context);
  await visit(s, EGRESS);
  await waitContent(page, "limits-egress");
  await page.getByRole("button", { name: "停用…" }).click();
  const dialog = page.getByRole("dialog");
  await dialog.getByLabel("账户 id").fill("acct-typo-9");
  await dialog.getByLabel(REASON).fill("real: typo account");
  await dialog.getByRole("button", { name: "确认停用" }).click();
  await expect(page.getByRole("alert")).toBeVisible();
  console.log("typo account alert: " + (await page.getByRole("alert").first().innerText()).replace(/\s+/g, " "));
  const events = await eventsWith(request, "real: typo account");
  expect(events).toHaveLength(1);
  expect(events[0].result).not.toBe("ok");
  await expectClean(s, { networkNoise: true });
});
