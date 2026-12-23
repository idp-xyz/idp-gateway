// 总览上的流量数字（ADR-0032 工作包 3 的页面）：时间范围、四个数、每分钟的请求量和延迟（共用一条时间轴）、调用最多的调用方。
// 数据来自 GET /v1/stats（gateway-logd 落盘的计数）：没有数据时写「没有数据」和原因，不写 0；真的 0 就是 0。
import { Fragment, useId, useMemo, useRef, useState, type ReactNode } from "react";
import type { StatsOutcome, StatsReport } from "../../api";
import { hrefOf } from "../../router";
import { useCallerNames } from "../../names";
import { Loading, LoadError, Notice, Time, fmtClock, fmtShort } from "../../ui";
import { availability, barTitle, barsOf, blockedLine, dataUntil, gapRuns, granularityText, latencyTitle, linePath, missingMinutes, msText, n0, niceMax, nothingCame, outcomeParts, pct, longSpan, spanText, ticksOf, type Bar } from "./traffic";
import { H24, rangeParams, type Range } from "../../range";
import { DataTable, TIME_ORDER, columnsOf } from "../../table/DataTable";
import { PLAIN, useTableState, type Sorts } from "../../table/useTableState";
import { useStats, type StatsState } from "./useStats";

const DAY: Range = { id: H24.id, from: "", to: "" };

// 图上选中了东西，这里就只算那个池（多于一个池时），也能改回所有池合计。
// 一个请求也没有的时候不摆一排 0：说一句，再往前看 24 小时。
export function Traffic({ all, pool, count, params, range, round }: { all: StatsState & { retry: () => void }; pool: string; count: number; params: URLSearchParams; range: Range; round: number }) {
  const [together, setTogether] = useState(""); // 选着这个池、但要看合计
  const picked = count > 1 ? pool : "";
  const scope = picked && together !== picked ? picked : "";
  const own = useStats(scope ? { pool: scope, range } : null, round);
  const { stats, error, retry } = scope ? own : all;
  const quiet = !!stats && nothingCame(stats);
  // 只有看最近一小会儿的时候才往前看：24 小时、7 天、自己选的那一段没有就是没有
  const short = range.id === "15m" || range.id === "1h";
  const day = useStats(quiet && short ? { pool: scope || undefined, range: DAY } : null, round);
  // 换池、换范围、往前看 24 小时的时候，读到之前留着上一份（变淡）：下面不会先塌下去再撑开
  const body = quiet ? (day.stats && !nothingCame(day.stats) ? day.stats : null) : stats;
  const pending = (!stats && !error) || (quiet && short && !day.stats && !day.error);
  const last = useRef<{ s: StatsReport; pool: string } | null>(null);
  if (!pending) last.current = body && { s: body, pool: scope };
  const view = last.current;

  // 控制台没有配流量读口（404）：一句话，不是出错。
  if (error && error.status === 404 && !stats) {
    return (
      <section className="panel" aria-labelledby="traffic-h">
        <h2 id="traffic-h">流量</h2>
        <p className="muted" data-state="not-configured">这个控制台没有配置流量数字（没有接日志收集的目录），所以这里没有流量。</p>
      </section>
    );
  }
  const until = stats ? dataUntil(stats) : null;
  return (
    <section className="stack traffic" aria-labelledby="traffic-h" data-scope={scope || "all"}>
      <div className="traffic-head">
        <h2 id="traffic-h">流量</h2>
        {count > 1 ? <span role="status">{scope ? <>只算 <strong>{scope}</strong></> : `${count} 个池合计`}</span> : null}
        {picked ? <button type="button" className="btn btn-link" onClick={() => setTogether(scope ? picked : "")}>{scope ? "看所有池合计" : `只看 ${picked}`}</button> : null}
        {stats ? <span className="traffic-until">{until ? `数据到 ${fmtClock(until)}` : "没有记录的时刻"}{availability(stats).ok && stats.summary.changing ? "，最近几分钟还会变" : ""}</span> : null}
      </div>
      {error && !stats ? <LoadError what="流量数字" error={error} onRetry={retry} /> : null}
      {error && stats ? <p className="muted" role="status">流量数字这一次没刷新成功，下面是上一次读到的。<button type="button" className="btn btn-link" onClick={retry}>重试</button></p> : null}
      {quiet ? (
        <p className="traffic-none">
          <strong>{spanText(range)}没有请求</strong>
          <span>日志收集一直在跑，不是漏记。{body ? "下面是过去 24 小时的。" : !short ? "" : day.stats ? "过去 24 小时也没有。" : day.error ? "过去 24 小时的没有读到。" : ""}</span>
        </p>
      ) : null}
      {pending && !view ? <Loading label="正在读取流量数字" lines={3} /> : null}
      {view ? <div className={`stack${pending ? " is-old" : ""}`} aria-busy={pending || undefined}><Body s={view.s} pool={view.pool} params={params} range={quiet ? DAY : range} /></div> : null}
    </section>
  );
}

