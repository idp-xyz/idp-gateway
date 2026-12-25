// 情形 many：每张表都有很多行，给翻页、排序、按时间段筛的测试和截图用。形状照 fixtures.json 里的那几行，数是算出来的（同一个序号总是同一行）。
//   封禁 120 条（每 11 小时一条，往回 55 天；每 5 条有 1 条过了期）、额度规则 60 条、停用的账户 60 个和操作 20 个、名单 40 人、
//   修改记录 730 件事（每 2 小时一件，往回 60 天，超过页面一次读的 500 条）、请求 400 条（每 7 秒一条）、入口池的发布 120 条、在用的那一版 80 条路由。
// 时间都写成相对 fixtures.base_time 的，server.mjs 会平移到「现在」。
const HOUR = 3600_000;
const pad = (n, w = 3) => String(n).padStart(w, "0");
const OWNER = "3f6a1c9e-77b2-4d51-9a0e-5c2d8e41b7f0";
const PEOPLE = [OWNER, "ops-check", "a81d44b0-92c3-4b7e-8f10-6d2e7c5a9b13"];
const BACKENDS = ["orders", "items", "billing", "shipping"];
const hex = (n, w) => (Math.imul(n + 1, 2654435761) >>> 0).toString(16).padStart(8, "0").repeat(8).slice(0, w);

