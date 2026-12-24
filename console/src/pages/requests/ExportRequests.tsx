// 把符合现在条件的请求存成 CSV：从新到旧一页一页接着要，不只是屏幕上这一页。最多 10,000 条，到了就停并写明。
// 文件里没有请求头和正文，只有这张表和详情里本来就有的那几项。读到一半出错就什么也不存：少一截的文件看不出来少。
import { useEffect, useRef, useState } from "react";
import { getRequests, type Failure, type RequestRow } from "../../api";
import { csvName, csvTime, download, timeHead, toCsv, type Cell } from "../../csv";
import type { useCallerNames } from "../../names";
import { markOf, pick, statusOf, type PoolKind } from "../../requestwords";
import { LoadError } from "../../ui";

export const EXPORT_AT_MOST = 10_000;
const PAGE = 200;

type State = { kind: "idle" } | { kind: "busy"; n: number } | { kind: "failed"; failure: Failure } | { kind: "said"; text: string };

export function ExportRequests({ pool, kind, ask, nameOf }: {
  pool: string;
  kind: PoolKind;
  // 现在的条件；时间没有填全时是 null
  ask: () => Parameters<typeof getRequests>[0] | null;
  nameOf: ReturnType<typeof useCallerNames>["find"];
}) {
  const [state, setState] = useState<State>({ kind: "idle" });
  const run = useRef(0);
  // 换了条件、离开了这一页：不接着读了
  useEffect(() => () => void run.current++, []);

  async function start() {
    const query = ask();
    if (!query) return;
    const mine = ++run.current;
    const rows: RequestRow[] = [];
    let missing: string[] = [];
    let cursor: string | undefined;
    setState({ kind: "busy", n: 0 });
    do {
      const r = await getRequests({ ...query, page_size: PAGE, cursor });
      if (mine !== run.current) return;
      if (!r.ok) return setState({ kind: "failed", failure: r });
      rows.push(...r.data.requests);
      missing = r.data.missing_days;
      cursor = r.data.next_cursor;
      setState({ kind: "busy", n: rows.length });
    } while (cursor && rows.length < EXPORT_AT_MOST);
    if (rows.length === 0) return setState({ kind: "said", text: "没有符合条件的请求，没有存文件。" });
    const kept = rows.slice(0, EXPORT_AT_MOST);
    download(csvName("请求", pool), toCsv(headOf(kind), kept.map((r) => rowOf(r, kind, nameOf))), "text/csv");
    setState({
      kind: "said",
      text: `已导出 ${kept.length.toLocaleString("en-US")} 条${cursor || rows.length > kept.length ? "，只到这里：一次最多这么多，更早的请把时间范围改小再导一次" : ""}${missing.length > 0 ? `。其中 ${missing.join("、")}（UTC）没有日志` : ""}。`,
    });
  }

  if (state.kind === "failed") return <LoadError what="要导出的请求" error={state.failure} onRetry={() => void start()} />;
  return (
    <span className="row">
      {state.kind === "busy" ? (
        <button type="button" className="btn btn-sm" onClick={() => { run.current++; setState({ kind: "said", text: "已停止，没有存文件。" }); }}>停止导出</button>
      ) : (
        <button type="button" className="btn btn-sm" onClick={() => void start()}>导出 CSV</button>
      )}
      <span role="status">{state.kind === "busy" ? `正在读，已读到 ${state.n.toLocaleString("en-US")} 条` : state.kind === "said" ? state.text : ""}</span>
    </span>
  );
}

const headOf = (kind: PoolKind): string[] => [
  timeHead("时间"), "方法", "路径", "状态码", "结果", ...(kind === "egress" ? ["账户", "操作", "发起"] : ["调用方", "调用方的编号", "租户"]), "后端", "路由", "耗时毫秒", "准入编号", "trace id",
];
const rowOf = (r: RequestRow, kind: PoolKind, nameOf: ReturnType<typeof useCallerNames>["find"]): Cell[] => {
  const subject = pick(r, "subject");
  return [
    csvTime(r.at), r.gateway?.method, r.gateway?.path, statusOf(r), markOf(r, kind).text,
    ...(kind === "egress" ? [pick(r, "account"), pick(r, "operation_id"), subject] : [nameOf(subject)?.name, subject, pick(r, "tenant")]),
    pick(r, "backend"), pick(r, "route"), r.duration_ms, pick(r, "decision_id"), r.trace_id,
  ];
};
