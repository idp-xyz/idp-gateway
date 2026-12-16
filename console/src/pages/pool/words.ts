// 池页的发布历史、路由与 Fabric 状态要写的话（ADR-0032 工作包 5）。纯函数，不依赖 React：tests/poolwords.spec.ts 直接测。
// 码到话的对照在 wording.json（release_state、release_command、fabric_state、route_field、path_match）；这里只做拼接和判断。
import type { FabricIntent, ReleaseView, RouteChange, RouteField, SnapshotRoute } from "../../api";
import { lookup } from "../../wording";
import type { Tone } from "../../ui";

// ---- 发布 ----

// 给人看的状态。`state` 是看守按「后来有没有更晚的生效」算出来的（SUPERSEDED 读的时候推出）。
export const releaseStateText = (state: string) => lookup("release_state", state).text;

export function releaseTone(state: string): Tone {
  switch (state) {
    case "ACTIVE":
      return "ok";
    case "FAILED":
      return "alarm";
    case "SUPERSEDED":
      return "unknown";
    default:
      return "warn"; // 还没有结局的几种和对账之前不明的
  }
}

// 命令：回滚要写回到哪一条。
export function commandText(r: Pick<ReleaseView, "command" | "rolled_back_to">): string {
  const word = lookup("release_command", r.command).text;
  return r.command === "rollback" && r.rolled_back_to ? `${word}到 #${r.rolled_back_to}` : word;
}

// 由 Fabric 发布的：命令是 publish，备注固定是 gateway-fabric（gateway-fabric 自己写的）。人手写的备注不会被当成它。
export const FABRIC_NOTE = "gateway-fabric";
export const publishedByFabric = (r: Pick<ReleaseView, "command" | "note">) => r.command === "publish" && r.note === FABRIC_NOTE;

// ---- 历史与看守报的快照对一下 ----

// pending：两边不一样，但看守上一次看池是在这一条生效之前（或没有看过），它的报告还是旧的，不算不一致，等它再看一次。
export type SnapshotCheck = { kind: "match" | "mismatch" | "pending" | "unknown"; history?: ReleaseView; reported?: string };

// 看守在指标里报的快照是 SHA-256 的前 12 位十六进制（internal/gatewayconfig/adapters/telemetry），历史里的 snapshot_id 是完整的 64 位：
// 两边不是同一种写法，要按前缀比，不能按全文比（宿主机上就是因为按全文比，每个池页都亮了一条假警报）。
// 看守报的短于 12 位或不是十六进制，不当成任何快照的摘要：不知道，不是一致（太短的前缀会碰巧对上）。
export const MIN_REPORTED_SNAPSHOT = 12;
const HEX = /^[0-9a-f]+$/;

// 看守报的值是不是某个完整快照的前缀。reported 不合格（不是十六进制、不足 12 位）或 full 不是完整的 64 位十六进制，返回 undefined（不知道）。
export function snapshotMatches(full: string | undefined, reported: string | undefined): boolean | undefined {
  const a = (full ?? "").toLowerCase();
  const b = (reported ?? "").toLowerCase();
  if (!/^[0-9a-f]{64}$/.test(a) || !HEX.test(b) || b.length < MIN_REPORTED_SNAPSHOT || b.length > 64) return undefined;
  return a.startsWith(b);
}

// 历史里「现在在用的那一条」的快照，和总览里看守报告的、池里正在跑的那个。
// 历史里没有生效过的发布，或者看守没报快照（读不到看守）、报的不成样子，就是不知道，不是一致。
export function checkSnapshot(releases: ReleaseView[], reported: string | undefined, lastLookAt?: string): SnapshotCheck {
  const history = releases.find((r) => r.current);
  if (!history || !reported) return { kind: "unknown", history, reported };
  const same = snapshotMatches(history.snapshot_id, reported);
  if (same === undefined) return { kind: "unknown", history, reported };
  if (same) return { kind: "match", history, reported };
  const look = lastLookAt ? Date.parse(lastLookAt) : NaN;
  const done = Date.parse(history.finished_at);
  // 没有看过，或者看的时间早于这一条生效：报告里的快照是这一条之前的
  if (Number.isNaN(look) || (!Number.isNaN(done) && look < done)) return { kind: "pending", history, reported };
  return { kind: "mismatch", history, reported };
}

