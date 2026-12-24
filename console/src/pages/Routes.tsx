// 接口（ADR-0042）：每个接口来了多少请求、被拦下和出错各占多少、有多慢，和哪些接口一直没人调用。
// 请求数、延迟来自 GET /v1/stats 的 routes（按整小时，gateway-logd 从日志数出来的）；有哪些接口来自现在在用的那一条发布。
// 两边按路由的名字合成一张表：没人调用的接口是 0，不是不出现；来过请求、现在的发布里已经没有的也列着。
// 条件、排序、页码、选中的那个都写在地址里。读不到发布时表照样有，只是说不出谁没人调用。
import { useEffect, useMemo, useState } from "react";
import { getPoolReleases, getReleaseRoutes, getStats, type Failure, type PoolOverview, type PoolReleases, type ReleaseRoutes, type StatsReport } from "../api";
import { csvName, type Cell } from "../csv";
import { TRAFFIC_PRESETS, rangeParams, readRange, windowOf, type Range } from "../range";
import { hrefOf, updateParams, useParam } from "../router";
import { DataTable, columnsOf, type Column } from "../table/DataTable";
import { useRange } from "../table/useRange";
import { useTableState, type Sorts } from "../table/useTableState";
import { isTestBackend } from "../wording";
import { Chips, ExportButton, Field, Filters, LoadError, Loading, NoMatch, Notice, PoolScope, SearchBox, TestMark, Time, usePoolChoice, type Ctx } from "../ui";
import { Part } from "./callers/Part";
import { Spark, stepsOf, type Step } from "./callers/Trend";
import { availability, msText, n0 } from "./overview/traffic";
import { useRead } from "./pool/read";
import { RouteDetail } from "./routes/Detail";
import { appOf, inShow, joinRoutes, type RouteLine, type Show } from "./routes/rows";
import { STATE_NOTE } from "./routes/words";

const DEFAULT_RANGE = "24h";
// 能排的列；缺省是请求数从多到少，一样多的照发布里的次序
const SORTS: Sorts = { name: "up", requests: "down", denied: "down", errors: "down", p50: "down", p95: "down" };
const SHOWS: { id: Show; label: string }[] = [{ id: "", label: "全部" }, { id: "used", label: "有请求" }, { id: "idle", label: "没人调用" }, { id: "errors", label: "有出错" }];

export function Routes({ ctx, params }: { ctx: Ctx; params: URLSearchParams }) {
  const [pools, pool, setPool] = usePoolChoice(ctx.pools, "any", params, "routes");
  const current = pools.find((p) => p.name === pool);
  if (ctx.pools && pools.length === 0) return <p className="empty">池清单是空的。</p>;
  return (
    <div className="stack">
      <PoolScope
        pools={pools}
        value={pool}
        onChange={(v) => {
          setPool(v);
          updateParams("routes", { pool: v, route: undefined, app: undefined, page: undefined });
        }}
      />
      {/* 换了池就是另一张表：选中的、筛的应用都不带过去。地址里的参数在换池那一下已经改好 */}
      {current ? <Body key={pool} pool={current} params={new URLSearchParams(window.location.hash.split("?")[1] ?? "")} /> : ctx.pools || ctx.poolsError ? null : <Loading label="正在读取接口" lines={5} />}
    </div>
  );
}

