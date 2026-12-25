// 替身后端：给浏览器测试用。纯 Node，没有依赖。
//
// 它做两件事：
//   1. 提供 console/dist，规则与 cmd/gateway-console/static.go 一样（只有 .html .css .js .svg），发同样的 CSP 头，
//      所以页面里的内联样式、内联脚本、别的来源的字体在测试里会被浏览器拦下并报出来。
//   2. 在 /ops/v1/… 上答 fixtures.json 里的固定数据。数据的形状照真的处理器写出来的（见 fixtures.json 的说明），
//      不是自己发明的；tests/contracts/test_console_stub_fixtures.py 核对每个应答的顶层字段都在 contracts/console/openapi.yaml 里。
//
// 情形（scenario）由浏览器的 cookie  idp_stub=<情形>.<编号> 选，编号把一个测试的请求记录与别的测试分开：
//   normal      正常，操作员
//   viewer      查看者
//   empty       空：各张表都没有行
//   quiet       几乎没有流量：每张表一两行
//   lull        三个池都正常，没有「需要处理」；最近 3 小时没有请求，更早的有；别的表照 normal
//   poolDown    sfintl 池的看守读不到（总览里 keeper_error），它的撤销表与操作封禁表 502
//   poolDownFresh 同 poolDown，但「需要处理」里还没有「看守读不到」（读不到不到一分钟）
//   keeperStale sfintl 的看守数据过期（最近一次看是 10 分钟前，状态 stale）
//   limiterDown 入口池的限流服务读不到（总览里 reachable=false，封禁表与额度表 502，改动记录 unavailable）
//   backendDown 整个后端不应答（连接直接断开）
//   expired     登录过期：所有 /v1 都是 401
//   denied      不在名单上：所有 /v1 都是 403（正文是 {"error":"forbidden","sub":…}，和真的一样）
//   allAttention 正常，但总览的「需要处理」十八种各有一项（fixtures.json 的 attention_all）
//   backendErrors 正常，但最近 15 分钟 ingress 的后端 items 有四成请求出错（流量数字和总览的「需要处理」都是）
//   slow        正常，但每个 GET 慢 1.5 秒（看加载中的占位）
//   scanLimit   正常，但请求查询带条件（class、q、调用方……）时每次只读 4 行就停下，给 scan_limit_reached 与游标（真的后端的上限是 50 万行）
//   missingDay  正常，但请求查询的 missing_days 是昨天
//   noLogs      正常，但请求查询范围里每一天都没有日志文件：没有行，missing_days 是范围里的每个 UTC 日
//   requestsDown 正常，但请求查询（只有它）答 502
//   statsGap    正常，但 gateway-logd 45 分钟前停了 15 分钟：流量数字里那一段没有格子（序列里是 null），停和起的那两个分钟只听了一部分
//   statsDown   gateway-logd 45 分钟前停了，到现在没起：最后一个格子在 45 分钟前；总览的「需要处理」多一项「日志收集没在跑」（每个池一项）
//   statsNone   一个格子也没有、也没有存活标记（gateway-logd 从来没有跑过这个版本）；总览同样多出「日志收集没在跑」
//   （流量数字的另两种情形是 quiet、empty，见 stats.mjs；最近 6 分钟「还在变」每个情形都有）
//   noEnv       正常，但 /v1/me 没有 environment（启动时没给 --environment-label）
//   evilEnv     正常，但 environment 是一段 HTML（真的后端不会放行这样的值；页面要当文本显示）
//   historyDown 正常，但看守读不到发布历史（池页的发布列表、路由、差别：502 downstream_error，下游 503 history_unavailable）
//   fabricIdle  正常，但 Fabric 的状态口还没有收到过任何发布意图
//   fabricDown  正常，但 Fabric 的状态口读不到（502 downstream_unreachable）
//   poolBodiesOff 正常，但池清单说这些池不记头与正文（record_bodies:false）：没有 req_id 的请求的详情答 pool_off
//   revealAuditDown 正常，但「显示完整」写不成审计行（500 audit_not_written，没有正文）
//   access      正常，请求是几个客户调在用的发布里的接口，有两种没有开通被拒的（fixtures.json 的 requests_access）
//   grantsOff   正常，但限流服务没有打开接口权限（旧版本）：三个口都是 404 grants_not_configured
//   many        每张表都有很多行（many.mjs）
//   historyMismatch 正常，但看守报告万邦池在跑的快照与发布历史里最后生效的那一条的不一致
//
// 写操作的几个固定的触发（理由写成这几个词；形状照 internal/opsconsole 的 Surface 与 Mutate 写出来的，见 console/src/writes.ts）：
//   rollbackOff 池的看守没有打开回滚的开关（pooldetail.mjs）
//   池回滚的几种结果见 rollback.mjs 开头（做成之后发布列表真的多一条 rollback）
//   dup（封禁的值）           409 already_blocked
//   stale-test                409 version_conflict（额度表、接口权限）
//   max_requests 为 1 的规则  422 invalid_rules
//   not-persisted             已生效但没有写进文件：封禁是 502 downstream_error，下游是 500 block_in_effect_not_persisted；
//                             停用账户、停用操作是 502 downstream_error，下游的 outcome 是 REVOKED_NOT_WRITTEN、BANNED_NOT_WRITTEN
//   unknown-result            不知道有没有生效：502 downstream_unreachable
//   record-missing            下游改了，控制台的记录没写成：500 change_in_effect_console_audit_not_written
//
// 控制口：GET /__stub/log?id=<编号> 给出这个编号收到的 /v1 请求（方法、路径、查询、正文）；POST /__stub/reset?id=<编号> 清掉。
import fs from "node:fs";
import http from "node:http";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { derive, search as searchRequests } from "./requests.mjs";
import { backendErrorItems, stats as statsReport } from "./stats.mjs";
import { poolDetail } from "./pooldetail.mjs";
import { rollback, view } from "./rollback.mjs";
import { many } from "./many.mjs";
import { bodyPart, detail as bodiesDetail, reveal as bodiesReveal, withReqIds } from "./bodies.mjs";

