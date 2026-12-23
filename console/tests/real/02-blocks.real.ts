// 封禁：新增（选到期预设）、列表、修改记录里这一次封禁只有一条且带着限流服务那边的记录（对合并规则的真检验）、
// 重复封禁得到「已经有了」、解封之后修改记录多一条。限流服务是真的：封上之后它真的拒绝，修改记录里的限流服务记录是它自己写的 changes.jsonl。
import { expect, test } from "@playwright/test";
import { apiGet, begin, eventsWith, expectClean, fileText, jsonLines, REASON, traffic, visit, waitContent } from "./support";

const BLOCKS = "/limits?pool=ingress&tab=blocks";

test("add a block with the 24 hour preset: it shows in the list, the real limiter refuses at once, the history has ONE event carrying the limiter's own record", async ({ page, context, request }) => {
  const s = await begin(page, context);
  await visit(s, BLOCKS);
  await waitContent(page, "limits-blocks");
  await expect(page.getByText("ingress 上没有封禁。")).toBeVisible();
  await page.getByLabel("调用方的 id").fill("real-blk-1");
  await page.getByRole("group", { name: "多久之后自动解封" }).getByRole("radio", { name: "24 小时" }).check();
  await page.getByLabel(REASON).fill("real: abuse in ticket 4411");
  const before = Date.now();
  await page.getByRole("button", { name: "封禁…" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "确认封禁" }).click();
  await expect(page.getByText("已封禁调用方 real-blk-1")).toBeVisible();

  // 列表
  const row = page.getByRole("row", { name: /real-blk-1/ });
  await expect(row).toContainText("所有后端");
  await expect(row).toContainText("拦截中");
  await expect(row).toContainText("real: abuse in ticket 4411");
  // 限流服务记的是令牌里的 sub，不是请求里写的；页面显示名单里的名字，编号在提示里
  await expect(row.locator("[data-person]")).toHaveText("操作员甲");
  await expect(row.locator("[data-person]")).toHaveAttribute("title", "操作员甲，编号 op-alice");
  await expect(row).toContainText(/2[34] 小时/); // 24 小时后到期
  const listed = (await apiGet(request, "/blocks?pool=ingress")).body.blocks;
  expect(listed).toHaveLength(1);
  expect(Math.abs(new Date(listed[0].expires_at).getTime() - (before + 24 * 3600_000))).toBeLessThan(60_000);

  // 真的限流服务：这个调用方被拒（403 CALLER_BLOCKED），别人不受影响
  const [blocked, other] = await traffic(request, [{ subject: "real-blk-1", backend: "orders", route: "orders-get" }, { subject: "someone-else", backend: "inventory", route: "inv-get" }]);
  expect(blocked.status).toBe(403);
  expect(blocked.reason).toBe("CALLER_BLOCKED");
  expect(other.status).toBe(200);

  // 修改记录：这一次封禁只有一条事件，控制台与限流服务各一条记录合在一起
  const events = await eventsWith(request, "real: abuse in ticket 4411");
  expect(events, "one event for one block").toHaveLength(1);
  const ev = events[0];
  expect(ev.console_record, "console record").toBeTruthy();
  expect(ev.limiter_record, "limiter record").toBeTruthy();
  expect(ev.operation).toBe("block.add");
  // 两份原始记录都在：控制台的审计行与限流服务自己写的 changes.jsonl 行，条数对得上
  const consoleLines = (await jsonLines(request, "console-audit")).filter((l) => JSON.stringify(l).includes("real: abuse in ticket 4411"));
  const limiterLines = (await jsonLines(request, "changes")).filter((l) => JSON.stringify(l).includes("real: abuse in ticket 4411"));
  expect(consoleLines).toHaveLength(1);
  expect(limiterLines).toHaveLength(1);
  const all = (await apiGet(request, "/changes?limit=200")).body;
  expect(all.records.filter((r: any) => JSON.stringify(r).includes("real: abuse in ticket 4411"))).toHaveLength(2); // 平的记录两条，事件一条

  // 页面上也只有一行
  await page.goto("/ops/#/changes");
  await waitContent(page, "changes");
  const line = page.locator("tr.event", { hasText: "real: abuse in ticket 4411" });
  await expect(line).toHaveCount(1);
  await expect(line).toContainText("封禁了调用方 real-blk-1（所有后端，");
  await expect(line).toContainText("后自动解封）");
  await expect(line).not.toContainText("不是经控制台改的");
  await expect(line).not.toContainText("没有执行");
  await expectClean(s);
});

