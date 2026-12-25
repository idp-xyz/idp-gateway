// 池页的发布历史、路由与 Fabric 状态（ADR-0032 工作包 5 的后端）：控制台经看守的操作员口（架子里用看守的同一个处理器，后面是一份
// 真的历史适配器写出来的历史目录，快照是对仓库里的编译规格用真的编译器编出来的）和真的 gateway-fabric 二进制的状态口读到的东西。
// 页面这一轮不动：这里只对着接口。放在最后：最后几个测试把口停掉，看「读不到」。
import fs from "node:fs";
import path from "node:path";
import { expect, test, type APIRequestContext } from "@playwright/test";
import { apiGet, control } from "./support";

const here = path.dirname(new URL(import.meta.url).pathname);
const fixtures = JSON.parse(fs.readFileSync(path.join(here, "../stub/fixtures.json"), "utf8")).pool_detail;

type Probe = { status?: number; body?: string; error?: string };
const probe = (request: APIRequestContext, target: string, as: string, p: string) => control<Probe>(request, "/probe", { target, as, path: p });

// 形状：每个路径上出现过哪些类型；两边比。只有这几个键是「有就有、没有就没有」的（omitempty）。
const optionalKeys = new Set(["rolled_back_to", "superseded_by"]);
// 真的 gateway-fabric 在架子里把每条意图都拒绝（离线加载用的是一个什么也不做的脚本），所以它记着的目标是空的，
// 看不到里面一条的形状：那由 Go 的测试管（internal/fabricpub/adapters/httpapi/ops_test.go、application/opsstatus_test.go）。
const unreachable = (p: string) => p.startsWith("$.active_intents[]");
function shapeOf(v: unknown, p: string, into: Map<string, Set<string>>) {
  const kinds = into.get(p) ?? new Set<string>();
  into.set(p, kinds);
  kinds.add(v === null ? "null" : Array.isArray(v) ? "array" : typeof v);
  if (Array.isArray(v)) for (const e of v) shapeOf(e, p + "[]", into);
  else if (v && typeof v === "object") for (const [k, x] of Object.entries(v)) shapeOf(x, `${p}.${k}`, into);
}
function shapeDiff(stub: unknown[], real: unknown[]): string[] {
  const a = new Map<string, Set<string>>();
  const b = new Map<string, Set<string>>();
  for (const v of stub) shapeOf(v, "$", a);
  for (const v of real) shapeOf(v, "$", b);
  const lines: string[] = [];
  for (const p of new Set([...a.keys(), ...b.keys()])) {
    if ([...optionalKeys].some((k) => p.endsWith("." + k)) || unreachable(p)) continue;
    const x = a.get(p) && [...a.get(p)!].sort().join("|");
    const y = b.get(p) && [...b.get(p)!].sort().join("|");
    if (x !== y) lines.push(`${p} stub=${x ?? "-"} real=${y ?? "-"}`);
  }
  return lines;
}

test("the release list of the Fabric pool: what the real history says", async ({ request }) => {
  const r = await apiGet(request, "/pools/releases?pool=wanbexpress");
  expect(r.status, JSON.stringify(r.body)).toBe(200);
  expect(r.body.pool).toBe("wanbexpress");
  expect(r.body.total).toBe(4);
  expect(r.body.current).toBe(4);
  // 万邦池由 Fabric 发布，它的看守没有开回滚的开关
  expect(r.body.rollback_enabled).toBe(false);
  const rows = r.body.releases;
  expect(rows.map((x: any) => x.number)).toEqual([4, 3, 2, 1]);
  expect(rows[0]).toMatchObject({ command: "rollback", rolled_back_to: 1, state: "ACTIVE", current: true, note: "back to 1", has_note: true, initiator_account: "keeper (uid 1000)" });
  expect(rows[0].started_at).toMatch(/^\d{4}-\d\d-\d\dT.*Z$/);
  expect(rows[0].snapshot_id).toHaveLength(64);
  expect(rows[0].snapshot).toBe(rows[0].snapshot_id.slice(0, 12));
  expect(rows[1]).toMatchObject({ state: "FAILED", recorded_state: "FAILED", current: false, reason: "the gateway did not take it" });
  expect(rows[2]).toMatchObject({ state: "SUPERSEDED", recorded_state: "ACTIVE", superseded_by: 4, note: "gateway-fabric" });
  // 回滚用的是第 1 条的快照，所以两条的摘要一样
  expect(rows[0].snapshot_id).toBe(rows[3].snapshot_id);
  const limited = await apiGet(request, "/pools/releases?pool=wanbexpress&limit=2");
  expect(limited.body.releases).toHaveLength(2);
  expect(limited.body.truncated).toBe(true);
});

