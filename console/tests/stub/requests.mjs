// GET /v1/requests 的替身：照 cmd/gateway-console/rows.go 与 internal/gatewaylogs/adapters/filestore/page.go 的规则，
// 对固定数据（fixtures.json）算翻页、结果类别、一个框搜。规则的例子在 contracts/console/request-rules.json，
// 真的后端（cmd/gateway-console/rows_test.go）与这里（tests/stubrequests.spec.ts）各跑一遍同一份。
// 契约在 contracts/console/openapi.yaml 的 GET /v1/requests。

export const CLASSES = ["ok", "blocked", "upstream_error", "unauthenticated", "other"];
const MAX_Q = 128;
const MAX_PAGE = 200;

const isDeny = (d) => String(d.result ?? "").toUpperCase() === "DENY";
const isAllow = (d) => String(d.result ?? "").toUpperCase() === "ALLOW";
const decisionsOf = (row) => (row.decisions ?? []).filter((d) => d.source !== "agentgateway");

export function classOf(row) {
  const ds = decisionsOf(row);
  const denied = ds.filter(isDeny);
  const status = row.gateway?.status ?? 0;
  if (denied.length > 0 && denied.every((d) => String(d.reason ?? "").toUpperCase() === "UNAUTHENTICATED")) return "unauthenticated";
  if (denied.length > 0) return "blocked";
  if (!row.gateway) return "other";
  if (ds.length === 0 && (status === 401 || status === 403)) return "unauthenticated";
  if (status >= 500 && ds.length > 0 && ds.every(isAllow)) return "upstream_error";
  if (status >= 200 && status < 400 && (ds.length === 0 || ds.every(isAllow))) return "ok";
  return "other";
}

export function forwardedOf(row) {
  const ds = decisionsOf(row);
  if (ds.some(isDeny)) return "no";
  if (ds.length > 0 && ds.every(isAllow) && row.gateway && (row.gateway.status ?? 0) > 0) return "yes";
  return "unknown";
}

export function traceIdOf(row) {
  for (const d of decisionsOf(row)) {
    const parts = String(d.traceparent ?? "").split("-");
    if (parts.length === 4 && parts[1].length === 32) return parts[1];
  }
  return null;
}

const linesOf = (row) => [...(row.gateway ? [row.gateway] : []), ...(row.decisions ?? [])];

export function matchesQ(row, q) {
  const needle = q.toLowerCase();
  const has = (v) => typeof v === "string" && v !== "" && v.toLowerCase().includes(needle);
  if (has(traceIdOf(row) ?? "")) return true;
  return linesOf(row).some((e) => ["subject", "tenant", "path", "backend", "decision_id", "request_id", "account", "operation_id", "refused_by"].some((k) => has(e[k])));
}

