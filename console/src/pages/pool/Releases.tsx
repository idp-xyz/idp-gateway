// 池页的「路由」和「发布历史」（ADR-0032 工作包 5 的页面；数据来自看守的操作员口，控制台只读）。
// 状态：加载中是骨架；池清单里没有配看守的口是一句平常的话（不是错误）；读不到（502）是「读不到」加重试；
// 历史里最后生效的那一条的快照与看守报告的不一致时明说，不悄悄显示其中一个。没有回滚按钮（工作包 6）。
import { useEffect, useState } from "react";
import {
  getPoolReleases,
  getReleaseDiff,
  getReleaseRoutes,
  isNotConfigured,
  type Failure,
  type PoolOverview,
  type PortNotConfigured,
  type Result,
  type PoolReleases,
  type ReleaseDiff,
  type ReleaseRoutes,
  type ReleaseView,
  type SnapshotRoute,
} from "../../api";
import { Badge, CopyButton, LoadError, Notice, Time, Trunc } from "../../ui";
import { checkSnapshot, commandText, dash, fieldChanges, hasTemplate, matchText, publishedByFabric, releaseStateText, releaseTone, routeLine, timeoutText } from "./words";

type Load<T> = { kind: "loading" } | { kind: "none" } | { kind: "error"; failure: Failure } | { kind: "ok"; data: T };

