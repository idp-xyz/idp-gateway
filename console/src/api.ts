// 控制台后端（contracts/console/openapi.yaml）的类型与调用。类型照 openapi 的 schema 抄；
// openapi 里写成 object 的几处（封禁表、限额表、判定行、改动记录）按限流服务与 gateway-logd 实际写出的形状补上，
// 没有的字段一律可选：页面不替后端保证它一定在。

import { useSyncExternalStore } from "react";

// 页面与接口同一个来源、同一个前缀：Vite 的 base 是 /ops/，接口在 /ops/v1/…。
// 用相对基路径拼，换前缀时只改 vite.config.ts。
const BASE = import.meta.env.BASE_URL;

export type Role = "viewer" | "operator";
// environment 是 gateway-console 的 --environment-label；没给就没有这个字段，页面不显示标识。
// site 是这台机器上几个地址（--fabric-url、--docs-url、--api-base、--token-url，ADR-0044）：给了才有，页面没有就不给那个链接、不预填。
// onboarding 为真：控制台接上了代建客户账号的程序，「接入客户」页可以当场建。
export type Site = { fabric_url?: string; docs_url?: string; api_base?: string; token_url?: string; onboarding?: boolean };
export type Me = { sub: string; role: Role; environment?: string; site?: Site };

export type Health = "healthy" | "unhealthy" | "unknown" | "stale" | "unreachable";
export type Release = { id: string; snapshot: string; activated_at: string };
export type Certificate = { file: string; subject?: string; not_after?: string; days_left?: number; error?: string };
export type LimiterSummary = {
  reachable?: boolean;
  error?: string;
  limits_version?: string;
  rules?: number;
  buckets?: number;
  last_load_error?: unknown;
  active_blocks?: number;
  blocks_older_than_7_days?: number;
};
export type PoolOverview = {
  name: string;
  kind: "egress" | "ingress";
  keeper: {
    health: Health;
    condition?: string;
    reconcile_outcome?: string;
    last_reconcile_at?: string;
    last_look_at?: string;
    last_look_failed?: boolean;
    release: Release | null;
  };
  keeper_error?: string;
  certificates: Certificate[];
  certificates_error?: string;
  // 最近到期的那张证书；一张也没读到就没有。
  nearest_certificate?: { file: string; days_left: number };
  limiter?: LimiterSummary;
  // 只用来测试的后端（池的 site.env 里的 TEST_BACKENDS）；没有就没有这一项。
  test_backends?: string[];
};

// 「需要处理」：后端只给种类、级别、起点和事实，话由页面按 kind 写（contracts/console/openapi.yaml 的 AttentionItem）。
export type AttentionKind =
  | "keeper_down"
  | "keeper_stalled"
  | "keeper_look_failing"
  | "pool_not_whole"
  | "pool_not_confirmed"
  | "pool_restart_pending"
  | "pool_brought_back"
  | "pool_snapshot_put_back"
  | "keeper_stale"
  | "upstream_unfollowed"
  | "tended_service_down"
  | "certificate_expiring"
  | "certificates_unreadable"
  | "limiter_unreachable"
  | "limiter_limits_load_failed"
  | "blocks_stale"
  | "log_collection_down"
  | "backend_errors"
  | "docs_stale";
// action：要处理；watch：要留意。
export type Severity = "action" | "watch";
export type AttentionItem = {
  kind: AttentionKind;
  pool: string;
  severity: Severity;
  since?: string;
  // 为真：since 只是控制台手里最早的样本，事情可能更早就开始了。
  since_is_lower_bound?: boolean;
  // 每一种的键见契约；值是数、字符串、布尔或它们的数组。
  facts: Record<string, unknown>;
};
export type Overview = { generated_at: string; pools: PoolOverview[]; attention: AttentionItem[] };

