// 池回滚（ADR-0032 工作包 6，后端）：控制台 → 看守的操作员口（架子里是同一个处理器，后面是真的应用层代码、真的历史适配器和真的配置目录，
// 只有离线加载和读网关是模拟的，见 harness/rollback.go）→ 历史与控制台的审计。证明整条路和三种结果的拒绝路径；
// 真的网关加载、回读由 tests/integration/compose 的回滚用例证明。放在 09 之前：09 把口停掉。
import fs from "node:fs";
import path from "node:path";
import { expect, test } from "@playwright/test";
import { apiGet, apiPost, eventsWith, jsonLines, PUBLIC } from "./support";

const here = path.dirname(new URL(import.meta.url).pathname);
const fixtures = JSON.parse(fs.readFileSync(path.join(here, "../stub/fixtures.json"), "utf8"));

const REASON = "real: the retired route is needed again";
const rows = async (request: any) => (await jsonLines(request, "console-audit")).filter((l) => l.operation === "pool.rollback");

test("a rollback goes from the console through the keeper's port into the history, and is audited", async ({ request }) => {
  const before = (await apiGet(request, "/pools/releases?pool=ingress")).body;
  expect(before.current).toBe(2);
  expect(before.rollback_enabled).toBe(true);
  const first = before.releases.find((r: any) => r.number === 1);
  // 确认处要的：release 是目标，against 是现在在用的；2 去掉了最后一条路由，所以回到 1 会增加一条
  const diff = (await apiGet(request, "/pools/release-diff?pool=ingress&release=1&against=2")).body;
  expect(diff.against).toBe(2);
  expect(diff.diff.added).toHaveLength(1);
  expect(diff.diff.removed).toEqual([]);
  const audited = (await rows(request)).length;

  const done = await apiPost(request, "/pools/rollback", { pool: "ingress", to: 1, expect_current: 2, reason: REASON });
  expect(done.status, JSON.stringify(done.body)).toBe(200);
  expect(done.body).toMatchObject({ result: "done", outcome: "ACTIVE", release: 3, rolled_back_to: 1, snapshot_id: first.snapshot_id, history_complete: true, previous_snapshot_id: before.releases[0].snapshot_id });
  expect(done.body.observed_digest).toHaveLength(64);
  // 形状同替身的固定答案（只多了可有可无的 warnings、detail）
  expect(Object.keys(done.body).sort()).toEqual(Object.keys(fixtures.post["/v1/pools/rollback"]).sort());
  for (const key of Object.keys(done.body)) expect(typeof done.body[key], key).toBe(typeof fixtures.post["/v1/pools/rollback"][key]);

  // 历史里多了一条 rollback，在用的是它，原来在用的被取代；备注标明来自运维控制台，带着操作者和理由
  const after = (await apiGet(request, "/pools/releases?pool=ingress")).body;
  expect(after.current).toBe(3);
  expect(after.total).toBe(3);
  expect(after.releases[0]).toMatchObject({ number: 3, command: "rollback", rolled_back_to: 1, state: "ACTIVE", current: true, snapshot_id: first.snapshot_id, has_note: true, note: `ops-console (op-alice): ${REASON}` });
  expect(after.releases.find((r: any) => r.number === 2)).toMatchObject({ state: "SUPERSEDED", superseded_by: 3 });
  // 新的一条里的路由就是目标的
  const routes = (await apiGet(request, "/pools/release-routes?pool=ingress&release=3")).body.routes;
  expect(routes).toEqual((await apiGet(request, "/pools/release-routes?pool=ingress&release=1")).body.routes);

  // 控制台的审计一行：操作名、目标、新的发布编号、理由、谁
  const lines = await rows(request);
  expect(lines).toHaveLength(audited + 1);
  expect(lines.at(-1)).toMatchObject({ operation: "pool.rollback", pool: "ingress", target: "1", ref: "3", result: "ok", reason: REASON, sub: "op-alice", role: "operator", downstream_status: 200 });
  // 修改记录里是一件事、一条（回滚没有限流服务的那一行）
  const events = await eventsWith(request, REASON);
  expect(events).toHaveLength(1);
  expect(events[0]).toMatchObject({ operation: "pool.rollback", via_console: true, result: "ok", target: "1", pool: "ingress", limiter_record: null });
});