const here = path.dirname(fileURLToPath(import.meta.url));
const args = new Map();
for (let i = 2; i < process.argv.length; i += 2) args.set(process.argv[i], process.argv[i + 1]);
const port = Number(args.get("--port") ?? 19290);
const dist = path.resolve(args.get("--dist") ?? path.join(here, "../../dist"));
const BASE = "/ops";
const ORIGIN = `http://127.0.0.1:${port}`;

// 与 cmd/gateway-console/static.go 里的 Content-Security-Policy 逐字相同。核对用：tests/csp.spec.ts 读 static.go 比较。
const PAGE_CSP = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'";
const API_CSP = "default-src 'none'; frame-ancestors 'none'";

const fixtures = JSON.parse(fs.readFileSync(path.join(here, "fixtures.json"), "utf8"));
const baseTime = Date.parse(fixtures.base_time);
const crowded = many(fixtures);

// 固定数据里所有的时间都按「现在」平移，页面上看到的「几分钟前」「还剩几天」才讲得通。
const ISO = /\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?Z/g;
function shifted(value, now = Date.now()) {
  const delta = now - baseTime;
  return JSON.parse(
    JSON.stringify(value).replace(ISO, (s) => {
      const t = Date.parse(s) + delta;
      const fraction = /\.\d+/.exec(s);
      return fraction ? new Date(t).toISOString() : new Date(t).toISOString().replace(/\.\d+Z$/, "Z");
    }),
  );
}

// 与后端 Attention 的排序一样：要处理在前，同级按池名，再按种类名。
const bySeverity = (a, b) =>
  (a.severity === b.severity ? 0 : a.severity === "action" ? -1 : 1) || (a.pool < b.pool ? -1 : a.pool > b.pool ? 1 : 0) || (a.kind < b.kind ? -1 : a.kind > b.kind ? 1 : 0);

const POOL_DETAIL_ROUTES = new Set(["/v1/pools/releases", "/v1/pools/release-routes", "/v1/pools/release-diff", "/v1/pools/fabric"]);
const POOLS = { wanbexpress: "egress", sfintl: "egress", ingress: "ingress" };
const log = new Map(); // 编号 -> 请求记录
const reveals = new Map(); // 编号 -> 这个测试做过的「显示完整」（修改记录里要看得到）
const ONBOARDING = new Set(["onboardOn", "onboardDown"]);
const rolledBack = new Map(); // 编号 -> 这个测试做过的池回滚（rollback.mjs）

function scenarioOf(req) {
  const m = /(?:^|;\s*)idp_stub=([a-zA-Z]+)\.([\w-]+)/.exec(req.headers.cookie ?? "");
  return m ? { name: m[1], id: m[2] } : { name: "normal", id: "default" };
}

function send(res, status, body, extra = {}) {
  const text = typeof body === "string" ? body : JSON.stringify(body);
  res.writeHead(status, { "Content-Type": "application/json", ...extra });
  res.end(text);
}

// ---- 静态页面 ----

const TYPES = { ".html": "text/html; charset=utf-8", ".css": "text/css; charset=utf-8", ".js": "text/javascript; charset=utf-8", ".svg": "image/svg+xml" };

