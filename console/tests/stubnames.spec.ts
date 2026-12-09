import { randomUUID } from "node:crypto";
import { expect, test, type APIRequestContext } from "@playwright/test";

// 替身后端的调用方名单与用量（ADR-0032 工作包 4）：页面下一轮靠它，所以每个情形先在这里钉住。固定数据在 fixtures.json 的
// callers_names 与 limits_usage，形状由 tests/contracts/test_console_stub_fixtures.py 对着契约核对。

async function get(request: APIRequestContext, path: string, scenario = "normal") {
  const r = await request.get(`/ops/v1${path}`, { headers: { Cookie: `idp_stub=${scenario}.${randomUUID()}` } });
  return { status: r.status(), body: await r.json() };
}

test("callers/names: ok, not configured, unreadable and stale (the previous list stays)", async ({ request }) => {
  const ok = await get(request, "/callers/names");
  expect(ok.status).toBe(200);
  expect(ok.body.status).toBe("ok");
  expect(ok.body.count).toBe(ok.body.callers.length);
  expect(new Set(ok.body.callers.map((c: any) => c.kind))).toEqual(new Set(["internal", "external"]));
  expect(ok.body.error).toBeUndefined();
  // 请求固定数据里的主体，有的在名单上，有的故意不在
  const names = new Set(ok.body.callers.map((c: any) => c.subject));
  expect(names.has("b0b4c5d2-6f1e-4c0a-9d3b-0123456789ab")).toBe(true);
  expect(names.has("new-code-caller")).toBe(false);
  expect(names.has("7e2d9f10-aa31-4c55-8b0e-7c4d2e19f3a6")).toBe(false);

  const none = await get(request, "/callers/names", "callersNone");
  expect(none.body).toMatchObject({ status: "not_configured", count: 0, callers: [], generated_at: null, loaded_at: null });

  const stale = await get(request, "/callers/names", "callersStale");
  expect(stale.body.status).toBe("stale");
  expect(stale.body.callers).toEqual(ok.body.callers);
  expect(stale.body.error).toBeTruthy();
  expect(Date.parse(stale.body.generated_at)).toBeLessThan(Date.parse(ok.body.generated_at));

  const bad = await get(request, "/callers/names", "callersUnreadable");
  expect(bad.body).toMatchObject({ status: "unreadable", count: 0, callers: [], loaded_at: null });
  expect(bad.body.error).toBeTruthy();

  // 查看者也读得到；没有登录是 401
  expect((await get(request, "/callers/names", "viewer")).status).toBe(200);
  expect((await get(request, "/callers/names", "expired")).status).toBe(401);
  expect((await request.post("/ops/v1/callers/names", { data: {} })).status()).toBe(405);
});

test("limits/usage: nearest buckets, per_rule, egress pool, limiter down, empty", async ({ request }) => {
  const u = await get(request, "/limits/usage?pool=ingress");
  expect(u.status).toBe(200);
  const rule = u.body.rules.find((r: any) => r.rule_id === "default-per-subject");
  expect(rule.nearest[0].remaining).toBe(0); // 刚被打空
  expect(rule.nearest[1].remaining).toBeGreaterThan(0);
  expect(rule.nearest[1].remaining).toBeLessThan(5); // 快到上限
  expect(rule.nearest.map((b: any) => b.remaining)).toEqual([...rule.nearest.map((b: any) => b.remaining)].sort((a: number, b: number) => a - b));

  const one = await get(request, "/limits/usage?pool=ingress&per_rule=1");
  expect(one.body.rules.every((r: any) => r.nearest.length <= 1)).toBe(true);
  expect((await get(request, "/limits/usage?pool=ingress&per_rule=51")).status).toBe(400);
  expect((await get(request, "/limits/usage?pool=ingress&per_rule=0")).status).toBe(400);

  const egress = await get(request, "/limits/usage?pool=wanbexpress");
  expect(egress.status).toBe(404);
  expect(egress.body.error).toBe("no_limiter");
  expect((await get(request, "/limits/usage?pool=nope")).status).toBe(404);

  const down = await get(request, "/limits/usage?pool=ingress", "limiterDown");
  expect(down.status).toBe(502);
  expect(down.body.error).toBe("downstream_unreachable");

  const empty = await get(request, "/limits/usage?pool=ingress", "empty");
  expect(empty.status).toBe(200);
  expect(empty.body.rules.every((r: any) => r.buckets === 0 && r.nearest.length === 0)).toBe(true);
  expect((await get(request, "/limits/usage?pool=ingress", "viewer")).status).toBe(200);
});