// 网关行与判定行（gateway-logd 的 Entry）；字段都可能没有。
export type LogEntry = {
  ts?: string;
  source?: string;
  event?: string;
  status?: number;
  decision_id?: string;
  subject?: string;
  tenant?: string;
  backend?: string;
  route?: string;
  method?: string;
  path?: string;
  duration_ms?: number;
  result?: string;
  reason?: string;
  refused_by?: string;
  error?: string;
  // 这个请求的头与正文在 <池>/<日>.bodies.jsonl 里的编号（ADR-0033）；老的行和没有开这项记录的池没有。
  req_id?: string;
  // 应答里 X-Request-Id 给了调用方的编号（ADR-0038）；没有开统一报错的池没有。
  request_id?: string;
  [key: string]: unknown;
};
// 结果类别、判定规则见 contracts/console/openapi.yaml 的 GET /v1/requests。
export type RequestClass = "ok" | "blocked" | "upstream_error" | "unauthenticated" | "other";
export const REQUEST_CLASSES: RequestClass[] = ["ok", "blocked", "upstream_error", "unauthenticated", "other"];
export type RequestRow = {
  // null：只有判定行，没有对应的网关行。
  gateway: LogEntry | null;
  decisions: LogEntry[];
  at: string;
  class: RequestClass;
  forwarded: "yes" | "no" | "unknown";
  // 只有网关行有总耗时；没有就是 null，不编。
  duration_ms: number | null;
  trace_id: string | null;
};
export type RequestResult = {
  requests: RequestRow[];
  truncated: boolean;
  // 日期 YYYY-MM-DD（UTC），从早到晚，整个范围的，不只这一页。
  missing_days: string[];
  // 没有就是没有更早的了。
  next_cursor?: string;
  // 读够了上限（50 万行）才停：这一页可能不满，用 next_cursor 接着读。
  scan_limit_reached: boolean;
  scanned_lines: number;
};
// 一个请求的请求头与正文（GET /v1/requests/detail，ADR-0033；契约在 openapi.yaml 的 RequestBodies）。
export type BodiesState = "ok" | "no_req_id" | "file_missing" | "not_in_file" | "unreadable";
export type BodyWhy = "too_large" | "compressed" | "binary" | "field_missing" | "guard" | "not_read" | "by_rule" | "unknown";
export type BodiesFacts = {
  headers_state: "recorded" | "not_recorded";
  body_state: "recorded" | "empty" | "not_recorded";
  body_size: number | null;
  body_truncated: boolean;
  why: BodyWhy | null;
};
export type BodiesFull = BodiesFacts & {
  headers: Record<string, string | string[]>;
  masked: { name: string; value: string }[];
  body: string | null;
  // 真：body 里有值被局部遮住了（夹在 \uE000 与 \uE001 之间），存下来的整份是完整的；假：没有命中任何规则，原文
  body_masked: boolean;
  masked_count: number;
  // body 只是遮过的正文的头一段（至多 100 KiB）：body_total 是整份（遮过的）的字节数，body_shown 是 body 的，body_more 为真是还有
  body_total: number;
  body_shown: number;
  body_more: boolean;
  // 没遮的部分里还有 8 位以上的数字串
  digit_hint: boolean;
};
export type RevealedBody = {
  state: BodiesState | "no_body";
  req_id: string;
  side: "req" | "resp";
  body: string | null;
  body_size: number | null;
  body_truncated: boolean;
};
export type RequestBodies = {
  state: BodiesState;
  // full：操作员，有头与正文；facts：查看者，只有事实（没有头的名字、值和正文，字段也没有）
  view: "full" | "facts";
  req_id: string;
  req: BodiesFull | BodiesFacts | null;
  resp: BodiesFull | BodiesFacts | null;
};
export type RequestQuery = {
  pool: string;
  since?: string;
  until?: string;
  subject?: string;
  backend?: string;
  status?: number;
  decision_id?: string;
  // 发布里那条路由的名字（精确）；no_route 是没有匹配到路由的。两个不能一起给
  route?: string;
  no_route?: "true";
  class?: RequestClass;
  q?: string;
  page_size?: number;
  cursor?: string;
};

