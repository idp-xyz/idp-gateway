// 额度规则：添加、修改、删除各一次，对着真的限流服务（真的会按新规则拒绝）；修改记录里改规则的那一条有改前改后，
// 写成人话的上限与规则表上的一致；用旧版本再存一次得到「别人刚改过」。
import { expect, test } from "@playwright/test";
import { apiGet, apiPost, begin, eventsWith, expectClean, REASON, traffic, visit, waitContent } from "./support";

const RULES = "/limits?pool=ingress&tab=rules";
const WHO = "real-rule-user";

test("add a rule on the form: the table shows it in words, the real limiter enforces it, one history event", async ({ page, context, request }) => {
  const s = await begin(page, context);
  await visit(s, "/limits/rule?pool=ingress");
  await waitContent(page, "rule-new");
  const form = page.getByRole("form", { name: "添加规则" });
  await form.getByRole("radio", { name: "只管一个调用方" }).check();
  await form.getByLabel("哪个调用方").fill(WHO);
  await form.getByRole("radio", { name: "每分钟" }).check();
  await form.getByLabel("最多几次").fill("2");
  await form.getByLabel(/一下子最多连发几次/).fill("2");
  await form.getByRole("checkbox", { name: /每个调用方/ }).check();
  await form.getByRole("checkbox", { name: /取代「default-per-subject」/ }).check();
  await form.getByLabel("规则的名字").fill("real-rule-1");
  await form.getByLabel(REASON).fill("real: add rule");
  await expect(page.getByRole("status").filter({ hasText: "每分钟 2 次" })).toBeVisible();
  await form.getByRole("button", { name: "保存规则…" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "确认保存" }).click();
  await expect(page.getByText(/规则 real-rule-1 已添加，新版本 \S+，立即生效/)).toBeVisible();

  await page.goto(`/ops/#${RULES}`);
  await waitContent(page, "limits-rules");
  const row = page.getByRole("row", { name: /real-rule-1/ });
  await expect(row).toContainText(WHO);
  await expect(row).toContainText("每分钟 2 次");
  await expect(row).toContainText("最多连发 2 次");
  await expect(row).toContainText("取代“default-per-subject”");

  // 真的限流服务：这个调用方的第三次是 429，别人不受影响
  const results = await traffic(request, [{ subject: WHO, backend: "inventory", route: "inv-get", count: 3 }, { subject: "real-rule-other", backend: "inventory", route: "inv-get", count: 3 }]);
  expect(results.map((r) => r.status)).toEqual([200, 200, 429, 200, 200, 200]);
  expect(results[2].reason).toBe("RATE_LIMITED");

  const events = await eventsWith(request, "real: add rule");
  expect(events).toHaveLength(1);
  expect(events[0].console_record).toBeTruthy();
  expect(events[0].limiter_record).toBeTruthy();
  expect(events[0].operation).toBe("limits.upsert_rule");
  await expectClean(s);
});

test("a rule the real limiter refuses (replaces a rule that counts something else): the reason is beside the form and nothing changed", async ({ page, context, request }) => {
  const s = await begin(page, context);
  await visit(s, "/limits/rule?pool=ingress");
  await waitContent(page, "rule-new");
  const form = page.getByRole("form", { name: "添加规则" });
  await form.getByRole("radio", { name: "只管一个租户" }).check();
  await form.getByLabel("哪个租户").fill("real-tenant-422");
  await form.getByRole("radio", { name: "每分钟" }).check();
  await form.getByLabel("最多几次").fill("10");
  await form.getByRole("checkbox", { name: /每个调用方/ }).check();
  await form.getByRole("checkbox", { name: /每个后端/ }).check();
  await form.getByRole("checkbox", { name: /取代「default-per-subject」/ }).check();
  await form.getByLabel("规则的名字").fill("real-rule-422");
  await form.getByLabel(REASON).fill("real: refused rule");
  await form.getByRole("button", { name: "保存规则…" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "确认保存" }).click();
  await expect(page.getByText(/key_dimensions differ|key_dimensions/).first()).toBeVisible();
  console.log("422 beside the form: " + (await page.getByText(/key_dimensions/).first().innerText()).replace(/\s+/g, " "));
  await expect(form).toBeVisible();
  const refused = await eventsWith(request, "real: refused rule");
  expect(refused).toHaveLength(1);
  expect(refused[0].result).toBe("refused");
  expect((await apiGet(request, "/limits?pool=ingress")).body.rules.find((r: any) => r.id === "real-rule-422")).toBeUndefined();
  await expectClean(s, { networkNoise: true });
});