function serveStatic(req, res, rel) {
  if (req.method !== "GET" && req.method !== "HEAD") return send(res, 405, { error: "method not allowed" });
  const cleaned = path.posix.normalize("/" + rel);
  const target = cleaned === "/" ? "/index.html" : cleaned;
  const ext = path.posix.extname(target).toLowerCase();
  const name = path.posix.basename(target);
  if (!TYPES[ext] || name.startsWith(".") || cleaned.includes("..")) return notFound(res);
  const full = path.join(dist, target);
  if (!full.startsWith(dist + path.sep)) return notFound(res);
  let data;
  try {
    data = fs.readFileSync(full);
  } catch {
    return notFound(res);
  }
  res.writeHead(200, {
    "Content-Type": TYPES[ext],
    "X-Content-Type-Options": "nosniff",
    "Referrer-Policy": "no-referrer",
    "X-Frame-Options": "DENY",
    "Content-Security-Policy": PAGE_CSP,
    "Cache-Control": "no-store",
  });
  res.end(req.method === "HEAD" ? undefined : data);
}

function notFound(res) {
  res.writeHead(404, { "Content-Type": "text/plain; charset=utf-8" });
  res.end("404 page not found\n");
}

// ---- /v1 ----

function bodyOf(req) {
  return new Promise((resolve) => {
    const chunks = [];
    req.on("data", (c) => chunks.push(c));
    req.on("end", () => resolve(Buffer.concat(chunks).toString("utf8")));
  });
}

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