// 流量数字（GET /v1/stats，contracts/console/openapi.yaml 的 StatsReport）。null 是「没有数据」，不是 0。
export type StatsCounts = { ok: number; blocked: number; upstream_error: number; unauthenticated: number; other: number };
// 请求走到了哪一步：四份之和恰好是请求数。同一个词在大数、图、详情里都取这一份，不各算各的。
export type StatsOutcome = { passed: number; denied: number; unrouted: number; unchecked: number };
// 一个调用方每一段（trend_step_seconds）的数，从 callers.from 起；null 是不知道，不是 0。
export type CallerTrend = { requests: (number | null)[]; denied: (number | null)[]; gateway_5xx: (number | null)[] };
export type StatsReport = {
  generated_at: string;
  // null：所有配了日志目录的池。
  pool: string | null;
  // 实际用的范围，since 向下、until 向上取到整分钟；请求页拿它们当 since、until，数就对得上。
  from: string;
  to: string;
  granularity_seconds: number;
  histogram_edges_ms: number[];
  summary: {
    requests: number | null;
    classes: StatsCounts | null;
    gateway_5xx: number | null;
    gateway_5xx_ratio: number | null;
    forwarded: number | null;
    outcome: StatsOutcome | null;
    latency: { p50_ms: number | null; p95_ms: number | null; p95_capped: boolean };
    blocked_reasons: { reason: string; count: number }[];
    minutes: number;
    covered_minutes: number;
    partial_minutes: number;
    // 范围里有还没定下来的分钟：合计之后还会变。
    changing: boolean;
  };
  series: {
    at: string;
    seconds: number;
    requests: number | null;
    ok: number | null;
    other: number | null;
    // 转给了后端的，和它们的延迟；没有转过去的就没有延迟。
    forwarded: number | null;
    p50_ms: number | null;
    p95_ms: number | null;
    p95_capped: boolean;
    minutes: number;
    covered_minutes: number;
    settled: boolean;
    partial: boolean;
  }[];
  backends: { pool: string; backend: string | null; requests: number; forwarded: number; outcome: StatsOutcome; gateway_5xx: number; gateway_5xx_ratio: number; p95_ms: number | null; p95_capped: boolean }[];
  backends_truncated: boolean;
  callers: {
    from: string;
    to: string;
    items: { pool: string; id: string | null; subject?: string; requests: number; denied: number; gateway_5xx: number; trend?: CallerTrend }[];
    other: { requests: number; denied: number; gateway_5xx: number; merged_callers: number } | null;
    truncated: boolean;
    changing: boolean;
    // 走势一格多久；没有要走势时是 null。
    trend_step_seconds: number | null;
  };
  // 只在查询要了 routes 时有
  routes?: RoutesBlock;
  pools: {
    name: string;
    kind: "egress" | "ingress";
    log_configured: boolean;
    data_until: string | null;
    settled_until: string | null;
    changing_from: string | null;
    computed_at: string | null;
    // 只是一条信息：池很久没有行，可能是真的没有流量，也可能是它的日志路径断了。
    last_line_at: string | null;
    no_data: boolean;
    covered_minutes: number;
    partial_minutes: number;
  }[];
  collection: { alive: boolean; alive_at: string | null; started_at: string | null; age_seconds: number | null; stale_after_seconds: number };
};
// 各条路由的计数。只有来过请求的在里面；route 是发布里那条路由的名字，null 是没有匹配到路由的。
export type RouteStat = {
  pool: string;
  route: string | null;
  backend: string | null;
  requests: number;
  forwarded: number;
  outcome: StatsOutcome;
  // outcome.denied 里令牌没过的那一部分
  unauthenticated: number;
  upstream_errors: number;
  gateway_5xx: number;
  p50_ms: number | null;
  p95_ms: number | null;
  p95_capped: boolean;
  trend: CallerTrend;
};
export type RoutesBlock = {
  from: string;
  to: string;
  items: RouteStat[];
  other: { requests: number; denied: number; gateway_5xx: number; merged_routes: number } | null;
  truncated: boolean;
  changing: boolean;
  // 有请求、但当时还没有按路由数的整小时数
  unknown_hours: number;
  trend_step_seconds: number;
};
// caller_trend：每个调用方再给一条走势，只有调用方页要。routes：各条路由的计数，只有接口页要。
export type StatsQuery = { pool?: string; since?: string; until?: string; callers?: number; caller_trend?: "true"; routes?: "true" };

export type Block = {
  id: string;
  kind: "subject" | "tenant";
  value: string;
  backend?: string;
  reason: string;
  by: string;
  at: string;
  expires_at?: string;
  expired?: boolean;
};
export type BlockList = { blocks: Block[] };

export type Dimension = "backend" | "subject" | "tenant" | "route";
export type LimitRule = {
  id: string;
  key_dimensions: Dimension[];
  max_requests: number;
  window_seconds: number;
  burst?: number;
  match?: { backend?: string; subject?: string; tenant?: string };
  replaces?: string[];
};
export type LimitTable = {
  version: string;
  read_at: string;
  buckets: number;
  last_load_error: { at: string; error: string } | null;
  rules: LimitRule[];
};

