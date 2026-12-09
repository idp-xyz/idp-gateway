import { randomUUID } from "node:crypto";
import { expect, test, type APIRequestContext } from "@playwright/test";
import type { FabricStatus, PoolReleases, PortNotConfigured, ReleaseDiff, ReleaseRoutes } from "../src/api";

// 替身后端的池页读口（ADR-0032 工作包 5 的后端；页面下一轮做）：三个池（入口池手工发布、万邦池由 Fabric 发布、顺丰池手工发布且看守读不到）
// 各自的发布列表、路由、差别、Fabric 状态，和三种读不到的情形。形状同 tests/contracts/test_console_stub_fixtures.py 核对过的契约。

async function get(request: APIRequestContext, query: string, scenario = "normal"): Promise<{ status: number; body: any }> {
  const r = await request.get(`/ops/v1/pools/${query}`, { headers: { Cookie: `idp_stub=${scenario}.${randomUUID()}` } });
  return { status: r.status(), body: await r.json() };
}

test("the release list: newest first, one release that did not take effect, one current", async ({ request }) => {
  for (const pool of ["ingress", "wanbexpress"]) {
    const { status, body } = await get(request, `releases?pool=${pool}`);
    const list = body as PoolReleases;
    expect(status).toBe(200);
    expect(list.releases.length).toBe(4);
    expect(list.releases.map((r) => r.number)).toEqual([...list.releases.map((r) => r.number)].sort((a, b) => b - a));
    expect(list.releases.filter((r) => r.current).map((r) => r.number)).toEqual([list.current]);
    expect(list.releases.filter((r) => r.recorded_state === "FAILED").length).toBe(1);
    expect(list.releases.filter((r) => r.state === "SUPERSEDED").length).toBe(2);
    expect(list.truncated).toBe(false);
  }
  // 万邦池由 Fabric 发布，备注固定是 gateway-fabric；入口池由人发布，备注是人写的话
  const wanb = (await get(request, "releases?pool=wanbexpress")).body as PoolReleases;
  expect(new Set(wanb.releases.map((r) => r.note))).toEqual(new Set(["gateway-fabric"]));
  const ingress = (await get(request, "releases?pool=ingress")).body as PoolReleases;
  expect(ingress.releases.some((r) => r.has_note && r.note !== "gateway-fabric")).toBe(true);
  expect(ingress.releases.some((r) => !r.has_note && r.note === "")).toBe(true);
  // 条数上限
  const limited = (await get(request, "releases?pool=ingress&limit=2")).body as PoolReleases;
  expect(limited.releases.length).toBe(2);
  expect(limited.truncated).toBe(true);
  expect(limited.total).toBe(4);
});

test("the routes of a release", async ({ request }) => {
  const list = (await get(request, "releases?pool=ingress")).body as PoolReleases;
  const sizes: number[] = [];
  for (const release of list.releases) {
    const { status, body } = await get(request, `release-routes?pool=ingress&release=${release.number}`);
    const routes = body as ReleaseRoutes;
    expect(status).toBe(200);
    expect(routes.release).toBe(release.number);
    expect(routes.snapshot).toBe(release.snapshot_id);
    sizes.push(routes.routes.length);
  }
  expect(Math.max(...sizes)).toBeGreaterThanOrEqual(10);
  expect(Math.min(...sizes)).toBeGreaterThanOrEqual(3);
  const current = (await get(request, `release-routes?pool=ingress&release=${list.current}`)).body as ReleaseRoutes;
  expect(current.routes.some((r) => r.path_match === "template" && r.path.includes("{*}"))).toBe(true);
  expect((await get(request, "release-routes?pool=ingress&release=99")).status).toBe(404);
  expect((await get(request, "release-routes?pool=ingress")).status).toBe(400);
  expect((await get(request, "release-routes?pool=ingress&release=0")).status).toBe(400);
});

