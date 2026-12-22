// 调用方（ADR-0032 决策 7、工作包 4 的页面）：谁在调、调了多少、被拦下多少、正被封禁吗、离限额多远。照 docs/design/console-v2-prototype/Callers.dc.html。
// 点列头排序：从大到小，再点一次反过来；写在地址里（sort、dir）。
// 数据：请求数、被拦下数、5xx 数来自 GET /v1/stats 的调用方计数（按整小时）；名字来自名单文件（names.ts，所有格子共用一次读）；
// 封禁来自封禁表；离限额最近的桶来自限流服务的用量读口（只给每条规则最接近上限的若干个）。条件写进地址：pool、range、q、caller。
// 出站池的调用方是账户：没有名字、没有限额这一列。读不到的那一块只在它的位置上说，其余照常。
import { useEffect, useMemo, useState, type ReactNode } from "react";
import { getBlocks, getLimitUsage, getRevocations, getStats, type Block, type Failure, type LimitUsage, type StatsReport } from "../api";
import { updateParams } from "../router";
import { useCallerNames } from "../names";
import { lookup } from "../wording";
import { Badge, Field, LoadError, Loading, Notice, PoolScope, Segmented, TechDetails, Time, usePoolChoice, type Ctx } from "../ui";
import { availability, n0 } from "./overview/traffic";
import { closestBuckets, namesLine, type Closest, type Row } from "./callers/words";
import { Meter } from "./callers/Meter";
import { CallerDetail } from "./callers/Detail";
import { useActions } from "./limits/actions";
import type { Row as Stopped } from "./limits/EgressTab";

type RangeId = "1h" | "24h";
const RANGES: { id: RangeId; label: string; ms: number }[] = [
  { id: "1h", label: "最近 1 小时", ms: 3600_000 },
  { id: "24h", label: "最近 24 小时", ms: 24 * 3600_000 },
];
const rangeOf = (raw: string | null): RangeId => (raw === "1h" ? "1h" : "24h");
// 能排的列；缺省是请求数从多到少（后端给的次序）
type SortId = "name" | "requests" | "denied" | "errors" | "limit";
type Sort = { by: SortId; down: boolean };
// 用掉了几成：越大离限额越近
const usedOf = (c: Closest | undefined) => (c ? 1 - c.bucket.remaining / c.bucket.capacity : null);
const SORTS: Record<SortId, string> = { name: "名字", requests: "请求", denied: "被拦下", errors: "后端出错", limit: "离限额最近" };
const sortOf = (by: string | null, dir: string | null): Sort => {
  const id = by && by in SORTS ? (by as SortId) : "requests";
  return { by: id, down: dir ? dir === "down" : id !== "name" };
};

