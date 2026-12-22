// 池页的「路由」和「发布历史」（ADR-0032 工作包 5 的页面；数据来自看守的操作员口，控制台只读）。
// 状态：加载中是骨架；池清单里没有配看守的口是一句平常的话（不是错误）；读不到（502）是「读不到」加重试；
// 历史里最后生效的那一条的快照与看守报告的不一致时明说，不悄悄显示其中一个。
// 回滚（工作包 6）：到过 ACTIVE 又不是在用的那一条有一个按钮，只给操作员、人手发布的池、看守开了回滚的开关的池；确认框在 Rollback.tsx。
import { useEffect, useRef, useState } from "react";
import { useCallerNames } from "../../names";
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
import { Badge, CopyButton, Notice, Time, Trunc } from "../../ui";
import { DiffLists, diffTotal } from "./Diff";
import { RollbackDialog, RollbackOutcomeNotice } from "./Rollback";
import { ReadFailed, Skeleton, useRead, type Load } from "./read";
import type { RollbackOutcome } from "./rollbackwords";
import { canRollbackTo, checkSnapshot, commandText, parseConsoleNote, dash, hasTemplate, matchText, publishedByFabric, releaseStateText, releaseTone, timeoutText } from "./words";

const NO_PORT = "这个池没有配发布历史的读口（池清单里没有写看守的操作员口），所以这里读不到它的路由和发布历史。";

// 回滚给不给：fabric（池由 Fabric 发布，只能看）、unsure（读不到 Fabric 状态，说不准）、checking（还在读）、
// off（看守没开开关）、viewer（不是操作员：不给，也不多说）、ready（给）。
export type RollbackMode = "fabric" | "unsure" | "checking" | "off" | "viewer" | "ready";

export function rollbackMode(pool: PoolOverview, list: Load<PoolReleases>, fabric: Load<FabricStatus>, canWrite: boolean): RollbackMode {
  if (list.kind !== "ok") return "viewer";
  const inUse = list.data.releases.find((r) => r.number === list.data.current);
  if (inUse && publishedByFabric(inUse)) return "fabric";
  if (pool.kind === "egress") {
    if (fabric.kind === "loading") return "checking";
    if (fabric.kind === "ok") return "fabric";
    if (fabric.kind === "error") return "unsure";
  }
  if (!canWrite) return "viewer";
  return list.data.rollback_enabled ? "ready" : "off";
}

export function PoolReleasesPanels({ pool, rev, canWrite, sub }: { pool: PoolOverview; rev: number; canWrite: boolean; sub: string }) {
  const [list, retryList] = useRead<PoolReleases>(() => getPoolReleases(pool.name), [pool.name, rev]);
  const current = list.kind === "ok" ? list.data.current : null;
  const [routes, retryRoutes] = useRead<ReleaseRoutes>(() => getReleaseRoutes(pool.name, current ?? 0), [pool.name, current, rev], current !== null);
  // 这个池是不是由 Fabric 发布：出站池读一下 Fabric 状态口（没配就是人手发布）；历史里在用的那一条是 Fabric 发的也算。
  const [fabric] = useRead<FabricStatus>(() => getFabricStatus(pool.name), [pool.name, rev], pool.kind === "egress" && list.kind === "ok");
  const mode = rollbackMode(pool, list, fabric, canWrite);
  return (
    <>
      <HistoryPanel pool={pool} list={list} retry={retryList} mode={mode} canWrite={canWrite} sub={sub} />
      <RoutesPanel pool={pool} list={list} routes={routes} current={current} retryList={retryList} retryRoutes={retryRoutes} />
    </>
  );
}

// ---- 路由 ----

