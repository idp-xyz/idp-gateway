// 调用方页（ADR-0032 工作包 4 的页面）对着真的进程：真的名单文件里的名字显示在调用方页、请求页和规则页上，名单里没有的标出来；
// 调用方页的请求数与 /v1/stats 一致；规则页上的用量与读口一致；名单改了、写坏了，页面跟着变、沿用旧的。
// 数据：这里发的一小批真请求（经真的限流服务，日志经真的 gateway-logd 落盘、计数）；名单经控制口写进控制台读的那个文件。
import { expect, test } from "@playwright/test";
import { apiGet, apiPost, begin, control, expectClean, traffic, visit, waitContent } from "./support";

test.describe.configure({ mode: "serial" });

const doc = (generated: string, ...entries: object[]) => JSON.stringify({ version: 1, generated_at: generated, callers: entries });
const entry = (subject: string, name: string, kind = "external") => ({ subject, name, tenant_name: `租户 ${name}`, kind });
const HEAVY = "cp-heavy";
const generated = () => new Date(Date.now() - 3600_000).toISOString().replace(/\.\d+Z$/, "Z");

async function statsItem(request: any, id: string) {
  const r = await apiGet<any>(request, `/stats?pool=ingress&since=${new Date(Date.now() - 24 * 3600_000).toISOString()}&callers=50`);
  expect(r.status).toBe(200);
  return (r.body.callers.items as any[]).find((i) => i.id === id);
}

test("the page shows the real names, marks the one the list lacks, and its numbers are /v1/stats' numbers", async ({ page, context, request }) => {
  test.setTimeout(150_000);
  await control(request, "/callers", { text: doc(generated(), entry(HEAVY, "重度客户"), entry("cp-other", "别的客户", "internal")) });
  await traffic(request, [
    { subject: HEAVY, tenant: "cp-tenant", backend: "cp-backend", route: "cp-get", count: 30, path: "/v1/cp" },
  ]);
  // 计数落盘要几十秒：等到 /v1/stats 里有了这两个调用方
  await expect.poll(async () => (await statsItem(request, HEAVY))?.requests, { timeout: 90_000, intervals: [3000] }).toBe(30);

  const s = await begin(page, context);
  await visit(s, "/callers?pool=ingress");
  await waitContent(page, "callers");
  await expect(page.locator("#names-line")).toContainText("名单正常");
  await expect(page.locator("#names-line")).toContainText("共 2 个");
  const heavy = page.locator("table.callers tbody tr").filter({ hasText: "重度客户" });
  await expect(heavy).toHaveCount(1);
  await expect(heavy).toContainText("租户 重度客户 · 外部");
  const api = await statsItem(request, HEAVY);
  const cells = (await heavy.locator("td.num").allInnerTexts()).map((t) => Number(t.replace(/[^\d]/g, "")));
  expect(cells).toEqual([api.requests, api.denied, api.gateway_5xx]);
  // 名单里没有的：原样显示编号并标出来，数与 /v1/stats 一致（进程里别的用例也发过请求，所以取页面上第一个标了「没有登记名字」的）
  const bare = page.locator("table.callers tbody tr").filter({ hasText: "没有登记名字" }).first();
  await expect(bare).toBeVisible();
  const bareId = (await bare.locator("button.req-pick").getAttribute("title"))!;
  expect(bareId).not.toMatch(/（编号/);
  await expect(bare.locator("button.req-pick")).toContainText(bareId);
  const bareStat = await statsItem(request, bareId);
  expect(Number((await bare.locator("td.num").first().innerText()).replace(/[^\d]/g, ""))).toBe(bareStat.requests);
  // 这些真请求没有被封禁
  await expect(heavy).not.toContainText("封禁中");
  await expectClean(s);

  // 请求页上同一个调用方也是名字（编号在 title 里）
  await visit(s, `/requests?pool=ingress&range=1h&q=${HEAVY}`);
  await waitContent(page, "requests");
  const reqRow = page.locator("table.requests tbody tr").filter({ hasText: "重度客户" }).first();
  await expect(reqRow).toBeVisible();
  await expect(reqRow.locator(".clip-fill").first()).toHaveAttribute("title", new RegExp(HEAVY));
  await expectClean(s);

  // 封了它：调用方页写「封禁中」；解封之后没有
  const blocked = await apiPost(request, "/blocks", { pool: "ingress", kind: "subject", value: HEAVY, reason: "callers page real test" });
  expect(blocked.status).toBe(200);
  try {
    await visit(s, "/callers?pool=ingress");
    await waitContent(page, "callers");
    await expect(page.locator("table.callers tbody tr").filter({ hasText: "重度客户" })).toContainText("封禁中");
  } finally {
    const list = await apiGet<any>(request, "/blocks?pool=ingress");
    for (const b of list.body.blocks.filter((x: any) => x.value === HEAVY)) await apiPost(request, "/blocks/remove", { pool: "ingress", id: b.id, reason: "callers page real test: unblock" });
  }
});