// 接口权限（ADR-0045）：谁能调一个应用的哪些接口。routes 是接口编号（SnapshotRoute.route_id）到方法；空的是一个也不能调。
// 一个请求只看最近的一项：客户自己的，没有就看公司（tenant）的，再没有看 default；一项也没有就是全部能调。
export type GrantKind = "subject" | "tenant" | "default";
export type GrantRoutes = Record<string, string[]>;
export type Grant = { kind: GrantKind; value?: string; backend: string; routes: GrantRoutes; reason: string; by: string; at: string };
export type GrantTable = { version: string; read_at: string; last_load_error: { at: string; error: string } | null; entries: Grant[] };

export type ChangeRecord = {
  source?: "console" | "limiter";
  time?: string;
  pool?: string;
  operation?: string;
  reason?: string;
  // 控制台的审计
  sub?: string;
  role?: string;
  target?: string;
  result?: string;
  downstream_status?: number;
  ref?: string;
  // 限流服务的 changes.jsonl
  by?: string;
  before?: unknown;
  after?: unknown;
  version?: string;
};

// 修改记录合并后的一件事（契约的 ChangeEvent）。before、after 是限流服务那一行里的，没有就没有这个键。
export type ChangeOperation =
  | "block.add"
  | "block.remove"
  | "limits.upsert_rule"
  | "limits.remove_rule"
  | "grant.set"
  | "grant.remove"
  | "account.revoke"
  | "account.restore"
  | "operation.ban"
  | "operation.unban"
  | "pool.rollback"
  | "client.create"
  | "request.body.reveal"
  | "other";
export type ChangeResult = "ok" | "refused" | "failed" | "forbidden" | "unknown";
export type ChangeEvent = {
  time: string;
  sub: string;
  role?: Role;
  pool?: string;
  operation: ChangeOperation;
  target?: string;
  reason: string;
  result: ChangeResult;
  // 为假：只有限流服务那一行，不是经控制台改的。
  via_console: boolean;
  before?: unknown;
  after?: unknown;
  console_record: ChangeRecord | null;
  limiter_record: ChangeRecord | null;
};
// total 是这段时间一共几件事；until 是这一次用的上界，接着往更早处读时带回去；cut_short 是没有读到底的来源。
export type ChangesResult = {
  records: ChangeRecord[];
  events: ChangeEvent[];
  total: number;
  until: string;
  unavailable?: string[];
  cut_short?: { source: "console" | "limiter"; pool?: string; before: string }[];
};

// 名单上的人：只读。name 是名单文件里写的名字，没写就没有；former 是写了名字、现在不在名单上的人（旧记录里还有他们的编号）。
export type RoleMember = { sub: string; role: Role; name?: string };
export type RoleList = { roles: RoleMember[]; former?: { sub: string; name: string }[] };

export type AuditRecord = {
  timestamp?: string;
  service?: string;
  event_type?: string;
  trace_id?: string;
  decision_id?: string;
  outcome?: string;
  reason?: string;
  account?: string;
  operation_id?: string;
  tenant?: string;
  path?: string;
  status?: number;
  duration_ms?: number;
};
export type RevokedAccount = { account_id: string; revoked_at: string; revoked_by: string; reason: string };
export type BannedOperation = { operation_id: string; banned_at: string; banned_by: string; reason: string };
export type Outcome = {
  outcome: string;
  http_status: number;
  account_id?: string;
  operation_id?: string;
  revoked?: boolean;
  banned?: boolean;
  changed?: boolean;
  revocation_epoch?: number;
  revoked_accounts?: RevokedAccount[];
  banned_operations?: BannedOperation[];
};

export type Failure = {
  ok: false;
  status: number; // 0 是根本没连上
  message: string;
  // 后端的正文原样留着，页面要读 current_version 之类的字段。
  body: Record<string, unknown>;
};
export type Success<T> = { ok: true; status: number; data: T };
export type Result<T> = Success<T> | Failure;

type Query = Record<string, string | number | undefined>;

