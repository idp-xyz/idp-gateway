// 池回滚的话（ADR-0032 工作包 6 的页面）：理由有多长、每一种结局怎么说。纯函数，不依赖 React：tests/poolwords.spec.ts 直接测。
// 码到话的对照在 wording.json 的 console_error（tests/contracts/test_console_wording.py 把它与 Go 里的码对着查）；这里只做拼接。
// 结局的形状见 api.ts 里 PoolRollbackDone 上面的说明；控制台与看守怎么分三种见 internal/opsconsole/application/poolrollback.go。
import type { Failure, PoolRollbackDone, PoolRollbackRefusal, Result } from "../../api";
import type { Tone } from "../../ui";
import { lookup } from "../../wording";
import { classifyWrite } from "../../writes";

// ---- 理由有多长 ----
// 写进发布历史的备注是 `ops-console (<登录的人>): <理由>`，最多 512 字节（与 internal/opsconsole/application/poolrollback.go 的检查一致）。
export const NOTE_PREFIX = "ops-console (";
export const NOTE_MIDDLE = "): ";
export const NOTE_MAX_BYTES = 512;
const encoder = new TextEncoder();
export const noteBytes = (sub: string, reason: string) => encoder.encode(NOTE_PREFIX + sub + NOTE_MIDDLE + reason).length;
// 理由最多还能写多少字节
export const reasonRoom = (sub: string) => NOTE_MAX_BYTES - noteBytes(sub, "");
export const reasonBytes = (reason: string) => encoder.encode(reason).length;

// ---- 结局 ----
export type OutcomeKind =
  | "done" // 做成了，历史也记全了
  | "done_unrecorded" // 池在跑目标，但历史的最后一行没写进去
  | "untouched" // 看守或控制台拒绝，池没有被动过
  | "current_changed" // 确认之后在用的那一条变了，什么也没做
  | "not_effective" // 换上去了没有生效，上一份已经放回去
  | "unknown" // 不知道做成没有
  | "audit_missing" // 做成了，控制台自己的记录没写成
  | "session" // 登录过期、没有权限
  | "invalid"; // 请求本身不合格（理由太长之类）

export type RollbackOutcome = {
  kind: OutcomeKind;
  tone: Tone;
  title: string;
  text: string;
  // 该怎么办
  todo?: string;
  // 列出来的东西（restart_required 时要重启才能改的设置）
  items?: string[];
  itemsTitle?: string;
  // 对照表里没有的码，页面带「未收录」标记
  unknownCode?: string;
  // 页面要重新读一遍发布历史
  reload: boolean;
  // 做成了或者变了的列表，焦点要移到这条提示上（原来的按钮可能没有了）
  moveFocus: boolean;
};

type Body = Record<string, unknown>;
const asBody = (v: unknown): Body => (v && typeof v === "object" ? (v as Body) : {});
const num = (v: unknown): number | undefined => (typeof v === "number" && Number.isFinite(v) ? v : undefined);
const str = (v: unknown) => (typeof v === "string" ? v : "");

const COMMAND = "gateway-control rollback";

// 每个拒绝码在对照表的话后面再加的一句：怎么办。没有就不加。
const AFTER: Record<string, { todo?: string; reload?: boolean }> = {
  busy: { todo: "过一会儿再点一次。" },
  restart_required: { todo: `这一类回滚要重启网关，控制台不做；到服务器上用 ${COMMAND} 命令做。` },
  rollback_disabled: { todo: `回滚要到服务器上用 ${COMMAND} 命令做，或者让管理员打开这个池守护程序的回滚开关。` },
  pool_not_ready: { todo: "等守护程序核对一次再试。" },
  not_done: { todo: "原因在守护程序的日志里；修好之后再试一次。" },
  would_lose_records: { todo: "先在服务器上把这个池的网关容器换回 syslog 驱动（site.env 里 OTLP_STDOUT=syslog，install.sh start），再回滚；或者回到一条有 otlp 通道的发布。", reload: true },
  never_active: { todo: "发布历史已经重新读取。", reload: true },
  already_current: { todo: "发布历史已经重新读取。", reload: true },
  release_not_found: { todo: "发布历史已经重新读取。", reload: true },
  history_unavailable: { todo: "原因在守护程序的日志里。" },
};

const done = (r: PoolRollbackDone, target: number): RollbackOutcome =>
  r.history_complete === false || r.outcome === "ACTIVE_NOT_RECORDED"
    ? {
        kind: "done_unrecorded", tone: "warn", reload: true, moveFocus: true,
        title: `已经回滚到 #${r.rolled_back_to ?? target}，但发布历史的最后一行没有写进去`,
        text: `池现在跑的是 #${r.rolled_back_to ?? target} 的快照，网关没有重启。只是这一次的结局没有记进发布历史，守护程序下一次核对会补上。`,
        todo: "发布历史里暂时看不到这一次的「回滚」那一行；稍后重新读取就有了。",
      }
    : {
        kind: "done", tone: "ok", reload: true, moveFocus: true,
        title: `已回滚到 #${r.rolled_back_to ?? target}`,
        text: `池现在跑的是 #${r.rolled_back_to ?? target} 的快照，发布历史里多了一条新的记录 #${r.release}（命令：回滚）。网关没有重启。`,
      };

