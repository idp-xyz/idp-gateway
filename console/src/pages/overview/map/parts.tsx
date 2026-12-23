// 图和详情栏都用的几样：放下的地方、几个写法、共用的那套动作的类型。
import { useEffect, useState } from "react";
import type { AttentionItem, Block } from "../../../api";
import type { useCallerNames } from "../../../names";
import type { PoolState } from "../../../wording";
import type { Tone } from "../../../ui";
import type { Closest } from "../../callers/words";
import type { Row } from "../../limits/EgressTab";
import { n0 } from "../traffic";
import type { PoolDetail } from "./details";
import type { Lane, LaneBackend, Sel } from "./model";
import type { Action } from "./Node";

export const STATE_TONE: Record<PoolState, Tone> = { ok: "ok", watch: "warn", action: "alarm", unreadable: "unknown" };
export const p95Text = (b: LaneBackend) => (b.p95 === null ? "—" : b.p95Capped ? "超过 10 秒" : `${n0(Math.round(b.p95))} ms`);
export const ratioText = (v: number) => (v === 0 ? "0%" : v < 0.001 ? "不到 0.1%" : `${(v * 100).toFixed(v < 0.1 ? 1 : 0)}%`);

// 图和详情栏共用的一套：名字、动作、数据
export type BoardApi = {
  canWrite: boolean;
  // 流量数字还在路上：写「正在读」，不写「没有数据」
  waiting: boolean;
  // 调用方的数覆盖哪几个整小时
  callerHours: string;
  // 去「调用方」页时带过去的时间范围
  callersRange: Record<string, string | undefined>;
  sub: string;
  lanes: Lane[];
  detail: (pool: string) => PoolDetail;
  attention: AttentionItem[];
  nameOf: (pool: string, id: string) => string;
  names: ReturnType<typeof useCallerNames>;
  blockOf: (pool: string, id: string) => Block | undefined;
  closestOf: (pool: string, id: string) => Closest | undefined;
  stopped: (pool: string) => Row[];
  callerActions: (lane: Lane, id: string) => Action[];
  blockActions: (pool: string, b: Block) => Action[];
  stoppedActions: (pool: string, r: Row) => Action[];
  operationActions: (pool: string, id: string) => Action[];
  backendActions: (lane: Lane, id: string) => Action[];
  select: (s: Sel | null) => void;
  reload: () => void;
};

// 拖着的时候刷新了、被拖的那个对象不在了，浏览器就不发 dragend，能放的地方会一直亮着。
// 拖动期间没有 pointermove；又收到了，就是拖动已经结束。
export function useDragOver(active: boolean, clear: () => void) {
  useEffect(() => {
    if (!active) return;
    window.addEventListener("pointermove", clear, { once: true });
    return () => window.removeEventListener("pointermove", clear);
  });
}

// 放下的地方：拖着能放的东西时才出现，盖在原来的内容上
export function Drop({ title, note, danger, onDrop }: { title: string; note: string; danger?: boolean; onDrop: () => void }) {
  const [over, setOver] = useState(false);
  return (
    <div
      className={`drop${danger ? " drop-danger" : ""}${over ? " is-over" : ""}`}
      data-drop={title}
      // 刚进来的那一下浏览器只发 dragenter，下一次移动才发 dragover
      onDragEnter={(e) => { e.preventDefault(); setOver(true); }}
      onDragOver={(e) => { e.preventDefault(); e.dataTransfer.dropEffect = "move"; setOver(true); }}
      onDragLeave={() => setOver(false)}
      onDrop={(e) => { e.preventDefault(); onDrop(); }}
    >
      <strong>{title}</strong>
      <span>{note}</span>
    </div>
  );
}
