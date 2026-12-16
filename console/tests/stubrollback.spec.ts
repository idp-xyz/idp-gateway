import { randomUUID } from "node:crypto";
import { expect, test, type APIRequestContext } from "@playwright/test";
import type { PoolReleases, PoolRollbackDone, ReleaseDiff, ReleaseRoutes } from "../src/api";

// 替身后端的池回滚（ADR-0032 工作包 6；页面下一轮做）：几种固定的结果，和做成之后池页的读口真的变了。
// 形状同 internal/opsconsole/application/poolrollback.go 与看守的 opsapi/rollback.go；页面按它们认三种结果（src/api.ts）。

const ORIGIN = "http://127.0.0.1:19290";

type Session = { cookie: string };
const session = (scenario = "normal"): Session => ({ cookie: `idp_stub=${scenario}.${randomUUID()}` });

async function post(request: APIRequestContext, s: Session, body: unknown, opts: { origin?: string | null; contentType?: string } = {}) {
  const headers: Record<string, string> = { Cookie: s.cookie, "Content-Type": opts.contentType ?? "application/json" };
  if (opts.origin !== null) headers.Origin = opts.origin ?? ORIGIN;
  const r = await request.post("/ops/v1/pools/rollback", { headers, data: typeof body === "string" ? body : JSON.stringify(body) });
  return { status: r.status(), body: (await r.json()) as any };
}
async function get(request: APIRequestContext, s: Session, query: string) {
  const r = await request.get(`/ops/v1/pools/${query}`, { headers: { Cookie: s.cookie } });
  return { status: r.status(), body: await r.json() };
}
const good = { pool: "ingress", to: 19, expect_current: 21, reason: "checkout broke" };

test("losesRecords: the list marks the releases the keeper would refuse, and the refusal is the keeper's, with the pool untouched", async ({ request }) => {
  const s = session("losesRecords");
  const list = (await get(request, s, "releases?pool=ingress")).body as PoolReleases;
  expect(list.log_driver).toBe("local");
  expect(list.releases.filter((r) => r.would_lose_records).map((r) => r.number)).toEqual([19, 18]);
  const refused = await post(request, s, { ...good, to: 19 });
  expect(refused).toMatchObject({ status: 422, body: { result: "rejected", error: "would_lose_records", pool_touched: false } });
  expect(((await get(request, s, "releases?pool=ingress")).body as PoolReleases).current).toBe(21);
  const normal = (await get(request, session(), "releases?pool=ingress")).body as PoolReleases;
  expect(normal.log_driver).toBe("syslog");
  expect(normal.releases.some((r) => r.would_lose_records)).toBe(false);
});

test("a rollback that is done adds a rollback release, and what is in use becomes the target's snapshot", async ({ request }) => {
  const s = session();
  const before = (await get(request, s, "releases?pool=ingress")).body as PoolReleases;
  expect(before.rollback_enabled).toBe(true);
  expect(((await get(request, session("rollbackOff"), "releases?pool=ingress")).body as PoolReleases).rollback_enabled).toBe(false);
  const target = before.releases.find((r) => r.number === 19)!;
  const done = await post(request, s, good);
  const reply = done.body as PoolRollbackDone;
  expect(done.status).toBe(200);
  expect(reply).toMatchObject({ result: "done", outcome: "ACTIVE", release: 22, rolled_back_to: 19, snapshot_id: target.snapshot_id, history_complete: true });
  expect(reply.previous_snapshot_id).toBe(before.releases[0].snapshot_id);

  const after = (await get(request, s, "releases?pool=ingress")).body as PoolReleases;
  expect(after.current).toBe(22);
  expect(after.total).toBe(5);
  expect(after.releases[0]).toMatchObject({ number: 22, command: "rollback", rolled_back_to: 19, state: "ACTIVE", current: true, snapshot_id: target.snapshot_id });
  expect(after.releases[0].note).toContain("checkout broke");
  expect(after.releases.filter((r) => r.current).map((r) => r.number)).toEqual([22]);
  expect(after.releases.find((r) => r.number === 21)).toMatchObject({ state: "SUPERSEDED", current: false, superseded_by: 22 });
  // 新的一条里的路由就是目标的路由
  const routes = (await get(request, s, "release-routes?pool=ingress&release=22")).body as ReleaseRoutes;
  const targetRoutes = (await get(request, s, "release-routes?pool=ingress&release=19")).body as ReleaseRoutes;
  expect(routes.routes).toEqual(targetRoutes.routes);
  // 确认处要的「回滚后会增、删、改的路由」：release 是目标，against 是现在在用的
  const diff = (await get(request, s, "release-diff?pool=ingress&release=19&against=21")).body as ReleaseDiff;
  expect(diff.diff).not.toBeNull();
  // 另一个测试（另一个编号）看不到它
  const other = (await get(request, session(), "releases?pool=ingress")).body as PoolReleases;
  expect(other.current).toBe(21);
  expect(other.releases.some((r) => r.command === "rollback")).toBe(false);
  // 再回滚一次：现在在用的是 22，18 也到过 ACTIVE
  const again = await post(request, s, { ...good, to: 18, expect_current: 22 });
  expect(again.status).toBe(200);
  expect(again.body.release).toBe(23);
  // 旧的确认过期了：409，在用的是 23
  const stale = await post(request, s, { ...good, to: 19, expect_current: 22 });
  expect(stale).toMatchObject({ status: 409, body: { result: "rejected", error: "current_changed", current: 23, pool_touched: false } });
});