// 从不抛：调用方每处都要把错误显示出来，抛出去只会有人漏接。
export async function call<T>(method: "GET" | "POST", path: string, opts: { query?: Query; body?: unknown } = {}): Promise<Result<T>> {
  const url = new URL(BASE + "v1/" + path, window.location.origin);
  for (const [k, v] of Object.entries(opts.query ?? {})) {
    if (v !== undefined && v !== "") url.searchParams.set(k, String(v));
  }
  const init: RequestInit = { method, headers: { Accept: "application/json" }, credentials: "same-origin" };
  if (method === "POST") {
    // Origin 由浏览器自己加；后端要求恰好等于公网来源。
    init.headers = { ...init.headers, "Content-Type": "application/json" };
    init.body = JSON.stringify(opts.body ?? {});
  }
  let response: Response;
  try {
    response = await fetch(url, init);
  } catch (e) {
    const message = `连不上控制台：${e instanceof Error ? e.message : String(e)}`;
    setReachability({ down: true, message });
    return { ok: false, status: 0, message, body: {} };
  }
  setReachability({ down: false, message: "" });
  const text = await response.text();
  let parsed: unknown = undefined;
  if (text) {
    try {
      parsed = JSON.parse(text);
    } catch {
      parsed = undefined;
    }
  }
  const body = (parsed && typeof parsed === "object" ? parsed : {}) as Record<string, unknown>;
  if (response.ok) {
    return { ok: true, status: response.status, data: parsed as T };
  }
  return { ok: false, status: response.status, message: describe(response.status, body, text), body };
}

// 把应答写成一句人读得懂的话，状态码一定在里面。
function describe(status: number, body: Record<string, unknown>, text: string): string {
  if (status === 401) return "登录已过期，请刷新页面";
  const parts: string[] = [];
  for (const key of ["error", "detail"]) {
    const v = body[key];
    if (typeof v === "string" && v) parts.push(v);
  }
  if (typeof body.downstream_status === "number") parts.push(`对方的服务应答 ${body.downstream_status}`);
  if (parts.length === 0 && text) parts.push(text.trim().slice(0, 200));
  return `HTTP ${status}${parts.length ? "：" + parts.join("；") : ""}`;
}

// ---- 后端有没有应答：整个后端不应答时只在页面最上面说一遍，各块不再各说各的 ----
export type Reachability = { down: boolean; message: string };
let reachability: Reachability = { down: false, message: "" };
const reachabilityListeners = new Set<() => void>();
function setReachability(next: Reachability) {
  if (next.down === reachability.down && next.message === reachability.message) return;
  reachability = next;
  reachabilityListeners.forEach((l) => l());
}
export function useReachability(): Reachability {
  return useSyncExternalStore(
    (cb) => {
      reachabilityListeners.add(cb);
      return () => reachabilityListeners.delete(cb);
    },
    () => reachability,
  );
}

// 登录代理（oauth2-proxy，前缀 /ops/oauth2）的入口；rd 是登录之后回到的页面，含 # 之后的部分。
export const loginUrl = () => BASE + "oauth2/start?rd=" + encodeURIComponent(window.location.pathname + window.location.search + window.location.hash);

// 退出登录：oauth2-proxy 的 {proxy-prefix}/sign_out，清掉控制台这边的会话；rd 是退出之后回到哪里（deploy/install/README.md
// 「运维控制台」写着 /ops/oauth2/sign_out?rd=/ops/，不带 rd 会落到站点根上，那里是 404）。前缀同样取自 Vite 的 base，不写死。
export const signOutUrl = () => BASE + "oauth2/sign_out?rd=" + encodeURIComponent(BASE);

export const getMe = () => call<Me>("GET", "me");
export const getOverview = () => call<Overview>("GET", "overview");
export const getRequests = (query: Query) => call<RequestResult>("GET", "requests", { query });
// 翻页：第一页不带 cursor，之后每页带上一页的 next_cursor（since、until 与别的条件不变，可以不再给 since 与 until）。
export const getRequestPage = (query: RequestQuery) => call<RequestResult>("GET", "requests", { query });
export const getRequestBodies = (query: { pool: string; ts: string; req_id: string }) => call<RequestBodies>("GET", "requests/detail", { query });
// 遮过的正文的一段（GET /v1/requests/body）：从 offset 起；next 是下一段的起点，没有了是 null。永远是遮过的；只有操作员。
export type BodyPart = { state: BodiesState | "no_body"; req_id: string; side: "req" | "resp"; offset: number; text: string | null; next: number | null; total: number };
export const getBodyPart = (query: { pool: string; ts: string; req_id: string; side: "req" | "resp"; offset: number; limit: number }) => call<BodyPart>("GET", "requests/body", { query });
// 「显示完整」：要操作员；后端先写一行审计才给正文。
export const revealBody = (body: { pool: string; ts: string; req_id: string; side: "req" | "resp" }) => call<RevealedBody>("POST", "requests/body/reveal", { body });
export const getStats = (query: StatsQuery) => call<StatsReport>("GET", "stats", { query });
export const getBlocks = (pool: string) => call<BlockList>("GET", "blocks", { query: { pool } });
export const addBlock = (body: { pool: string; kind: string; value: string; backend?: string; expires_at?: string; reason: string }) =>
  call<Record<string, unknown>>("POST", "blocks", { body });