test("the routes of a release come from the real snapshot", async ({ request }) => {
  const wanb = await apiGet(request, "/pools/release-routes?pool=wanbexpress&release=4");
  expect(wanb.status, JSON.stringify(wanb.body)).toBe(200);
  expect(wanb.body.routes.map((x: any) => x.name)).toEqual(["wanbexpress-parcels-create", "wanbexpress-parcels-delete", "wanbexpress-parcels-get", "wanbexpress-whoami-get"]);
  expect(wanb.body.routes[0]).toEqual({ name: "wanbexpress-parcels-create", method: "POST", path_match: "prefix", path: "/providers/wanbexpress/v1/parcels", backend: "api-sbx.wanbexpress.com:80", timeout: "9s" });
  const ingress = await apiGet(request, "/pools/release-routes?pool=ingress&release=1");
  expect(ingress.status).toBe(200);
  const routes = ingress.body.routes as any[];
  expect(routes.length).toBe(9);
  expect(routes.filter((x) => x.path_match === "template").length).toBeGreaterThan(0);
  expect(routes.every((x) => ["exact", "template"].includes(x.path_match) && x.method && x.backend && x.timeout)).toBe(true);
  expect(routes.find((x) => x.path_match === "template").path).toContain("{*}");
  // 接入客户页照这些写给客户看的话（ADR-0041）：每条路由属于一个应用，每个应用说得出受众和签发者；出站的发布没有
  expect(ingress.body.apps.map((x: any) => x.app)).toEqual([...new Set(routes.map((x) => x.app))].sort());
  expect(ingress.body.apps.every((x: any) => x.audiences.length > 0 && x.issuer.startsWith("https://"))).toBe(true);
  expect(wanb.body).not.toHaveProperty("apps");
  expect((await apiGet(request, "/pools/release-routes?pool=wanbexpress&release=9")).status).toBe(404);
  expect((await apiGet(request, "/pools/release-routes?pool=wanbexpress")).status).toBe(400);
});

test("the difference between releases", async ({ request }) => {
  // 2 去掉了 whoami、超时改成 5s
  const two = (await apiGet(request, "/pools/release-diff?pool=wanbexpress&release=2")).body;
  expect(two.against).toBe(1);
  expect(two.against_default).toBe(true);
  expect(two.diff.removed.map((x: any) => x.name)).toEqual(["wanbexpress-whoami-get"]);
  expect(two.diff.added).toEqual([]);
  expect(two.diff.changed).toHaveLength(3);
  expect(two.diff.changed.every((c: any) => c.fields.join() === "timeout" && c.after.timeout === "5s" && c.before.timeout === "9s")).toBe(true);
  // 3 没有生效，改了路径与超时；4（回滚）默认与它前一条生效过的 2 比，3 不算
  const three = (await apiGet(request, "/pools/release-diff?pool=wanbexpress&release=3")).body;
  expect(three.against).toBe(2);
  const get = three.diff.changed.find((c: any) => c.name === "wanbexpress-parcels-get");
  expect(get.fields).toEqual(["path", "timeout"]);
  expect(get.after.path).toBe("/providers/wanbexpress/v1/parcels/lookup");
  const four = (await apiGet(request, "/pools/release-diff?pool=wanbexpress&release=4")).body;
  expect(four.against).toBe(2);
  expect(four.diff.added.map((x: any) => x.name)).toEqual(["wanbexpress-whoami-get"]);
  // 回滚到 1：与 1 比没有差别
  const same = (await apiGet(request, "/pools/release-diff?pool=wanbexpress&release=4&against=1")).body;
  expect(same.against_default).toBe(false);
  expect(same.diff).toEqual({ added: [], removed: [], changed: [] });
  const first = (await apiGet(request, "/pools/release-diff?pool=wanbexpress&release=1")).body;
  expect(first.against).toBeNull();
  expect(first.diff).toBeNull();
  // 入口池：去掉最后一条路由
  const ingress = (await apiGet(request, "/pools/release-diff?pool=ingress&release=2")).body;
  expect(ingress.diff.removed.length).toBeGreaterThan(0);
  expect(ingress.diff.added).toEqual([]);
});

