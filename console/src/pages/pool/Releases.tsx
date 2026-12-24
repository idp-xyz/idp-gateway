// 池页的「路由」和「发布历史」（ADR-0032 工作包 5 的页面；数据来自看守的操作员口，控制台只读）。
// 状态：加载中是骨架；池清单里没有配看守的口是一句平常的话（不是错误）；读不到（502）是「读不到」加重试；
// 历史里最后生效的那一条的快照与看守报告的不一致时明说，不悄悄显示其中一个。
// 回滚（工作包 6）：到过 ACTIVE 又不是在用的那一条有一个按钮，只给操作员、人手发布的池、看守开了回滚的开关的池；确认框在 Rollback.tsx。
import { Term } from "../../helpui";
import { useEffect, useMemo, useRef, useState } from "react";
import {
  getFabricStatus,
  getPoolReleases,
  getReleaseDiff,
  getReleaseRoutes,
  type FabricStatus,
  type PoolOverview,
  type PoolReleases,
  type ReleaseDiff,
  type ReleaseRoutes,
  type ReleaseView,
  type SnapshotRoute,
} from "../../api";
import { usePeople } from "../../names";
import { ANY, RECORD_PRESETS, inWindow, rangeParams, readRange, windowOf, type Range } from "../../range";
import { hrefOf, updateParams, useParam } from "../../router";
import { DataTable, TIME_ORDER, columnsOf } from "../../table/DataTable";
import { useRange } from "../../table/useRange";
import { PAGE_SIZES, useTableState, type Sorts } from "../../table/useTableState";
import { Badge, Chips, CopyButton, Filters, NoMatch, Notice, Person, SearchBox, Time, Trunc, TestMark } from "../../ui";
import { DiffLists, diffTotal } from "./Diff";
import { RollbackDialog, RollbackOutcomeNotice } from "./Rollback";
import { ReadFailed, Skeleton, useRead, type Load } from "./read";
import type { RollbackOutcome } from "./rollbackwords";
import { canRollbackTo, checkSnapshot, commandText, parseConsoleNote, dash, hasTemplate, matchText, publishedByFabric, releaseStateText, releaseTone, timeoutText } from "./words";
import { isTestBackend } from "../../wording";

// 看守一次最多给这么多条；再早的读不到，页面上说明
const READ_AT_MOST = 200;
// 只有几行的表不摆筛选条
const FEW = PAGE_SIZES[0];
const NO_PORT = "控制台没有接上这个池的守护程序（池清单里没有写），所以这里读不到它的路由和发布历史。";

// 回滚给不给：fabric（池由 Fabric 发布，只能看）、unsure（读不到 Fabric 状态，说不准）、checking（还在读）、
// off（看守没开开关）、viewer（不是操作员：不给，也不多说）、ready（给）。
export type RollbackMode = "fabric" | "unsure" | "checking" | "off" | "viewer" | "ready";

export function rollbackMode(list: Load<PoolReleases>, fabric: Load<FabricStatus>, canWrite: boolean): RollbackMode {
  if (list.kind !== "ok") return "viewer";
  const inUse = list.data.releases.find((r) => r.number === list.data.current);
  if (inUse && publishedByFabric(inUse)) return "fabric";
  if (fabric.kind === "loading") return "checking";
  if (fabric.kind === "ok") return "fabric";
  if (fabric.kind === "error") return "unsure";
  if (!canWrite) return "viewer";
  return list.data.rollback_enabled ? "ready" : "off";
}

export function PoolReleasesPanels({ pool, params, rev, canWrite, sub }: { pool: PoolOverview; params: URLSearchParams; rev: number; canWrite: boolean; sub: string }) {
  const [list, retryList] = useRead<PoolReleases>(() => getPoolReleases(pool.name, READ_AT_MOST), [pool.name, rev]);
  const current = list.kind === "ok" ? list.data.current : null;
  const [routes, retryRoutes] = useRead<ReleaseRoutes>(() => getReleaseRoutes(pool.name, current ?? 0), [pool.name, current, rev], current !== null);
  // 这个池是不是由 Fabric 发布：读一下 Fabric 状态口（没配就是人手发布）；历史里在用的那一条是 Fabric 发的也算。
  const [fabric] = useRead<FabricStatus>(() => getFabricStatus(pool.name), [pool.name, rev], list.kind === "ok");
  const mode = rollbackMode(list, fabric, canWrite);
  return (
    <>
      <HistoryPanel pool={pool} params={params} list={list} retry={retryList} mode={mode} canWrite={canWrite} sub={sub} />
      <RoutesPanel pool={pool} params={params} list={list} routes={routes} current={current} retryList={retryList} retryRoutes={retryRoutes} />
    </>
  );
}