test("the difference: by default with the latest earlier release that took effect", async ({ request }) => {
  // 入口池 21 对 19：20 没有生效，不算
  const d21 = (await get(request, "release-diff?pool=ingress&release=21")).body as ReleaseDiff;
  expect(d21.against).toBe(19);
  expect(d21.against_default).toBe(true);
  expect(d21.diff!.removed.map((r) => r.name)).toEqual(["orders-collection-slash-get"]);
  expect(d21.diff!.added.map((r) => r.name)).toEqual(["returns-create"]);
  const changed = Object.fromEntries(d21.diff!.changed.map((c) => [c.name, c.fields]));
  expect(changed).toEqual({ "labels-create": ["timeout"], "orders-item-get": ["backend"], "public-shipment-item-get": ["path"] });
  // 没有生效的那一条也能看：20 对 19
  const d20 = (await get(request, "release-diff?pool=ingress&release=20")).body as ReleaseDiff;
  expect(d20.against).toBe(19);
  expect(d20.diff!.added.length).toBe(2);
  // 指定
  const explicit = (await get(request, "release-diff?pool=ingress&release=21&against=18")).body as ReleaseDiff;
  expect(explicit.against).toBe(18);
  expect(explicit.against_default).toBe(false);
  // 第一条之前没有东西可比
  const first = (await get(request, "release-diff?pool=ingress&release=18")).body as ReleaseDiff;
  expect(first.against).toBeNull();
  expect(first.diff).toBeNull();
  expect((await get(request, "release-diff?pool=ingress&release=21&against=21")).status).toBe(400);
  expect((await get(request, "release-diff?pool=ingress&release=21&against=99")).status).toBe(404);
  // 万邦池：改的是路径，删的是 parcels-delete
  const w = (await get(request, "release-diff?pool=wanbexpress&release=12")).body as ReleaseDiff;
  expect(w.against).toBe(10);
  expect(w.diff!.removed.map((r) => r.name)).toEqual(["wanbexpress-parcels-delete"]);
  expect(w.diff!.changed.map((c) => [c.name, c.fields])).toEqual([["wanbexpress-parcels-get", ["path"]]]);
});

test("Fabric status: connected, not configured, not readable", async ({ request }) => {
  const connected = (await get(request, "fabric?pool=wanbexpress")).body as FabricStatus;
  expect(connected.configured).toBe(true);
  expect(connected.connected).toBe(true);
  expect(connected.received).toBe(true);
  expect(connected.last_intent!.terminal).toBe(true);
  expect(Date.parse(connected.last_intent!.received_at)).toBeLessThan(Date.now());
  for (const pool of ["ingress", "sfintl"]) {
    const none = await get(request, `fabric?pool=${pool}`);
    expect(none.status).toBe(200);
    expect(none.body as PortNotConfigured).toEqual({ pool, configured: false });
  }
  const idle = await get(request, "fabric?pool=wanbexpress", "fabricIdle");
  expect(idle.status).toBe(200);
  expect(idle.body.received).toBe(false);
  expect(idle.body.last_intent).toBeNull();
  const down = await get(request, "fabric?pool=wanbexpress", "fabricDown");
  expect(down.status).toBe(502);
  expect(down.body.error).toBe("downstream_unreachable");
});

test("the keeper that cannot be read, and a history that cannot be read", async ({ request }) => {
  for (const q of ["releases?pool=sfintl", "release-routes?pool=sfintl&release=1", "release-diff?pool=sfintl&release=2"]) {
    const r = await get(request, q);
    expect(r.status, q).toBe(502);
    expect(r.body.error).toBe("downstream_unreachable");
  }
  const history = await get(request, "releases?pool=ingress", "historyDown");
  expect(history.status).toBe(502);
  expect(history.body.error).toBe("downstream_error");
  expect(history.body.downstream).toEqual({ error: "history_unavailable", detail: expect.any(String) });
  expect((await get(request, "releases?pool=nope")).status).toBe(404);
  expect((await get(request, "releases")).status).toBe(400);
});

test("the four reads also work for a viewer and are refused when the login has expired", async ({ request }) => {
  expect((await get(request, "releases?pool=ingress", "viewer")).status).toBe(200);
  expect((await get(request, "fabric?pool=wanbexpress", "viewer")).status).toBe(200);
  expect((await get(request, "releases?pool=ingress", "expired")).status).toBe(401);
  expect((await get(request, "releases?pool=ingress", "denied")).status).toBe(403);
});
