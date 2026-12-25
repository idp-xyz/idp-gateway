// 页面上「怎么处理」的去处，都在这一张表里。值是「文章#小节」；null 是这个码不用处理。
// tests/help.spec.ts 核对：对照表里的每个原因码、每种「需要处理」都在这里，指到的小节真的有。
import type { AttentionKind } from "./api";

export const REASON_HELP: Record<"limiter_reason" | "authz_reason", Record<string, string | null>> = {
  limiter_reason: {
    WITHIN_LIMITS: null,
    RATE_LIMITED: "failed-request#s429",
    UNAUTHENTICATED: "failed-request#s403",
    CALLER_BLOCKED: "failed-request#s403",
    ROUTE_NOT_ALLOWED: "open-interface#refused",
    GATEWAY_WORKLOAD_UNAUTHENTICATED: "failed-request#gateway",
  },
  authz_reason: {
    ACTIVE_ACCOUNT_GRANT: null,
    UNAUTHENTICATED: "failed-request#s401",
    ENVIRONMENT_MISMATCH: "failed-request#egress",
    PATH_NOT_CANONICAL: "failed-request#egress",
    METHOD_NOT_ALLOWED: "failed-request#egress",
    TENANT_NOT_GRANTED: "failed-request#egress",
    SERVICE_NOT_GRANTED: "failed-request#egress",
    ACCOUNT_NOT_GRANTED: "failed-request#egress",
    CREDENTIAL_BINDING_MISSING: "failed-request#egress",
    NO_MATCHING_ALLOWLIST_OPERATION: "failed-request#egress",
    AMBIGUOUS_TRUSTED_CONTEXT: "failed-request#egress",
    AMBIGUOUS_ACCOUNT_REQUEST: "failed-request#egress",
    ACCOUNT_REVOKED: "block-caller#egress",
    OPERATION_BANNED: "block-caller#egress",
    RATE_LIMITED: "failed-request#s429",
    REVOCATION_STATE_UNAVAILABLE: "failed-request#gateway",
    CREDENTIAL_UNAVAILABLE: "failed-request#gateway",
    GRANT_STATE_UNAVAILABLE: "failed-request#gateway",
    RATE_LIMIT_STATE_UNAVAILABLE: "failed-request#gateway",
    GATEWAY_WORKLOAD_UNAUTHENTICATED: "failed-request#gateway",
    REVOKER_WORKLOAD_UNAUTHENTICATED: "failed-request#gateway",
    PUBLISHER_WORKLOAD_UNAUTHENTICATED: "failed-request#gateway",
    // 停用和读登记表这些管理调用自己的码，不是业务请求被拒
    method_not_allowed: null,
    invalid_decision_request: null,
    invalid_revocation_request: null,
    invalid_operation_ban_request: null,
  },
};

export const ATTENTION_HELP: Record<AttentionKind, string> = {
  keeper_down: "alerts#keeper",
  keeper_stalled: "alerts#keeper",
  keeper_look_failing: "alerts#keeper",
  keeper_stale: "alerts#keeper",
  pool_not_whole: "alerts#containers",
  tended_service_down: "alerts#containers",
  pool_brought_back: "alerts#containers",
  pool_not_confirmed: "alerts#config",
  pool_restart_pending: "alerts#config",
  pool_snapshot_put_back: "alerts#config",
  upstream_unfollowed: "alerts#upstream",
  limiter_unreachable: "alerts#limiter",
  limiter_limits_load_failed: "alerts#limiter",
  log_collection_down: "alerts#logs",
  certificate_expiring: "certificates",
  certificates_unreadable: "certificates#unreadable",
  blocks_stale: "block-caller#unblock",
  backend_errors: "failed-request#s5xx",
  docs_stale: "publish-change#docs",
};

// 读不到某一块时，按控制台后端答的状态码。
export const readErrorHelp = (status: number): string =>
  `read-error#${status === 401 || status === 403 || status === 404 ? `s${status}` : status === 0 ? "s0" : "s502"}`;

// 请求详情：有拒绝原因的按原因，没有的按结果类别和状态码；成功的没有。
export function requestHelp(row: { class: string }, reason: string | undefined, section: "limiter_reason" | "authz_reason", status: number | undefined): string | null {
  if (reason) return REASON_HELP[section][reason] ?? (row.class === "blocked" ? "failed-request" : null);
  if (row.class === "ok") return null;
  if (row.class === "unauthenticated") return "failed-request#s401";
  if (row.class === "upstream_error") return "failed-request#s5xx";
  if (status === 404) return "failed-request#s404";
  if (status !== undefined && status >= 500) return "failed-request#s5xx";
  return "failed-request";
}