function Body({ pool, params }: { pool: PoolOverview; params: URLSearchParams }) {
  const [range, setRange] = useState(() => readRange(params, TRAFFIC_PRESETS, DEFAULT_RANGE));
  const [q, setQ] = useParam("routes", params, "q");
  const [app, setApp] = useParam("routes", params, "app");
  const [rawShow, setShow] = useParam("routes", params, "show");
  const show = SHOWS.find((s) => s.id === rawShow)?.id ?? "";
  const [picked, setPicked] = useState(params.get("route") ?? "");
  const [nonce, setNonce] = useState(0);
  const again = () => setNonce((n) => n + 1);

  const [stats, setStats] = useState<StatsReport | null>(null);
  const [statsError, setStatsError] = useState<Failure | null>(null);
  const [at, setAt] = useState("");
  const time = useRange({
    name: "routes-range",
    presets: TRAFFIC_PRESETS,
    value: range,
    onChange: (r: Range) => {
      setRange(r);
      updateParams("routes", rangeParams(r, DEFAULT_RANGE));
    },
    limits: { bounded: true },
  });
  useEffect(() => {
    let alive = true;
    setStats(null);
    setStatsError(null);
    const w = windowOf(range, TRAFFIC_PRESETS);
    void getStats({ pool: pool.name, since: w.since?.toISOString(), until: w.until?.toISOString(), routes: "true" }).then((r) => {
      if (!alive) return;
      if (r.ok) setStats(r.data);
      else setStatsError(r);
      setAt(new Date().toISOString());
    });
    return () => {
      alive = false;
    };
  }, [pool.name, range, nonce]);

  // 现在在用的那一条发布里有哪些接口
  const [list] = useRead<PoolReleases>(() => getPoolReleases(pool.name, 1), [pool.name, nonce]);
  const release = list.kind === "ok" ? list.data.current : null;
  const [snapshot] = useRead<ReleaseRoutes>(() => getReleaseRoutes(pool.name, release ?? 0), [pool.name, release, nonce], release !== null);
  const reading = list.kind === "loading" || (release !== null && snapshot.kind === "loading");
  const routes = release !== null && snapshot.kind === "ok" ? snapshot.data.routes : null;
  const unread = list.kind === "error" ? list.failure : release !== null && snapshot.kind === "error" ? snapshot.failure : null;

  const avail = stats ? availability(stats) : null;
  const block = avail?.ok ? stats?.routes : undefined;
  const lines = useMemo(() => (block && !reading ? joinRoutes(block.items.filter((i) => i.pool === pool.name), routes, !block.truncated && !block.other) : []), [block, reading, routes, pool.name]);
  const none = block?.items.find((i) => i.route === null && i.pool === pool.name);
  const apps = useMemo(() => [...new Set(lines.map(appOf))].filter(Boolean).sort(), [lines]);

  const needle = q.trim().toLowerCase();
  const matching = useMemo(() => lines.filter((l) =>
    (!app || appOf(l) === app) && (!needle || [`${l.route?.method ?? ""} ${l.route?.path ?? ""}`, l.name, appOf(l), l.route?.backend].some((t) => t?.toLowerCase().includes(needle))),
  ), [lines, app, needle]);
  const shown = useMemo(() => matching.filter((l) => inShow(l, show)), [matching, show]);
  const sel = picked ? lines.find((l) => l.name === picked) : undefined;

  function pick(name: string) {
    const next = picked === name ? "" : name;
    setPicked(next);
    updateParams("routes", { route: next || undefined });
  }
  const stepsFor = useMemo(() => (l: Pick<RouteLine, "stat">): Step[] => (block && l.stat ? stepsOf(l.stat.trend, block.from, block.trend_step_seconds, block.changing) : []), [block]);
  const state = useTableState({ page: "routes", params, sorts: SORTS, by: "requests", resetKey: JSON.stringify([q, app, show, range]) });
  const columns = useMemo(
    () => routeColumns({ pool, picked, stepsFor, onPick: pick }),
    // pick 只用到 picked
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [pool, picked, stepsFor],
  );
  const filtered = !!needle || !!app || !!show;
  const clear = () => {
    setQ("");
    setApp("");
    setShow("");
  };
  const options = SHOWS.filter((s) => routes !== null || s.id !== "idle").map((s) => ({ ...s, count: block && !reading ? matching.filter((l) => inShow(l, s.id)).length : undefined }));

  return (
    <>
      <Filters label="接口筛选" below={time.row}>
        <SearchBox value={q} onChange={setQ} placeholder="路径、方法、名字、后端" />
        {apps.length > 1 || app ? (
          <Field label="应用">
            <select value={app} onChange={(e) => setApp(e.target.value)}>
              <option value="">全部应用</option>
              {(app && !apps.includes(app) ? [...apps, app] : apps).map((a) => <option key={a} value={a}>{a}</option>)}
            </select>
          </Field>
        ) : null}
        {time.picker}
        <button type="button" className="btn" onClick={again}>重新读取</button>
        <ExportButton name={() => csvName("接口", pool.name)} disabled={shown.length === 0} head={CSV_HEAD} rows={() => shown.map(csvRow)} />
      </Filters>
      <Chips label="有没有请求" id="route-show" value={show} onChange={setShow} options={options} />

      <LoadError what="各接口的请求数" error={statsError} onRetry={again} />
      <LoadError what="现在的发布里有哪些接口" error={unread} onRetry={again} />
      {!statsError && (!stats || (avail?.ok && reading)) ? <Loading label="正在读取接口" lines={5} /> : null}
      {avail && !avail.ok ? (
        <Notice tone="unknown">
          <strong>没有数据：</strong> {avail.reason}。这不等于没有请求，也不是 0。
        </Notice>
      ) : null}

      {block && !reading ? (
        <div className={sel ? "req-split has-detail" : "req-split"}>
          <div className="stack">
            <p role="status" className="muted">
              {n0(shown.length)} 个接口{filtered ? `符合条件（一共 ${n0(lines.length)} 个）` : ""}，按整小时统计：<Time iso={block.from} short /> 到 <Time iso={block.to} short />{block.changing ? "，最近一个小时还没过完，数字还会变" : ""}。查于 <Time iso={at} />
            </p>
            {routes === null ? (
              <p className="muted" data-routes="unknown">
                {unread ? "读不到现在的发布" : list.kind === "ok" ? "这个池还没有生效过的发布" : "控制台没有接上这个池的守护程序"}，所以下面只有来过请求的接口，写的是它们的名字，也说不出哪些没人调用。
              </p>
            ) : null}
            {block.unknown_hours > 0 ? (
              <Notice tone="unknown">这段时间里有 {n0(block.unknown_hours)} 个小时只记了总数，没有按接口数：那几个小时的请求不在表里，写着 0 的也不一定真是 0。</Notice>
            ) : null}
            {lines.length === 0 && !none ? <p className="empty">{routes === null ? "这段时间没有请求。" : "现在的发布里没有接口，这段时间也没有请求。"}</p> : null}
            {lines.length > 0 && shown.length === 0 ? <NoMatch onClear={clear}>没有符合条件的接口。</NoMatch> : null}
            {shown.length > 0 || (none && !filtered) ? (
              <div className="panel panel-flush">
                <DataTable
                  label="接口"
                  caption="接口。列头是按钮，点一下按那一列排"
                  className="callers by-route"
                  unit="个"
                  columns={columns}
                  data={shown}
                  rowId={(l) => l.name}
                  state={state}
                  rowProps={(l) => ({ className: picked === l.name ? "is-selected" : undefined, "data-route": l.name, "data-state": l.state })}
                  foot={(cols) => none && !filtered ? (
                    <tr className="foot-row">
                      <td>
                        <a className="link-inline" href={hrefOf("requests", { pool: pool.name, no_route: "true", ...rangeParams(range, "1h") })}>没匹配到路由</a>
                        <span className="cell-sub is-wrap">地址或方法没有对上任何接口，没有转给应用{cols < 5 ? `：${n0(none.requests)} 个` : ""}</span>
                      </td>
                      {cols < 5 ? <td colSpan={cols - 1}>{cols === 2 ? n0(none.requests) : null}</td> : (
                        <>
                          <td className="num">{n0(none.requests)}</td>
                          <td className="trend-cell"><Spark steps={stepsFor({ stat: none })} /></td>
                          <td className="num"><Part n={none.outcome.denied} of={none.requests} /></td>
                          <td className="num"><Part n={none.gateway_5xx} of={none.requests} errors /></td>
                          {cols > 5 ? <td colSpan={cols - 5} /> : null}
                        </>
                      )}
                    </tr>
                  ) : null}
                />
              </div>
            ) : null}
            {block.other ? <p className="muted">其余接口共 {n0(block.other.requests)} 个请求：每小时的接口超过上限的部分并在一起，累计 {n0(block.other.merged_routes)} 个，所以不在上表里。</p> : null}
            {block.truncated ? <p className="muted">来过请求的接口太多，只读得到请求最多的 500 个，其余的写「没有列出」，不等于没人调用。</p> : null}
            <p className="muted notes">耗时是转给应用的请求从进网关到答完的时间：一半的请求不超过 P50，百分之九十五不超过 P95。被拦下的不算在里面。</p>
          </div>
          {sel ? <RouteDetail key={sel.name} line={sel} pool={pool} release={release} steps={stepsFor(sel)} range={rangeParams(range, "1h")} onClose={() => pick(sel.name)} /> : null}
        </div>
      ) : null}
    </>
  );
}

