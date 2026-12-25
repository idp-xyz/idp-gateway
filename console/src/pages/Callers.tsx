// 调用方（ADR-0032 决策 7、工作包 4 的页面）：谁在调、调了多少、走势、被拦下和出错各占多少、正被封禁吗、额度用了多少。
// 点列头排序：数量从大到小，再点一次反过来；排序、页码、时间范围、搜索词都写在地址里。
// 数据：请求数、被拦下数、5xx 数来自 GET /v1/stats 的调用方计数（按整小时）；名字来自名单文件（names.ts，所有格子共用一次读）；
// 封禁来自封禁表；额度用量来自限流服务的用量读口（只给每条规则最接近上限的若干个）。
// 出站池的调用方是账户：没有名字、没有限额这一列。读不到的那一块只在它的位置上说，其余照常。
import { useEffect, useMemo, useState } from "react";
import { getBlocks, getLimitUsage, getRevocations, getStats, type Block, type Failure, type LimitUsage, type StatsReport } from "../api";
import { hrefOf, updateParams, useParam } from "../router";
import { csvName } from "../csv";
import { useCallerNames } from "../names";
import { TRAFFIC_PRESETS, rangeParams, readRange, windowOf, type Range } from "../range";
import { DataTable, columnsOf, type Column } from "../table/DataTable";
import { useRange } from "../table/useRange";
import { useTableState, type Sorts } from "../table/useTableState";
import { lookup } from "../wording";
import { Badge, ExportButton, Filters, LoadError, Loading, NoMatch, Notice, PoolScope, SearchBox, TechDetails, Time, usePoolChoice, type Ctx } from "../ui";
import { availability, n0 } from "./overview/traffic";
import { closestBuckets, namesLine, type Closest, type Row } from "./callers/words";
import { Meter } from "./callers/Meter";
import { Part } from "./callers/Part";
import { Spark, stepsOf, type Step } from "./callers/Trend";
import { CallerDetail } from "./callers/Detail";
import { useActions } from "./limits/actions";
import type { Row as Stopped } from "./limits/EgressTab";

const DEFAULT_RANGE = "24h";
// 能排的列；缺省是请求数从多到少（后端给的次序）
const SORTS: Sorts = { name: "up", requests: "down", denied: "down", errors: "down", limit: "down" };

