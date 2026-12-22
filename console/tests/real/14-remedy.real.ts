// 对着真的进程走一遍值班的人会走的路（ADR-0036 第二轮）：后端出错上总览、拿着编号找请求、从被拦的请求就地解封、单独限额。
// 排在最后：它灌的出错行会让「需要处理」多一项，限额会清掉别的用例数过的桶。
import { expect, test } from "@playwright/test";
import { apiGet, apiPost, begin, control, traffic, visit, waitContent } from "./support";

const POOL = "ingress";
const iso = (ms: number) => new Date(ms).toISOString();

test("a caller blocked for real: its refused request names the block and why; unblocking there lets the next one through", async ({ page, context, request }) => {
  const who = "remedy-client";
  const call = [{ subject: who, tenant: "remedy-tenant", backend: "remedy-back", route: "remedy-get", count: 1 }];
  expect((await apiPost(request, "/blocks", { pool: POOL, kind: "subject", value: who, reason: "real: leaked credential" })).status).toBe(200);
  const [refused] = await traffic(request, call);
  expect(refused.status).toBe(403);
  const s = await begin(page, context);
  // 只有编号，不知道在哪个池：贴进 Ctrl K，回车
  await visit(s, "/overview");
  await waitContent(page, "overview");
  await expect.poll(async () => (await apiGet<{ requests: unknown[] }>(request, `/requests?pool=${POOL}&q=${refused.decision_id}&since=${iso(Date.now() - 600_000)}&until=${iso(Date.now())}`)).body.requests.length, { timeout: 10_000 }).toBe(1);
  await page.keyboard.press("Control+k");
  await page.getByRole("combobox", { name: "搜索或执行操作" }).fill(refused.decision_id);
  await page.keyboard.press("Enter");
  const d = page.getByRole("complementary", { name: "请求详情" });
  const card = d.getByRole("region", { name: "拦着它的封禁" });
  await expect(card).toContainText("real: leaked credential");
  await card.getByRole("button", { name: "解封…" }).click();
  await page.getByRole("dialog").getByLabel(/理由/).fill("real: rotated the credential");
  await page.getByRole("dialog").getByRole("button", { name: "确认解封" }).click();
  await expect(d.getByRole("region", { name: "现在没有封禁拦着它" })).toBeVisible();
  expect((await traffic(request, call))[0].status).toBe(200);
});

test("a limit of its own, from the map's dialog, is what the real limiter then enforces", async ({ page, context, request }) => {
  const who = "remedy-limited";
  const call = (count: number) => traffic(request, [{ subject: who, tenant: "remedy-tenant", backend: "remedy-back", route: "remedy-get", count }]);
  const seen = await call(3);
  expect(seen.every((v: { status: number }) => v.status === 200)).toBe(true);
  const s = await begin(page, context);
  await visit(s, `/requests?pool=${POOL}&subject=${who}`);
  await waitContent(page, "requests");
  await page.locator("[data-row-index] .req-pick").first().click();
  await page.getByRole("complementary", { name: "请求详情" }).getByRole("link", { name: "在图上看" }).click();
  await page.getByRole("complementary", { name: "详情" }).getByRole("button", { name: "单独限额…" }).click();
  const dialog = page.getByRole("dialog");
  await dialog.getByLabel("最多几次").fill("2");
  await dialog.getByLabel(/理由/).fill("real: scanning");
  await dialog.getByRole("button", { name: "确认限额" }).click();
  await expect(page.getByText(/现在是每分钟 2 次/)).toBeVisible();
  try {
    expect((await call(4)).map((v: { status: number }) => v.status)).toEqual([200, 200, 429, 429]);
  } finally {
    const t = (await apiGet<{ version: string; rules: { id: string; match?: { subject?: string } }[] }>(request, `/limits?pool=${POOL}`)).body;
    const mine = t.rules.find((r) => r.match?.subject === who);
    if (mine) await apiPost(request, "/limits/remove_rule", { pool: POOL, rule_id: mine.id, expected_version: t.version, reason: "real: clean up" });
  }
});

test("a backend that really answers 5xx shows up on the overview, and leads to its failed requests", async ({ page, context, request }) => {
  const now = iso(Date.now());
  const one = (n: number, status: number) => [
    { tag: "ingress.gateway-limiter", text: JSON.stringify({ time: now, level: "INFO", msg: "ingress limit", decision_id: `dec-remedy-${n}`, status: 200, result: "ALLOW", reason: "WITHIN_LIMITS", backend: "remedy-bad", route_id: "r", subject: "remedy-up", tenant: "t1" }) },
    { tag: "ingress.agentgateway", text: `${now}\tinfo\trequest listener=https http.method=GET http.status=${status} http.path="/remedy/${n}" duration=9ms tenant_ref="t1" subject_ref="remedy-up" limit_decision_id="dec-remedy-${n}"` },
  ];
  type Item = { kind: string; pool: string; severity: string; facts: { backends?: { backend: string; forwarded: number; errors: number }[] } };
  const mine = async () => (await apiGet<{ attention: Item[] }>(request, "/overview")).body.attention.find((i) => i.kind === "backend_errors" && i.pool === POOL)?.facts.backends?.find((b) => b.backend === "remedy-bad");
  // 19 个里 8 个出错：太少，不判
  await control(request, "/logs", Array.from({ length: 19 }, (_, i) => one(i, i < 8 ? 502 : 200)).flat());
  const forwarded = async () => {
    const r = await apiGet<{ backends: { backend: string | null; forwarded: number }[] }>(request, `/stats?pool=${POOL}&since=${iso(Date.now() - 600_000)}&until=${iso(Date.now())}`);
    return r.body.backends?.find((b) => b.backend === "remedy-bad")?.forwarded ?? 0;
  };
  await expect.poll(forwarded, { timeout: 30_000 }).toBe(19);
  expect(await mine()).toBeUndefined();
  // 再来一个，到 20 个：8/20 是 40%
  await control(request, "/logs", one(19, 200));
  await expect.poll(mine, { timeout: 30_000 }).toMatchObject({ backend: "remedy-bad", forwarded: 20, errors: 8 });
  const s = await begin(page, context);
  await visit(s, "/overview");
  await waitContent(page, "overview");
  await expect(page.locator(`[data-node="backend:${POOL}:remedy-bad"]`)).toContainText("最近 15 分钟 40% 出错");
  await page.locator('li.attn[data-kind="backend_errors"]').getByRole("link", { name: "看出错的请求" }).click();
  await expect(page.locator("table.requests tbody tr[data-row-index]").filter({ hasText: "502 后端出错" }).first()).toBeVisible();
});