async function api(req, res, url, scenario) {
  const record = { method: req.method, path: url.pathname, query: Object.fromEntries(url.searchParams), body: null };
  const bucket = log.get(scenario.id) ?? [];
  log.set(scenario.id, bucket);
  const common = { "Cache-Control": "no-store", "Content-Security-Policy": API_CSP, "X-Content-Type-Options": "nosniff", "X-Frame-Options": "DENY" };
  const reply = (status, body, extra = {}) => send(res, status, body, { ...common, ...extra });

  if (scenario.name === "backendDown") {
    // 真的连不上：连接直接断开，fetch 抛网络错误。
    bucket.push(record);
    req.socket.destroy();
    return;
  }
  if (scenario.name === "expired") {
    bucket.push(record);
    return reply(401, { error: "unauthenticated" }, { "WWW-Authenticate": 'Bearer realm="ops-console"' });
  }
  if (scenario.name === "denied") {
    bucket.push(record);
    return reply(403, { error: "forbidden", sub: fixtures.get["/v1/me"].sub });
  }
  if (scenario.name === "slow" && req.method === "GET") await sleep(1500);
  if (url.pathname in WP4_ROUTES) {
    bucket.push(record);
    return workPackage4(req, url, scenario, reply);
  }

  const route = url.pathname.replace(/^\/v1/, "/v1");
  // 池页的四个读口（pooldetail.mjs）：固定数据在 fixtures.json 的 pool_detail 里，不在 get 里
  if (POOL_DETAIL_ROUTES.has(route)) {
    bucket.push(record);
    if (req.method !== "GET") return reply(405, { error: "method_not_allowed" }, { Allow: "GET" });
    const out = poolDetail({ ...fixtures, pool_detail: view((scenario.name === "many" ? crowded : fixtures).pool_detail, rolledBack.get(scenario.id)) }, scenario.name, route, url.searchParams, shifted);
    return reply(out.status, out.body);
  }
  // 客户文档页的自动更新：只有入口池接上了。docsFailed：没换成，网上还是上一次的；docsBehind：正在换；noEnv：没有接上
  if (route === "/v1/docs") {
    bucket.push(record);
    const p = url.searchParams.get("pool") ?? "";
    if (!(p in POOLS)) return reply(404, { error: "not_found" });
    if (p !== "ingress" || scenario.name === "noEnv") return reply(200, { pool: p, configured: false });
    const now = fixtures.pool_detail.releases.ingress.current;
    const at = (minutes) => new Date(Date.now() - minutes * 60_000).toISOString().replace(/\.\d+Z$/, "Z");
    const docs = structuredClone(fixtures.docs);
    Object.assign(docs.status, { checked_at: at(1), written_at: at(20), release: now });
    if (scenario.name === "docsNever") docs.status = null;
    if (scenario.name === "docsFailed" || scenario.name === "docsBehind") Object.assign(docs.status, { written_at: at(3000), release: now - 1, operations: 5 });
    if (scenario.name === "docsFailed") Object.assign(docs.status, { state: "failed", reason: "openapi_unreadable", app: "orders" });
    return reply(200, docs);
  }
  // 在页面上建客户账号（ADR-0044）：没有接上代建程序时两个路径都是 404，与真的一样。onboardDown：接上了，程序没有应答
  if (route.startsWith("/v1/onboarding") && !ONBOARDING.has(scenario.name)) {
    bucket.push(record);
    return reply(404, { error: "not_found" });
  }
  if (route === "/v1/onboarding" && req.method === "GET") {
    bucket.push(record);
    return scenario.name === "onboardDown" ? reply(502, { error: "downstream_unreachable" }) : reply(200, fixtures.onboarding);
  }
  // 一个请求的头与正文（bodies.mjs）：不在 fixtures.get 里；角色决定给多少
  if (route === "/v1/requests/detail") {
    bucket.push(record);
    if (req.method !== "GET") return reply(405, { error: "method_not_allowed" }, { Allow: "GET" });
    const out = bodiesDetail(fixtures.request_bodies, url.searchParams, scenario.name === "viewer" ? "viewer" : "operator", POOLS, scenario.name === "poolBodiesOff");
    return reply(out.status, out.body);
  }
  if (route === "/v1/requests/body") {
    bucket.push(record);
    if (req.method !== "GET") return reply(405, { error: "method_not_allowed" }, { Allow: "GET" });
    const out = bodyPart(fixtures.request_bodies, url.searchParams, scenario.name === "viewer" ? "viewer" : "operator", POOLS);
    return reply(out.status, out.body);
  }
  const known = route in fixtures.get || route in fixtures.post || route === "/v1/requests/body/reveal";
  if (!known) {
    bucket.push(record);
    return reply(404, { error: "not_found" });
  }
  const role = scenario.name === "viewer" ? "viewer" : "operator";

  if (req.method === "POST" && route === "/v1/requests/body/reveal") {
    const text = await bodyOf(req);
    try {
      record.body = JSON.parse(text);
    } catch {
      record.body = text;
    }
    bucket.push(record);
    // 与真的一样：角色、Origin、Content-Type 在读正文之前；不要理由
    if (role !== "operator") return reply(403, { error: "forbidden" });
    if (req.headers.origin !== ORIGIN) return reply(403, { error: "origin_not_allowed" });
    if (!String(req.headers["content-type"] ?? "").startsWith("application/json")) return reply(415, { error: "content_type_must_be_json" });
    if (typeof record.body !== "object" || record.body === null) return reply(400, { error: "bad_request" });
    const out = bodiesReveal(fixtures.request_bodies, record.body, fixtures.get["/v1/me"].sub, POOLS, scenario.name === "revealAuditDown");
    if (out.audit) reveals.set(scenario.id, [out.audit, ...(reveals.get(scenario.id) ?? [])]);
    return reply(out.status, out.body);
  }
  if (req.method === "POST") {
    // 与 internal/opsconsole/adapters/httpapi/handler.go 的顺序一致：角色、Origin、Content-Type，之后才读正文。
    if (!(route in fixtures.post)) {
      bucket.push(record);
      return reply(405, { error: "method_not_allowed" }, { Allow: "GET" });
    }
    const text = await bodyOf(req);
    try {
      record.body = JSON.parse(text);
    } catch {
      record.body = text;
    }
    bucket.push(record);
    if (role !== "operator") return reply(403, { error: "forbidden" });
    if (req.headers.origin !== ORIGIN) return reply(403, { error: "origin_not_allowed" });
    if (!String(req.headers["content-type"] ?? "").startsWith("application/json")) return reply(415, { error: "content_type_must_be_json" });
    const b = record.body ?? {};
    // 池回滚（rollback.mjs）：理由与别的检查在那里，应答是几种固定结果，做成之后池页的读口跟着变。
    if (route === "/v1/pools/rollback") {
      // 理由写成 slow-keeper：看守做得慢（页面要把控制键灰掉、不让第二次提交）
      if (b.reason === "slow-keeper") await sleep(1500);
      const out = rollback(fixtures, scenario, b, rolledBack, shifted);
      return reply(out.status, out.body);
    }
    const reason = typeof b.reason === "string" ? b.reason : "";
    if (!reason || Buffer.byteLength(reason) > 512) return reply(400, { error: "bad_request", detail: "reason must be 1 to 512 bytes" });
    // 几个固定的触发：值叫 dup 的封禁已经存在；理由写成 stale-test 的额度表改动得到 409（别人刚改过）。
    if (route === "/v1/blocks" && b.value === "dup") return reply(409, { error: "already_blocked", block: shifted(fixtures.get["/v1/blocks"].blocks[0]) });
    if (route.startsWith("/v1/grants/") && scenario.name === "grantsOff") return reply(404, { error: "grants_not_configured" });
    if ((route === "/v1/limits/upsert_rule" || route === "/v1/limits/remove_rule" || route.startsWith("/v1/grants/")) && reason === "stale-test")
      return reply(409, { error: "version_conflict", current_version: "9f2c4e7a1b63" });
    if (route === "/v1/limits/upsert_rule" && b.rule && b.rule.max_requests === 1) return reply(422, { error: "invalid_rules", detail: "rule rejected by the stub: max_requests 1" });
    // 三种非常规的结局（理由写成触发词）。
    if (reason === "unknown-result") return reply(502, { error: "downstream_unreachable" });
    let ok;
    if (route === "/v1/onboarding/clients") {
      // 名字写成 Taken：已经有了；理由写成触发词：建了一半、建得慢、名单和修改记录没写成
      if (b.name === "Taken") return reply(422, { error: "name_taken", detail: "" });
      if (reason === "half-made") return reply(502, { error: "maybe_created", detail: "登记受众：HTTP 500。没建成的客户端 c-left 也没有删掉，要在 Gatekeeper 里手动删。" });
      if (reason === "slow-create") await sleep(1500);
      ok = structuredClone(fixtures.post[route]);
      const known = fixtures.onboarding.tenants.find((t) => t.id === b.tenant);
      Object.assign(ok, known ? { tenant_id: known.id, tenant_name: known.name } : { tenant_id: "t-new", tenant_name: b.new_tenant });
      if (reason === "unlogged") Object.assign(ok, { listed: false, audit_written: false });
    } else if (route === "/v1/revocations") {
      ok = shifted(fixtures.post[route]);
      Object.assign(ok, { account_id: b.account_id, revoked: b.revoked === true, outcome: b.revoked ? "REVOKED" : "LIFTED" });
    } else if (route === "/v1/operation-bans") {
      ok = shifted(fixtures.post[route]);
      Object.assign(ok, { operation_id: b.operation_id, banned: b.banned === true, outcome: b.banned ? "BANNED" : "LIFTED" });
    } else {
      ok = shifted(fixtures.post[route]);
    }
    if (reason === "not-persisted") {
      if (route === "/v1/blocks")
        return reply(502, { error: "downstream_error", downstream_status: 500, downstream: { ...ok, in_effect: true, persisted: false, error: "block_in_effect_not_persisted" } });
      if (route === "/v1/revocations" || route === "/v1/operation-bans") {
        const stop = b.revoked === true || b.banned === true;
        const outcome = stop ? (route === "/v1/revocations" ? "REVOKED_NOT_WRITTEN" : "BANNED_NOT_WRITTEN") : "LIFT_NOT_WRITTEN";
        return reply(502, { error: "downstream_error", downstream_status: 500, downstream: { ...ok, outcome, http_status: 500 } });
      }
    }
    if (reason === "record-missing") return reply(500, { error: "change_in_effect_console_audit_not_written", downstream: ok });
    return reply(200, ok);
  }

  if (req.method !== "GET") {
    bucket.push(record);
    return reply(405, { error: "method_not_allowed" });
  }
  bucket.push(record);
  if (!(route in fixtures.get)) return reply(405, { error: "method_not_allowed" }, { Allow: "POST" });

  const data = shifted((scenario.name === "many" ? crowded : fixtures).get[route]);
  const pool = url.searchParams.get("pool") ?? "";
  const q = (k) => url.searchParams.get(k) ?? "";
  const needPool = (kind) => {
    if (!pool) return null;
    if (!(pool in POOLS) || POOLS[pool] !== kind) {
      reply(404, { error: "not_found", detail: `unknown pool ${JSON.stringify(pool)}` });
      return true; // 已经答过了：调用的地方见到它就停
    }
    return null;
  };
  const empty = scenario.name === "empty";
  const quiet = scenario.name === "quiet";

  switch (route) {
    case "/v1/me":
      data.role = role;
      if (scenario.name === "noEnv") {
        delete data.environment;
        delete data.site;
      }
      // onboardOn：几个地址都配了，也接上了代建客户账号的程序
      if (ONBOARDING.has(scenario.name)) Object.assign(data.site, { api_base: "https://api.idp.test", token_url: "https://gk.idp.test/oauth2/token", onboarding: true });
      if (scenario.name === "evilEnv") data.environment = "<img src=x onerror=alert(1)>";
      return reply(200, data);
    case "/v1/overview": {
      if (empty) {
        data.attention = [];
        for (const p of data.pools) {
          p.certificates = [];
          delete p.nearest_certificate;
          if (p.limiter) Object.assign(p.limiter, { rules: 0, buckets: 0, active_blocks: 0, blocks_older_than_7_days: 0 });
        }
      }
      if (scenario.name === "lull") {
        data.attention = [];
        for (const p of data.pools) {
          for (const c of [...p.certificates, p.nearest_certificate]) if (c.days_left < 60) Object.assign(c, { days_left: 300, not_after: new Date(Date.now() + 300 * 86400_000).toISOString() });
          if (p.limiter) p.limiter.blocks_older_than_7_days = 0;
        }
      }
      if (quiet) {
        const l = data.pools.find((p) => p.limiter).limiter;
        Object.assign(l, { buckets: 1, active_blocks: 1, blocks_older_than_7_days: 0 });
        data.attention = data.attention.filter((a) => a.kind !== "blocks_stale");
      }
      if (scenario.name === "poolDown" || scenario.name === "poolDownFresh") {
        const p = data.pools.find((x) => x.name === "sfintl");
        p.keeper = { health: "unreachable", release: null };
        p.keeper_error = 'Get "http://127.0.0.1:19161/metrics": dial tcp 127.0.0.1:19161: connect: connection refused';
        // 读不到看守时只剩「看守读不到」和不靠看守的项（证书）。
        data.attention = data.attention.filter((a) => a.pool !== "sfintl" || a.kind === "certificate_expiring");
        // poolDownFresh：控制台刚启动，「看守读不到」还没有持续满一分钟，所以「需要处理」里还没有这一项。
        if (scenario.name === "poolDown") {
          data.attention.push({ kind: "keeper_down", pool: "sfintl", severity: "action", since: shifted("2026-12-09T07:50:00Z"), facts: { last_reachable_at: shifted("2026-12-09T07:49:40Z") } });
          data.attention.sort(bySeverity);
        }
      }
      if (scenario.name === "keeperStale") {
        // 看守在跑，但最近一次看已经是 10 分钟前（间隔 5 秒）：数据过期，靠看守才知道的几项不知道。
        const p = data.pools.find((x) => x.name === "sfintl");
        p.keeper.health = "stale";
        p.keeper.last_look_at = shifted("2026-12-09T07:50:00Z");
        data.attention.push({ kind: "keeper_stale", pool: "sfintl", severity: "watch", facts: { look_interval_seconds: 5, threshold_looks: 5, last_look_at: shifted("2026-12-09T07:50:00Z"), seconds_since_last_look: 600 } });
        data.attention.sort(bySeverity);
      }
      if (scenario.name === "allAttention") {
        data.attention = shifted(fixtures.attention_all).sort(bySeverity);
      }
      if (scenario.name === "statsDown" || scenario.name === "statsNone") {
        // 日志收集没在跑：一个 gateway-logd 一项（pool 为空，facts.pools 是它管的池），要留意。statsDown 的存活标记是 45 分钟前的，statsNone 没有标记。
        const names = data.pools.map((p) => p.name).sort();
        const ago45 = new Date(Date.now() - 45 * 60_000).toISOString().replace(/\.\d+Z$/, "Z");
        data.attention.push(
          scenario.name === "statsDown"
            ? { kind: "log_collection_down", pool: "", severity: "watch", since: ago45, facts: { marker: "stale", stale_after_seconds: 120, last_alive_at: ago45, seconds_since_alive: 2700, pools: names } }
            : { kind: "log_collection_down", pool: "", severity: "watch", facts: { marker: "missing", stale_after_seconds: 120, pools: names } },
        );
        data.attention.sort(bySeverity);
      }
      if (scenario.name === "backendErrors") {
        data.attention.push(...backendErrorItems(scenario.name));
        data.attention.sort(bySeverity);
      }
      if (scenario.name === "historyMismatch") {
        // 看守报告池里在跑的快照，与发布历史里最后生效的那一条的不是同一份（pool_detail 里万邦池 #12 是 0848…）
        const p = data.pools.find((x) => x.name === "wanbexpress");
        p.keeper.release = { ...p.keeper.release, snapshot: "c0ffee" + p.keeper.release.snapshot.slice(6) };
      }
      if (scenario.name === "limiterDown") {
        const p = data.pools.find((x) => x.limiter);
        p.limiter = { reachable: false, error: "limiter admin API is not answering", rules: 0, buckets: 0, last_load_error: null, active_blocks: 0, blocks_older_than_7_days: 0 };
        data.attention = data.attention.filter((a) => a.kind !== "blocks_stale");
        data.attention.push({ kind: "limiter_unreachable", pool: p.name, severity: "action", facts: {} });
        data.attention.sort(bySeverity);
      }
      return reply(200, data);
    }
    case "/v1/stats": {
      if (pool && !(pool in POOLS)) return reply(404, { error: "not_found", detail: `unknown pool ${JSON.stringify(pool)}` });
      const out = statsReport(url.searchParams, scenario.name, pool);
      return reply(out.status, out.body);
    }
    case "/v1/requests": {
      if (!pool) return reply(400, { error: "bad_request", detail: "pool is required" });
      if (!(pool in POOLS)) return reply(404, { error: "not_found", detail: `unknown pool ${JSON.stringify(pool)}` });
      if (scenario.name === "requestsDown") return reply(502, { error: "downstream_unreachable", detail: "dial tcp 10.0.0.7:9000: connect: connection refused" });
      let rows = POOLS[pool] === "egress" ? shifted(fixtures.requests_egress) : scenario.name === "access" ? shifted(fixtures.requests_access) : data.requests;
      // 两个出站池用同一批固定行；判定编号在真的日志里不会重复，所以第二个池的换一个
      if (pool === "sfintl") rows = JSON.parse(JSON.stringify(rows).replaceAll('"dec-', '"dec-5f'));
      if (empty) rows = [];
      if (quiet) rows = rows.slice(0, 1);
      const out = searchRequests(withReqIds(rows.map(derive), pool, fixtures.request_bodies), url.searchParams, scenario.name, pool);
      return reply(out.status, out.body);
    }
    case "/v1/grants": {
      const wrong = needPool("ingress");
      if (wrong) return wrong;
      if (scenario.name === "limiterDown") return reply(502, { error: "downstream_unreachable" });
      if (scenario.name === "grantsOff") return reply(404, { error: "grants_not_configured" });
      if (empty || quiet) data.entries = [];
      return reply(200, data);
    }
    case "/v1/blocks":
    case "/v1/limits": {
      const wrong = needPool("ingress");
      if (wrong) return wrong;
      if (scenario.name === "limiterDown") return reply(502, { error: "downstream_unreachable" });
      if (route === "/v1/blocks") {
        if (empty) data.blocks = [];
        if (quiet) data.blocks = data.blocks.slice(0, 1);
      } else if (empty) {
        data.rules = [];
        data.buckets = 0;
      } else if (quiet) {
        data.rules = data.rules.slice(0, 1);
        data.buckets = 1;
      }
      return reply(200, data);
    }
    case "/v1/changes": {
      // 与 internal/opsconsole/application/changes.go 一样：时间段 [since, until) 挑事件，total 是挑完之后的条数，再跳过 offset 条给至多 limit 条
      const limit = Number(q("limit") || 50);
      const offset = Number(q("offset") || 0);
      const instant = (k) => (q(k) ? Date.parse(q(k)) : null);
      const [since, until] = [instant("since"), instant("until")];
      if (!(limit >= 1 && limit <= 500) || !(offset >= 0) || Number.isNaN(since) || Number.isNaN(until) || (since !== null && until !== null && since >= until)) return reply(400, { error: "bad_request" });
      const within = (r) => (since === null || Date.parse(r.time) >= since) && (until === null || Date.parse(r.time) < until);
      let rows = data.records;
      if (empty) rows = [];
      if (quiet) rows = rows.slice(0, 1);
      if (q("pool")) rows = rows.filter((r) => r.pool === q("pool"));
      if (q("source")) rows = rows.filter((r) => r.source === q("source"));
      rows = rows.filter(within).slice(0, Math.min(limit, 200));
      let events = [...(reveals.get(scenario.id) ?? []), ...data.events];
      if (empty) events = [];
      if (quiet) events = events.slice(0, 1);
      if (q("pool")) events = events.filter((e) => e.pool === q("pool"));
      if (q("source") === "console") events = events.filter((e) => e.console_record);
      if (q("source") === "limiter") events = events.filter((e) => e.limiter_record);
      events = events.filter(within);
      const body = { records: rows, events, total: 0, until: q("until") || new Date().toISOString() };
      if (scenario.name === "limiterDown") {
        body.records = rows.filter((r) => r.source === "console");
        // 限流服务不应答：只剩控制台那一行，配对的事件里限流服务那一边没有了；只有限流服务一行的事件整条没有。
        body.events = events
          .filter((e) => e.console_record)
          .map((e) => {
            if (!e.limiter_record) return e;
            const { before, after, ...rest } = e;
            return { ...rest, limiter_record: null };
          });
        body.unavailable = ["ingress"];
      }
      // 情形 many：限流服务一次只给 200 行，更早的事只剩控制台那一行
      if (scenario.name === "many" && q("source") !== "console") {
        const before = new Date(Date.now() - 34 * 86400_000).toISOString();
        if (since === null || since < Date.parse(before)) body.cut_short = [{ source: "limiter", pool: "ingress", before }];
        body.events = body.events.map((e) => {
          if (!e.limiter_record || e.time >= before) return e;
          const { before: b, after, ...rest } = e;
          return { ...rest, limiter_record: null };
        });
      }
      body.total = body.events.length;
      body.events = body.events.slice(offset, offset + limit);
      return reply(200, body);
    }
    case "/v1/roles":
      return reply(200, data);
    case "/v1/audit": {
      let rows = data.records;
      if (empty) rows = [];
      if (quiet) rows = rows.slice(0, 1);
      if (q("trace_id")) rows = rows.filter((r) => r.trace_id === q("trace_id"));
      if (q("decision_id")) rows = rows.filter((r) => r.decision_id === q("decision_id"));
      if (q("outcome")) rows = rows.filter((r) => r.outcome === q("outcome"));
      return reply(200, { records: rows.slice(0, Number(q("limit") || 50)) });
    }
    case "/v1/revocations":
    case "/v1/operation-bans": {
      const wrong = needPool("egress");
      if (wrong) return wrong;
      if (scenario.name === "poolDown" && pool === "sfintl") return reply(502, { error: "downstream_unreachable" });
      // 固定数据是 wanbexpress 的；别的池、空情形的表是空的。
      if (empty || pool === "sfintl") {
        if (data.revoked_accounts) data.revoked_accounts = [];
        if (data.banned_operations) data.banned_operations = [];
      }
      if (quiet && data.revoked_accounts) data.revoked_accounts = [];
      return reply(200, data);
    }
    default:
      return reply(404, { error: "not_found" });
  }
}

