// 替身后端的池页读口（ADR-0032 工作包 5）：发布列表、某一条发布里的路由、两条发布之间的差别、Fabric 状态。
// 固定数据在 fixtures.json 的 pool_detail 里；形状照 internal/gatewayconfig/adapters/opsapi（看守的操作员口）、
// internal/fabricpub/adapters/httpapi/ops.go（Fabric 的状态口）和控制台的 internal/opsconsole/application/pooldetail.go 写出来的。
// 差别由路由现算，规则与 internal/gatewayconfig/domain/routes.go 的 DiffRoutes 一样：按名字，字段是 method、path、backend、timeout。
//
// 情形（与 server.mjs 的其余情形并用）：
//   historyDown   看守读不到历史（503 history_unavailable，控制台把它整理成 502 downstream_error）
//   fabricIdle    Fabric 的状态口通，但还没有收到过任何发布意图
//   fabricIngress 入口池也接上了 Fabric（ADR-0039）：状态口通，应答里 target_id 是空串（入口池的目标是每次发布自己说的）
//   fabricDown    Fabric 的状态口读不到（502 downstream_unreachable）
//   rollbackOff   看守没有打开回滚的开关：发布列表的 rollback_enabled 为假，POST 回滚答 404 rollback_disabled（其余情形下为真）
//   losesRecords  网关容器的日志驱动是 local：发布列表的 log_driver 是 local，没有生效过的发布之外、不在用的发布里编号小于 20 的（入口池的 18、19）标 would_lose_records，POST 回滚到它们答 422 would_lose_records
//   noHistoryPort 池清单里没有写看守的操作员口：三个读口都答 configured:false
//   keeperOld     看守是旧版本：某一条发布的路由里没有 apps（ADR-0041 之前），路由也没有编号（ADR-0045 之前）
// 没有情形的话：入口池和万邦池读得到；万邦池由 Fabric 发布（有 Fabric 状态），入口池和顺丰池由人发布（Fabric 状态是「没有配」）；
// 顺丰池的看守读不到（502 downstream_unreachable）。

const POOLS = ["ingress", "wanbexpress", "sfintl"];

const positive = (raw) => {
  if (raw === "") return 0;
  const n = Number(raw);
  return Number.isInteger(n) && n > 0 && String(n) === raw ? n : null;
};

function differences(from, to) {
  const before = new Map(from.map((r) => [r.name, r]));
  const names = new Set(to.map((r) => r.name));
  const diff = { added: [], removed: [], changed: [] };
  for (const route of to) {
    const old = before.get(route.name);
    if (!old) {
      diff.added.push(route);
      continue;
    }
    const fields = [];
    if (old.method !== route.method) fields.push("method");
    if (old.path_match !== route.path_match || old.path !== route.path) fields.push("path");
    if (old.backend !== route.backend) fields.push("backend");
    if (old.timeout !== route.timeout) fields.push("timeout");
    if (fields.length) diff.changed.push({ name: route.name, fields, before: old, after: route });
  }
  for (const route of from) if (!names.has(route.name)) diff.removed.push(route);
  const byName = (a, b) => (a.name < b.name ? -1 : a.name > b.name ? 1 : 0);
  diff.added.sort(byName);
  diff.removed.sort(byName);
  diff.changed.sort(byName);
  return diff;
}

const downstreamError = (status, downstream) => ({ status: 502, body: { error: "downstream_error", downstream_status: status, downstream } });

// 这一条发布里有路由的应用（真的看守从快照里读）；many 情形的应用是现编的，照样子补上
const appsIn = (routes, known) =>
  [...new Set(routes.map((r) => r.app))].sort().map((app) => known.find((a) => a.app === app) ?? { app, hostname: `${app}.example`, issuer: "https://gk.idp.test", audiences: [`${app}-api`], json_errors: true, forwarded_headers: ["accept", "content-type", "traceparent"] });

// poolDetail 答 /v1/pools/…。返回 { status, body }。
export function poolDetail(fixtures, scenario, route, params, shifted) {
  const detail = fixtures.pool_detail;
  const pool = params.get("pool") ?? "";
  if (!pool) return { status: 400, body: { error: "bad_request", detail: "pool is required" } };
  if (!POOLS.includes(pool)) return { status: 404, body: { error: "not_found", detail: `unknown pool ${JSON.stringify(pool)}` } };

  if (route === "/v1/pools/fabric") {
    const status = scenario === "fabricIngress" && pool === "ingress" ? { ...detail.fabric.wanbexpress, pool, target_id: "" } : detail.fabric[pool];
    if (!status) return { status: 200, body: { pool, configured: false } };
    if (scenario === "fabricDown") return { status: 502, body: { error: "downstream_unreachable" } };
    const out = shifted(status);
    if (scenario === "fabricIdle") Object.assign(out, { received: false, last_intent: null, active_intents: [] });
    return { status: 200, body: out };
  }

  // 以下三个读口都经看守的操作员口。
  if (scenario === "noHistoryPort") return { status: 200, body: { pool, configured: false } };
  if (pool === "sfintl") return { status: 502, body: { error: "downstream_unreachable" } };
  if (scenario === "historyDown") return downstreamError(503, { error: "history_unavailable", detail: "the release history could not be read" });
  const list = detail.releases[pool];

  if (route === "/v1/pools/releases") {
    const limit = positive(params.get("limit") ?? "");
    if (limit === null || limit > 200) return { status: 400, body: { error: "bad_request", detail: "limit" } };
    const out = shifted(list);
    if (scenario === "rollbackOff") out.rollback_enabled = false;
    out.log_driver = scenario === "losesRecords" ? "local" : "syslog";
    out.releases = out.releases.map((r) => ({ ...r, would_lose_records: scenario === "losesRecords" && !r.current && r.recorded_state === "ACTIVE" && r.number < 20 }));
    if (limit && limit < out.releases.length) {
      out.releases = out.releases.slice(0, limit);
      out.truncated = true;
    }
    return { status: 200, body: out };
  }

  const release = positive(params.get("release") ?? "");
  if (!release) return { status: 400, body: { error: "bad_request", detail: "release is required and must be a release number" } };
  const found = list.releases.find((r) => r.number === release);
  if (!found) return { status: 404, body: { error: "release_not_found" } };

  if (route === "/v1/pools/release-routes") {
    return { status: 200, body: { pool, release, snapshot: found.snapshot_id, routes: detail.routes[pool][String(release)].map(({ route_id, ...r }) => (route_id && scenario !== "keeperOld" ? { ...r, route_id } : r)), ...(detail.apps[pool] && scenario !== "keeperOld" ? { apps: appsIn(detail.routes[pool][String(release)], detail.apps[pool]) } : {}) } };
  }

  // release-diff
  const againstRaw = params.get("against") ?? "";
  const against = positive(againstRaw);
  if (against === null || against === release) return { status: 400, body: { error: "bad_request", detail: "against must be a release number" } };
  let base;
  if (against) {
    base = list.releases.find((r) => r.number === against);
    if (!base) return { status: 404, body: { error: "release_not_found" } };
  } else {
    // 默认：它之前最近一条到过 ACTIVE 的
    base = list.releases.filter((r) => r.number < release && r.recorded_state === "ACTIVE").sort((a, b) => b.number - a.number)[0];
  }
  if (!base) return { status: 200, body: { pool, release, against: null, against_default: true, diff: null } };
  const diff = differences(detail.routes[pool][String(base.number)], detail.routes[pool][String(release)]);
  return { status: 200, body: { pool, release, against: base.number, against_default: !against, diff } };
}