test("a rollback that is refused leaves the release list as it was", async ({ request }) => {
  const s = session();
  const cases: [string, any, number, string][] = [
    ["a release that never took effect", { ...good, to: 20 }, 422, "never_active"],
    ["a release that is not in the history", { ...good, to: 99 }, 404, "release_not_found"],
    ["the release in use", { ...good, to: 21 }, 422, "already_current"],
    ["a confirmation that is out of date", { ...good, expect_current: 20 }, 409, "current_changed"],
    ["a pool published by Fabric", { ...good, pool: "wanbexpress", to: 10, expect_current: 12 }, 422, "fabric_published"],
    ["a keeper that is busy", { ...good, reason: "busy" }, 409, "busy"],
    ["a keeper with the switch off", { ...good, reason: "keeper-off" }, 404, "rollback_disabled"],
    ["a snapshot the pool did not take", { ...good, reason: "not-effective" }, 422, "not_effective"],
  ];
  for (const [name, body, status, error] of cases) {
    const r = await post(request, s, body);
    expect(r.status, name).toBe(status);
    expect(r.body.error, name).toBe(error);
    if (error !== "fabric_published") expect(r.body.result, name).toBe("rejected");
    // 池没被碰过的拒绝说得明白；换上去又放回去的那一种是 pool_touched 为真
    if (error !== "fabric_published") expect(r.body.pool_touched, name).toBe(error === "not_effective");
  }
  expect(((await get(request, s, "releases?pool=ingress")).body as PoolReleases).current).toBe(21);
  // 控制台自己拒绝的两种：什么也没发给看守
  expect(await post(request, session("noHistoryPort"), good)).toMatchObject({ status: 422, body: { error: "not_configured" } });
});

test("a rollback whose outcome is not known says so in the two ways the page must tell apart", async ({ request }) => {
  const s = session();
  expect(await post(request, s, { ...good, reason: "unknown-result" })).toMatchObject({ status: 502, body: { error: "downstream_unreachable" } });
  expect(await post(request, s, { ...good, pool: "sfintl", to: 1, expect_current: 2 })).toMatchObject({ status: 502, body: { error: "downstream_unreachable" } });
  const unknown = await post(request, s, { ...good, reason: "unknown-outcome" });
  expect(unknown.status).toBe(502);
  expect(unknown.body).toMatchObject({ error: "downstream_error", downstream_status: 500, downstream: { result: "unknown", outcome: "UNKNOWN", release: 22, history: { release: 22 } } });
  // 做成了，控制台的记录没写成
  const recordMissing = await post(request, s, { ...good, reason: "record-missing" });
  expect(recordMissing.status).toBe(500);
  expect(recordMissing.body).toMatchObject({ error: "change_in_effect_console_audit_not_written", downstream: { result: "done", release: 22 } });
  // 这些里没有一个让池页的发布列表变掉，除了「做成了」那一个（record-missing 确实回滚了）
  const list = (await get(request, s, "releases?pool=ingress")).body as PoolReleases;
  expect(list.releases[0]).toMatchObject({ number: 22, command: "rollback" });
});

test("only an operator with the right origin and a reason gets anywhere", async ({ request }) => {
  const viewer = session("viewer");
  expect((await post(request, viewer, good)).status).toBe(403);
  const s = session();
  expect(await post(request, s, good, { origin: "https://evil.example" })).toMatchObject({ status: 403, body: { error: "origin_not_allowed" } });
  expect(await post(request, s, good, { origin: null })).toMatchObject({ status: 403, body: { error: "origin_not_allowed" } });
  expect((await post(request, s, good, { contentType: "text/plain" })).status).toBe(415);
  for (const bad of [
    { ...good, reason: "" },
    { ...good, reason: "a\nb" },
    { ...good, reason: "x".repeat(513) },
    { pool: "ingress", to: 19, expect_current: 21 },
    { ...good, to: 0 },
    { ...good, expect_current: "21" },
    { ...good, with_restart: true },
    "nope",
  ]) {
    expect((await post(request, s, bad)).status, JSON.stringify(bad)).toBe(400);
  }
  expect((await post(request, s, { ...good, pool: "nope" })).status).toBe(404);
  // GET 不行
  const r = await request.get("/ops/v1/pools/rollback", { headers: { Cookie: s.cookie } });
  expect(r.status()).toBe(405);
  expect(((await get(request, s, "releases?pool=ingress")).body as PoolReleases).current).toBe(21);
  // 查看者的那一次，替身记下的请求里也只有一次（它被拒在读正文之后，与真的一样先查角色）
});