function RoutesPanel({ pool, list, routes, current, retryList, retryRoutes }: { pool: PoolOverview; list: Load<PoolReleases>; routes: Load<ReleaseRoutes>; current: number | null; retryList: () => void; retryRoutes: () => void }) {
  let body;
  if (list.kind === "loading") body = <Skeleton label="正在读取路由" />;
  else if (list.kind === "none") body = <p className="panel-note muted" data-state="not-configured">{NO_PORT}</p>;
  else if (list.kind === "error") body = <ReadFailed what="路由" failure={list.failure} onRetry={retryList} />;
  else if (current === null) body = <p className="panel-note muted">发布历史里还没有生效过的发布，没有「在用的路由」可看。</p>;
  else if (routes.kind === "loading") body = <Skeleton label="正在读取路由" />;
  else if (routes.kind === "none") body = <p className="panel-note muted" data-state="not-configured">{NO_PORT}</p>;
  else if (routes.kind === "error") body = <ReadFailed what="路由" failure={routes.failure} onRetry={retryRoutes} />;
  else body = <RouteTable routes={routes.data.routes} />;
  const release = list.kind === "ok" ? list.data.releases.find((r) => r.number === current) : undefined;
  return (
    <section aria-labelledby="routes-h" className="panel panel-flush" data-block="routes">
      <div className="panel-title">
        <h2 id="routes-h">路由</h2>
        {release ? <small>发布历史里现在在用的那一条是 #{release.number}。只读：改路由要重新发布，不在这里改。</small> : null}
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
          看守报告池里正在跑的快照是 <span className="mono">{check.reported.slice(0, 12)}</span>。下面「路由」是历史里 #{check.history.number} 的，不一定是池里实际在跑的。
        </Notice>
      </div>
    );
  }
  if (check.kind === "pending" && check.history) {
    return (
      <p className="panel-note muted" data-snapshot="pending">
        <Badge tone="unknown">等看守再看</Badge> 历史里最后生效的 #{check.history.number}（<span className="mono">{check.history.snapshot}</span>）是在看守上一次看这个池之后才生效的，所以现在对不上是正常的；看守下一次看过之后，这一行会变成「一致」或者说明哪里不一致。
      </p>
    );
  }
  if (check.kind === "match" && check.history) {
    return (
      <p className="panel-note muted" data-snapshot="match">
        <Badge tone="ok">一致</Badge> 历史里的 #{check.history.number} 与看守报告的池里正在跑的快照是同一份（<span className="mono">{check.history.snapshot}</span>）。
      </p>
    );
  }
  return (
    <p className="panel-note muted" data-snapshot="unknown">
      <Badge tone="unknown">没法对照</Badge> {!check.history
        ? "历史里没有生效过的发布。"
        : check.reported
          ? "看守报告的快照写法认不得（应该是快照摘要的前 12 位十六进制），所以没法拿它和历史对照。"
          : "看守没有报告池里正在跑的快照（读不到看守，或看守还没有确认过发布），所以没法拿它和历史对照。"}
    </p>
  );
}

function RouteTable({ routes }: { routes: SnapshotRoute[] }) {
  if (routes.length === 0) return <p className="panel-note muted">这一版里没有业务路由。</p>;
  return (
    <>
      {hasTemplate(routes) ? <p className="panel-note muted">路径里的 {"{*}"} 是一段变量；变量名没有记在快照里，所以这里写不出。</p> : null}
      <div className="table-wrap">
        <table className="routes">
          <thead>
            <tr>
              <th scope="col">名字</th>
              <th scope="col">方法</th>
              <th scope="col">路径</th>
              <th scope="col">后端</th>
              <th scope="col">超时</th>
            </tr>
          </thead>
          <tbody>
            {routes.map((r) => (
              <tr key={r.name} data-route={r.name}>
                <td className="wrap">{r.name}</td>
                <td>{dash(r.method)}</td>
                <td className="wrap">
                  <span className="mono">{dash(r.path)}</span>
                  {r.path_match ? <span className="cell-sub">{matchText(r.path_match)}</span> : null}
                </td>
                <td className="wrap"><span className="mono">{dash(r.backend)}</span></td>
                <td title={r.timeout || undefined}>{r.timeout ? timeoutText(r.timeout) : "—"}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </>
  );
}

// ---- 发布历史 ----

function HistoryPanel({ pool, list, retry, mode, canWrite, sub }: { pool: PoolOverview; list: Load<PoolReleases>; retry: () => void; mode: RollbackMode; canWrite: boolean; sub: string }) {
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
            历史里一共有 {list.data.total} 条，这里只显示最近 {list.data.releases.length} 条。
          </p>
        ) : null}
        <div className="table-wrap">
          <table className="releases">
            <thead>
              <tr>
                <th scope="col">编号</th>
                <th scope="col">状态</th>
                <th scope="col">开始</th>
                <th scope="col">命令</th>
                <th scope="col">谁</th>
                <th scope="col">备注</th>
                <th scope="col">快照</th>
                <th scope="col"><span className="sr-only">改了什么</span></th>
              </tr>
            </thead>
            <tbody>
              {list.data.releases.map((r) => (
                <ReleaseRow key={r.number} pool={pool.name} release={r} rollback={ready ? { enabled: currentNumber !== null && canRollbackTo(r, currentRelease) && !r.would_lose_records, blocked: currentNumber !== null && canRollbackTo(r, currentRelease) && r.would_lose_records === true, start: () => { setOutcome(null); setTarget(r); } } : undefined} />
              ))}
            </tbody>
          </table>
        </div>
        <RollbackNote mode={mode} canWrite={canWrite} />
        {ready && list.data.releases.some((r) => r.would_lose_records) ? <LosesRecordsNote driver={list.data.log_driver ?? ""} /> : null}
      </>
    );
  return (
    <section aria-labelledby="history-h" className="panel panel-flush" data-block="history">
      <div className="panel-title">
        <h2 id="history-h">发布历史</h2>
        <small>新的在前。「谁」和备注是发布的进程与操作员自己写的，没有人核实；「经控制台」的那几条，操作者是控制台转来的登录身份。</small>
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
      return <p className="panel-note muted" data-rollback-note="fabric">这个池由 API Fabric 发布，回滚在 Fabric 里做，这里只能看。</p>;
    case "off":
      return <p className="panel-note muted" data-rollback-note="off">这个池的看守没有打开回滚，所以这里不给回滚的按钮；回滚要在服务器上用 gateway-control rollback 命令做。</p>;
    case "unsure":
      return canWrite ? <p className="panel-note muted" data-rollback-note="unsure">读不到 Fabric 的状态，不能确定这个池是不是由 Fabric 发布的，所以这里先不给回滚的按钮。</p> : null;
    default:
      return null;
  }
}