// ---- ADR-0032 工作包 4：调用方名单与限流服务的用量（固定数据在 fixtures.json 的 callers_names 与 limits_usage） ----
//
// 情形（cookie idp_stub 的值）：
//   callersNone        没有给 --callers-file：status not_configured
//   callersStale       名单读不成，沿用上一份：status stale，有 error 与 error_at
//   callersUnreadable  名单读不成，也没有上一份：status unreadable，没有条目
//   callersOld         名单正常，但是 45 天前生成的
//   usageIdle          用量读口答「每条规则现在都没有桶」（额度规则页那一列写“—”）
//   usageDown          只有用量读口读不到（502 downstream_unreachable），额度表与封禁表照常
//   limiterDown        限流服务读不到：用量是 502 downstream_unreachable（与额度表、封禁表一样）
//   empty              用量里每条规则都没有桶
//   别的情形（含 viewer）：名单 ok，用量是固定数据。出站池没有限流服务：404 no_limiter。
// 写方法是 405（Allow: GET），与真的处理器一样。
const WP4_ROUTES = { "/v1/callers/names": true, "/v1/limits/usage": true };

function workPackage4(req, url, scenario, reply) {
  if (req.method !== "GET") return reply(405, { error: "method_not_allowed" }, { Allow: "GET" });
  if (url.pathname === "/v1/callers/names") {
    const state = { callersNone: "not_configured", callersStale: "stale", callersUnreadable: "unreadable" }[scenario.name] ?? "ok";
    const body = shifted(fixtures.callers_names[state]);
    // callersOld：名单是 45 天前生成的（页面要提示「名单可能旧了」）
    if (scenario.name === "callersOld") body.generated_at = new Date(Date.now() - 45 * 24 * 3600_000).toISOString().replace(/\.\d+Z$/, "Z");
    return reply(200, body);
  }
  const pool = url.searchParams.get("pool") ?? "";
  if (pool && !(pool in POOLS)) return reply(404, { error: "not_found", detail: `unknown pool ${JSON.stringify(pool)}` });
  if (pool && POOLS[pool] === "egress") return reply(404, { error: "no_limiter", detail: "this pool has no limiter" });
  const raw = url.searchParams.get("per_rule");
  let perRule = 10;
  if (raw !== null) {
    perRule = Number(raw);
    if (!/^\d+$/.test(raw) || perRule < 1 || perRule > 50) return reply(400, { error: "bad_request", detail: "per_rule" });
  }
  if (scenario.name === "limiterDown" || scenario.name === "usageDown") return reply(502, { error: "downstream_unreachable" });
  const data = shifted(fixtures.limits_usage);
  for (const rule of data.rules) {
    if (scenario.name === "empty" || scenario.name === "usageIdle") Object.assign(rule, { buckets: 0, nearest: [] });
    rule.nearest = rule.nearest.slice(0, perRule);
  }
  return reply(200, data);
}