// 读一个口：没配（configured:false）、读不到、读到了。rev 变了就再读（页面上的「立即刷新」）；再读的时候旧数据留着，不闪回骨架。
function useRead<T extends object>(read: () => Promise<Result<T | PortNotConfigured>>, deps: unknown[], enabled = true): [Load<T>, () => void] {
  const [state, setState] = useState<Load<T>>({ kind: "loading" });
  const [again, setAgain] = useState(0);
  useEffect(() => {
    if (!enabled) return;
    let current = true;
    setState((prev) => (prev.kind === "ok" ? prev : { kind: "loading" }));
    void read().then((r) => {
      if (!current) return;
      if (!r.ok) setState({ kind: "error", failure: r });
      else if (isNotConfigured(r.data)) setState({ kind: "none" });
      else setState({ kind: "ok", data: r.data });
    });
    return () => {
      current = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [...deps, again, enabled]);
  return [state, () => setAgain((n) => n + 1)];
}

// 读不到：照现有的「读不到……」加重试；看守说它读不到历史时，多说一句是为什么。
function ReadFailed({ what, failure, onRetry }: { what: string; failure: Failure; onRetry: () => void }) {
  const downstream = failure.body.downstream as { error?: string } | undefined;
  return (
    <div className="stack panel-note">
      <LoadError what={what} error={failure} onRetry={onRetry} />
      {downstream?.error === "history_unavailable" ? <p className="muted">看守说它读不到这个池的发布历史（没有给历史目录，或者历史读不成样子）。</p> : null}
    </div>
  );
}

// 骨架：框架先出来，数据到了再填。放在已经有标题的面板里，所以不再套一层面板。
function Skeleton({ label }: { label: string }) {
  return (
    <div className="panel-note" aria-busy="true">
      <p className="sr-only" role="status">{label}</p>
      <div aria-hidden="true">
        <span className="skeleton pct-60" />
        <span className="skeleton pct-90" />
        <span className="skeleton pct-40" />
      </div>
    </div>
  );
}

const NO_PORT = "这个池没有配发布历史的读口（池清单里没有写看守的操作员口），所以这里读不到它的路由和发布历史。";

export function PoolReleasesPanels({ pool, rev }: { pool: PoolOverview; rev: number }) {
  const [list, retryList] = useRead<PoolReleases>(() => getPoolReleases(pool.name), [pool.name, rev]);
  const current = list.kind === "ok" ? list.data.current : null;
  const [routes, retryRoutes] = useRead<ReleaseRoutes>(() => getReleaseRoutes(pool.name, current ?? 0), [pool.name, current, rev], current !== null);
  return (
    <>
      <RoutesPanel pool={pool} list={list} routes={routes} current={current} retryList={retryList} retryRoutes={retryRoutes} />
      <HistoryPanel pool={pool} list={list} retry={retryList} />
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
  const check = checkSnapshot(releases, pool.keeper.release?.snapshot);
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
  if (check.kind === "match" && check.history) {
    return (
      <p className="panel-note muted" data-snapshot="match">
        <Badge tone="ok">一致</Badge> 历史里的 #{check.history.number} 与看守报告的池里正在跑的快照是同一份（<span className="mono">{check.history.snapshot}</span>）。
      </p>
    );
  }
  return (
    <p className="panel-note muted" data-snapshot="unknown">
      <Badge tone="unknown">没法对照</Badge> {check.history ? "看守没有报告池里正在跑的快照（读不到看守，或看守还没有确认过发布），所以没法拿它和历史对照。" : "历史里没有生效过的发布。"}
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

function HistoryPanel({ pool, list, retry }: { pool: PoolOverview; list: Load<PoolReleases>; retry: () => void }) {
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
                <ReleaseRow key={r.number} pool={pool.name} release={r} />
              ))}
            </tbody>
          </table>
        </div>
      </>
    );
  return (
    <section aria-labelledby="history-h" className="panel panel-flush" data-block="history">
      <div className="panel-title">
        <h2 id="history-h">发布历史</h2>
        <small>新的在前。「谁」和备注是发布的进程与操作员自己写的，没有人核实。</small>
      </div>
      {body}
    </section>
  );
}

function ReleaseRow({ pool, release: r }: { pool: string; release: ReleaseView }) {
  const [open, setOpen] = useState(false);
  const fabric = publishedByFabric(r);
  const panelId = `diff-${r.number}`;
  return (
    <>
      <tr data-release={r.number} data-state={r.state}>
        <td>#{r.number}</td>
        <td title={r.reason || undefined}><Badge tone={releaseTone(r.state)} icon={r.state === "SUPERSEDED" ? "–" : undefined}>{releaseStateText(r.state)}</Badge></td>
        <td><Time iso={r.started_at} short /></td>
        <td>{commandText(r)}</td>
        <td title={r.initiator_workload || undefined}><Trunc value={r.initiator_account} size="lg" /></td>
        <td>
          {fabric ? <span className="badge tone-unknown"><span>Fabric 发布</span></span> : r.has_note ? <Trunc value={r.note} size="lg" /> : "—"}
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
  const { added, removed, changed } = d.diff;
  const same = added.length + removed.length + changed.length === 0;
  return (
    <div className="diff" data-diff="compared">
      <p className="muted">
        与前一条生效的发布 #{d.against} 比{release.state === "FAILED" ? "（这一条没有生效，下面是它想做的改动）" : ""}：
      </p>
      {same ? <p>路由没有变化。</p> : null}
      {added.length ? (
        <div>
          <h3 className="diff-h">增了 {added.length} 条</h3>
          <ul className="diff-list" data-kind="added">
            {added.map((r) => (
              <li key={r.name}><strong>{r.name}</strong> <span className="mono">{routeLine(r)}</span></li>
            ))}
          </ul>
        </div>
      ) : null}
      {removed.length ? (
        <div>
          <h3 className="diff-h">删了 {removed.length} 条</h3>
          <ul className="diff-list" data-kind="removed">
            {removed.map((r) => (
              <li key={r.name}><strong>{r.name}</strong> <span className="mono">{routeLine(r)}</span></li>
            ))}
          </ul>
        </div>
      ) : null}
      {changed.length ? (
        <div>
          <h3 className="diff-h">改了 {changed.length} 条</h3>
          <ul className="diff-list" data-kind="changed">
            {changed.map((c) => (
              <li key={c.name}>
                <strong>{c.name}</strong>
                <ul>
                  {fieldChanges(c).map((f) => (
                    <li key={f.field} data-field={f.field}>
                      {f.label}：<span className="mono">{f.before}</span> 改成 <span className="mono">{f.after}</span>
                    </li>
                  ))}
                </ul>
              </li>
            ))}
          </ul>
        </div>
      ) : null}
    </div>
  );
}