function ReleaseRow({ pool, release: r, rollback }: { pool: string; release: ReleaseView; rollback?: { enabled: boolean; blocked?: boolean; start: () => void } }) {
  const [open, setOpen] = useState(false);
  const fabric = publishedByFabric(r);
  const names = useCallerNames();
  // 经控制台回滚写进历史的备注：备注只写理由，谁是「经控制台 · 名字」（操作者是控制台转来的登录身份）
  const viaConsole = parseConsoleNote(r.note);
  const named = viaConsole ? names.find(viaConsole.by) : undefined;
  const panelId = `diff-${r.number}`;
  return (
    <>
      <tr data-release={r.number} data-state={r.state}>
        <td>#{r.number}</td>
        <td title={r.reason || undefined}><Badge tone={releaseTone(r.state)} icon={r.state === "SUPERSEDED" ? "–" : undefined}>{releaseStateText(r.state)}</Badge></td>
        <td><Time iso={r.started_at} short /></td>
        <td>{commandText(r)}</td>
        <td title={r.initiator_workload || undefined}>
          {viaConsole ? (
            <span className="cell" data-via="console">
              <span>经控制台 ·</span> <Trunc value={named ? named.name : viaConsole.by} size="md" />
            </span>
          ) : (
            <Trunc value={r.initiator_account} size="lg" />
          )}
        </td>
        <td>
          {fabric ? <span className="badge tone-unknown"><span>Fabric 发布</span></span> : r.has_note ? <Trunc value={viaConsole ? viaConsole.reason : r.note} size="lg" /> : "—"}
        </td>
        <td>
          <span className="cell">
            <span className="mono" title={r.snapshot_id}>{r.snapshot}</span>
            <CopyButton value={r.snapshot_id} label="快照摘要" />
          </span>
        </td>
        <td>
          <button type="button" className="btn btn-link" aria-expanded={open} aria-controls={panelId} onClick={() => setOpen(!open)}>
            {open ? "收起" : "改了什么"}
            <span className="sr-only"> #{r.number}</span>
          </button>
          {rollback?.enabled ? (
            <span className="cell-sub">
              <button type="button" className="btn btn-sm" onClick={rollback.start}>
                回滚到这一版…
                <span className="sr-only"> #{r.number}</span>
              </button>
            </span>
          ) : rollback?.blocked ? (
            <span className="cell-sub muted" data-rollback-blocked="would_lose_records">
              不能回到这一版<span className="sr-only"> #{r.number}</span>：回去之后这个池就没有请求记录了
            </span>
          ) : null}
        </td>
      </tr>
      {open ? (
        <tr className="detail-row" id={panelId}>
          <td colSpan={8}>
            <div className="detail-box">
              <ReleaseChanges pool={pool} release={r} />
              {r.state === "FAILED" && r.reason ? <p className="muted">没有生效的原因：{r.reason}</p> : null}
            </div>
          </td>
        </tr>
      ) : null}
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