test("the nearest bucket on the page is the limiter's bucket; the rules page lists it with the name", async ({ page, context, request }) => {
  test.setTimeout(120_000);
  // 一条慢规则（3 个、3600 秒窗口，测试期间补不回来），只管后端 cp-slow：重度客户用掉 2 个，剩 1 个
  const table = await apiGet(request, "/limits?pool=ingress");
  const rule = { id: "cp-slow", key_dimensions: ["subject"], max_requests: 3, window_seconds: 3600, match: { backend: "cp-slow" } };
  const added = await apiPost(request, "/limits/upsert_rule", { pool: "ingress", rule, expected_version: table.body.version, reason: "callers page real test: slow rule" });
  expect(added.status).toBe(200);
  try {
    await control(request, "/callers", { text: doc(generated(), entry(HEAVY, "重度客户")) });
    await traffic(request, [{ subject: HEAVY, tenant: "cp-tenant", backend: "cp-slow", route: "cp-slow-get", count: 2, path: "/v1/slow" }]);
    const usage = (await apiGet<any>(request, "/limits/usage?pool=ingress&per_rule=50")).body;
    const bucket = usage.rules.find((r: any) => r.rule_id === "cp-slow").nearest.find((b: any) => b.key.subject === HEAVY);
    expect(bucket.remaining).toBeGreaterThan(0.99);
    expect(bucket.remaining).toBeLessThan(1.05);

    // 调用方页：等到它的请求数里有这一批，再看「离限额最近」
    await expect.poll(async () => (await statsItem(request, HEAVY))?.requests, { timeout: 90_000, intervals: [3000] }).toBeGreaterThanOrEqual(32);
    const s = await begin(page, context);
    await visit(s, "/callers?pool=ingress");
    await waitContent(page, "callers");
    const row = page.locator("table.callers tbody tr").filter({ hasText: "重度客户" });
    // 最接近上限的是慢规则里的 1 / 3（比例最小），不是默认规则里满的那个
    const meter = row.locator("meter");
    await expect(meter).toHaveAttribute("max", "3");
    const value = Number(await meter.getAttribute("value"));
    expect(Math.abs(value - bucket.remaining)).toBeLessThan(0.05);
    await expect(row).toContainText(`${value.toFixed(1)} / 3`);
    await expectClean(s);

    // 规则页：这条规则下面有它，用的是名字，剩余与读口一致
    await visit(s, "/limits?pool=ingress&tab=rules");
    await waitContent(page, "limits-rules");
    const usageRows = page.locator("tr.usage-row");
    await expect(usageRows.first()).toBeVisible();
    const ruleIndex = (await apiGet<any>(request, "/limits?pool=ingress")).body.rules.findIndex((r: any) => r.id === "cp-slow");
    const mine = usageRows.nth(ruleIndex);
    await expect(mine).toContainText("重度客户");
    await expect(mine).toContainText(`${value.toFixed(1)} / 3`);
    await expect(mine).toContainText("补满");
    await expectClean(s);

    // 封禁表单的确认处：最近一小时的请求数就是 /v1/stats 的数
    await visit(s, `/limits?pool=ingress&tab=blocks&kind=subject&value=${HEAVY}`);
    await waitContent(page, "limits-blocks");
    const form = page.getByRole("form", { name: "新增封禁" });
    await form.getByLabel(/^理由/).fill("callers page real test: look only");
    await form.getByRole("button", { name: "封禁…" }).click();
    const dialog = page.getByRole("dialog");
    await expect(dialog).toContainText("名单里它叫 重度客户");
    const shown = Number((await dialog.getByText(/它最近一小时的请求：/).innerText()).match(/：\s*(\d[\d,]*)\s*个/)![1].replace(/,/g, ""));
    const hour = await apiGet<any>(request, `/stats?pool=ingress&since=${new Date(Date.now() - 3600_000).toISOString()}&callers=50`);
    expect(shown).toBe(hour.body.callers.items.find((i: any) => i.id === HEAVY).requests);
    await dialog.getByRole("button", { name: "取消" }).click();
  } finally {
    const now = await apiGet(request, "/limits?pool=ingress");
    await apiPost(request, "/limits/remove_rule", { pool: "ingress", id: "cp-slow", expected_version: now.body.version, reason: "callers page real test: remove slow rule" });
  }
});

test("the list file changes: the page follows; a broken file keeps the last good one and says so; the file removed also keeps the last good one", async ({ page, context, request }) => {
  const s = await begin(page, context);
  const open = async () => {
    await visit(s, "/callers?pool=ingress");
    await page.reload();
    await waitContent(page, "callers");
  };
  await control(request, "/callers", { text: doc(generated(), entry(HEAVY, "重度客户")) });
  await open();
  await expect(page.locator("#names-line")).toContainText("名单正常");
  await expect(page.locator("table.callers tbody tr").filter({ hasText: "重度客户" })).toHaveCount(1);
  // 改了名字
  await control(request, "/callers", { text: doc(generated(), entry(HEAVY, "改过名的客户")) });
  await open();
  await expect(page.locator("table.callers tbody tr").filter({ hasText: "改过名的客户" })).toHaveCount(1);
  await expect(page.locator("table.callers tbody tr").filter({ hasText: "重度客户" })).toHaveCount(0);
  // 写坏：沿用上一份，页面说读不成
  await control(request, "/callers", { text: '{"version":1,"generated_at":"2026-12-10T00:00:00Z","callers":[{"subject":' });
  await open();
  await expect(page.locator("#names-line")).toContainText("名单读不成，用的是旧的一份");
  await expect(page.locator("table.callers tbody tr").filter({ hasText: "改过名的客户" })).toHaveCount(1);
  // 文件没了：同样沿用上一份（控制台读过的那一份还在），页面说读不成
  await control(request, "/callers", { remove: true });
  await open();
  await expect(page.locator("#names-line")).toContainText("名单读不成，用的是旧的一份");
  await expect(page.locator("table.callers tbody tr").filter({ hasText: "改过名的客户" })).toHaveCount(1);
  await expectClean(s, { networkNoise: true });
});