// 匹配到的路由，写成发布里的名字（internal/gatewaylogs/domain/stats.go 的 RouteOf）：网关行的算数，前面的 default/ 去掉；没有就看判定行。
export const routeOf = (row) => (row.gateway?.route ? row.gateway.route.replace(/^default\//, "") : (decisionsOf(row).find((d) => d.route)?.route ?? ""));

const rowStatus = (row) => (row.gateway ? row.gateway.status : decisionsOf(row).at(-1)?.status) ?? 0;

// 每一行加上后端算好的几项（与 openapi.yaml 的 RequestRow 一致）。
export function derive(row) {
  const dur = row.gateway?.duration_ms;
  return {
    ...row,
    at: row.gateway?.ts ?? row.decisions[0]?.ts,
    class: classOf(row),
    forwarded: forwardedOf(row),
    duration_ms: typeof dur === "number" && dur > 0 ? dur : null,
    trace_id: traceIdOf(row),
  };
}

const b64 = (o) => Buffer.from(JSON.stringify(o)).toString("base64url");

// params: URLSearchParams。rows: 这个池的全部行（新的在前，已经 derive 过）。scenario: 情形名。
// 返回 {status, body}。
export function search(rows, params, scenario, fingerprintBase) {
  const bad = (detail) => ({ status: 400, body: { error: "bad_request", detail } });
  const get = (k) => params.get(k) ?? "";
  let size = 50;
  for (const name of ["limit", "page_size"]) {
    if (get(name) !== "") {
      if (!/^\d+$/.test(get(name))) return bad(name);
      size = Number(get(name));
    }
  }
  if (size < 1 || size > MAX_PAGE) return bad("bad query: limit must be 1 to 200");
  const cls = get("class");
  if (cls && !CLASSES.includes(cls)) return bad("bad query: class must be one of " + CLASSES.join(", "));
  const q = get("q").trim();
  if (Buffer.byteLength(q) > MAX_Q) return bad("bad query: q is longer than 128 bytes");
  if (get("status") !== "" && !(Number(get("status")) >= 100 && Number(get("status")) <= 599)) return bad("status");
  if (get("no_route") && !["true", "false"].includes(get("no_route"))) return bad("no_route must be true or false");
  const noRoute = get("no_route") === "true";
  if (noRoute && get("route")) return bad("bad query: route and no_route exclude each other");
  // 情形 noLogs：范围里每一天都没有日志文件，一行也没有（日志收集整段时间都停了）。
  if (scenario === "noLogs") {
    const since = Date.parse(get("since"));
    const until = Date.parse(get("until"));
    const days = [];
    if (!Number.isNaN(since) && !Number.isNaN(until)) {
      for (let t = Date.UTC(new Date(since).getUTCFullYear(), new Date(since).getUTCMonth(), new Date(since).getUTCDate()); t < until; t += 86400000) days.push(new Date(t).toISOString().slice(0, 10));
    }
    return { status: 200, body: { requests: [], truncated: false, missing_days: days, scan_limit_reached: false, scanned_lines: 0 } };
  }
  const fingerprint = [fingerprintBase, get("subject"), get("backend"), get("decision_id"), get("status"), cls, q.toLowerCase(), get("route"), noRoute].join("\u0000");
  let start = 0;
  if (get("cursor")) {
    let c;
    try {
      c = JSON.parse(Buffer.from(get("cursor"), "base64url").toString("utf8"));
    } catch {
      return bad("bad query: cursor");
    }
    if (!c || typeof c.i !== "number" || c.i < 0) return bad("bad query: cursor");
    if (c.f !== fingerprint) return bad("bad query: the cursor was made for other filters");
    start = c.i + 1;
  }
  const keep = (row) => {
    if (get("subject") && !linesOf(row).some((e) => e.subject === get("subject"))) return false;
    if (get("backend") && !linesOf(row).some((e) => e.backend === get("backend"))) return false;
    if (get("decision_id") && !linesOf(row).some((e) => e.decision_id === get("decision_id"))) return false;
    if (get("status") && String(rowStatus(row)) !== get("status")) return false;
    if (cls && row.class !== cls) return false;
    if (get("route") && routeOf(row) !== get("route")) return false;
    if (noRoute && routeOf(row) !== "") return false;
    return q === "" || matchesQ(row, q);
  };
  // 情形 scanLimit：带条件的查询每次只读 4 行（真的后端是 50 万行），读到就停下并给游标。
  const budget = scenario === "scanLimit" && (cls || q || get("subject") || get("backend") || get("status") || get("decision_id")) ? 4 : Infinity;
  const out = [];
  let last = start - 1;
  let scanned = 0;
  let more = false;
  let hit = false;
  for (let i = start; i < rows.length; i++) {
    if (scanned >= budget) {
      hit = true;
      break;
    }
    scanned++;
    if (keep(rows[i])) {
      if (out.length === size) {
        more = true;
        break;
      }
      out.push(rows[i]);
      last = i;
    } else if (out.length < size) {
      last = i;
    }
  }
  const body = { requests: out, truncated: false, missing_days: [], scan_limit_reached: hit, scanned_lines: scanned };
  if (hit) {
    body.next_cursor = b64({ i: last, f: fingerprint });
  } else if (more) {
    body.next_cursor = b64({ i: last, f: fingerprint });
  }
  body.truncated = body.next_cursor !== undefined;
  if (scenario === "missingDay") body.missing_days = [new Date(Date.now() - 24 * 3600e3).toISOString().slice(0, 10)];
  return { status: 200, body };
}