// ---- 经控制台写进历史的备注 ----
// 看守写的是 `ops-console (<操作者>): <理由>`（internal/gatewayconfig/adapters/opsapi/rollback.go 的 NotePrefix 与 BuildNote）。
// 操作者是控制台转来的登录身份，没有别的核实；理由里可以有 "): "，所以从第一个 "): " 切，不是最后一个：操作者（令牌的 sub）里不会有它。
// 不是这个样子的原样不动（返回 null）。
export function parseConsoleNote(note: string): { by: string; reason: string } | null {
  const prefix = "ops-console (";
  if (!note.startsWith(prefix)) return null;
  const rest = note.slice(prefix.length);
  const at = rest.indexOf("): ");
  if (at <= 0) return null;
  const reason = rest.slice(at + 3);
  if (!reason) return null;
  return { by: rest.slice(0, at), reason };
}

// 回滚的按钮：到过生效、不是在用的、快照也与在用的那一条不一样（一样的只会得到 already_current）。
export function canRollbackTo(r: Pick<ReleaseView, "recorded_state" | "current" | "snapshot_id">, inUse: Pick<ReleaseView, "snapshot_id"> | undefined): boolean {
  return r.recorded_state === "ACTIVE" && !r.current && (!inUse || r.snapshot_id !== inUse.snapshot_id);
}

// ---- 路由 ----

// 超时：9s、500ms、2m 写成「9 秒」「500 毫秒」「2 分钟」；认不得的原样。
export function timeoutText(raw: string): string {
  const m = /^(\d+(?:\.\d+)?)(ms|s|m|h)$/.exec(raw);
  if (!m) return raw || "—";
  const unit = { ms: "毫秒", s: "秒", m: "分钟", h: "小时" }[m[2] as "ms" | "s" | "m" | "h"];
  return `${m[1]} ${unit}`;
}

export const dash = (v: string) => (v === "" ? "—" : v);

export const matchText = (kind: string) => (kind ? lookup("path_match", kind).text : "");

// 路径里有没有入口模板的变量（{*}）：有就要在表头下写一句，变量名没有记在快照里。
export const hasTemplate = (routes: SnapshotRoute[]) => routes.some((r) => r.path.includes("{*}"));

// ---- 差别 ----

const fieldValue = (route: SnapshotRoute, field: RouteField): string => {
  switch (field) {
    case "method":
      return route.method || "—";
    case "path":
      return route.path || "—";
    case "backend":
      return route.backend || "—";
    case "timeout":
      return timeoutText(route.timeout);
  }
};

export type FieldChange = { field: RouteField; label: string; before: string; after: string };

// 改了的字段：哪个字段，从什么变成什么。
export function fieldChanges(change: RouteChange): FieldChange[] {
  return change.fields.map((field) => ({
    field,
    label: lookup("route_field", field).text,
    before: fieldValue(change.before, field),
    after: fieldValue(change.after, field),
  }));
}

// 一条路由写成一行：方法 路径。
export const routeLine = (r: SnapshotRoute) => `${r.method || "—"} ${r.path || "—"}`;

// ---- Fabric ----

export const fabricStateText = (state: string) => lookup("fabric_state", state).text;

export function fabricTone(i: Pick<FabricIntent, "state" | "terminal">): Tone {
  if (i.state === "ACTIVE") return "ok";
  if (i.state === "REJECTED" || i.state === "FAILED") return "alarm";
  return i.terminal ? "unknown" : "warn";
}