export const removeBlock = (body: { pool: string; id: string; reason: string }) => call<Record<string, unknown>>("POST", "blocks/remove", { body });
export const getLimits = (pool: string) => call<LimitTable>("GET", "limits", { query: { pool } });
export const upsertRule = (body: { pool: string; rule: LimitRule; expected_version: string; reason: string }) =>
  call<Record<string, unknown>>("POST", "limits/upsert_rule", { body });
export const removeRule = (body: { pool: string; id: string; expected_version: string; reason: string }) =>
  call<Record<string, unknown>>("POST", "limits/remove_rule", { body });
export const getGrants = (pool: string) => call<GrantTable>("GET", "grants", { query: { pool } });
type GrantTarget = { pool: string; kind: GrantKind; value?: string; backend: string; expected_version: string; reason: string };
export const setGrant = (body: GrantTarget & { routes: GrantRoutes }) => call<Record<string, unknown>>("POST", "grants/set", { body });
export const removeGrant = (body: GrantTarget) => call<Record<string, unknown>>("POST", "grants/remove", { body });
export const getChanges = (query: Query) => call<ChangesResult>("GET", "changes", { query });
export const getRoles = () => call<RoleList>("GET", "roles");
export const getAudit = (query: Query) => call<{ records: AuditRecord[] }>("GET", "audit", { query });
export const getRevocations = (pool: string) => call<Outcome>("GET", "revocations", { query: { pool } });
export const changeRevocation = (body: { pool: string; account_id: string; revoked: boolean; reason: string }) =>
  call<Outcome>("POST", "revocations", { body });
export const getOperationBans = (pool: string) => call<Outcome>("GET", "operation-bans", { query: { pool } });
export const changeOperationBan = (body: { pool: string; operation_id: string; banned: boolean; reason: string }) =>
  call<Outcome>("POST", "operation-bans", { body });

// ---- 池页的发布历史、路由与 Fabric 状态（ADR-0032 工作包 5 的后端；页面下一轮做） ----
// 「没有配」是一种正常的答案：池清单里没有写那个口，应答是 { pool, configured: false }，不是错误。
export type PortNotConfigured = { pool: string; configured: false };
export const isNotConfigured = (v: unknown): v is PortNotConfigured => !!v && typeof v === "object" && (v as { configured?: unknown }).configured === false;

export type ReleaseCommand = "publish" | "restart" | "rollback";
export type ReleaseView = {
  number: number;
  /** 给人看的状态：生效过、后来又有更晚一次生效的是 SUPERSEDED（读的时候算出来的，不是写下来的） */
  state: string;
  /** 历史里写下的最后一步：STAGED、APPLYING、OBSERVING、ACTIVE、FAILED、UNKNOWN、OVERTAKEN */
  recorded_state: string;
  started_at: string;
  /** 还没有结局时是空串 */
  finished_at: string;
  command: ReleaseCommand;
  /** 谁：发布器证书里的身份和操作系统账号，都是进程自己报的，没有人核实 */
  initiator_workload: string;
  initiator_account: string;
  has_note: boolean;
  /** 操作员自己的话，没有人核实；Fabric 发布的备注固定是 gateway-fabric */
  note: string;
  snapshot: string;
  snapshot_id: string;
  rolled_back_to?: number;
  superseded_by?: number;
  /** 历史认为现在在用的那一条（编号最大的 ACTIVE）；池里实际是什么以池的记录为准 */
  current: boolean;
  reason: string;
  /** 回到这一条会被看守挡下（would_lose_records）：它没有 otlp 通道，在用的有，而网关容器的日志驱动不是 syslog。页面不给它回滚的按钮。旧的看守没有这个字段 */
  would_lose_records?: boolean;
};
export type PoolReleases = {
  pool: string;
  current: number | null;
  total: number;
  truncated: boolean;
  /** 这个池的看守打开了回滚的开关（--ops-allow-rollback）。为假时页面不给回滚的按钮：它只会失败 */
  rollback_enabled: boolean;
  /** 网关容器的日志驱动（syslog、local、none…）；看守没有问或读不到时是空串 */
  log_driver?: string;
  releases: ReleaseView[];
};