function Body({ s, pool, params, range }: { s: StatsReport; pool: string; params: URLSearchParams; range: Range }) {
  const avail = availability(s);
  const bars = barsOf(s);
  const missing = missingMinutes(bars);
  const partial = missing > 0 && avail.ok;
  return (
    <>
      {!avail.ok ? (
        <Notice tone="warn">
          <strong>没有数据。</strong> {avail.reason}。下面的数字不是 0，是不知道。
        </Notice>
      ) : null}
      <Kpis s={s} avail={avail.ok} reason={avail.ok ? "" : avail.reason} />
      {partial ? (
        <p className="muted" role="status">
          这段时间里有 {n0(missing)} 分钟日志收集没有在听（图里的缺口），数字只含有数据的分钟。
        </p>
      ) : null}
      <div className="traffic-split">
        <Chart s={s} bars={bars} params={params} />
        <Callers s={s} pool={pool} range={range} />
      </div>
    </>
  );
}

// 请求数是由哪几份加起来的；折行时词和它的数不分开
function Outcome({ o }: { o: StatsOutcome }) {
  return (
    <>
      {outcomeParts(o).map((p, i, all) => (
        <Fragment key={p.key}>
          {i > 0 ? <wbr /> : null}
          <span className="nw">{p.word} {n0(p.count)}{i < all.length - 1 ? "，" : ""}</span>
        </Fragment>
      ))}
    </>
  );
}

function Kpis({ s, avail, reason }: { s: StatsReport; avail: boolean; reason: string }) {
  const sum = s.summary;
  // 与分层图的准入一层是同一份数（summary.outcome 是各后端那几行之和）
  const blocked = sum.outcome?.denied ?? 0;
  const forwardedNone = sum.forwarded === 0;
  const p95 = sum.latency.p95_ms;
  const tile = (id: string, label: string, value: string | null, sub: ReactNode) => (
    <div className="kpi" data-kpi={id}>
      <div className="kpi-label">{label}</div>
      {value === null ? (
        <div className="kpi-value kpi-nodata" title={reason}>没有数据</div>
      ) : (
        <div className="kpi-value">{value}</div>
      )}
      <div className="kpi-sub">{value === null ? "原因见上面的说明" : sub}</div>
    </div>
  );
  const reqs = avail ? (sum.requests as number) : null;
  const ok = sum.classes?.ok ?? 0;
  return (
    <div className="kpis" role="group" aria-label="流量的四个数">
      {tile("requests", "请求数", reqs === null ? null : n0(reqs), reqs === 0 || !sum.outcome ? "这段时间确实没有请求" : <Outcome o={sum.outcome} />)}
      {tile("success", "成功的比例", reqs === null ? null : pct(ok, reqs), "按 HTTP 状态算：200 到 399")}
      {tile(
        "p95",
        "P95 延迟",
        reqs === null ? null : forwardedNone ? "—" : msText(p95, sum.latency.p95_capped),
        forwardedNone || p95 === null ? "没有转给后端的请求" : `只算转给后端的请求${sum.latency.p50_ms !== null ? `；P50 ${n0(Math.round(sum.latency.p50_ms))} ms` : ""}`,
      )}
      {tile("blocked", "被拦下", reqs === null ? null : n0(blocked), blocked === 0 ? "没有被拦下的请求" : blockedLine(s) || "限流、封禁、没有授权、令牌没过")}
    </div>
  );
}