export function Callers({ ctx, params }: { ctx: Ctx; params: URLSearchParams }) {
  const [pools, pool, setPool] = usePoolChoice(ctx.pools, "any", params, "callers");
  const kind = pools.find((p) => p.name === pool)?.kind;
  const [range, setRange] = useState(() => readRange(params, TRAFFIC_PRESETS, DEFAULT_RANGE));
  const [q, setQ] = useParam("callers", params, "q");
  const [picked, setPicked] = useState(params.get("caller") ?? "");
  const names = useCallerNames();

  const [stats, setStats] = useState<StatsReport | null>(null);
  const [statsError, setStatsError] = useState<Failure | null>(null);
  const [blocks, setBlocks] = useState<Block[] | null>(null);
  const [usage, setUsage] = useState<LimitUsage | null>(null);
  // 限流服务那两块各读各的：读不到只影响各自那一列
  const [blocksError, setBlocksError] = useState<Failure | null>(null);
  const [usageError, setUsageError] = useState<Failure | null>(null);
  const [at, setAt] = useState("");
  const [nonce, setNonce] = useState(0);
  // 就地封禁、解封、停用、恢复；做完只重读封禁和停用，表里的数字不闪
  const [gateRev, setGateRev] = useState(0);
  const act = useActions(() => setGateRev((n) => n + 1));
  const [stopped, setStopped] = useState<Stopped[]>([]);

  const time = useRange({
    name: "callers-range",
    presets: TRAFFIC_PRESETS,
    value: range,
    onChange: (r: Range) => {
      setRange(r);
      updateParams("callers", rangeParams(r, DEFAULT_RANGE));
    },
    limits: { bounded: true },
  });
  useEffect(() => {
    if (!pool || !kind) return;
    let alive = true;
    setStats(null);
    setStatsError(null);
    setUsage(null);
    setUsageError(null);
    const w = windowOf(range, TRAFFIC_PRESETS);
    void (async () => {
      const [s, u] = await Promise.all([
        getStats({ pool, since: w.since?.toISOString(), until: w.until?.toISOString(), callers: 50, caller_trend: "true" }),
        kind === "ingress" ? getLimitUsage(pool, 50) : null,
      ]);
      if (!alive) return;
      if (s.ok) setStats(s.data);
      else setStatsError(s);
      if (u) (u.ok ? setUsage(u.data) : setUsageError(u));
      setAt(new Date().toISOString());
    })();
    return () => {
      alive = false;
    };
  }, [pool, kind, range, nonce]);
  useEffect(() => {
    setBlocks(null);
    setBlocksError(null);
    setStopped([]);
  }, [pool, kind, nonce]);
  useEffect(() => {
    if (!pool || !kind) return;
    let alive = true;
    void (async () => {
      if (kind === "ingress") {
        const b = await getBlocks(pool);
        if (!alive) return;
        setBlocks(b.ok ? b.data.blocks : null);
        setBlocksError(b.ok ? null : b);
      } else {
        // 读不到就当没有停用的标记：停用表在「限流与封禁」页，那里会说读不到
        const r = await getRevocations(pool);
        if (alive && r.ok) setStopped((r.data.revoked_accounts ?? []).map((x) => ({ kind: "account", name: x.account_id, reason: x.reason, by: x.revoked_by, at: x.revoked_at })));
      }
    })();
    return () => {
      alive = false;
    };
  }, [pool, kind, nonce, gateRev]);

  const avail = stats ? availability(stats) : null;
  const rows: Row[] = useMemo(() => (stats && avail?.ok ? stats.callers.items.filter((i): i is typeof i & { id: string } => i.id !== null && i.pool === pool) : []), [stats, avail?.ok, pool]);
  const nobody = stats && avail?.ok ? stats.callers.items.find((i) => i.id === null && i.pool === pool) : undefined;
  const closest = useMemo(() => closestBuckets(usage), [usage]);
  const blockOf = useMemo(() => {
    const m = new Map<string, Block>();
    // 一个调用方可以有几条：所有后端的那条说了算，没有才是只封一个后端的
    for (const b of blocks ?? []) if (b.kind === "subject" && !b.expired && (!m.has(b.value) || !b.backend)) m.set(b.value, b);
    return m;
  }, [blocks]);

  // 搜索：名字、编号、租户名、内部或外部
  const needle = q.trim().toLowerCase();
  const found = useMemo(() => rows.filter((r) => {
    if (!needle) return true;
    const n = names.find(r.id);
    return [r.id, r.subject, n?.name, n?.tenant_name, n ? lookup("caller_kind", n.kind).text : ""].some((t) => t?.toLowerCase().includes(needle));
  }), [rows, needle, names.find]);
  const sel = picked ? rows.find((r) => r.id === picked) : undefined;

  function pick(id: string) {
    const next = picked === id ? "" : id;
    setPicked(next);
    updateParams("callers", { caller: next || undefined });
  }
  const span = stats?.callers;
  const stepsFor = useMemo(() => (r: Pick<Row, "trend">): Step[] => (span ? stepsOf(r.trend, span.from, span.trend_step_seconds, span.changing) : []), [span]);
  const line = namesLine(names.state);
  const ingress = kind === "ingress";
  const state = useTableState({ page: "callers", params, sorts: SORTS, by: "requests", resetKey: JSON.stringify([pool, q, range]) });
  const listed = names.state.data?.status === "ok" || names.state.data?.status === "stale";
  const nameOf = names.find;
  const columns = useMemo(
    () => callerColumns({ ingress, picked, listed, nameOf, blockOf, blocksKnown: blocks !== null, closest, usageKnown: usage !== null, stepsFor, onPick: pick }),
    // pick 只用到 picked
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [ingress, picked, listed, nameOf, blockOf, blocks !== null, closest, usage !== null, stepsFor],
  );

  const limiterDown = ingress && (blocksError || usageError);

  if (ctx.pools && pools.length === 0) return <p className="empty">池清单是空的。</p>;
  return (
    <div className="stack">
      {act.result}
      {act.dialogs}
      <Filters label="调用方筛选" below={time.row}>
        <PoolScope
          pools={pools}
          value={pool}
          onChange={(v) => {
            setPool(v);
            setPicked("");
            updateParams("callers", { pool: v, caller: undefined });
          }}
        />
        <SearchBox value={q} onChange={setQ} placeholder={ingress ? "名字、编号或租户" : "账户"} />
        {time.picker}
        <button type="button" className="btn" onClick={() => setNonce((n) => n + 1)}>
          重新读取
        </button>
        <ExportButton
          name={() => csvName(ingress ? "调用方" : "账户", pool)}
          disabled={found.length === 0}
          head={ingress ? ["名字", "编号", "租户", "类别", "请求", "被拦下", "出错"] : ["账户", "发起", "请求", "被拦下", "出错"]}
          rows={() => found.map((r) => {
            const n = ingress ? names.find(r.id) : undefined;
            return [...(ingress ? [n?.name, r.id, n?.tenant_name, n ? lookup("caller_kind", n.kind).text : ""] : [r.id, r.subject]), r.requests, r.denied, r.gateway_5xx];
          })}
        />
        {ingress ? <a className="btn" href={hrefOf("access", { pool })}>接口权限</a> : null}
        {ingress ? <a className="btn" href={hrefOf("onboard", { pool })}>接入客户…</a> : null}
      </Filters>

      <LoadError what="调用方的请求数" error={statsError} onRetry={() => setNonce((n) => n + 1)} />
      {limiterDown ? (
        <Notice tone="warn">
          <strong>限流服务读不到：</strong> {blocksError ? "「封禁」" : ""}
          {blocksError && usageError ? "和" : ""}
          {usageError ? "「额度用量」" : ""}这{blocksError && usageError ? "两" : "一"}列暂时没有，其余照常。
        </Notice>
      ) : null}
      {(blocksError || usageError) && (blocksError ?? usageError) ? <TechDetails>{(blocksError ?? usageError)!.message}</TechDetails> : null}

      {!stats && !statsError && pool ? <Loading label="正在读取调用方" lines={5} /> : null}
      {stats && avail && !avail.ok ? (
        <Notice tone="unknown">
          <strong>没有数据：</strong> {avail.reason}。这不等于没有调用方，也不是 0。
        </Notice>
      ) : null}

      {stats && avail?.ok ? (
        <div className={sel ? "req-split has-detail" : "req-split"}>
          <div className="stack">
            <p role="status" className="muted">
              {n0(found.length)} 个{ingress ? "调用方" : "账户"}{needle ? `符合搜索（一共 ${n0(rows.length)} 个）` : ""}，按整小时统计：<Time iso={stats.callers.from} short /> 到 <Time iso={stats.callers.to} short />{stats.callers.changing ? "，最近一个小时还没过完，数字还会变" : ""}。查于 <Time iso={at} />
            </p>
            {rows.length === 0 && !nobody ? <p className="empty">这段时间没有调用方。</p> : null}
            {rows.length > 0 && found.length === 0 ? <NoMatch onClear={() => setQ("")}>没有符合搜索的调用方。</NoMatch> : null}
            {found.length > 0 || (nobody && !needle) ? (
              <div className="panel panel-flush">
                <DataTable
                  label={ingress ? "调用方" : "账户"}
                  caption="调用方。列头是按钮，点一下按那一列排"
                  className="callers"
                  unit="个"
                  columns={columns}
                  data={found}
                  rowId={(r) => r.id}
                  state={state}
                  rowProps={(r) => ({ className: picked === r.id ? "is-selected" : undefined })}
                  foot={(cols) => nobody && !needle ? (
                    <tr className="foot-row">
                      <td>
                        <span title="令牌里没有调用方，或记录里没有账户">没有调用方</span>
                        <span className="cell-sub">没有调用方的请求合在这一行{cols < 5 ? `：${n0(nobody.requests)} 个，被拦下 ${n0(nobody.denied)}，出错 ${n0(nobody.gateway_5xx)}` : ""}</span>
                      </td>
                      {cols < 5 ? <td colSpan={cols - 1} /> : (
                        <>
                          <td className="num">{n0(nobody.requests)}</td>
                          <td className="trend-cell"><Spark steps={stepsFor(nobody)} /></td>
                          <td className="num"><Part n={nobody.denied} of={nobody.requests} /></td>
                          <td className="num"><Part n={nobody.gateway_5xx} of={nobody.requests} errors /></td>
                          {cols > 5 ? <td colSpan={cols - 5} /> : null}
                        </>
                      )}
                    </tr>
                  ) : null}
                />
              </div>
            ) : null}
            {stats.callers.other && stats.callers.other.requests > 0 ? (
              <p className="muted">
                其余调用方共 {n0(stats.callers.other.requests)} 个请求（被拦下 {n0(stats.callers.other.denied)}）：每小时超过上限的部分并在一起，累计 {n0(stats.callers.other.merged_callers)} 个，所以不在上表里。
              </p>
            ) : null}
            {stats.callers.truncated ? <p className="muted">调用方太多，只读得到请求最多的 50 个，搜索和排序也只在这 50 个里。</p> : null}
            <div className="notes muted">
              <p role="status" id="names-line">
                <Badge tone={line.tone}>{line.badge}</Badge> {line.text}
              </p>
              {ingress && usage ? <p>「额度用量」是它用得最满的那一条规则，越满离上限越近。只列得出最接近上限的一批，没列出的写“—”。</p> : null}
              {kind === "egress" ? <p>出站池的调用方是账户，没有名字和额度这两项；停用账户在「限流与封禁」的出站停用标签里。</p> : null}
            </div>
            {names.state.data?.error ? <TechDetails>{names.state.data.error}</TechDetails> : null}
          </div>
          {sel ? (
            <CallerDetail
              key={sel.id + pool}
              row={sel}
              pool={pool}
              kind={kind ?? "ingress"}
              names={names}
              block={blockOf.get(sel.id)}
              closest={closest.get(sel.id)}
              stopped={stopped.find((x) => x.name === sel.id)}
              steps={stepsFor(sel)}
              canWrite={ctx.canWrite}
              act={act}
              range={rangeParams(range, "1h")}
              since={stats.callers.from}
              until={stats.callers.to}
              onClose={() => pick(sel.id)}
            />
          ) : null}
        </div>
      ) : null}
    </div>
  );
}

