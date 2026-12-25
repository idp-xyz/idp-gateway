// 写操作失败时，后端的状态码与正文各表示什么（核对过 internal/opsconsole 的 Surface 与 Mutate，限流服务的 admin.go，
// gateway-authz 的 bans.go 与 handler.go，cmd/gateway-console/revoker.go）：
//
//   控制台把下游的 200、400、404、409、422 原样透出；别的状态一律成 502：
//     502 {"error":"downstream_unreachable"}                      没有从下游得到应答（超时或连不上）：不知道有没有生效
//     502 {"error":"downstream_error","downstream_status":N,"downstream":{…下游的正文}}
//   限流服务的非常规结局（downstream 里）：
//     409 already_blocked / version_conflict（原样透出，不经 502）
//     500 block_in_effect_not_persisted   封禁已生效，没有写进文件，重启就丢
//     500 change_in_effect_changes_log_not_written  已生效已落盘，限流服务的改动记录没写成
//     500 not_written / state_file_unreadable        没改成
//   gateway-authz 经 revoker.go 的 report 写成 {"outcome":…,"http_status":…}：
//     REVOKED_NOT_WRITTEN / BANNED_NOT_WRITTEN       已生效，没有写进文件，重启就丢
//     LIFT_NOT_WRITTEN                               没有恢复（仍然停用）
//     UNKNOWN                                        不知道（请求可能到了也可能没到）
//   控制台自己：500 {"error":"change_in_effect_console_audit_not_written","downstream":{…}}：下游改了，控制台的记录没写成。
// 页面据此把非常规的结局各用一句固定的话说清楚（ADR-0032 决策 17）；纯函数，tests/wording.spec.ts 直接测。
import type { Failure } from "./api";
import { lookup } from "./wording";

export type WriteKind =
  | "unknown" // 不知道有没有生效
  | "in_effect_not_saved" // 已经生效，但没有写进文件
  | "record_missing" // 已经生效，但改动记录没写成
  | "exists" // 已经有了（409）
  | "conflict" // 别人刚改过（409，额度表、接口权限）
  | "not_changed" // 明确没改成
  | "invalid" // 请求或规则本身有问题（400、422）
  | "forbidden"
  | "expired"
  | "other";

export type WriteProblem = {
  kind: WriteKind;
  tone: "warn" | "alarm" | "unknown";
  title: string;
  text: string;
  // 该怎么办，没有就没有。
  todo?: string;
  // 页面要重新读一遍列表。
  reread: boolean;
  // 版本冲突时现在的版本。
  currentVersion?: string;
  // 对照表里没有的码，页面要带标记。
  unknownCode?: string;
};

type Body = Record<string, unknown>;
const asBody = (v: unknown): Body => (v && typeof v === "object" ? (v as Body) : {});