function unknownWhy(f: Failure): string {
  const down = asBody(f.body.downstream);
  if (f.status === 0) return "页面没有连上控制台";
  if (str(f.body.error) === "downstream_unreachable") return "控制台没有得到守护程序的应答";
  if (str(down.result) === "unknown") return "守护程序自己也说不清";
  return "守护程序答了一个控制台不认识的结果";
}

function unknown(f: Failure, target: number): RollbackOutcome {
  const down = asBody(f.body.downstream);
  const history = asBody(down.history);
  const state = lookup("release_state", str(history.state));
  const where = num(history.release) !== undefined && state.known ? `守护程序记着这一次是发布 #${num(history.release)}，历史里记到「${state.text}」。` : "";
  return {
    kind: "unknown", tone: "warn", reload: true, moveFocus: false,
    title: "不知道回滚做成没有",
    text: `回滚到 #${target} 没有拿到确定的结果（${unknownWhy(f)}），可能已经做了，也可能没有。${where}`,
    todo: "先去发布历史里看：最上面多了一条「回滚」，就是做成了；没有，就是没做。看清楚之后再决定要不要重做，不要直接再点一次。",
  };
}

// 失败的结局。what 不用：回滚只有一种。
function failure(f: Failure, target: number): RollbackOutcome {
  const body = f.body as PoolRollbackRefusal & Body;
  const error = str(body.error);
  if (f.status === 401 || f.status === 403) {
    const p = classifyWrite(f, "回滚");
    return { kind: "session", tone: p.tone, title: p.title, text: p.text, todo: p.todo, reload: false, moveFocus: false };
  }
  if (f.status === 500 && error === "change_in_effect_console_audit_not_written") {
    const down = asBody(body.downstream);
    const release = num(down.release);
    return {
      kind: "audit_missing", tone: "warn", reload: true, moveFocus: true,
      title: `已经回滚到 #${num(down.rolled_back_to) ?? target}，但控制台的记录没有写成`,
      text: `池已经按这次回滚在跑了${release !== undefined ? `，发布历史里的新记录是 #${release}` : ""}；只是控制台自己的修改记录里没有这一行。`,
      todo: "修改记录里会少这一条；发布历史里的那一条是有的。",
    };
  }
  if (f.status === 0 || f.status >= 500) return unknown(f, target);

  // 400、404、409、422：拒绝了。看守的（result 为 rejected）和控制台自己的（没有 result）都在这里。
  if (error === "current_changed") {
    const now = num(body.current);
    return {
      kind: "current_changed", tone: "warn", reload: true, moveFocus: true,
      title: "池里在用的发布已经变了，这次没有回滚",
      text: `打开确认之后，在用的发布变成了 ${now !== undefined ? `#${now}` : "另一条"}，所以没有照原来的确认去做。什么也没有改。`,
      todo: "发布历史已经重新读取；请按现在的样子重新选一条，再看一遍要改的路由。",
    };
  }
  if (error === "not_effective") {
    const release = num(body.release);
    return {
      kind: "not_effective", tone: "alarm", reload: true, moveFocus: false,
      title: `回滚到 #${target} 没有生效，已经放回原来的`,
      text: `池里换上了 #${target} 的快照，但网关没有按它生效；守护程序已经把上一份放了回去，并确认过。池现在和点之前一样。${release !== undefined ? `发布历史里多了一条没有生效的记录 #${release}。` : ""}`,
      todo: "这一版现在回不去；原因在发布历史那一条的「没有生效的原因」里，或守护程序的日志里。",
    };
  }
  const tooLong = error === "reason_too_long" || (error === "bad_request" && /too long/.test(str(body.detail)));
  if (f.status === 400) {
    const text = tooLong
      ? `${lookup("console_error", "reason_too_long").text}：理由加上登录的名字，最多 ${NOTE_MAX_BYTES} 个字节。`
      : `${lookup("console_error", error || "bad_request").text}。`;
    return { kind: "invalid", tone: "alarm", reload: false, moveFocus: false, title: "没有回滚", text: `${text}什么也没有改。`, todo: "改一下再点一次。" };
  }
  const l = lookup("console_error", error);
  const after = AFTER[error] ?? {};
  const restart = Array.isArray(body.restart) ? body.restart.filter((x): x is string => typeof x === "string") : [];
  return {
    kind: "untouched", tone: "alarm", reload: !!after.reload, moveFocus: false,
    title: "没有回滚",
    text: `回滚到 #${target}：${l.text}。池没有被动过，什么也没有改。`,
    todo: after.todo,
    items: error === "restart_required" && restart.length ? restart : undefined,
    itemsTitle: restart.length ? "回到这一份要重启才能生效的设置：" : undefined,
    unknownCode: l.known ? undefined : error || undefined,
  };
}

// target 是要回到的那条发布的编号。
export function classifyRollback(r: Result<PoolRollbackDone>, target: number): RollbackOutcome {
  return r.ok ? done(r.data, target) : failure(r, target);
}