test("Fabric status: nothing received, then the real binary's answer to an intent; a pool without a status port says so", async ({ request }) => {
  const before = await apiGet(request, "/pools/fabric?pool=wanbexpress");
  expect(before.status, JSON.stringify(before.body)).toBe(200);
  expect(before.body).toMatchObject({ pool: "wanbexpress", configured: true, connected: true, received: false, last_intent: null, active_intents: [], target_id: "fabric-target:egress-test" });
  const submit = await control<{ status: number; body: string }>(request, "/fabric/submit", {});
  expect(submit.status, submit.body).toBe(202);
  await expect
    .poll(async () => (await apiGet(request, "/pools/fabric?pool=wanbexpress")).body.last_intent?.terminal, { timeout: 15_000 })
    .toBe(true);
  const after = (await apiGet(request, "/pools/fabric?pool=wanbexpress")).body;
  expect(after.received).toBe(true);
  expect(after.last_intent).toMatchObject({ state: "REJECTED", terminal: true, release_ref: "fabric-release:wanbexpress/0001" });
  expect(Date.parse(after.last_intent.received_at)).toBeGreaterThan(Date.now() - 60_000);
  // 不由 Fabric 发布的池：池清单里没有 fabric_status，照实说，不连任何东西
  const none = await apiGet(request, "/pools/fabric?pool=ingress");
  expect(none.status).toBe(200);
  expect(none.body).toEqual({ pool: "ingress", configured: false });
});

test("the ports answer only the console's identity; other identities and the pool's own CA are refused", async ({ request }) => {
  for (const target of ["keeper-wanbexpress", "keeper-ingress"]) {
    const ok = await probe(request, target, "console", "/v1/ops/releases");
    expect(ok.status, target).toBe(200);
    // 同一个 CA 签的别的身份：握手过、应用层 401，什么也没给
    const other = await probe(request, target, "other", "/v1/ops/releases");
    expect(other.status, target).toBe(401);
    expect(other.body).not.toContain("snapshot");
    // 池的 CA 签的同名身份、没有证书：连 HTTP 都没有
    expect((await probe(request, target, "pool-ca", "/v1/ops/releases")).error, target).toBeTruthy();
    expect((await probe(request, target, "none", "/v1/ops/releases")).error, target).toBeTruthy();
    // 别的路径 404，哪怕证书对
    for (const p of ["/", "/metrics", "/v1/ops/releases/1", "/v1/ops/releases/1/rollback"]) expect((await probe(request, target, "console", p)).status, `${target} ${p}`).toBe(404);
  }
  expect((await probe(request, "fabric", "console", "/v1/ops/fabric-status")).status).toBe(200);
  expect((await probe(request, "fabric", "other", "/v1/ops/fabric-status")).status).toBe(401);
  expect((await probe(request, "fabric", "pool-ca", "/v1/ops/fabric-status")).error).toBeTruthy();
  expect((await probe(request, "fabric", "none", "/v1/ops/fabric-status")).error).toBeTruthy();
  expect((await probe(request, "fabric", "console", "/v1/route-intents/x/status")).status).toBe(404);
});

test("a viewer reads them too; someone who is not on the list does not", async ({ request, playwright }) => {
  // 代理按 cookie real_user 选令牌：查看者读得到
  const viewer = await playwright.request.newContext({ baseURL: process.env.REAL_PUBLIC_PORT ? `http://127.0.0.1:${process.env.REAL_PUBLIC_PORT}` : undefined, extraHTTPHeaders: { Cookie: "real_user=viewer" } });
  expect((await viewer.get("/ops/v1/pools/releases?pool=ingress")).status()).toBe(200);
  expect((await viewer.get("/ops/v1/pools/fabric?pool=wanbexpress")).status()).toBe(200);
  const nobody = await playwright.request.newContext({ baseURL: `http://127.0.0.1:${process.env.REAL_PUBLIC_PORT}`, extraHTTPHeaders: { Cookie: "real_user=none" } });
  expect((await nobody.get("/ops/v1/pools/releases?pool=ingress")).status()).toBe(401);
  await viewer.dispose();
  await nobody.dispose();
  expect((await apiGet(request, "/pools/releases?pool=nope")).status).toBe(404);
  expect((await apiGet(request, "/pools/releases")).status).toBe(400);
});