const CSV_HEAD = ["方法", "路径", "名字", "应用", "后端", "请求", "被拦下", "其中令牌没过", "出错", "其中应用自己出错", "P50 毫秒", "P95 毫秒", "说明"];
const csvRow = (l: RouteLine): Cell[] => [
  l.route?.method, l.route?.path, l.name, appOf(l), l.route?.backend, ...(l.uncounted ? [null, null, null, null, null] : [l.stat?.requests ?? 0, l.stat?.outcome.denied ?? 0, l.stat?.unauthenticated ?? 0, l.stat?.gateway_5xx ?? 0, l.stat?.upstream_errors ?? 0]),
  l.stat?.p50_ms, l.stat?.p95_ms, [STATE_NOTE[l.state], l.uncounted ? "请求少，没有列出" : "", l.stat?.p95_capped ? "P95 超过 10 秒" : ""].filter(Boolean).join("；"),
];

const col = columnsOf<RouteLine>();
const ratio = (part: number | undefined, l: RouteLine) => (l.stat ? (part ?? 0) / Math.max(1, l.stat.requests) : undefined);

function routeColumns({ pool, picked, stepsFor, onPick }: { pool: PoolOverview; picked: string; stepsFor: (l: RouteLine) => Step[]; onPick: (name: string) => void }): Column<RouteLine>[] {
  return col.columns([
    // 按路径排，同一条路径的几种方法挨着
    col.accessor((l) => (l.route ? `${l.route.path} ${l.route.method}` : l.name), {
      id: "name",
      header: "接口",
      cell: ({ row: { original: l } }) => {
        const on = picked === l.name;
        const app = appOf(l);
        const title = l.route ? `${l.route.method} ${l.route.path}` : l.name;
        return (
          <>
            <button type="button" className="req-pick" aria-pressed={on} aria-controls={on ? "route-detail" : undefined} title={title} onClick={() => onPick(l.name)}>
              {l.route ? <span className="mono req-method">{l.route.method || "任意"}</span> : null}
              <span className="mono req-path">{l.route ? l.route.path : l.name}</span>
            </button>
            <span className="cell-sub sub-line">
              {app ? <span>{app}</span> : null}
              <TestMark on={isTestBackend(pool, app)} />
              {STATE_NOTE[l.state] ? <span>{STATE_NOTE[l.state]}</span> : null}
            </span>
          </>
        );
      },
    }),
    col.accessor((l) => (l.uncounted ? undefined : (l.stat?.requests ?? 0)), { id: "requests", header: "请求", meta: { num: true }, cell: ({ row: { original: l } }) => (l.stat ? n0(l.stat.requests) : <span className="muted">{l.uncounted ? "—" : "0"}</span>) }),
    col.display({ id: "trend", header: "走势", meta: { className: "trend-cell", fold: true }, cell: ({ row: { original: l } }) => (l.stat ? <Spark steps={stepsFor(l)} /> : <span className="muted">{l.uncounted ? "请求少，没有列出" : "没人调用"}</span>) }),
    col.accessor((l) => ratio(l.stat?.outcome.denied, l), { id: "denied", header: "被拦下", meta: { num: true, fold: true, order: ["比例低的在前", "比例高的在前"] }, cell: ({ row: { original: l } }) => (l.stat ? <Part n={l.stat.outcome.denied} of={l.stat.requests} /> : "—") }),
    col.accessor((l) => ratio(l.stat?.gateway_5xx, l), { id: "errors", header: "出错", meta: { num: true, fold: true, order: ["比例低的在前", "比例高的在前"] }, cell: ({ row: { original: l } }) => (l.stat ? <Part n={l.stat.gateway_5xx} of={l.stat.requests} errors /> : "—") }),
    col.accessor((l) => l.stat?.p50_ms ?? undefined, { id: "p50", header: "P50", meta: { num: true, fold: true, order: ["快的在前", "慢的在前"] }, cell: ({ row: { original: l } }) => msText(l.stat?.p50_ms ?? null) }),
    col.accessor((l) => l.stat?.p95_ms ?? undefined, { id: "p95", header: "P95", meta: { num: true, fold: true, order: ["快的在前", "慢的在前"] }, cell: ({ row: { original: l } }) => msText(l.stat?.p95_ms ?? null, l.stat?.p95_capped) }),
  ]);
}
