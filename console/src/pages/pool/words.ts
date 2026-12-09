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

export type SnapshotCheck = { kind: "match" | "mismatch" | "unknown"; history?: ReleaseView; reported?: string };

// 历史里「现在在用的那一条」的快照摘要，和总览里看守报告的、池里正在跑的那个。
// 历史里没有生效过的发布，或者看守没报快照（读不到看守），就是不知道，不是一致。
export function checkSnapshot(releases: ReleaseView[], reported: string | undefined): SnapshotCheck {
  const history = releases.find((r) => r.current);
  if (!history || !reported) return { kind: "unknown", history, reported };
  return { kind: history.snapshot_id === reported ? "match" : "mismatch", history, reported };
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