export type PathMatch = "exact" | "prefix" | "template" | "regex" | "";
export type SnapshotRoute = { name: string; method: string; path_match: PathMatch; path: string; backend: string; timeout: string; app?: string; route_id?: string };
/** 一个入口应用对调用方的要求（ADR-0041） */
export type SnapshotApp = { app: string; hostname: string; issuer: string; audiences: string[]; json_errors: boolean; /** 转给应用的请求头，小写；没有这一项是守护程序旧或读不出 */ forwarded_headers?: string[] };
export type ReleaseRoutes = { pool: string; release: number; snapshot: string; routes: SnapshotRoute[]; apps?: SnapshotApp[] };

export type RouteField = "method" | "path" | "backend" | "timeout";
export type RouteChange = { name: string; fields: RouteField[]; before: SnapshotRoute; after: SnapshotRoute };
export type RouteDiff = { added: SnapshotRoute[]; removed: SnapshotRoute[]; changed: RouteChange[] };
/** against 与 diff 都是 null：这一条之前没有生效过的发布，没有东西可比 */
export type ReleaseDiff = { pool: string; release: number; against: number | null; against_default: boolean; diff: RouteDiff | null };

export type FabricIntent = {
  intent_id: string;
  release_ref: string;
  state: string;
  /** 为假：还在往前走，或者（UNKNOWN、PARTIAL）等对账 */
  terminal: boolean;
  received_at: string;
  desired_digest: string;
  observed_digest: string;
};
export type FabricActiveIntent = { intent_id: string; operation_id: string; method: string; logical_path: string };
/** 读到了：已连接。没收到过意图时 received 为假、last_intent 为 null。读不到是 502（Failure），池清单里没有配是 PortNotConfigured。 */
export type FabricStatus = {
  pool: string;
  configured: true;
  connected: true;
  target_id: string;
  received: boolean;
  last_intent: FabricIntent | null;
  active_intents: FabricActiveIntent[];
};

export const getPoolReleases = (pool: string, limit?: number) =>
  call<PoolReleases | PortNotConfigured>("GET", "pools/releases", { query: limit ? { pool, limit } : { pool } });
export const getReleaseRoutes = (pool: string, release: number) =>
  call<ReleaseRoutes | PortNotConfigured>("GET", "pools/release-routes", { query: { pool, release } });
/** against 不给：与它前一条生效过的发布比 */
export const getReleaseDiff = (pool: string, release: number, against?: number) =>
  call<ReleaseDiff | PortNotConfigured>("GET", "pools/release-diff", { query: against ? { pool, release, against } : { pool, release } });
export const getFabricStatus = (pool: string) => call<FabricStatus | PortNotConfigured>("GET", "pools/fabric", { query: { pool } });
// ---- ADR-0032 工作包 4：调用方名单与限流服务的用量（页面下一轮接上） ----
export type CallerKind = "internal" | "external";
export type CallerName = { subject: string; name: string; tenant_name: string; kind: CallerKind };
// not_configured 没有给名单文件；ok 用的是最近读成的；stale 最近一次读不成、用的是上一份（loaded_at 是那一份读成的时间）；
// unreadable 读不成而且没有上一份。
export type CallerNamesStatus = "not_configured" | "ok" | "stale" | "unreadable";
export type CallerNames = {
  status: CallerNamesStatus;
  generated_at: string | null;
  loaded_at: string | null;
  count: number;
  callers: CallerName[];
  error?: string;
  error_at?: string;
};
export type BucketUsage = { key: Record<string, string>; remaining: number; capacity: number; seconds_to_full: number };
export type RuleUsage = {
  rule_id: string;
  key_dimensions: string[];
  max_requests: number;
  window_seconds: number;
  burst?: number;
  buckets: number;
  nearest: BucketUsage[];
};
export type LimitUsage = { version: string; read_at: string; rules: RuleUsage[] };
export const getCallerNames = () => call<CallerNames>("GET", "callers/names");
// 出站池没有限流服务：404，正文的 error 是 no_limiter。perRule 不给就是限流服务的缺省（10），最多 50。
export const getLimitUsage = (pool: string, perRule?: number) =>
  call<LimitUsage>("GET", "limits/usage", { query: perRule === undefined ? { pool } : { pool, per_rule: String(perRule) } });