function Chart({ s, bars, params }: { s: StatsReport; bars: Bar[]; params: URLSearchParams }) {
  const patternId = useId().replace(/:/g, "");
  const n = bars.length;
  const max = niceMax(Math.max(1, ...bars.map((b) => (b.requests ?? 0))));
  const H = 100;
  const dated = longSpan(s);
  const gaps = gapRuns(bars);
  const anyData = bars.some((b) => b.requests !== null);
  const label = `${granularityText(s.granularity_seconds)}的请求量柱状图，共 ${n} 根柱${gaps.length ? `，其中有 ${gaps.length} 段没有数据` : ""}；数字在下面的表格里`;
  const ticks = ticksOf(max);
  // 延迟：P95 与 P50 两条线。没有转给后端的那几段没有延迟，线断开
  const worst = bars.reduce<Bar | null>((a, b) => ((b.p95 ?? -1) > (a?.p95 ?? -1) ? b : a), null);
  const slowest = worst && worst.p95 !== null ? worst : null;
  const msMax = niceMax(Math.max(1, slowest?.p95 ?? 1));
  const latencyLabel = slowest ? `${granularityText(s.granularity_seconds)}的延迟折线图：P95 最高是 ${dated ? fmtShort(slowest.at) : fmtClock(slowest.at)} 的 ${msText(slowest.p95, slowest.p95Capped)}；数字在下面的表格里` : "";
  const table = useTableState({ page: "overview", params, sorts: BAR_SORTS, by: "at", prefix: "chart_", resetKey: s.granularity_seconds + (dated ? "d" : "") });
  const times = n > 0 ? [0, 1, 2, 3].map((k) => bars[Math.min(n - 1, Math.round(((n - 1) * k) / 3))]) : [];
  return (
    <section className="panel chart" aria-labelledby="chart-h">
      <div className="panel-title">
        <h3 id="chart-h">请求量</h3>
        <small>{granularityText(s.granularity_seconds)}一根柱</small>
      </div>
      <ul className="legend" aria-label="图例">
        <li><span className="swatch swatch-ok" aria-hidden="true" />成功</li>
        <li><span className="swatch swatch-other" aria-hidden="true" />其余（被拦下、没匹配到路由或出错）</li>
        <li><span className="swatch swatch-pending" aria-hidden="true" />浅色带虚线：还没定下来，会变</li>
        <li><span className="swatch swatch-gap" aria-hidden="true" />斜线：没有数据（日志收集没在听）</li>
      </ul>
      <div className="chart-body">
        <div className="chart-y" aria-hidden="true">
          {ticks.map((t) => <span key={t}>{n0(Math.round(t))}</span>)}
        </div>
        <svg className="chart-svg" data-chart="requests" viewBox={`0 0 ${Math.max(1, n) * 10} ${H}`} preserveAspectRatio="none" role="img" aria-label={label}>
          <defs>
            <pattern id={patternId} width="6" height="6" patternUnits="userSpaceOnUse" patternTransform="rotate(45)">
              <line className="gap-hatch" x1="0" y1="0" x2="0" y2="6" />
            </pattern>
          </defs>
          <line className="chart-grid" x1="0" x2={n * 10} y1={H / 2} y2={H / 2} vectorEffect="non-scaling-stroke" />
          {bars.map((b, i) => {
            const x = i * 10 + 1;
            const key = b.at;
            if (b.gap) {
              return (
                <g key={key}>
                  <title>{barTitle(b, dated)}</title>
                  <rect className="bar-gap" x={x - 1} y={0} width={10} height={H} fill={`url(#${patternId})`} />
                </g>
              );
            }
            if (b.requests === null) return <g key={key}><title>{barTitle(b, dated)}</title></g>;
            const okH = (b.ok / max) * H;
            const otherH = (b.other / max) * H;
            const cls = b.settled ? "" : " bar-pending";
            return (
              <g key={key}>
                <title>{barTitle(b, dated)}</title>
                {b.requests === 0 ? <rect className="bar-zero" x={x} y={H - 0.8} width={8} height={0.8} /> : null}
                {b.ok > 0 ? <rect className={`bar-ok${cls}`} x={x} y={H - okH} width={8} height={okH} /> : null}
                {b.other > 0 ? <rect className={`bar-other${cls}`} x={x} y={H - okH - otherH} width={8} height={otherH} /> : null}
              </g>
            );
          })}
        </svg>
      </div>
      {slowest ? (
        <>
          <div className="panel-title chart-second">
            <h3 id="latency-h">延迟</h3>
            <small>毫秒，只算转给后端的请求</small>
            <ul className="legend" aria-label="延迟的图例">
              <li><span className="swatch-line swatch-p95" aria-hidden="true" />P95：95% 的请求比它快</li>
              <li><span className="swatch-line swatch-p50" aria-hidden="true" />P50：一半的请求比它快</li>
            </ul>
          </div>
          <div className="chart-body">
            <div className="chart-y chart-low" aria-hidden="true">
              {ticksOf(msMax).map((t) => <span key={t}>{n0(t)}</span>)}
            </div>
            <svg className="chart-svg chart-low" data-chart="latency" viewBox={`0 0 ${Math.max(1, n) * 10} ${H}`} preserveAspectRatio="none" role="img" aria-label={latencyLabel}>
              <line className="chart-grid" x1="0" x2={n * 10} y1={H / 2} y2={H / 2} vectorEffect="non-scaling-stroke" />
              <path className="line-p50" d={linePath(bars.map((b) => b.p50), msMax, H)} vectorEffect="non-scaling-stroke" />
              <path className="line-p95" d={linePath(bars.map((b) => b.p95), msMax, H)} vectorEffect="non-scaling-stroke" />
              {bars.map((b, i) => (
                <g key={b.at}>
                  <title>{latencyTitle(b, dated)}</title>
                  <rect className={b.gap ? "bar-gap" : "bar-hit"} x={i * 10} y={0} width={10} height={H} fill={b.gap ? `url(#${patternId})` : undefined} />
                </g>
              ))}
            </svg>
          </div>
        </>
      ) : null}
      <div className="chart-x" aria-hidden="true">
        {times.map((b, i) => <span key={i}>{dated ? fmtShort(b.at) : fmtClock(b.at)}</span>)}
      </div>
      {gaps.length > 0 ? (
        <ul className="chart-gaps" aria-label="没有数据的时间段">
          {gaps.map((g) => (
            <li key={g.from}>没有数据：{fmtShort(g.from)} 到 {fmtShort(g.to)}（日志收集没在听，不是 0）</li>
          ))}
        </ul>
      ) : null}
      {!anyData ? <p className="muted">这段时间一个点也没有数据。</p> : null}
      <details className="tech chart-table">
        <summary>用表格看</summary>
        <DataTable label="请求量" caption={`${granularityText(s.granularity_seconds)}的请求量和延迟`} columns={BAR_COLUMNS} data={bars} rowId={(b) => b.at} state={table} sticky={false} />
      </details>
    </section>
  );
}