const server = http.createServer(async (req, res) => {
  const url = new URL(req.url ?? "/", ORIGIN);
  const scenario = scenarioOf(req);
  if (url.pathname === "/__stub/log") return send(res, 200, log.get(url.searchParams.get("id") ?? "default") ?? []);
  if (url.pathname === "/__stub/reset") {
    log.delete(url.searchParams.get("id") ?? "default");
    rolledBack.delete(url.searchParams.get("id") ?? "default");
    return send(res, 200, {});
  }
  // 登录代理（oauth2-proxy）在 /ops/oauth2/ 下：只做到测试要看的程度。
  if (url.pathname === `${BASE}/oauth2/start`) {
    res.writeHead(200, { "Content-Type": "text/html; charset=utf-8" });
    return res.end("<!doctype html><title>stub login</title><h1>stub login</h1>");
  }
  if (url.pathname === `${BASE}/oauth2/sign_out`) {
    res.writeHead(302, { Location: url.searchParams.get("rd") ?? "/" });
    return res.end();
  }
  if (url.pathname === BASE) {
    res.writeHead(308, { Location: BASE + "/" });
    return res.end();
  }
  if (!url.pathname.startsWith(BASE + "/")) return notFound(res);
  const inner = url.pathname.slice(BASE.length);
  if (inner.startsWith("/v1/")) return api(req, res, Object.assign(url, { pathname: inner }), scenario);
  serveStatic(req, res, inner);
});

server.listen(port, "127.0.0.1", () => {
  process.stdout.write(`stub console listening on ${ORIGIN}${BASE}/ (dist ${dist})\n`);
});
