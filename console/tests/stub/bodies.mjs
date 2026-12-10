// GET /v1/requests/detail 的替身（ADR-0033 工作包 1）：一个请求的请求头与正文。
// 固定数据在 fixtures.json 的 request_bodies 里：rows 说某池的第几行带哪个 req_id（替身把它放进网关行里，与真的 gateway-logd 一样），
// cases 是操作员得到的应答。查看者的应答由同一个 case 去掉后端去掉的东西（头、缩短的头、正文）得到：规则与
// internal/opsconsole/application/bodies.go 的 present 一样，tests/viewer.spec.ts 与 bodies.spec.ts 核对没有一个字漏出去。
// 契约在 contracts/console/openapi.yaml 的 RequestBodies。

const REQ_ID = /^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$/;

// 给一个池的行加上 req_id。rows 是 derive 之后、新的在前的那一批（复制，不改固定数据）。
export function withReqIds(rows, pool, table) {
  const ids = table.rows[pool] ?? {};
  return rows.map((row, i) => {
    const id = ids[String(i)];
    if (!id || !row.gateway) return row;
    return { ...row, gateway: { ...row.gateway, req_id: id } };
  });
}

const facts = (side) => ({ headers_state: side.headers_state, body_state: side.body_state, body_size: side.body_size, body_truncated: side.body_truncated, why: side.why });

// params: URLSearchParams；role: operator 或 viewer；pools: 池名到种类。返回 {status, body}。
export function detail(table, params, role, pools, poolOff = false) {
  const bad = (d) => ({ status: 400, body: { error: "bad_request", detail: d } });
  const pool = params.get("pool") ?? "";
  if (!pool) return bad("pool is required");
  if (!(pool in pools)) return { status: 404, body: { error: "not_found", detail: `unknown pool ${JSON.stringify(pool)}` } };
  if (!params.get("ts") || Number.isNaN(Date.parse(params.get("ts")))) return bad("ts is required and must be RFC 3339");
  const id = params.get("req_id") ?? "";
  const view = role === "operator" ? "full" : "facts";
  const answer = (state, req = null, resp = null) => ({ status: 200, body: { state, view, req_id: id, req, resp } });
  if (id === "") return answer(poolOff ? "pool_off" : "no_req_id");
  if (!REQ_ID.test(id)) return bad("req_id");
  const c = table.cases[id];
  if (!c || c.pool !== pool) return answer("not_in_file"); // 这个池里没有这一行
  if (c.state !== "ok") return answer(c.state);
  const side = (s) => (view === "full" ? s : facts(s));
  return answer("ok", side(c.req), side(c.resp));
}

// POST /v1/requests/body/reveal 的替身：整份正文在 fixtures 的 request_bodies.whole 里。成功时给出审计事件（server.mjs 记下，修改记录里看得到）。
export function reveal(table, body, sub, pools, auditDown) {
  const bad = (d) => ({ status: 400, body: { error: "bad_request", detail: d } });
  const keys = Object.keys(body ?? {});
  if (keys.some((k) => !["pool", "ts", "req_id", "side"].includes(k))) return bad("unknown field");
  const { pool, ts, req_id: id, side } = body ?? {};
  if (!pool || !ts || !id) return bad("pool, ts and req_id are required");
  if (side !== "req" && side !== "resp") return bad("side must be req or resp");
  if (!REQ_ID.test(id)) return bad("req_id");
  if (!(pool in pools)) return { status: 404, body: { error: "not_found", detail: `unknown pool ${JSON.stringify(pool)}` } };
  const answer = (state, extra = {}) => ({ status: 200, body: { state, req_id: id, side, body: null, body_size: null, body_truncated: false, ...extra } });
  const c = table.cases[id];
  if (!c || c.pool !== pool) return answer("not_in_file");
  if (c.state !== "ok") return answer(c.state);
  const stored = c[side];
  const whole = table.whole[`${id}:${side}`];
  if (stored.body_state !== "recorded" || whole === undefined) return answer("no_body");
  if (auditDown) return { status: 500, body: { error: "audit_not_written" } };
  const at = new Date().toISOString();
  const record = { time: at, sub, role: "operator", operation: "request.body.reveal", pool, target: `${id}:${side}`, reason: "", result: "ok" };
  return {
    status: 200,
    body: { state: "ok", req_id: id, side, body: whole, body_size: stored.body_size, body_truncated: stored.body_truncated },
    audit: { time: at, sub, role: "operator", pool, operation: "request.body.reveal", target: `${id}:${side}`, reason: "", result: "ok", via_console: true, console_record: record, limiter_record: null },
  };
}