type StatsCaller = StatsReport["callers"]["items"][number];
const BAR_SORTS: Sorts = { at: "up", requests: "down", ok: "down", other: "down", p50: "down", p95: "down" };
const barCol = columnsOf<Bar>();
const BAR_COLUMNS = barCol.columns([
  barCol.accessor((b) => Date.parse(b.at), { id: "at", header: "从", meta: { className: "nw", label: "时间", order: TIME_ORDER }, cell: ({ row }) => <Time iso={row.original.at} short /> }),
  barCol.accessor((b) => b.requests ?? undefined, { id: "requests", header: "请求", meta: { num: true }, cell: ({ row: { original: b } }) => (b.requests === null ? "没有数据" : n0(b.requests)) }),
  barCol.accessor((b) => (b.requests === null ? undefined : b.ok), { id: "ok", header: "成功", meta: { num: true }, cell: ({ row: { original: b } }) => (b.requests === null ? "—" : n0(b.ok)) }),
  barCol.accessor((b) => (b.requests === null ? undefined : b.other), { id: "other", header: "其余", meta: { num: true }, cell: ({ row: { original: b } }) => (b.requests === null ? "—" : n0(b.other)) }),
  barCol.accessor((b) => b.p50 ?? undefined, { id: "p50", header: "P50", meta: { num: true, fold: true }, cell: ({ row: { original: b } }) => msText(b.p50) }),
  barCol.accessor((b) => b.p95 ?? undefined, { id: "p95", header: "P95", meta: { num: true, fold: true }, cell: ({ row: { original: b } }) => msText(b.p95, b.p95Capped) }),
  barCol.display({ id: "note", header: "说明", meta: { fold: true }, cell: ({ row: { original: b } }) => (b.gap ? "日志收集没在听" : b.justNow ? "刚过去，还没有算出来" : [b.settled ? "" : "还会变", b.partial ? "没有听满" : ""].filter(Boolean).join("，")) }),
]);