export function Callers({ ctx, params }: { ctx: Ctx; params: URLSearchParams }) {
  const [pools, pool, setPool] = usePoolChoice(ctx.pools, "any", params, "callers");
  const kind = pools.find((p) => p.name === pool)?.kind;
  const [range, setRange] = useState<RangeId>(rangeOf(params.get("range")));
  const [q, setQ] = useState(params.get("q") ?? "");
  const [picked, setPicked] = useState(params.get("caller") ?? "");
  const [sort, setSort] = useState<Sort>(sortOf(params.get("sort"), params.get("dir")));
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

  const ms = RANGES.find((r) => r.id === range)!.ms;
  useEffect(() => {
    if (!pool || !kind) return;
    let alive = true;
    setStats(null);
    setStatsError(null);
    setUsage(null);
    setUsageError(null);
    void (async () => {
      const [s, u] = await Promise.all([
        getStats({ pool, since: new Date(Date.now() - ms).toISOString(), callers: 50 }),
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
  }, [pool, kind, ms, nonce]);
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
  const found = rows.filter((r) => {
    if (!needle) return true;
    const n = names.find(r.id);
    return [r.id, n?.name, n?.tenant_name, n ? lookup("caller_kind", n.kind).text : ""].some((t) => t?.toLowerCase().includes(needle));
  });
  // 没有数的（离限额最近只列出最接近上限的那些）总在最后，不管哪个方向
  const weight = (r: Row): number | string | null => {
    switch (sort.by) {
      case "name": return (kind === "egress" ? r.id : names.find(r.id)?.name) ?? r.id;
      case "requests": return r.requests;
      case "denied": return r.denied;
      case "errors": return r.gateway_5xx;
      case "limit": return usedOf(closest.get(r.id));
    }
  };
  const shown = found
    .map((r) => ({ r, w: weight(r) }))
    .sort((a, b) => {
      if (a.w === null || b.w === null) return a.w === b.w ? 0 : a.w === null ? 1 : -1;
      const d = typeof a.w === "string" ? a.w.localeCompare(String(b.w), "zh-Hans") : a.w - Number(b.w);
      return (sort.down ? -d : d) || b.r.requests - a.r.requests;
    })
    .map((x) => x.r);
  function sortBy(by: SortId) {
    const next = sort.by === by ? { by, down: !sort.down } : sortOf(by, null);
    setSort(next);
    const plain = sortOf(next.by, null).down === next.down;
    updateParams("callers", { sort: next.by === "requests" ? undefined : next.by, dir: plain ? undefined : next.down ? "down" : "up" });
  }
  const head = (by: SortId, num = false) => <SortHead by={by} sort={sort} num={num} onSort={sortBy}>{by === "name" ? (kind === "egress" ? "账户" : "调用方") : SORTS[by]}</SortHead>;
  const sel = picked ? rows.find((r) => r.id === picked) : undefined;

  function pick(id: string) {
    const next = picked === id ? "" : id;
    setPicked(next);
    updateParams("callers", { caller: next || undefined });
  }
  const line = namesLine(names.state);
  const ingress = kind === "ingress";
  const colCount = ingress ? 6 : 4;

  const limiterDown = ingress && (blocksError || usageError);

  if (ctx.pools && pools.length === 0) return <p className="empty">池清单是空的。</p>;
  return (
    <div className="stack">
      {act.result}
      {act.dialogs}
      <div className="req-filter">
        <PoolScope
          pools={pools}
          value={pool}
          onChange={(v) => {
            setPool(v);
            setPicked("");
            updateParams("callers", { pool: v, caller: undefined });
          }}
        />
        <Segmented
          legend="时间范围"
          name="callers-range"
          value={range}
          options={RANGES.map((r) => ({ id: r.id, label: r.label }))}
          onChange={(v) => {
            setRange(v);
            updateParams("callers", { range: v === "24h" ? undefined : v });
          }}
        />
        <div className="req-search">
          <Field label="搜索">
            <input
              type="search"
              value={q}
              placeholder="名字、编号或租户"
              maxLength={128}
              onChange={(e) => {
                setQ(e.target.value);
                updateParams("callers", { q: e.target.value.trim() || undefined });
              }}
            />
          </Field>
        </div>
        <button type="button" className="btn" onClick={() => setNonce((n) => n + 1)}>
          重新读取
        </button>
      </div>

      <p className="muted" role="status" id="names-line">
        <Badge tone={line.tone}>{line.badge}</Badge> {line.text}
      </p>
      {names.state.data?.error ? <TechDetails>{names.state.data.error}</TechDetails> : null}

      <p className="muted">
        请求数、被拦下数和后端出错数按<strong>整小时</strong>统计：
        {stats && avail?.ok ? <>范围是 <Time iso={stats.callers.from} short /> 到 <Time iso={stats.callers.to} short />，{stats.callers.changing ? "最近一个小时还没过完，数字还会变。" : "数字已经定下来。"}</> : "读到数据之后在这里写明范围。"}
        {ingress && usage ? " 「离限额最近」只列出最接近上限的桶，没列出的调用方这一格写“—”。" : ""}
        {kind === "egress" ? " 出站池的调用方是账户，没有名字和额度这两项；停用账户在「限流与封禁」的出站停用标签里。" : ""}
      </p>

      <LoadError what="调用方的请求数" error={statsError} onRetry={() => setNonce((n) => n + 1)} />
      {limiterDown ? (
        <Notice tone="warn">
          <strong>限流服务读不到：</strong> {blocksError ? "「封禁」" : ""}
          {blocksError && usageError ? "和" : ""}
          {usageError ? "「离限额最近」" : ""}这{blocksError && usageError ? "两" : "一"}列暂时没有，其余照常。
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
              {shown.length} 个调用方 · 池 {pool} · {sort.by === "name" ? "按名字排" : sort.by === "limit" ? `离限额${sort.down ? "近" : "远"}的在前` : `${SORTS[sort.by]}${sort.down ? "多" : "少"}的在前`} · 查于 <Time iso={at} />
            </p>
            {rows.length === 0 && !nobody ? <p className="empty">这段时间没有调用方。</p> : null}
            {rows.length > 0 && shown.length === 0 ? <p className="empty">没有符合搜索的调用方。</p> : null}
            {shown.length > 0 || nobody ? (
              <div className="panel panel-flush table-wrap">
                <table className="callers">
                  <caption className="sr-only">调用方。列头是按钮，点一下按那一列排</caption>
                  <thead>
                    <tr>
                      {head("name")}
                      {head("requests", true)}
                      {head("denied", true)}
                      {head("errors", true)}
                      {ingress ? <th scope="col">封禁</th> : null}
                      {ingress ? head("limit") : null}
                    </tr>
                  </thead>
                  <tbody>
                    {shown.map((r) => (
                      <CallerRow
                        key={r.id}
                        row={r}
                        ingress={ingress}
                        selected={picked === r.id}
                        onPick={() => pick(r.id)}
                        block={blockOf.get(r.id)}
                        blocksKnown={blocks !== null}
                        closest={closest.get(r.id)}
                        usageKnown={usage !== null}
                        names={names}
                      />
                    ))}
                    {nobody && !needle ? (
                      <tr>
                        <td>
                          <span title="令牌里没有调用方，或判定行里没有账户">没有调用方</span>
                          <span className="cell-sub">没有调用方的请求合在这一行</span>
                        </td>
                        <td className="num">{n0(nobody.requests)}</td>
                        <td className="num">{n0(nobody.denied)}</td>
                        <td className="num">{n0(nobody.gateway_5xx)}</td>
                        {ingress ? <td colSpan={colCount - 4}>—</td> : null}
                      </tr>
                    ) : null}
                  </tbody>
                </table>
              </div>
            ) : null}
            {stats.callers.other && stats.callers.other.requests > 0 ? (
              <p className="muted">
                其余调用方共 {n0(stats.callers.other.requests)} 个请求（被拦下 {n0(stats.callers.other.denied)}）：每小时超过上限的部分并在一起，累计 {n0(stats.callers.other.merged_callers)} 个，所以不在上表里。
              </p>
            ) : null}
            {stats.callers.truncated ? <p className="muted">调用方太多，只列出请求最多的 50 个{sort.by === "requests" ? "" : "，排序也只在这 50 个里排"}。</p> : null}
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
              canWrite={ctx.canWrite}
              act={act}
              range={range}
              since={stats.callers.from}
              onClose={() => pick(sel.id)}
            />
          ) : null}
        </div>
      ) : null}
    </div>
  );
}

// 能排的列头：一个按钮；只有正在排的那一列有 aria-sort，箭头是给看的
function SortHead({ by, sort, num, onSort, children }: { by: SortId; sort: Sort; num: boolean; onSort: (by: SortId) => void; children: ReactNode }) {
  const on = sort.by === by;
  return (
    <th scope="col" className={num ? "num" : undefined} aria-sort={on ? (sort.down ? "descending" : "ascending") : undefined}>
      <button type="button" className="th-sort" onClick={() => onSort(by)}>
        {children}
        <span aria-hidden="true" className="th-arrow">{on ? (sort.down ? "↓" : "↑") : "↕"}</span>
      </button>
    </th>
  );
}

function CallerRow({ row, ingress, selected, onPick, block, blocksKnown, closest, usageKnown, names }: {
  row: Row;
  ingress: boolean;
  selected: boolean;
  onPick: () => void;
  block: Block | undefined;
  blocksKnown: boolean;
  closest: Closest | undefined;
  usageKnown: boolean;
  names: ReturnType<typeof useCallerNames>;
}) {
  const n = ingress ? names.find(row.id) : undefined;
  const listed = names.state.data?.status === "ok" || names.state.data?.status === "stale";
  return (
    <tr className={selected ? "is-selected" : undefined}>
      <td>
        <span className="req-cell">
          <button type="button" className="req-pick" aria-pressed={selected} aria-controls={selected ? "caller-detail" : undefined} title={n ? `${n.name}（编号 ${row.id}）` : row.id} onClick={onPick}>
            <span className={n ? "clip-fill" : "mono clip-fill"}>{n ? n.name : row.id}</span>
          </button>
        </span>
        {ingress ? (
          n ? (
            <span className="cell-sub clip-fill" title={`${n.tenant_name} · ${lookup("caller_kind", n.kind).text}`}>
              {n.tenant_name ? `${n.tenant_name} · ` : ""}{lookup("caller_kind", n.kind).text}
            </span>
          ) : listed ? (
            <span className="cell-sub"><Badge tone="unknown">没有登记名字</Badge></span>
          ) : null
        ) : row.subject && row.subject !== row.id ? (
          <span className="cell-sub clip-fill" title={`发起：${row.subject}`}>发起：{row.subject}</span>
        ) : null}
      </td>
      <td className="num">{n0(row.requests)}</td>
      <td className="num">{n0(row.denied)}</td>
      <td className="num">{n0(row.gateway_5xx)}</td>
      {ingress ? (
        <td>
          {!blocksKnown ? "—" : block ? (
            <>
              <Badge tone="alarm">封禁中</Badge>
              {block.backend ? <span className="cell-sub">只封后端 {block.backend}</span> : null}
            </>
          ) : (
            <span className="muted">没有</span>
          )}
        </td>
      ) : null}
      {ingress ? (
        <td>
          {!usageKnown ? <span className="muted" title="限流服务的用量读不到">读不到</span> : closest ? <Meter c={closest} /> : <span title="限流服务只列出最接近上限的桶，这个调用方不在里面">—</span>}
        </td>
      ) : null}
    </tr>
  );
}