export function many(fixtures) {
  const base = Date.parse(fixtures.base_time);
  const at = (ms) => new Date(base - ms).toISOString().replace(/\.\d+Z$/, "Z");
  const out = structuredClone(fixtures);
  const seq = (n, f) => Array.from({ length: n }, (_, i) => f(i));

  out.get["/v1/blocks"].blocks = seq(120, (i) => {
    const expired = i % 5 === 4;
    return {
      id: `blk_many_${pad(i)}`, kind: i % 4 === 3 ? "tenant" : "subject", value: i % 4 === 3 ? `tenant-${pad(i)}` : `caller-${pad(i)}`,
      ...(i % 3 === 0 ? { backend: BACKENDS[i % BACKENDS.length] } : {}),
      reason: `第 ${i} 次：${i % 2 ? "超量重试，等对方改好" : "疑似凭证泄漏"}`, by: PEOPLE[i % 3], at: at(i * 11 * HOUR + HOUR),
      ...(expired ? { expires_at: at(i * HOUR) } : i % 2 ? { expires_at: at(-(i + 1) * HOUR) } : {}), expired,
    };
  });
  out.get["/v1/limits"].rules = [
    ...out.get["/v1/limits"].rules,
    ...seq(57, (i) => ({ id: `rule-${pad(i)}`, key_dimensions: ["subject"], max_requests: 10 * (i + 1), window_seconds: i % 2 ? 60 : 1, burst: 5 * (i + 1), match: { tenant: `tenant-${pad(i)}` } })),
  ];
  out.get["/v1/revocations"].revoked_accounts = seq(60, (i) => ({ account_id: `acct-${pad(i)}`, revoked_at: at(i * 13 * HOUR + HOUR), revoked_by: PEOPLE[i % 3], reason: `第 ${i} 个：账户欠费` }));
  out.get["/v1/operation-bans"].banned_operations = seq(20, (i) => ({ operation_id: `operation${pad(i)}`, banned_at: at(i * 17 * HOUR + HOUR), banned_by: PEOPLE[i % 3], reason: `第 ${i} 个：承运商接口故障` }));
  out.get["/v1/roles"].roles = [...out.get["/v1/roles"].roles, ...seq(37, (i) => ({ sub: `person-${pad(i)}`, role: i % 3 ? "viewer" : "operator", ...(i % 4 ? { name: `同事 ${pad(i)}` } : {}) }))];

  // 一件事一到两行：封禁、解封、改规则经限流服务，停用账户只有控制台一行
  const events = seq(730, (i) => {
    const time = at(i * 2 * HOUR + HOUR / 2);
    const sub = PEOPLE[i % 3];
    const kind = i % 4;
    const operation = ["block.add", "block.remove", "limits.upsert_rule", "account.revoke"][kind];
    const pool = kind === 3 ? "wanbexpress" : "ingress";
    const id = `blk_many_${pad(i)}`;
    const target = [`subject:caller-${pad(i)}`, id, `rule-${pad(i)}`, `acct-${pad(i)}`][kind];
    const result = i % 10 === 9 ? "refused" : "ok";
    const reason = `第 ${i} 件`;
    const console_record = { time, sub, role: "operator", operation, pool, target, reason, result, downstream_status: result === "ok" ? 200 : 409, ref: result === "ok" ? id : "already_blocked" };
    const block = { id, kind: "subject", value: `caller-${pad(i)}`, reason, by: sub, at: time };
    const rule = (n) => ({ id: `rule-${pad(i)}`, key_dimensions: ["subject"], max_requests: n, window_seconds: 60 });
    const sides = kind === 0 ? { after: block } : kind === 1 ? { before: block } : { before: rule(60), after: rule(120) };
    const limiter = result === "ok" && kind !== 3;
    return {
      time, sub, role: "operator", pool, operation, target, reason, result, via_console: true, ...(limiter ? sides : {}), console_record,
      limiter_record: limiter ? { time, operation: ["add_block", "remove_block", "upsert_rule"][kind], by: sub, reason, before: null, after: null, ...sides, persisted: true } : null,
    };
  });
  out.get["/v1/changes"] = { records: [], events, total: events.length, until: fixtures.base_time };

  const model = fixtures.get["/v1/requests"].requests[0];
  out.get["/v1/requests"].requests = seq(400, (i) => {
    const ts = new Date(base - i * 7000 - 1000).toISOString();
    const line = { ts, decision_id: `dec-many-${pad(i, 4)}-0000`, subject: `caller-${pad(i % 50)}` };
    return {
      gateway: { ...model.gateway, ...line, limit_decision_id: line.decision_id, path: `/v1/orders/${pad(i, 4)}`, status: i % 9 === 8 ? 502 : 200, duration_ms: 10 + ((i * 37) % 900) },
      decisions: [{ ...model.decisions[0], ...line, backend: BACKENDS[i % BACKENDS.length] }],
    };
  });

  const list = out.pool_detail.releases.ingress;
  const older = list.releases.at(-1);
  const first = 200;
  const releases = seq(120, (i) => {
    const number = first - i;
    const state = i === 0 ? "ACTIVE" : i % 6 === 5 ? "FAILED" : "SUPERSEDED";
    const started = at(i * 9 * HOUR + HOUR);
    return {
      ...older, number, state, recorded_state: state === "FAILED" ? "FAILED" : "ACTIVE", started_at: started, finished_at: started, command: "publish", current: i === 0,
      initiator_account: i % 2 ? "tops (uid 1000)" : "release-bot", has_note: true, note: `release note ${number}`, snapshot: hex(number, 12), snapshot_id: hex(number, 64),
    };
  });
  const routes = seq(80, (i) => ({ name: `route-${pad(i)}`, method: ["GET", "POST", "PUT", "DELETE"][i % 4], path_match: i % 2 ? "prefix" : "exact", path: `/v1/${BACKENDS[i % 4]}/${pad(i)}`, backend: `${BACKENDS[i % 4]}-api.example:443`, timeout: `${(i % 9) + 1}s`, app: BACKENDS[i % 4], route_id: `${BACKENDS[i % 4]}-${pad(i)}` }));
  out.pool_detail.releases.ingress = { ...list, current: first, total: releases.length, releases };
  out.pool_detail.routes.ingress = Object.fromEntries(releases.map((r) => [String(r.number), r.number === first ? routes : routes.slice(1)]));
  // 看守报告在跑的就是最新这一版
  const keeper = out.get["/v1/overview"].pools.find((p) => p.name === "ingress").keeper;
  keeper.release = { ...keeper.release, id: first, snapshot: hex(first, 12), activated_at: releases[0].finished_at };
  return out;
}

// 在用的那一版的 80 条路由里，最后 20 条没人调用
export const MANY_ROUTES = Array.from({ length: 60 }, (_, i) => [`route-${pad(i)}`, 1 / (i + 1), BACKENDS[i % 4]]);
// 入口池的 80 个调用方：只列出请求最多的 50 个，其余写「没有列出」
export const MANY_CALLERS = Array.from({ length: 80 }, (_, i) => `caller-${pad(i)}`);