function Callers({ s, pool, range }: { s: StatsReport; pool: string; range: Range }) {
  const c = s.callers;
  const down = !availability(s).ok;
  const items = useMemo(() => (down ? [] : c.items.slice(0, 5)), [down, c.items]);
  // 名字只对入口池的调用方（subject）有：出站池的是账户，不在名单里
  const names = useCallerNames();
  const find = names.find;
  const columns = useMemo(() => {
    const kindOf = (pool: string) => s.pools.find((p) => p.name === pool)?.kind;
    const nameOf = (i: { pool: string; id: string | null }) => (kindOf(i.pool) === "ingress" ? find(i.id) : undefined);
    const col = columnsOf<StatsCaller>();
    return col.columns([
      col.display({
        id: "caller",
        header: "调用方",
        cell: ({ row: { original: i } }) => (
          <>
            {i.id === null ? (
              <span title="令牌里没有调用方，或记录里没有账户">没有调用方</span>
            ) : (
              <a href={hrefOf("requests", { pool: i.pool, q: i.id, ...rangeParams(range, "1h") })} className="clip-fill caller-link" title={nameOf(i) ? `在请求页查 ${nameOf(i)!.name}（编号 ${i.id}）` : `在请求页查 ${i.id}`}>{nameOf(i)?.name ?? i.id}</a>
            )}
            {pool ? null : <span className="cell-sub">{i.pool}</span>}
            {nameOf(i) ? <span className="cell-sub">编号 <span className="trunc trunc-sm" title={i.id ?? undefined}>{i.id}</span></span> : null}
            {i.subject && i.subject !== i.id ? <span className="cell-sub">发起：{i.subject}</span> : null}
          </>
        ),
      }),
      col.display({ id: "requests", header: "请求", meta: { num: true }, cell: ({ row }) => n0(row.original.requests) }),
      col.display({ id: "denied", header: "被拦下", meta: { num: true }, cell: ({ row }) => n0(row.original.denied) }),
    ]);
  }, [s.pools, find, pool, range]);
  return (
    <section className="panel panel-flush" aria-labelledby="callers-h">
      <div className="panel-title">
        <h3 id="callers-h">调用最多的调用方</h3>
        <small>按整小时统计</small>
      </div>
      {items.length === 0 ? (
        <p className="panel-note muted">{down || s.summary.requests === null ? "没有数据。" : "这段时间没有调用方。"}</p>
      ) : (
        <DataTable label="调用最多的调用方" caption="调用最多的前五个调用方" columns={columns} data={items} rowId={(i) => i.pool + (i.id ?? "")} state={PLAIN} sticky={false} />
      )}
      <div className="panel-note callers-foot muted">
        {!down && c.other && c.other.requests > 0 ? <p>其余调用方共 {n0(c.other.requests)} 个请求（被拦下 {n0(c.other.denied)}）：每小时超过上限的部分并在一起，累计 {n0(c.other.merged_callers)} 个。</p> : null}
        {!down && (c.truncated || c.items.length > 5) ? <p>这里只列前五个，<a className="link-inline" href={hrefOf("callers", { pool: pool || undefined, ...rangeParams(range, "24h") })}>在「调用方」页看全部</a>。</p> : null}
        <p>名字来自调用方名单，名单里没有的显示编号（去「调用方」页看名单的状态）。{c.changing ? "最近一个小时还没过完，会变。" : ""}</p>
      </div>
    </section>
  );
}