test("what the keeper refuses comes back as a refusal, the history does not move, and the audit says refused", async ({ request }) => {
  const list = async () => (await apiGet(request, "/pools/releases?pool=ingress")).body;
  const state = await list();
  expect(state.current).toBe(3);
  const audited = (await rows(request)).length;
  const cases: [string, any, number, string][] = [
    ["the confirmation is out of date", { to: 1, expect_current: 2 }, 409, "current_changed"],
    ["the release in use", { to: 3, expect_current: 3 }, 422, "already_current"],
    ["no such release", { to: 99, expect_current: 3 }, 404, "release_not_found"],
  ];
  for (const [name, body, status, error] of cases) {
    const r = await apiPost(request, "/pools/rollback", { pool: "ingress", reason: `real: ${name}`, ...body });
    expect(r.status, `${name}: ${JSON.stringify(r.body)}`).toBe(status);
    expect(r.body).toMatchObject({ result: "rejected", error, pool_touched: false });
    if (error === "current_changed") expect(r.body.current).toBe(3);
  }
  const after = await list();
  expect(after.total).toBe(state.total);
  expect(after.current).toBe(3);
  const lines = (await rows(request)).slice(audited);
  expect(lines.map((l) => [l.result, l.ref, l.target])).toEqual([["refused", "current_changed", "1"], ["refused", "already_current", "3"], ["refused", "release_not_found", "99"]]);
});

test("what the console refuses never reaches the keeper and leaves no audit row", async ({ request, playwright }) => {
  const total = async () => (await apiGet(request, "/pools/releases?pool=ingress")).body.total;
  const audited = (await rows(request)).length;
  const sent = await total();
  const good = { pool: "ingress", to: 1, expect_current: 3, reason: "real: refused by the console" };
  // 由 Fabric 发布的池
  expect(await apiPost(request, "/pools/rollback", { ...good, pool: "wanbexpress" })).toMatchObject({ status: 422, body: { error: "fabric_published" } });
  // 没有理由、理由是空白、没有 expect_current、多余的字段、不认识的池、Origin 不对
  for (const bad of [{ ...good, reason: "" }, { ...good, reason: "   " }, { pool: "ingress", to: 1, reason: "r" }, { ...good, by: "someone" }, { ...good, to: 0 }]) {
    expect((await apiPost(request, "/pools/rollback", bad)).status, JSON.stringify(bad)).toBe(400);
  }
  expect((await apiPost(request, "/pools/rollback", { ...good, pool: "nope" })).status).toBe(404);
  expect((await apiPost(request, "/pools/rollback", good, "https://evil.example")).status).toBe(403);
  expect((await apiPost(request, "/pools/rollback", good, null)).status).toBe(403);
  // 查看者
  const viewer = await playwright.request.newContext({ extraHTTPHeaders: { Cookie: "real_user=viewer" } });
  const asViewer = await viewer.post(`${PUBLIC}/ops/v1/pools/rollback`, { data: good, headers: { Origin: PUBLIC } });
  expect(asViewer.status()).toBe(403);
  // 没有登录
  const nobody = await playwright.request.newContext({ extraHTTPHeaders: { Cookie: "real_user=none" } });
  expect((await nobody.post(`${PUBLIC}/ops/v1/pools/rollback`, { data: good, headers: { Origin: PUBLIC } })).status()).toBe(401);
  // 一件也没有到看守，也没有写审计
  expect(await total()).toBe(sent);
  expect((await rows(request)).length).toBe(audited);
  expect((await apiGet(request, "/pools/releases?pool=ingress")).body.current).toBe(3);
});