// ---- 池回滚（ADR-0032 工作包 6；页面下一轮接）----
// 三种结果分得开，页面按 Result 的样子认：
//   做成      Success<PoolRollbackDone>（200）
//   拒绝了    Failure，status 400、404、409、422，body.result 为 "rejected" 的是看守的拒绝（pool_touched 为假：池没有被碰过；为真：error not_effective，
//             换上去没有生效、上一份已放回去），没有 result 的是控制台自己的拒绝（fabric_published、not_configured、bad_request…）
//   不知道    Failure，status 502：downstream_unreachable（没有应答），或 downstream_error 而 body.downstream.result 为 "unknown"
//             （看守自己也不知道，downstream.history 是历史记到哪一步）；还有 500 change_in_effect_console_audit_not_written（做成了，控制台的记录没写成）
export type PoolRollbackDone = {
  result: "done";
  /** ACTIVE_NOT_RECORDED：池在跑目标的快照，但历史的最后一行没有写进去（history_complete 为假），对账会补上 */
  outcome: "ACTIVE" | "ACTIVE_NOT_RECORDED";
  /** 新的发布编号，历史里记成一条 rollback */
  release: number;
  rolled_back_to: number;
  previous_snapshot_id?: string;
  snapshot: string;
  /** 现在在用的快照 */
  snapshot_id: string;
  observed_digest: string;
  history_complete: boolean;
  warnings?: number;
  detail?: string;
};
/** 拒绝时的正文（看守的，或控制台自己的）。 */
export type PoolRollbackRefusal = {
  result?: "rejected";
  error: string;
  detail?: string;
  pool_touched?: boolean;
  /** current_changed：现在在用的那一条 */
  current?: number;
  /** not_effective：这次失败的尝试在历史里的编号 */
  release?: number;
  restart?: string[];
};
// 客户文档页的自动更新（GET /v1/docs，ADR-0044；没有接上的池是 PortNotConfigured）：写网页的那个小程序每次做完留下的一份记录。status 是 null：它还没有做过一次。
// release、operations、written_at 说的是现在网上的那一页；state 为 failed 时那一页是旧的，reason 是为什么没换成。
export type DocsReason = "source_unreadable" | "openapi_unreadable" | "openapi_invalid" | "nothing_matched" | "inside_address" | "write_failed";
export type DocsStatus = { state: "ok" | "failed"; checked_at: string; written_at?: string; release?: number; operations?: number; reason?: DocsReason; app?: string };
export type Docs = { configured: true; pool: string; status: DocsStatus | null };
export const getDocs = (pool: string) => call<Docs | PortNotConfigured>("GET", "docs", { query: { pool } });

export type PoolRollbackRequest = { pool: string; to: number; expect_current: number; reason: string };
// ---- 在页面上建客户账号（ADR-0044）：site.onboarding 为真才有这两个口，只给操作员 ----
export type OnboardChoices = { tenants: { id: string; name: string }[]; new_tenants: boolean };
export type NewClient = { pool: string; tenant?: string; new_tenant?: string; name: string; apps: string[]; reason: string };
// client_secret 只有这一次。listed 为假：名单里还没有它的名字；audit_written 为假：控制台的修改记录没有写成。
export type MadeClient = { client_id: string; client_secret: string; tenant_id: string; tenant_name: string; audiences: string[]; listed: boolean; audit_written?: boolean };
export const getOnboarding = () => call<OnboardChoices>("GET", "onboarding");
export const createClient = (body: NewClient) => call<MadeClient>("POST", "onboarding/clients", { body });

export const rollbackPool = (body: PoolRollbackRequest) => call<PoolRollbackDone>("POST", "pools/rollback", { body });
