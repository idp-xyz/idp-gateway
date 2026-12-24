// 导出：请求页一页一页读到底（有上限、能停、读到一半出错不存半份），修改记录存的是筛过的全部。
import fs from "node:fs";
import { expect, test, type Download, type Page } from "@playwright/test";
import { expectClean, log, start, visit, waitContent, type Scenario } from "./helpers";

async function open(page: Page, context: Parameters<typeof start>[1], scenario: Scenario, hash: string, id: "requests" | "changes") {
  const s = await start(page, context, scenario);
  await visit(s, hash);
  await waitContent(page, id);
  return s;
}
const lines = async (d: Download) => fs.readFileSync((await d.path())!, "utf8").replace("\ufeff", "").trim().split("\r\n");
const button = (page: Page) => page.getByRole("button", { name: "导出 CSV" });

test("requests: all that match, not just the page on the screen, with the conditions of the page", async ({ page, context }) => {
  const s = await open(page, context, "many", "/requests?pool=ingress&range=24h", "requests");
  const [file] = await Promise.all([page.waitForEvent("download"), button(page).click()]);
  expect(file.suggestedFilename()).toMatch(/^请求-ingress-\d{8}-\d{4}\.csv$/);
  const all = await lines(file);
  expect(all[0]).toMatch(/^时间（UTC\+08:00）,方法,路径,状态码,结果,调用方,调用方的编号,租户,后端,路由,耗时毫秒,准入编号,trace id$/);
  expect(all).toHaveLength(401);
  expect(new Set(all).size).toBe(401); // 翻页没有重复
  await expect(page.getByText("已导出 400 条。")).toBeVisible();
  const reads = (await log(s)).filter((r) => r.path === "/v1/requests" && r.query.page_size === "200");
  expect(reads.map((r) => !!r.query.cursor)).toEqual([false, true]);
  await page.getByRole("button", { name: /^后端出错/ }).click();
  await expect(page.locator("table.requests tbody tr[data-row-index]").first()).toContainText("502");
  const [bad] = await Promise.all([page.waitForEvent("download"), button(page).click()]);
  const some = await lines(bad);
  expect(some.length).toBeGreaterThan(2);
  expect(some.slice(1).every((l) => l.includes(",502,"))).toBe(true);
  await expectClean(s);
});

test("requests: stops at the limit and says so; can be stopped; a failure half way saves nothing", async ({ page, context }) => {
  await open(page, context, "normal", "/requests?pool=ingress&range=24h", "requests");
  let calls = 0;
  let mode: "endless" | "hang" | "fail" = "endless";
  await context.route("**/ops/v1/requests?*page_size=200*", async (route) => {
    calls++;
    if (mode === "hang" && calls > 2) return; // 不答：停在这里
    if (mode === "fail" && calls > 2) return route.fulfill({ status: 502, json: { error: "downstream_unreachable" } });
    const one = { at: "2026-12-09T10:00:00Z", class: "ok", forwarded: "yes", duration_ms: 3, trace_id: null, gateway: { source: "agentgateway", ts: "2026-12-09T10:00:00Z", method: "GET", path: "/x", status: 200 }, decisions: [] };
    await route.fulfill({ json: { requests: Array.from({ length: 200 }, () => one), truncated: true, missing_days: ["2026-12-08"], scan_limit_reached: false, scanned_lines: 200, next_cursor: `c${calls}` } });
  });
  const [file] = await Promise.all([page.waitForEvent("download"), button(page).click()]);
  expect(await lines(file)).toHaveLength(10_001);
  expect(calls).toBe(50);
  await expect(page.getByText(/已导出 10,000 条，只到这里：一次最多这么多/)).toBeVisible();
  await expect(page.getByText(/2026-12-08（UTC）没有日志/)).toBeVisible();

  let saved = 0;
  page.on("download", () => saved++);
  mode = "hang";
  calls = 0;
  await button(page).click();
  await expect(page.getByText("已读到 400 条")).toBeVisible();
  await page.getByRole("button", { name: "停止导出" }).click();
  await expect(page.getByText("已停止，没有存文件。")).toBeVisible();
  mode = "fail";
  calls = 0;
  await button(page).click();
  await expect(page.getByRole("alert")).toContainText("读不到要导出的请求");
  expect(saved).toBe(0);
});

test("requests: nothing to export, no button", async ({ page, context }) => {
  await open(page, context, "empty", "/requests?pool=ingress&range=24h", "requests");
  await expect(button(page)).toHaveCount(0);
});

test("changes: what the filters leave, all pages, in words", async ({ page, context }) => {
  const s = await open(page, context, "many", "/changes", "changes");
  await expect(button(page)).toBeEnabled();
  const [file] = await Promise.all([page.waitForEvent("download"), button(page).click()]);
  expect(file.suggestedFilename()).toMatch(/^修改记录-\d{8}-\d{4}\.csv$/);
  const all = await lines(file);
  expect(all[0]).toBe("时间（UTC+08:00）,谁,谁的编号,池,改了什么,对象的编号,改之前,改之后,理由,结果,经控制台");
  expect(all.length).toBeGreaterThan(500);
  await page.getByLabel("搜索", { exact: true }).fill("第 7 件");
  await expect(page.locator("table .event-main")).toHaveCount(2); // 列头和一行
  const [one] = await Promise.all([page.waitForEvent("download"), button(page).click()]);
  expect((await lines(one)).length).toBe(2);
  await expectClean(s);
});