test("edit the rule: the history event has before and after in words that match the rules table; a stale save says someone else just changed it", async ({ page, context, request }) => {
  const s = await begin(page, context);
  await visit(s, "/limits/rule?pool=ingress&id=real-rule-1");
  await waitContent(page, "rule-edit");
  const form = page.getByRole("form", { name: /修改规则/ });
  await expect(form.getByLabel("规则的名字")).toHaveValue("real-rule-1");
  await expect(form.getByLabel("哪个调用方")).toHaveValue(WHO);
  await expect(form.getByLabel("最多几次")).toHaveValue("2");
  await form.getByLabel("最多几次").fill("4");
  await form.getByLabel(/一下子最多连发几次/).fill("4");

  // 页面打开之后别人改了额度表（直接经控制台写一条别的规则）：页面手里的版本是旧的
  const table = (await apiGet(request, "/limits?pool=ingress")).body;
  const other = await apiPost(request, "/limits/upsert_rule", {
    pool: "ingress", expected_version: table.version, reason: "real: somebody else",
    rule: { id: "real-rule-2", key_dimensions: ["subject"], max_requests: 10, window_seconds: 60, burst: 10, match: { subject: "zzz-someone" } },
  });
  expect(other.status).toBe(200);
  await form.getByLabel(REASON).fill("real: stale edit");
  await form.getByRole("button", { name: "保存规则…" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "确认保存" }).click();
  await expect(page.getByRole("alert").filter({ hasText: "别人刚改过这份额度" })).toContainText(`现在的版本是 ${other.body.version}`);
  await expect(form).toBeVisible(); // 填的留着
  // 没改成的那一次：限流服务没有记录，规则还是 2 次
  const rules = (await apiGet(request, "/limits?pool=ingress")).body.rules;
  expect(rules.find((r: any) => r.id === "real-rule-1").max_requests).toBe(2);
  const stale = await eventsWith(request, "real: stale edit");
  expect(stale).toHaveLength(1);
  expect(stale[0].result).not.toBe("ok");
  expect(stale[0].limiter_record ?? null).toBeNull();

  // 页面重新读过之后再存一次：成功
  await form.getByLabel(REASON).fill("real: edit rule");
  await form.getByRole("button", { name: "保存规则…" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "确认保存" }).click();
  await expect(page.getByText(/规则 real-rule-1 已修改，新版本/)).toBeVisible();

  // 真的限流服务按新规则：这个调用方一分钟里 4 次（上面的计数在改规则时重新开始）
  const results = await traffic(request, [{ subject: WHO, backend: "inventory", route: "inv-get", count: 5 }]);
  expect(results.map((r) => r.status)).toEqual([200, 200, 200, 200, 429]);

  // 修改记录：一条事件，改前改后写成人话，与规则表上的一致
  const events = await eventsWith(request, "real: edit rule");
  expect(events).toHaveLength(1);
  expect(events[0].before).toBeTruthy();
  expect(events[0].after).toBeTruthy();
  await page.goto(`/ops/#${RULES}`);
  await waitContent(page, "limits-rules");
  const tableRow = page.getByRole("row", { name: /real-rule-1/ });
  const rate = (await tableRow.locator("td").nth(2).innerText()).replace(/\s+/g, " ").trim();
  expect(rate).toBe("每分钟 4 次 最多连发 4 次");
  await page.goto("/ops/#/changes");
  await waitContent(page, "changes");
  const line = page.locator("tr.event", { hasText: "real: edit rule" });
  await expect(line).toHaveCount(1);
  await expect(line).toContainText("改了额度规则「real-rule-1」");
  const diff = (await line.locator(".event-diff").innerText()).replace(/\s+/g, " ").trim();
  expect(diff).toBe("每分钟 2 次，最多连发 2 次 → 改成 每分钟 4 次，最多连发 4 次");
  expect(diff.split("→")[1]).toContain(rate.replace(" 最多", "，最多"));
  await expect(line.locator(".event-diff")).not.toContainText("max_requests");
  await expectClean(s, { networkNoise: true });
});

test("delete the rules: a confirm dialog, the real limiter stops enforcing, the history says what the rule was", async ({ page, context, request }) => {
  const s = await begin(page, context);
  await visit(s, RULES);
  await waitContent(page, "limits-rules");
  await page.getByRole("row", { name: /real-rule-1/ }).getByRole("button", { name: "删除…" }).click();
  const dialog = page.getByRole("dialog", { name: /删除规则/ });
  await expect(dialog).toContainText("所有计数会重新开始");
  await dialog.getByLabel(REASON).fill("real: delete rule");
  await dialog.getByRole("button", { name: "确认删除" }).click();
  await expect(page.getByText(/已删除/)).toBeVisible();
  await expect(page.getByRole("row", { name: /real-rule-1/ })).toHaveCount(0);
  const results = await traffic(request, [{ subject: WHO, backend: "inventory", route: "inv-get", count: 5 }]);
  expect(results.every((r) => r.status === 200)).toBe(true);

  const events = await eventsWith(request, "real: delete rule");
  expect(events).toHaveLength(1);
  expect(events[0].operation).toBe("limits.remove_rule");
  expect(events[0].limiter_record).toBeTruthy();
  await page.goto("/ops/#/changes");
  await waitContent(page, "changes");
  const line = page.locator("tr.event", { hasText: "real: delete rule" });
  await expect(line).toContainText("删除了额度规则「real-rule-1」");
  await expect(line).toContainText("删除前：每分钟 4 次，最多连发 4 次");

  // 收拾：real-rule-2 也删掉
  await visit(s, RULES);
  await waitContent(page, "limits-rules");
  await page.getByRole("row", { name: /real-rule-2/ }).getByRole("button", { name: "删除…" }).click();
  await page.getByRole("dialog").getByLabel(REASON).fill("real: delete rule 2");
  await page.getByRole("dialog").getByRole("button", { name: "确认删除" }).click();
  await expect(page.getByRole("row", { name: /real-rule-2/ })).toHaveCount(0);
  await expectClean(s);
});