// what 是这次在做什么（「封禁」「停用」「改额度」），写进话里。
export function classifyWrite(f: Failure, what: string): WriteProblem {
  const body = f.body as Body;
  const error = typeof body.error === "string" ? body.error : "";
  const down = asBody(body.downstream);
  const dError = typeof down.error === "string" ? down.error : "";
  const dOutcome = typeof down.outcome === "string" ? down.outcome : "";
  const service = dOutcome ? "gateway-authz " : "限流服务";

  if (f.status === 0) {
    return {
      kind: "unknown", tone: "warn", reread: true,
      title: "不知道有没有生效",
      text: `页面没有连上控制台，这次${what}可能已经送到，也可能没有。`,
      todo: "先去列表里确认，再决定要不要重做。",
    };
  }
  if (f.status === 401) return { kind: "expired", tone: "alarm", reread: false, title: "登录已过期", text: "这次没有改，填的内容还在。重新登录之后回到这里再点一次。" };
  if (f.status === 403) return { kind: "forbidden", tone: "alarm", reread: false, title: "没有权限", text: lookup("console_error", error || "forbidden").text + "。这次没有改。" };
  if (f.status === 409) {
    if (error === "version_conflict") {
      const cv = typeof body.current_version === "string" ? body.current_version : "";
      return { kind: "conflict", tone: "warn", reread: true, currentVersion: cv, title: "别人刚改过这份表", text: `现在的版本是 ${cv || "?"}，已经重新读取。这次没有改。`, todo: "对照新的再改一次。" };
    }
    return { kind: "exists", tone: "warn", reread: true, title: "已经有了", text: `${lookup("console_error", error || "already_blocked").text}，这次没有再加。` };
  }
  if (f.status === 400 || f.status === 422) {
    // 422 与 400 是下游的正文原样透出：撤销与封禁的正文里是 outcome（UNKNOWN_ACCOUNT），限流服务的是 error（invalid_rules）。
    const own = typeof body.outcome === "string" ? body.outcome : "";
    const code = own || dOutcome || error;
    const l = lookup("console_error", code);
    const detail = typeof body.detail === "string" && body.detail ? `（${body.detail}）` : "";
    return { kind: "invalid", tone: "alarm", reread: false, title: "没有改成", text: `${l.text}${detail}。什么也没有改。`, unknownCode: l.known ? undefined : code || undefined };
  }
  if (f.status === 500 && error === "change_in_effect_console_audit_not_written") {
    return {
      kind: "record_missing", tone: "warn", reread: true,
      title: `${what}已经生效，但控制台的记录没有写成`,
      text: "这次改动已经在执行了，只是控制台自己的修改记录里没有这一行。",
      todo: "修改记录里会少这一条；限流服务一侧的记录如果写成了还在，去那里核对。",
    };
  }
  if (f.status === 502 || f.status >= 500) {
    if (error === "downstream_unreachable") {
      return {
        kind: "unknown", tone: "warn", reread: true,
        title: "不知道有没有生效",
        text: `控制台没有从${service.trim() === "gateway-authz" ? "gateway-authz " : "限流服务"}得到应答（超时，或连不上），这次${what}可能已经生效，也可能没有。`,
        todo: "先去列表里确认，再决定要不要重做。",
      };
    }
    if (dError === "block_in_effect_not_persisted" || dOutcome === "REVOKED_NOT_WRITTEN" || dOutcome === "BANNED_NOT_WRITTEN") {
      return {
        kind: "in_effect_not_saved", tone: "warn", reread: true,
        title: "已经生效，但没有写进文件",
        text: `${service}现在已经按这次${what}在拦了，但没有写进它的文件：它一重启，这次${what}就没了。`,
        todo: `现在的拦截是有效的，先不要重启它。去服务器上看它的日志，找出写不进文件的原因（磁盘满了、文件只读之类）；下一次改动写成功时会把这一条一起写下去。列表已经重新读取，可以确认它在。`,
      };
    }
    if (dError === "change_in_effect_changes_log_not_written") {
      return {
        kind: "record_missing", tone: "warn", reread: true,
        title: `${what}已经生效，但限流服务的改动记录没有写成`,
        text: "改动已经生效也已经写进文件，只是限流服务的改动记录里没有这一行（控制台自己的记录是有的）。",
        todo: "修改记录里这一条会缺改前改后；去服务器上看限流服务的日志。",
      };
    }
    if (dOutcome === "LIFT_NOT_WRITTEN" || dError === "not_written" || dError === "state_file_unreadable") {
      const code = dOutcome || dError;
      return { kind: "not_changed", tone: "alarm", reread: true, title: "没有改成", text: `${lookup("console_error", code).text}。什么也没有改，现在的状态和点之前一样。`, todo: "原因在服务器上的日志里（磁盘、文件权限）；修好之后再试一次。" };
    }
    if (dOutcome === "NOT_REVOKER" || dOutcome === "NO_REVOKER_CONFIGURED" || dOutcome === "REQUEST_REFUSED") {
      return { kind: "not_changed", tone: "alarm", reread: false, title: "没有改成", text: `${lookup("console_error", dOutcome).text}。什么也没有改。` };
    }
    // 其余的下游错误（含 outcome UNKNOWN）：没有拿到确定的结果。
    const code = dOutcome || dError || error;
    const l = lookup("console_error", code);
    return {
      kind: "unknown", tone: "warn", reread: true,
      title: "不知道有没有生效",
      text: `对方的服务答了一个没有确定结果的错误（${l.known ? l.text : code || "没有正文"}），这次${what}可能已经生效，也可能没有。`,
      todo: "先去列表里确认，再决定要不要重做。",
      unknownCode: l.known || !code ? undefined : code,
    };
  }
  return { kind: "other", tone: "alarm", reread: false, title: "没有改成", text: f.message };
}