test("the real answers have the stub's shapes", async ({ request }) => {
  const real = {
    releases: [(await apiGet(request, "/pools/releases?pool=wanbexpress")).body, (await apiGet(request, "/pools/releases?pool=ingress")).body],
    routes: [(await apiGet(request, "/pools/release-routes?pool=wanbexpress&release=4")).body, (await apiGet(request, "/pools/release-routes?pool=ingress&release=1")).body],
    diff: [
      (await apiGet(request, "/pools/release-diff?pool=wanbexpress&release=3")).body,
      (await apiGet(request, "/pools/release-diff?pool=wanbexpress&release=1")).body,
      (await apiGet(request, "/pools/release-diff?pool=ingress&release=2")).body,
    ],
    fabric: [(await apiGet(request, "/pools/fabric?pool=wanbexpress")).body],
  };
  const stub = {
    releases: Object.values(fixtures.releases),
    routes: [fixtures.routes.wanbexpress["12"], fixtures.routes.ingress["21"]].map((routes, i) => ({ pool: "p", release: 1, snapshot: "s", routes, ...(i === 1 ? { apps: fixtures.apps.ingress } : {}) })),
    // 有改动、没有前一条、有增删的各一份
    diff: [
      { pool: "p", release: 3, against: 2, against_default: true, diff: diffOf(fixtures.routes.wanbexpress["10"], fixtures.routes.wanbexpress["12"]) },
      { pool: "p", release: 1, against: null, against_default: true, diff: null },
      { pool: "p", release: 2, against: 1, against_default: true, diff: onlyRemovedHaveApp(diffOf(fixtures.routes.ingress["19"], fixtures.routes.ingress["21"])) },
    ],
    fabric: Object.values(fixtures.fabric),
  };
  // 差别里 before/after 是整条路由；真的后端在「没有改动」时 changed 是空数组：数组里没有元素的路径两边不同，忽略
  const lines: string[] = [];
  for (const key of Object.keys(real) as (keyof typeof real)[]) {
    for (const l of shapeDiff(stub[key], real[key])) lines.push(`${key}: ${l}`);
  }
  // 真的 Fabric 状态在「收到过」之后 last_intent 是对象；此时两边一样
  expect(lines).toEqual([]);
});

// 路由的 app 和 route_id 只有入口有（ADR-0041、ADR-0045）。真的这几份差别里，增和改都来自出站池，入口的只有删除：这两项只在删除里比得到
function onlyRemovedHaveApp(d: ReturnType<typeof diffOf>) {
  const bare = ({ app: _, route_id: __, ...r }: any) => r;
  return { added: d.added.map(bare), removed: d.removed, changed: d.changed.map((c) => ({ ...c, before: bare(c.before), after: bare(c.after) })) };
}

function diffOf(from: any[], to: any[]) {
  const before = new Map(from.map((r) => [r.name, r]));
  const names = new Set(to.map((r) => r.name));
  const out = { added: [] as any[], removed: [] as any[], changed: [] as any[] };
  for (const r of to) {
    const old = before.get(r.name);
    if (!old) out.added.push(r);
    else if (JSON.stringify(old) !== JSON.stringify(r)) out.changed.push({ name: r.name, fields: ["path"], before: old, after: r });
  }
  for (const r of from) if (!names.has(r.name)) out.removed.push(r);
  return out;
}

test("when a port cannot be reached the console says so, and says it the same way for each", async ({ request }) => {
  await control(request, "/ops-port", { name: "keeper-ingress" });
  const keeper = await apiGet(request, "/pools/releases?pool=ingress");
  expect(keeper.status).toBe(502);
  expect(keeper.body.error).toBe("downstream_unreachable");
  expect(JSON.stringify(keeper.body)).not.toContain("127.0.0.1");
  expect((await apiGet(request, "/pools/release-routes?pool=ingress&release=1")).status).toBe(502);
  // 万邦池的看守口还在：别的池不受影响
  expect((await apiGet(request, "/pools/releases?pool=wanbexpress")).status).toBe(200);
  await control(request, "/ops-port", { name: "fabric" });
  const fabric = await apiGet(request, "/pools/fabric?pool=wanbexpress");
  expect(fabric.status).toBe(502);
  expect(fabric.body.error).toBe("downstream_unreachable");
  expect(fabric.body.configured).toBeUndefined();
  expect(JSON.stringify(fabric.body)).not.toContain("127.0.0.1");
});
