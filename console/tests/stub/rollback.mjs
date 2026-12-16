// 替身后端的池回滚（ADR-0032 工作包 6）：POST /v1/pools/rollback。形状照 internal/opsconsole/application/poolrollback.go（控制台这一侧：
// 谁能发、理由、Fabric 的池、没配口的池、三种结果怎么转）和 internal/gatewayconfig/adapters/opsapi/rollback.go（看守的应答）写出来的；
// 固定的成功应答在 fixtures.json 的 post 里，其余的在这里按请求现算。
//
// 回滚做成之后，这个测试（cookie 里的编号）看到的池页读口是变了的：发布列表多一条 command 为 rollback 的发布（编号是最大的加一，
// rolled_back_to 是目标），它是现在在用的那一条，原来在用的变成 SUPERSEDED；它的快照和路由是目标的。别的测试看不到（状态按编号分）。
//
// 固定的结果（形状见 console/src/writes.ts；理由写成触发词，与别的写口一样）：
//   做成                      200 result done                     （入口池 ingress；to 是 19 或 18，expect_current 是 21，之后是 22、23…）
//   to 是 20（没生效过）       422 never_active
//   to 不在历史里              404 release_not_found
//   to 就是在用的              422 already_current
//   expect_current 对不上     409 current_changed，current 是现在在用的
//   wanbexpress（Fabric）    422 fabric_published，什么也没发
//   noHistoryPort 情形        422 not_configured，什么也没发
//   sfintl（看守读不到）       502 downstream_unreachable
//   理由 slow-keeper          做成，但慢 1.5 秒
//   情形 losesRecords 且 to 是 18 或 19  422 would_lose_records，池没有被碰过（发布列表里它们标了 would_lose_records）
//   理由 busy                 409 busy
//   理由 keeper-off           404 rollback_disabled（情形 rollbackOff 也是，那时发布列表的 rollback_enabled 为假）
//   理由 not-effective        422 not_effective（pool_touched 为真）
//   理由 unknown-outcome      502 downstream_error，下游是看守的 result unknown（历史记到 APPLYING）
//   理由 unknown-result       502 downstream_unreachable（与别的写口同一个触发词）
//   理由 record-missing       500 change_in_effect_console_audit_not_written（回滚做成了，控制台的记录没写成）

const POOL_KIND = { ingress: "pool by hand", wanbexpress: "fabric", sfintl: "keeper down" };

const positive = (v) => typeof v === "number" && Number.isInteger(v) && v > 0;

// view 是这个测试看到的 pool_detail：固定数据加上它做过的回滚。
export function view(detail, state) {
  if (!state) return detail;
  return { ...detail, releases: { ...detail.releases, ...state.releases }, routes: { ...detail.routes, ...Object.fromEntries(Object.entries(state.routes).map(([p, r]) => [p, { ...detail.routes[p], ...r }])) } };
}

// rollback 答 POST /v1/pools/rollback 的正文已经读到、角色与 Origin 与内容类型都已经过了之后的部分。
// 返回 { status, body }；做成时同时改 states。
export function rollback(fixtures, scenario, body, states, shifted) {
  const detail = fixtures.pool_detail;
  const reason = typeof body.reason === "string" ? body.reason : "";
  const valid = positive(body.to) && positive(body.expect_current) && typeof body.pool === "string" && body.pool !== "" && Object.keys(body).every((k) => ["pool", "to", "expect_current", "reason"].includes(k));
  if (!valid || !reason || Buffer.byteLength(reason) > 512 || /[\u0000-\u001f\u007f]/.test(reason) || reason.trim() === "")
    return { status: 400, body: { error: "bad_request", detail: "pool, to, expect_current and a reason of 1 to 512 bytes are required" } };
  if (!(body.pool in POOL_KIND)) return { status: 404, body: { error: "not_found", detail: `unknown pool ${JSON.stringify(body.pool)}` } };
  // 以下两种控制台自己拒绝，什么也不发给看守。
  if (body.pool === "wanbexpress") return { status: 422, body: { error: "fabric_published", detail: "this pool is published by Fabric: roll back in Fabric" } };
  if (scenario.name === "noHistoryPort") return { status: 422, body: { error: "not_configured", detail: "the pool list has no keeper_ops port for this pool" } };
  // 以下是看守的应答（控制台转过来）。
  if (reason === "unknown-result" || body.pool === "sfintl") return { status: 502, body: { error: "downstream_unreachable" } };
  const rejected = (status, error, extra = {}) => ({ status, body: { result: "rejected", error, pool_touched: false, ...extra } });
  if (reason === "keeper-off" || scenario.name === "rollbackOff") return rejected(404, "rollback_disabled");
  if (reason === "busy") return rejected(409, "busy");

  const current = view(detail, states.get(scenario.id)).releases[body.pool];
  const now = current.current;
  if (body.expect_current !== now) return rejected(409, "current_changed", { current: now });
  const target = current.releases.find((r) => r.number === body.to);
  if (!target) return rejected(404, "release_not_found");
  if (target.recorded_state !== "ACTIVE") return rejected(422, "never_active");
  if (target.number === now) return rejected(422, "already_current");
  if (scenario.name === "losesRecords" && target.number < 20) return rejected(422, "would_lose_records");
  const created = Math.max(...current.releases.map((r) => r.number)) + 1;
  if (reason === "not-effective") return { status: 422, body: { result: "rejected", error: "not_effective", pool_touched: true, release: created, detail: "the pool did not take the snapshot; the previous one was put back" } };
  if (reason === "unknown-outcome")
    return { status: 502, body: { error: "downstream_error", downstream_status: 500, downstream: { result: "unknown", outcome: "UNKNOWN", release: created, rolled_back_to: target.number, detail: "the new snapshot did not take effect and the keeper could not confirm that the previous one is back", history: { release: created, state: "UNKNOWN" } } } };

  // 做成：发布列表多一条 rollback，在用的变成目标的快照。时间按固定数据的基准时间存（读的时候统一平移，所以总是「刚刚」）。
  const previous = current.releases.find((r) => r.number === now);
  const stamp = fixtures.base_time;
  const added = {
    number: created, state: "ACTIVE", recorded_state: "ACTIVE", started_at: stamp, finished_at: stamp, command: "rollback",
    initiator_workload: "spiffe://idp.test/gateway-control/publisher", initiator_account: "tops (uid 1000)",
    has_note: true, note: `ops-console (${fixtures.get["/v1/me"].sub}): ${reason}`,
    snapshot: target.snapshot, snapshot_id: target.snapshot_id, rolled_back_to: target.number, current: true, reason: "",
  };
  const releases = [added, ...current.releases.map((r) => (r.number === now ? { ...r, state: "SUPERSEDED", current: false, superseded_by: created } : r))];
  const state = states.get(scenario.id) ?? { releases: {}, routes: {} };
  state.releases[body.pool] = { ...current, current: created, total: releases.length, releases };
  const routesOf = view(detail, state).routes[body.pool];
  state.routes[body.pool] = { ...(state.routes[body.pool] ?? {}), [String(created)]: routesOf[String(target.number)] };
  states.set(scenario.id, state);

  const ok = shifted(fixtures.post["/v1/pools/rollback"]);
  Object.assign(ok, { release: created, rolled_back_to: target.number, previous_snapshot_id: previous.snapshot_id, snapshot: target.snapshot, snapshot_id: target.snapshot_id });
  if (reason === "record-missing") return { status: 500, body: { error: "change_in_effect_console_audit_not_written", downstream: ok } };
  return { status: 200, body: ok };
}
