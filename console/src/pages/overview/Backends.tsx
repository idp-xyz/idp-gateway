// 总览的后端表：每个池每个后端一行，请求数、5xx 比例、P95。「没走到后端」那一项是没匹配到路由的 404、没过令牌的 401，
// 或记录里没有写后端的请求，不是一个叫这个名字的后端。
import { useMemo } from "react";
import type { PoolOverview, StatsReport } from "../../api";
import { rangeParams, type Range } from "../../range";
import { hrefOf } from "../../router";
import { DataTable, columnsOf } from "../../table/DataTable";
import { useTableState, type Sorts } from "../../table/useTableState";
import { ratioText } from "./map/parts";
import { TRAFFIC_DEFAULT, availability, n0 } from "./traffic";
import { TestMark } from "../../ui";
import { isTestBackend } from "../../wording";

type BackendRow = StatsReport["backends"][number];
// 缺省是请求多的在前（后端给的次序）
const SORTS: Sorts = { backend: "up", pool: "up", requests: "down", errors: "down", p95: "down" };
const col = columnsOf<BackendRow>();

const NOWHERE = "「没走到后端」是还没分到哪个后端就结束了的请求：没匹配到路由的（多半是 404）、令牌没过的（401）。";

export function Backends({ s, pools, range, params }: { s: StatsReport; pools: PoolOverview[]; range: Range; params: URLSearchParams }) {
  const state = useTableState({ page: "overview", params, sorts: SORTS, by: "requests", prefix: "backends_" });
  const columns = useMemo(() => {
    const poolKind = (name: string) => s.pools.find((p) => p.name === name)?.kind;
    return col.columns([
      col.accessor((b) => b.backend ?? undefined, {
        id: "backend",
        header: "后端",
        cell: ({ row: { original: b } }) =>
          b.backend === null ? (
            <span className="muted" title={NOWHERE}>没走到后端</span>
          ) : poolKind(b.pool) === "ingress" ? (
            <><a href={hrefOf("requests", { pool: b.pool, backend: b.backend, ...rangeParams(range, TRAFFIC_DEFAULT) })}>{b.backend}</a> <TestMark on={isTestBackend(pools.find((p) => p.name === b.pool), b.backend)} /></>
          ) : (
            <span title="出站请求按承运商记，请求页还不能按它筛">{b.backend}</span>
          ),
      }),
      col.accessor("pool", { id: "pool", header: "池", meta: { fold: true }, cell: ({ row }) => row.original.pool }),
      col.accessor("requests", { id: "requests", header: "请求", meta: { num: true }, cell: ({ row }) => n0(row.original.requests) }),
      col.accessor("gateway_5xx_ratio", { id: "errors", header: "5xx 比例", meta: { num: true }, cell: ({ row }) => ratioText(row.original.gateway_5xx_ratio) }),
      col.accessor((b) => b.p95_ms ?? undefined, {
        id: "p95",
        header: "P95",
        meta: { num: true, fold: true },
        cell: ({ row: { original: b } }) => (b.p95_ms === null ? "—" : b.p95_capped ? "超过 10 秒" : `${n0(Math.round(b.p95_ms))} ms`),
      }),
    ]);
  }, [s.pools, pools, range]);
  // 日志收集没在跑时这些数不是「现在」的数：不列，原因在上面的流量里说过。
  if (!availability(s).ok) return null;
  return (
    <section aria-labelledby="backends-h" className="stack">
      <div className="panel-title">
        <h2 id="backends-h">后端</h2>
        <small>入口池的后端是应用，出站池的是承运商；5xx 比例是网关答 5xx 的请求占这个后端全部请求的比例</small>
      </div>
      {s.backends.length === 0 ? (
        <p className="empty">这段时间没有请求。</p>
      ) : (
        <div className="panel panel-flush">
          {s.backends.some((b) => b.backend === null) ? <p className="panel-note muted">{NOWHERE}</p> : null}
          <DataTable label="后端" caption="每个池每个后端一行" columns={columns} data={s.backends} rowId={(b) => b.pool + (b.backend ?? "\0")} state={state} unit="个" rowProps={(b) => ({ "data-backend": b.backend ?? "" })} />
        </div>
      )}
      {s.backends_truncated ? <p className="muted">只列了请求最多的 100 行。</p> : null}
    </section>
  );
}