// ---- 路由 ----

function RoutesPanel({ pool, params, list, routes, current, retryList, retryRoutes }: { pool: PoolOverview; params: URLSearchParams; list: Load<PoolReleases>; routes: Load<ReleaseRoutes>; current: number | null; retryList: () => void; retryRoutes: () => void }) {
  let body;
  if (list.kind === "loading") body = <Skeleton label="正在读取路由" />;
  else if (list.kind === "none") body = <p className="panel-note muted" data-state="not-configured">{NO_PORT}</p>;
  else if (list.kind === "error") body = <ReadFailed what="路由" failure={list.failure} onRetry={retryList} />;
  else if (current === null) body = <p className="panel-note muted">发布历史里还没有生效过的发布，没有「在用的路由」可看。</p>;
  else if (routes.kind === "loading") body = <Skeleton label="正在读取路由" />;
  else if (routes.kind === "none") body = <p className="panel-note muted" data-state="not-configured">{NO_PORT}</p>;
  else if (routes.kind === "error") body = <ReadFailed what="路由" failure={routes.failure} onRetry={retryRoutes} />;
  else body = <RouteTable pool={pool} routes={routes.data.routes} params={params} />;
  const release = list.kind === "ok" ? list.data.releases.find((r) => r.number === current) : undefined;
  return (
    <section aria-labelledby="routes-h" className="panel panel-flush" data-block="routes">
      <div className="panel-title">
        <h2 id="routes-h">路由</h2>
        {release ? <small>发布历史里现在在用的那一条是 #{release.number}。只读：改路由要重新发布，不在这里改。</small> : null}
        <small><a className="link-inline" href={hrefOf("routes", { pool: pool.name })}>看各接口的请求和快慢</a></small>
      </div>
      {list.kind === "ok" ? <SnapshotAgreement pool={pool} releases={list.data.releases} /> : null}
      {body}
    </section>
  );
}

// 历史里最后生效的那一条的快照，与看守报告的、池里正在跑的快照对一下。
function SnapshotAgreement({ pool, releases }: { pool: PoolOverview; releases: ReleaseView[] }) {
  const check = checkSnapshot(releases, pool.keeper.release?.snapshot, pool.keeper.last_look_at);
  if (check.kind === "mismatch" && check.history && check.reported) {
    return (
      <div className="panel-note" data-snapshot="mismatch">
        <Notice tone="alarm">
          <strong>发布历史记的和池里正在跑的不一致。</strong> 历史里最后生效的是 #{check.history.number}（快照 <span className="mono">{check.history.snapshot}</span>），
          守护程序报告池里正在跑的快照是 <span className="mono">{check.reported.slice(0, 12)}</span>。下面「路由」是历史里 #{check.history.number} 的，不一定是池里实际在跑的。
        </Notice>
      </div>
    );
  }
  if (check.kind === "pending" && check.history) {
    return (
      <p className="panel-note muted" data-snapshot="pending">
        <Badge tone="unknown">等下一次检查</Badge> 历史里最后生效的 #{check.history.number}（<span className="mono">{check.history.snapshot}</span>）是在守护程序上一次检查之后才生效的，所以现在对不上是正常的；下一次检查过后，这一行会变成「一致」或者说明哪里不一致。
      </p>
    );
  }
  if (check.kind === "match" && check.history) {
    return (
      <p className="panel-note muted" data-snapshot="match">
        <Badge tone="ok">一致</Badge> 历史里的 #{check.history.number} 与守护程序报告的池里正在跑的快照是同一份（<span className="mono">{check.history.snapshot}</span>）。
      </p>
    );
  }
  return (
    <p className="panel-note muted" data-snapshot="unknown">
      <Badge tone="unknown">没法对照</Badge> {!check.history
        ? "历史里没有生效过的发布。"
        : check.reported
          ? "守护程序报告的快照写法认不得（应该是快照摘要的前 12 位十六进制），所以没法拿它和历史对照。"
          : "守护程序没有报告池里正在跑的快照（读不到它，或它还没有确认过发布），所以没法拿它和历史对照。"}
    </p>
  );
}

const ROUTE_SORTS: Sorts = { name: "up", method: "up", path: "up", backend: "up", timeout: "down" };
// 超时写成 9s、500ms、2m：按长短排，不按字排
const seconds = (raw: string): number | undefined => {
  const m = /^(\d+(?:\.\d+)?)(ms|s|m|h)$/.exec(raw);
  return m ? Number(m[1]) * { ms: 0.001, s: 1, m: 60, h: 3600 }[m[2] as "ms" | "s" | "m" | "h"] : undefined;
};
const routeCol = columnsOf<SnapshotRoute>();
const routeColumns = (pool: PoolOverview) => routeCol.columns([
  routeCol.accessor("name", { id: "name", header: "名字", meta: { className: "wrap" }, cell: ({ row }) => row.original.name }),
  routeCol.accessor("method", { id: "method", header: "方法", cell: ({ row }) => dash(row.original.method) }),
  routeCol.accessor("path", {
    id: "path",
    header: "路径",
    meta: { className: "wrap", fold: true },
    cell: ({ row: { original: r } }) => <><span className="mono">{dash(r.path)}</span>{r.path_match ? <span className="cell-sub">{matchText(r.path_match)}</span> : null}</>,
  }),
  routeCol.accessor("backend", { id: "backend", header: "后端", meta: { className: "wrap", fold: true }, cell: ({ row }) => <span className="badges"><span className="mono">{dash(row.original.backend)}</span><TestMark on={isTestBackend(pool, row.original.app)} /></span> }),
  routeCol.accessor((r) => seconds(r.timeout), { id: "timeout", header: "超时", meta: { order: ["从短到长", "从长到短"] }, cell: ({ row: { original: r } }) => <span title={r.timeout || undefined}>{r.timeout ? timeoutText(r.timeout) : "—"}</span> }),
]);

function RouteTable({ pool, routes, params }: { pool: PoolOverview; routes: SnapshotRoute[]; params: URLSearchParams }) {
  const [q, setQ] = useParam("pool", params, "routes_q");
  const needle = q.trim().toLowerCase();
  const shown = useMemo(() => (needle ? routes.filter((r) => [r.name, r.method, r.path, r.backend].some((t) => t.toLowerCase().includes(needle))) : routes), [routes, needle]);
  const columns = useMemo(() => routeColumns(pool), [pool]);
  // 缺省照快照里的次序：它就是网关匹配的次序
  const state = useTableState({ page: "pool", params, sorts: ROUTE_SORTS, by: "", prefix: "routes_", resetKey: needle });
  if (routes.length === 0) return <p className="panel-note muted">这一版里没有业务路由。</p>;
  return (
    <>
      {hasTemplate(routes) ? <p className="panel-note muted">路径里的 {"{*}"} 是一段变量；变量名没有记在快照里，所以这里写不出。</p> : null}
      {routes.length > FEW || q ? <Filters label="路由筛选"><SearchBox value={q} onChange={setQ} placeholder="名字、方法、路径、后端" /></Filters> : null}
      {shown.length === 0 ? <NoMatch onClear={() => setQ("")}>没有符合搜索的路由。</NoMatch> : (
        <DataTable label="路由" caption="在用的路由" className="routes" columns={columns} data={shown} rowId={(r) => r.name} state={state} rowProps={(r) => ({ "data-route": r.name })} />
      )}
    </>
  );
}

// ---- 发布历史 ----

function HistoryPanel({ pool, params, list, retry, mode, canWrite, sub }: { pool: PoolOverview; params: URLSearchParams; list: Load<PoolReleases>; retry: () => void; mode: RollbackMode; canWrite: boolean; sub: string }) {
  const [target, setTarget] = useState<ReleaseView | null>(null);
  const [outcome, setOutcome] = useState<RollbackOutcome | null>(null);
  const box = useRef<HTMLDivElement>(null);
  const ready = mode === "ready";
  const currentNumber = list.kind === "ok" ? list.data.current : null;
  const currentRelease = list.kind === "ok" ? list.data.releases.find((r) => r.number === currentNumber) : undefined;

  // 框关的时候浏览器把焦点还给打开它的按钮；做成了、在用的变了的时候那个按钮已经没有了（或马上没有），焦点改放到结局这一条上。
  // 以前这里用 requestAnimationFrame：它与 React 的提交（结局那一条在提交里才出现，框在提交后的 effect 里才关、焦点才被还回去）谁先谁后
  // 取决于机器忙不忙，机器忙时焦点先放上去又被还给按钮，或者结局那一条还没有出现、放不上去。现在放焦点的是这一条出现之后的 effect：
  // 它在同一次提交里，子组件（框）的 effect 之后跑，所以框先关、焦点先还回去，然后才放到结局上。
  const [focusOutcome, setFocusOutcome] = useState(0);
  useEffect(() => {
    if (focusOutcome > 0) box.current?.focus();
  }, [focusOutcome]);

  function finished(o: RollbackOutcome) {
    setTarget(null);
    setOutcome(o);
    if (o.reload) retry();
    if (o.moveFocus) setFocusOutcome((n) => n + 1);
  }

  let body;
  if (list.kind === "loading") body = <Skeleton label="正在读取发布历史" />;
  else if (list.kind === "none") body = <p className="panel-note muted" data-state="not-configured">{NO_PORT}</p>;
  else if (list.kind === "error") body = <ReadFailed what="发布历史" failure={list.failure} onRetry={retry} />;
  else if (list.data.releases.length === 0) body = <p className="panel-note muted">发布历史是空的：这个池还没有记下过一次发布。</p>;
  else
    body = (
      <>
        {list.data.truncated ? (
          <p className="panel-note muted" data-state="truncated">
            历史里一共有 {list.data.total} 条，这里只读得到最近 {list.data.releases.length} 条。
          </p>
        ) : null}
        <ReleaseTable
          pool={pool.name}
          releases={list.data.releases}
          params={params}
          rollback={ready && currentNumber !== null ? {
            state: (r) => (!canRollbackTo(r, currentRelease) ? "no" : r.would_lose_records ? "blocked" : "yes"),
            start: (r) => { setOutcome(null); setTarget(r); },
          } : undefined}
        />
        <RollbackNote mode={mode} canWrite={canWrite} />
        {ready && list.data.releases.some((r) => r.would_lose_records) ? <LosesRecordsNote driver={list.data.log_driver ?? ""} /> : null}
      </>
    );
  return (
    <section aria-labelledby="history-h" className="panel panel-flush" data-block="history">
      <div className="panel-title">
        <h2 id="history-h">发布历史</h2>
        <small>新的在前。每一次发布有编号和<Term name="快照" />。「谁」和备注是发布的进程与操作员自己写的，没有人核实；「经控制台」的那几条，操作者是控制台转来的登录身份。</small>
      </div>
      {outcome ? <RollbackOutcomeNotice outcome={outcome} onReload={retry} boxRef={box} /> : null}
      {body}
      <RollbackDialog pool={pool} target={target} current={currentNumber !== null ? { number: currentNumber, release: currentRelease } : null} sub={sub} onClose={() => setTarget(null)} onOutcome={finished} />
    </section>
  );
}

// 有发布被标了 would_lose_records 时历史下面再多的一句：为什么那几条没有按钮，该怎么办。
function LosesRecordsNote({ driver }: { driver: string }) {
  return (
    <p className="panel-note muted" data-rollback-note="loses-records">
      {driver ? <>这个池的网关容器的日志驱动是 <span className="mono">{driver}</span>，</> : <>读不到这个池的网关容器的日志驱动，</>}
      请求记录只靠在用的配置里的 otlp 通道到日志服务；标着「不能回到这一版」的发布没有这个通道，回去之后这个池就一条请求也不记了。
      要回到它们：先在服务器上把网关容器换回 syslog 驱动（<span className="mono">OTLP_STDOUT=syslog</span>，<span className="mono">install.sh start</span>）；或者回到一条有 otlp 通道的发布。
    </p>
  );
}

// 历史下面那一句：回滚是什么样的，或者为什么这里不给。
function RollbackNote({ mode, canWrite }: { mode: RollbackMode; canWrite: boolean }) {
  switch (mode) {
    case "ready":
      return <p className="panel-note muted" data-rollback-note="ready">回滚会先列出要增、删、改的路由，填了理由、确认之后才做。</p>;
    case "fabric":
      return <p className="panel-note muted" data-rollback-note="fabric">这个池接上了 API Fabric，回滚在 Fabric 里做，这里只能看。</p>;
    case "off":
      return <p className="panel-note muted" data-rollback-note="off">这个池的守护程序没有打开回滚，所以这里不给回滚的按钮；回滚要在服务器上用 gateway-control rollback 命令做。</p>;
    case "unsure":
      return canWrite ? <p className="panel-note muted" data-rollback-note="unsure">读不到 Fabric 的状态，不能确定这个池是不是由 Fabric 发布的，所以这里先不给回滚的按钮。</p> : null;
    default:
      return null;
  }
}

type Rollback = { state: (r: ReleaseView) => "yes" | "blocked" | "no"; start: (r: ReleaseView) => void };
type Outcome = "" | "took" | "failed" | "open";
const tookEffect = (r: ReleaseView) => r.state === "ACTIVE" || r.state === "SUPERSEDED";
const hasOutcome = (r: ReleaseView, o: Outcome) => (o === "took" ? tookEffect(r) : o === "failed" ? r.state === "FAILED" : o === "open" ? !tookEffect(r) && r.state !== "FAILED" : true);
const RELEASE_SORTS: Sorts = { number: "down" };
const releaseCol = columnsOf<ReleaseView>();

function ReleaseTable({ pool, releases, params, rollback }: { pool: string; releases: ReleaseView[]; params: URLSearchParams; rollback?: Rollback }) {
  const { whoIs } = usePeople();
  const [q, setQ] = useParam("pool", params, "q");
  const [rawState, setOutcome] = useParam("pool", params, "state");
  const outcome: Outcome = rawState === "took" || rawState === "failed" || rawState === "open" ? rawState : "";
  const [range, setRange] = useState(() => readRange(params, RECORD_PRESETS, ANY.id));
  const pickRange = (r: Range) => {
    setRange(r);
    updateParams("pool", rangeParams(r, ANY.id));
  };
  const time = useRange({ legend: "开始时间", name: "release-at", presets: RECORD_PRESETS, value: range, onChange: pickRange, limits: { bounded: false }, shift: false });
  const found = useMemo(() => {
    const needle = q.trim().toLowerCase();
    const w = windowOf(range, RECORD_PRESETS);
    return releases.filter((r) => {
      if (!inWindow(r.started_at, w)) return false;
      const by = parseConsoleNote(r.note)?.by;
      return !needle || [`#${r.number}`, r.note, r.initiator_account, r.snapshot_id, by, by ? whoIs(by) : ""].some((t) => t?.toLowerCase().includes(needle));
    });
  }, [releases, q, range, whoIs]);
  const shown = useMemo(() => found.filter((r) => hasOutcome(r, outcome)), [found, outcome]);
  const state = useTableState({ page: "pool", params, sorts: RELEASE_SORTS, by: "number", size: 10, resetKey: JSON.stringify([q, outcome, range]) });
  // 展开着哪几条：记在表外面，翻页、排序回来还开着
  const [open, setOpen] = useState<ReadonlySet<number>>(new Set());
  const toggle = (n: number) => setOpen((was) => {
    const next = new Set(was);
    if (!next.delete(n)) next.add(n);
    return next;
  });
  const columns = useMemo(() => releaseCol.columns([
    releaseCol.accessor("number", { id: "number", header: "编号", meta: { order: TIME_ORDER }, cell: ({ row }) => `#${row.original.number}` }),
    releaseCol.display({
      id: "state",
      header: "状态",
      cell: ({ row: { original: r } }) => <span title={r.reason || undefined}><Badge tone={releaseTone(r.state)} icon={r.state === "SUPERSEDED" ? "–" : undefined}>{releaseStateText(r.state)}</Badge></span>,
    }),
    releaseCol.display({ id: "at", header: "开始", meta: { className: "nw" }, cell: ({ row }) => <Time iso={row.original.started_at} short /> }),
    releaseCol.display({ id: "command", header: "命令", meta: { fold: true }, cell: ({ row }) => commandText(row.original) }),
    releaseCol.display({
      id: "who",
      header: "谁",
      meta: { fold: true },
      cell: ({ row: { original: r } }) => {
        // 经控制台回滚写进历史的备注：备注只写理由，谁是「经控制台 · 名字」（操作者是控制台转来的登录身份）
        const via = parseConsoleNote(r.note);
        return via ? (
          <span className="cell" data-via="console" title={r.initiator_workload || undefined}><span>经控制台 ·</span> <Person id={via.by} size="md" /></span>
        ) : <Trunc value={r.initiator_account} size="lg" />;
      },
    }),
    releaseCol.display({
      id: "note",
      header: "备注",
      meta: { fold: true },
      cell: ({ row: { original: r } }) => {
        if (publishedByFabric(r)) return <span className="badge tone-unknown"><span>Fabric 发布</span></span>;
        return r.has_note ? <Trunc value={parseConsoleNote(r.note)?.reason ?? r.note} size="lg" /> : "—";
      },
    }),
    releaseCol.display({
      id: "snapshot",
      header: "快照",
      meta: { fold: true },
      cell: ({ row: { original: r } }) => (
        <span className="cell">
          <span className="mono" title={r.snapshot_id}>{r.snapshot}</span>
          <CopyButton value={r.snapshot_id} label="快照摘要" />
        </span>
      ),
    }),
    releaseCol.display({
      id: "do",
      header: () => <span className="sr-only">改了什么</span>,
      meta: { className: "actions-cell", fold: true },
      cell: ({ row: { original: r } }) => {
        const on = open.has(r.number);
        const back = rollback?.state(r) ?? "no";
        return (
          <>
            <span className="row-actions">
              <button type="button" className="btn btn-link" aria-expanded={on} aria-controls={`diff-${r.number}`} onClick={() => toggle(r.number)}>
                {on ? "收起" : "改了什么"}
                <span className="sr-only"> #{r.number}</span>
              </button>
              {back === "yes" ? (
                <button type="button" className="btn btn-sm" onClick={() => rollback?.start(r)}>
                  回滚到这一版…
                  <span className="sr-only"> #{r.number}</span>
                </button>
              ) : null}
            </span>
            {back === "blocked" ? (
              <span className="cell-sub muted" data-rollback-blocked="would_lose_records">
                不能回到这一版<span className="sr-only"> #{r.number}</span>：回去之后这个池就没有请求记录了
              </span>
            ) : null}
          </>
        );
      },
    }),
  ]), [open, rollback]);
  const count = (o: Outcome) => found.filter((r) => hasOutcome(r, o)).length;
  return (
    <>
      {releases.length > FEW || q || outcome || range.id !== ANY.id ? (
        <Filters label="发布筛选" below={time.row}>
          <SearchBox value={q} onChange={setQ} placeholder="编号、谁、备注、快照" />
          {time.picker}
          <Chips label="结局" id="release" value={outcome} onChange={setOutcome} options={[
            { id: "", label: "全部", count: found.length },
            { id: "took", label: "生效过", count: count("took") },
            { id: "failed", label: "没有生效", count: count("failed") },
            ...(releases.some((r) => hasOutcome(r, "open")) ? [{ id: "open" as const, label: "还没有结局", count: count("open") }] : []),
          ]} />
        </Filters>
      ) : null}
      {shown.length === 0 ? (
        <NoMatch onClear={() => { setQ(""); setOutcome(""); pickRange({ id: ANY.id, from: "", to: "" }); }}>没有符合条件的发布。</NoMatch>
      ) : (
        <DataTable
          label="发布"
          caption="发布历史，新的在前"
          className="releases"
          columns={columns}
          data={shown}
          rowId={(r) => String(r.number)}
          state={state}
          rowProps={(r) => ({ "data-release": r.number, "data-state": r.state })}
          after={(r, cols) => open.has(r.number) ? (
            <tr className="detail-row" id={`diff-${r.number}`}>
              <td colSpan={cols}>
                <div className="detail-box">
                  <ReleaseChanges pool={pool} release={r} />
                  {r.state === "FAILED" && r.reason ? <p className="muted">没有生效的原因：{r.reason}</p> : null}
                </div>
              </td>
            </tr>
          ) : null}
        />
      )}
    </>
  );
}

// 展开：这一条与它前一条生效的发布比，路由增了、删了、改了什么。
function ReleaseChanges({ pool, release }: { pool: string; release: ReleaseView }) {
  const [diff, retry] = useRead<ReleaseDiff>(() => getReleaseDiff(pool, release.number), [pool, release.number]);
  if (diff.kind === "loading") return <Skeleton label="正在读取改了什么" />;
  if (diff.kind === "none") return <p className="muted">{NO_PORT}</p>;
  if (diff.kind === "error") return <ReadFailed what="这一条改了什么" failure={diff.failure} onRetry={retry} />;
  const d = diff.data;
  if (d.against === null || d.diff === null) return <p className="muted" data-diff="first">这是第一条：它之前没有生效过的发布，没有东西可比。</p>;
  const same = diffTotal(d.diff) === 0;
  return (
    <div className="diff" data-diff="compared">
      <p className="muted">
        与前一条生效的发布 #{d.against} 比{release.state === "FAILED" ? "（这一条没有生效，下面是它想做的改动）" : ""}：
      </p>
      {same ? <p>路由没有变化。</p> : null}
      <DiffLists diff={d.diff} />
    </div>
  );
}