const col = columnsOf<Row>();

function callerColumns({ ingress, picked, listed, nameOf, blockOf, blocksKnown, closest, usageKnown, stepsFor, onPick }: {
  ingress: boolean;
  picked: string;
  // 名单读到了：名单里没有的要标出来
  listed: boolean;
  nameOf: ReturnType<typeof useCallerNames>["find"];
  blockOf: Map<string, Block>;
  blocksKnown: boolean;
  closest: Map<string, Closest>;
  usageKnown: boolean;
  stepsFor: (r: Pick<Row, "trend">) => Step[];
  onPick: (id: string) => void;
}): Column<Row>[] {
  return col.columns([
    col.accessor((r) => (ingress ? nameOf(r.id)?.name : undefined) ?? r.id, {
      id: "name",
      header: ingress ? "调用方" : "账户",
      cell: ({ row: { original: r } }) => {
        const n = ingress ? nameOf(r.id) : undefined;
        const on = picked === r.id;
        return (
          <>
            <button type="button" className="req-pick" aria-pressed={on} aria-controls={on ? "caller-detail" : undefined} title={n ? `${n.name}（编号 ${r.id}）` : r.id} onClick={() => onPick(r.id)}>
              <span className={n ? "clip-fill" : "mono clip-fill"}>{n ? n.name : r.id}</span>
            </button>
            {ingress ? (
              n ? (
                <span className="cell-sub clip-fill" title={`${n.tenant_name} · ${lookup("caller_kind", n.kind).text}`}>
                  {n.tenant_name ? `${n.tenant_name} · ` : ""}{lookup("caller_kind", n.kind).text}
                </span>
              ) : listed ? (
                <span className="cell-sub">没有登记名字</span>
              ) : null
            ) : r.subject && r.subject !== r.id ? (
              <span className="cell-sub clip-fill" title={`发起：${r.subject}`}>发起：{r.subject}</span>
            ) : null}
          </>
        );
      },
    }),
    col.accessor("requests", { id: "requests", header: "请求", meta: { num: true }, cell: ({ row }) => n0(row.original.requests) }),
    col.display({ id: "trend", header: "走势", meta: { className: "trend-cell", fold: true }, cell: ({ row }) => <Spark steps={stepsFor(row.original)} /> }),
    // 这两列比的是占它自己请求的比例：量大的调用方出错的个数总是多，比个数看不出谁不正常
    col.accessor((r) => r.denied / Math.max(1, r.requests), { id: "denied", header: "被拦下", meta: { num: true, fold: true, order: ["比例低的在前", "比例高的在前"] }, cell: ({ row: { original: r } }) => <Part n={r.denied} of={r.requests} /> }),
    col.accessor((r) => r.gateway_5xx / Math.max(1, r.requests), { id: "errors", header: "出错", meta: { num: true, fold: true, order: ["比例低的在前", "比例高的在前"] }, cell: ({ row: { original: r } }) => <Part n={r.gateway_5xx} of={r.requests} errors /> }),
    ...(ingress ? [
      col.display({
        id: "block",
        header: "封禁",
        meta: { fold: true },
        cell: ({ row: { original: r } }) => {
          const block = blockOf.get(r.id);
          if (!blocksKnown) return "—";
          if (!block) return <span className="muted">没有</span>;
          return <><Badge tone="alarm">封禁中</Badge>{block.backend ? <span className="cell-sub">只封后端 {block.backend}</span> : null}</>;
        },
      }),
      // 用掉了几成：越大离限额越近；没有数的排在最后
      col.accessor((r) => { const c = closest.get(r.id); return c ? 1 - c.bucket.remaining / c.bucket.capacity : undefined; }, {
        id: "limit",
        header: "额度用量",
        meta: { fold: true, order: ["用得少的在前", "用得多的在前"] },
        cell: ({ row: { original: r } }) => {
          const c = closest.get(r.id);
          if (!usageKnown) return <span className="muted" title="限流服务的用量读不到">读不到</span>;
          return c ? <Meter c={c} /> : <span title="限流服务只列出最接近上限的一批，这个调用方不在里面">—</span>;
        },
      }),
    ] : []),
  ]);
}