test("a block that already exists: 'already there' in words, no second history event", async ({ page, context, request }) => {
  const s = await begin(page, context);
  await visit(s, BLOCKS);
  await waitContent(page, "limits-blocks");
  const before = (await eventsWith(request, "real-blk-1")).length;
  await page.getByLabel("调用方的 id").fill("real-blk-1");
  await page.getByLabel(REASON).fill("real: block again");
  await page.getByRole("button", { name: "封禁…" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "确认封禁" }).click();
  await expect(page.getByRole("alert").filter({ hasText: "已经有了" })).toContainText("这个对象已经被封了");
  // 没改成的那一次在修改记录里写成「没有执行」，而且只有控制台一侧的记录（限流服务没有改）
  const events = await eventsWith(request, "real: block again");
  expect(events).toHaveLength(1);
  expect(events[0].result).not.toBe("ok");
  expect(events[0].limiter_record ?? null).toBeNull();
  expect((await eventsWith(request, "real-blk-1")).length).toBe(before + 1);
  await page.goto("/ops/#/changes");
  await waitContent(page, "changes");
  const line = page.locator("tr.event", { hasText: "real: block again" });
  await expect(line).toContainText("没有执行：这个对象已经被封了");
  await expectClean(s, { networkNoise: true });
});

test("a tenant block for one backend with no expiry, then lift both: the history has one event per change", async ({ page, context, request }) => {
  const s = await begin(page, context);
  await visit(s, BLOCKS);
  await waitContent(page, "limits-blocks");
  await page.getByRole("radio", { name: "租户" }).check();
  await page.getByLabel("租户的 id").fill("real-tenant-9");
  await page.getByLabel("范围").selectOption("one");
  await page.getByLabel("后端的名字").fill("orders");
  await expect(page.getByRole("radio", { name: "不自动解封" })).toBeChecked();
  await page.getByLabel(REASON).fill("real: tenant block");
  await page.getByRole("button", { name: "封禁…" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "确认封禁" }).click();
  await expect(page.getByText("已封禁租户 real-tenant-9")).toBeVisible();
  const [onOrders, onInventory] = await traffic(request, [
    { subject: "anyone", tenant: "real-tenant-9", backend: "orders", route: "orders-get" },
    { subject: "anyone", tenant: "real-tenant-9", backend: "inventory", route: "inv-get" },
  ]);
  expect(onOrders.status).toBe(403);
  expect(onInventory.status).toBe(200);
  expect(await eventsWith(request, "real: tenant block")).toHaveLength(1);

  // 解封两个：每一次一个确认框，理由写进修改记录
  for (const [who, word, reason] of [["real-tenant-9", "租户", "real: lift tenant"], ["real-blk-1", "调用方", "real: lift caller"]] as const) {
    await page.getByRole("row", { name: new RegExp(who) }).getByRole("button", { name: "解封…" }).click();
    const dialog = page.getByRole("dialog");
    await dialog.getByLabel(REASON).fill(reason);
    await dialog.getByRole("button", { name: "确认解封" }).click();
    await expect(page.getByText(`已解封${word} ${who}，`)).toBeVisible();
    const events = await eventsWith(request, reason);
    expect(events, reason).toHaveLength(1);
    expect(events[0].console_record).toBeTruthy();
    expect(events[0].limiter_record).toBeTruthy();
    expect(events[0].operation).toBe("block.remove");
  }
  await expect(page.getByText("ingress 上没有封禁。")).toBeVisible();
  expect((await traffic(request, [{ subject: "real-blk-1", backend: "orders", route: "orders-get" }]))[0].status).toBe(200);
  expect(JSON.parse(await fileText(request, "blocks")).entries).toHaveLength(0);

  await page.goto("/ops/#/changes");
  await waitContent(page, "changes");
  await expect(page.locator("tr.event", { hasText: "real: lift caller" })).toContainText("解封了调用方 real-blk-1");
  await expect(page.locator("tr.event[data-operation=\"block.add\"]", { hasText: "real: tenant block" })).toContainText("封禁了租户 real-tenant-9（只封后端 orders，不自动解封）");
  await expectClean(s);
});
