// 总览右边那一栏的详情：选中的池、层、调用方、准入、路由、后端各一种。能做的事与图上的菜单是同一份（BoardApi 的 *Actions）。
import { ATTENTION_HELP } from "../../../helpmap";
import { HowTo } from "../../../helpui";
import { createContext, useContext, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import type { Block, ReleaseView } from "../../../api";
import { buildChecks, CHECK_TEXT, CHECK_TONE } from "../../../poolinfo";
import { hrefOf } from "../../../router";
import { attentionLink, attentionText, limitLine, lookup, poolState, POOL_STATE_TEXT, whoText, isTestBackend, testText } from "../../../wording";
import { Badge, CopyButton, LoadError, Person, Time, ago, until, TestMark } from "../../../ui";
import { Meter } from "../../callers/Meter";
import { fillText } from "../../callers/usage";
import { KIND_WORD } from "../../limits/BlocksTab";
import { WORD } from "../../limits/EgressTab";
import type { Load } from "../../pool/read";
import { ReleaseNote } from "../../pool/Note";
import { rollbackMode } from "../../pool/Releases";
import { RollbackDialog, RollbackOutcomeNotice } from "../../pool/Rollback";
import type { RollbackOutcome } from "../../pool/rollbackwords";
import { canRollbackTo, commandText, releaseStateText, routeLine, timeoutText } from "../../pool/words";
import { n0, outcomeParts, share } from "../traffic";
import { Drop, p95Text, ratioText, STATE_TONE, useDragOver, type BoardApi } from "./parts";
import { LAYERS, type Lane, type Sel } from "./model";
import type { Action } from "./Node";

// 详情长过一屏时只有它自己滚，「回到需要处理」和标题留在顶上（Head 里画，粘在滚动区的顶边）。
const Back = createContext<ReactNode>(null);

// 长的单子先给前几条，其余点了再列：详情栏是看一眼的地方，全部的在池页。
function useShort<T>(items: T[], first: number, unit: string): [T[], ReactNode] {
  const [all, setAll] = useState(false);
  const rest = items.length - first;
  if (rest <= 0) return [items, null];
  return [
    all ? items : items.slice(0, first),
    <button key="more" type="button" className="btn btn-link insp-solo" aria-expanded={all} onClick={() => setAll(!all)}>{all ? `只看前 ${first} ${unit}` : `还有 ${rest} ${unit}`}</button>,
  ];
}

export function Inspector({ sel, api, attention, generatedAt }: { sel: Sel; api: BoardApi; attention: number; generatedAt: string }) {
  const lane = sel.type === "layer" ? undefined : api.lanes.find((l) => l.pool.name === sel.pool);
  let body: ReactNode;
  if (sel.type === "layer") body = <LayerView layer={sel.layer} api={api} />;
  else if (!lane) body = <><Head where="总览" title="没有这个池" /><p className="muted">总览里没有池 {sel.pool}。</p></>;
  else if (sel.type === "pool") body = <PoolView lane={lane} api={api} generatedAt={generatedAt} />;
  else if (sel.type === "caller") body = <CallerView lane={lane} id={sel.id} api={api} />;
  else if (sel.type === "gate") body = <GateView lane={lane} api={api} />;
  else if (sel.type === "routes") body = <RoutesView key={lane.pool.name} lane={lane} api={api} />;
  else body = <BackendView lane={lane} id={sel.id} api={api} />;
  return (
    <aside className="panel inspector" aria-label="详情">
      <Back.Provider value={<button type="button" className="btn btn-link insp-back" onClick={() => api.select(null)}>{attention > 0 ? `回到需要处理（${attention}）` : "关掉详情"}</button>}>{body}</Back.Provider>
    </aside>
  );
}

function Head({ title, where, mark }: { title: ReactNode; where: string; mark?: ReactNode }) {
  return (
    <header className="insp-head">
      {useContext(Back)}
      <span className="muted">{where}</span>
      <h2>{title}</h2>
      {mark}
    </header>
  );
}
function Actions({ items }: { items: Action[] }) {
  return (
    <div className="row insp-actions">
      {items.filter((a) => a.id !== "copy").map((a) =>
        a.href ? <a key={a.id} className="btn btn-sm" href={a.href}>{a.label}</a> : <button key={a.id} type="button" className="btn btn-sm" onClick={a.run}>{a.label}</button>,
      )}
    </div>
  );
}
function Fact({ name, children }: { name: string; children: ReactNode }) {
  return <div className="kv-row"><dt>{name}</dt><dd>{children}</dd></div>;
}
// 一样东西读到了没有：读到了给内容，没有就在原位说
function When<T>({ load, what, retry, children }: { load: Load<T>; what: string; retry: () => void; children: (d: T) => ReactNode }) {
  if (load.kind === "ok") return <>{children(load.data)}</>;
  if (load.kind === "loading") return <p className="muted" aria-busy="true">正在读取{what}…</p>;
  if (load.kind === "none") return <p className="muted">控制台没有接上这个池的{what}。</p>;
  return <LoadError what={what} error={load.failure} onRetry={retry} />;
}

function PoolView({ lane, api, generatedAt }: { lane: Lane; api: BoardApi; generatedAt: string }) {
  const { pool } = lane;
  const state = poolState(pool, api.attention);
  const items = api.attention.filter((i) => i.pool === pool.name);
  return (
    <>
      <Head where={pool.kind === "ingress" ? "入口池" : "出站池"} title={pool.name} mark={<Badge tone={STATE_TONE[state]}>{POOL_STATE_TEXT[state]}</Badge>} />
      {items.length > 0 ? (
        <section>
          <h3>要看的 {items.length} 项</h3>
          <ul className="insp-list">
            {items.map((i) => {
              const t = attentionText(i);
              const link = attentionLink(i, pool.kind === "ingress");
              return (
                <li key={i.kind} data-kind={i.kind}>
                  <div className="insp-line"><strong>{t.title}</strong></div>
                  {t.consequence ? <div>{t.consequence}</div> : null}
                  {link.page === "pool" ? null : <a className="link-inline" href={hrefOf(link.page, link.params)}>{link.label}</a>}{" "}
                  <HowTo to={ATTENTION_HELP[i.kind]} about={t.title} />
                </li>
              );
            })}
          </ul>
        </section>
      ) : null}
      <section>
        <h3>这个池靠什么在跑</h3>
        <ul className="insp-checks">
          {buildChecks(pool, api.attention).map((c) => (
            <li key={c.id}><Badge tone={CHECK_TONE[c.state]}>{CHECK_TEXT[c.state]}</Badge><span><strong>{c.name}</strong> {c.text}</span></li>
          ))}
        </ul>
        <p className="muted">读于 <Time iso={generatedAt} short /></p>
      </section>
      <div className="row insp-actions">
        <a className="btn btn-sm" href={hrefOf("pool", { pool: pool.name })}>池的全部细节</a>
        <a className="btn btn-sm" href={hrefOf("requests", { pool: pool.name })}>看它的请求</a>
        <a className="btn btn-sm" href={hrefOf("changes", { pool: pool.name })}>看它的修改记录</a>
      </div>
    </>
  );
}

function CallerView({ lane, id, api }: { lane: Lane; id: string; api: BoardApi }) {
  const p = lane.pool.name;
  const inbound = lane.pool.kind === "ingress";
  const c = lane.callers.find((x) => x.id === id);
  const n = inbound ? api.names.find(id) : undefined;
  const block = api.blockOf(p, id);
  const stop = inbound ? undefined : api.stopped(p).find((r) => r.kind === "account" && r.name === id);
  const near = api.closestOf(p, id);
  return (
    <>
      <Head where={`${p} 的${inbound ? "调用方" : "账户"}`} title={n?.name ?? <><span className="mono">{id}</span> <CopyButton value={id} label={inbound ? "编号" : "账户"} /></>} mark={block ? <Badge tone="alarm">{block.backend ? `只封后端 ${block.backend}` : "已封禁"}</Badge> : stop ? <Badge tone="alarm">已停用</Badge> : undefined} />
      {n ? <div className="row"><span className="mono id-line">{id}</span><CopyButton value={id} label="编号" /></div> : null}
      <dl className="fields">
        {n ? <Fact name="租户">{n.tenant_name || "—"}，{lookup("caller_kind", n.kind).text}</Fact> : null}
        {c?.subject && c.subject !== id ? <Fact name="发起">{c.subject}</Fact> : null}
        {c ? <><Fact name="请求">{n0(c.requests)}</Fact><Fact name="被拦下">{n0(c.denied)}（{share(c.denied, c.requests)}）</Fact><Fact name="出错">{n0(c.e5xx)}（{share(c.e5xx, c.requests)}）</Fact></> : null}
        {near ? <Fact name="额度用量"><Meter c={near} /><span className="cell-sub">规则 {near.rule}，{fillText(near.bucket.seconds_to_full)}</span></Fact> : null}
        {block ? <><Fact name="封禁理由">{block.reason}</Fact><Fact name="到期">{block.expires_at ? <>{until(block.expires_at)}</> : "不自动解封"}</Fact></> : null}
        {stop ? <Fact name="停用理由">{stop.reason}</Fact> : null}
      </dl>
      <p className="muted">{c ? `请求数按整小时计（${api.callerHours}）。` : "它不在图上列出的几个里：这段时间没来过，或者排在后面。"}{inbound && !n ? "名单里没有这个编号。" : ""}</p>
      <Actions items={api.callerActions(lane, id)} />
      <a className="link-inline" href={hrefOf("callers", { pool: p, caller: id, ...api.callersRange })}>在「调用方」页里看</a>
    </>
  );
}

function BlockItem({ b, pool, api }: { b: Block; pool: string; api: BoardApi }) {
  const name = b.kind === "tenant" ? `租户 ${b.value}` : api.nameOf(pool, b.value);
  return (
    <li>
      <div className="insp-line"><strong title={`${KIND_WORD[b.kind]} ${b.value}`}>{name}</strong>
        {api.canWrite ? <button type="button" className="btn btn-sm" onClick={api.blockActions(pool, b).find((a) => a.id === "unblock")?.run}>解封…<span className="sr-only"> {name}</span></button> : null}
      </div>
      <div className="muted">{b.backend ? `只封后端 ${b.backend}` : "所有后端"}，{b.expires_at ? until(b.expires_at) : "不自动解封"}；<Person id={b.by} /> {ago(b.at)}封的</div>
      <div>{b.reason}</div>
    </li>
  );
}

function GateView({ lane, api }: { lane: Lane; api: BoardApi }) {
  const p = lane.pool.name;
  const inbound = lane.pool.kind === "ingress";
  const d = api.detail(p);
  return (
    <>
      <Head where={p} title="准入" />
      <p>{LAYERS[1].about[lane.pool.kind]}</p>
      {lane.known ? (
        <dl className="fields">
          <Fact name="请求">{n0(lane.requests)}</Fact>
          {outcomeParts(lane.outcome).map((o) => <Fact key={o.key} name={o.word}>{n0(o.count)}<span className="cell-sub">{o.about}</span></Fact>)}
        </dl>
      ) : null}
      {inbound ? (
        <>
          <section>
            <h3>封禁</h3>
            <When load={d.blocks} what="封禁表" retry={api.reload}>
              {(blocks) => {
                const live = blocks.filter((b) => !b.expired);
                return live.length === 0 ? <p className="muted">没有封禁。</p> : <ul className="insp-list">{live.map((b) => <BlockItem key={b.id} b={b} pool={p} api={api} />)}</ul>;
              }}
            </When>
          </section>
          <section>
            <h3>额度规则</h3>
            <When load={d.limits} what="额度表" retry={api.reload}>
              {(t) => t.rules.length === 0 ? <p className="muted">没有额度规则。</p> : (
                <ul className="insp-list">
                  {t.rules.map((r) => (
                    <li key={r.id}>
                      <div className="insp-line"><strong>{whoText(r)}</strong>{api.canWrite ? <a className="btn btn-sm" href={hrefOf("rule", { pool: p, id: r.id })}>修改…<span className="sr-only"> {r.id}</span></a> : null}</div>
                      <div>{limitLine(r)}</div>
                      <div className="muted mono">{r.id}</div>
                    </li>
                  ))}
                </ul>
              )}
            </When>
          </section>
          <div className="row insp-actions">
            {api.canWrite ? <a className="btn btn-sm" href={hrefOf("rule", { pool: p })}>添加规则…</a> : null}
            <a className="btn btn-sm" href={hrefOf("limits", { pool: p, tab: "blocks" })}>到限流与封禁页</a>
          </div>
        </>
      ) : (
        <>
          <section>
            <h3>停用的账户和操作</h3>
            <When load={d.accounts} what="停用的账户" retry={api.reload}>{() => null}</When>
            <When load={d.bans} what="停用的操作" retry={api.reload}>{() => null}</When>
            {d.accounts.kind === "ok" && d.bans.kind === "ok" && api.stopped(p).length === 0 ? <p className="muted">没有停用的。</p> : null}
            <ul className="insp-list">
              {api.stopped(p).map((r) => (
                <li key={r.kind + r.name}>
                  <div className="insp-line"><strong>{WORD[r.kind]} {r.name}</strong>{api.canWrite ? <button type="button" className="btn btn-sm" onClick={api.stoppedActions(p, r).find((a) => a.id === "restore")?.run}>恢复…<span className="sr-only"> {r.name}</span></button> : null}</div>
                  <div className="muted"><Person id={r.by} /> {ago(r.at)}停的</div>
                  <div>{r.reason}</div>
                </li>
              ))}
            </ul>
          </section>
          <a className="btn btn-sm insp-solo" href={hrefOf("limits", { pool: p, tab: "egress" })}>到限流与封禁页</a>
        </>
      )}
    </>
  );
}

function RoutesView({ lane, api }: { lane: Lane; api: BoardApi }) {
  const { pool } = lane;
  const p = pool.name;
  const d = api.detail(p);
  const mode = rollbackMode(d.releases, d.fabric, api.canWrite);
  const [dragging, setDragging] = useState<ReleaseView | null>(null);
  useDragOver(!!dragging, () => setDragging(null));
  const [target, setTarget] = useState<ReleaseView | null>(null);
  const [outcome, setOutcome] = useState<RollbackOutcome | null>(null);
  const [q, setQ] = useState("");
  const box = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (outcome?.moveFocus) box.current?.focus();
  }, [outcome]);
  const releases = d.releases.kind === "ok" ? d.releases.data.releases : [];
  const number = d.releases.kind === "ok" ? d.releases.data.current : null;
  const inUse = releases.find((r) => r.number === number);
  const can = (r: ReleaseView) => mode === "ready" && number !== null && canRollbackTo(r, inUse) && !r.would_lose_records;
  const routes = useMemo(() => {
    const all = d.routes.kind === "ok" ? d.routes.data : [];
    const needle = q.trim().toLowerCase();
    return needle ? all.filter((r) => `${r.method} ${r.path} ${r.name} ${r.backend}`.toLowerCase().includes(needle)) : all;
  }, [d.routes, q]);
  const [older, moreOlder] = useShort(releases.filter((r) => r.number !== number), 3, "次");
  const [someRoutes, moreRoutes] = useShort(routes, 6, "条");
  return (
    <>
      <Head where={p} title="路由和发布" />
      <p>来自现在在用的那一次发布{mode !== "fabric" ? "。改路由要重新发布。" : lane.pool.kind === "ingress" ? "。这个池接上了 API Fabric：交给它的应用，路由在 Fabric 里改；没交的还是手写的。回滚都在 Fabric 里做。" : "，由 API Fabric 发的。改路由和回滚都在 Fabric 里做。"}</p>
      {outcome ? <RollbackOutcomeNotice outcome={outcome} onReload={api.reload} boxRef={box} /> : null}
      <When load={d.releases} what="发布历史" retry={api.reload}>
        {() => (
          <section>
            <h3>现在在用</h3>
            <div className="slot">
              {inUse ? <><strong>#{inUse.number}</strong> <span>{commandText(inUse)}，{ago(inUse.finished_at || inUse.started_at)}生效</span><ReleaseNote release={inUse} className="slot-note" /></> : <span className="muted">还没有生效过的发布</span>}
              {dragging ? <Drop title={`回滚到 #${dragging.number}`} note="先列出会改哪些路由" danger onDrop={() => { setTarget(dragging); setDragging(null); }} /> : null}
            </div>
            <h3>以前的</h3>
            <ul className="insp-list insp-releases">
              {older.map((r) => (
                <li
                  key={r.number}
                  className={can(r) ? "can-drag" : undefined}
                  draggable={can(r) || undefined}
                  onDragStart={(e) => { e.dataTransfer.setData("text/plain", `#${r.number}`); e.dataTransfer.effectAllowed = "move"; window.setTimeout(() => setDragging(r), 0); }}
                  onDragEnd={() => setDragging(null)}
                >
                  <div className="insp-line"><span><strong>#{r.number}</strong> {releaseStateText(r.state)}</span>{can(r) ? <button type="button" className="btn btn-sm" onClick={() => setTarget(r)}>回滚到这一版…<span className="sr-only"> #{r.number}</span></button> : null}</div>
                  <div className="muted">{commandText(r)}，{ago(r.started_at)}</div>
                  <ReleaseNote release={r} />
                </li>
              ))}
            </ul>
            {moreOlder}
            {mode === "ready" || mode === "off" || mode === "unsure" ? (
              <p className="muted">{mode === "ready" ? "把以前的一版拖到「现在在用」，或者点它的按钮，就是回滚。" : mode === "off" ? "这个池的守护程序没有打开回滚，要在服务器上用命令做。" : "读不到 Fabric 的状态，先不给回滚。"}</p>
            ) : null}
          </section>
        )}
      </When>
      {d.releases.kind === "ok" ? (
        <When load={d.routes} what="路由" retry={api.reload}>
          {(all) => (
            <section>
              <h3>在用的 {all.length} 条路由</h3>
              {all.length > 8 ? <input type="search" aria-label="筛选路由" placeholder="方法、路径或后端" value={q} onChange={(e) => setQ(e.target.value)} /> : null}
              <ul className="insp-routes" aria-label="路由">
                {someRoutes.map((r) => (
                  <li key={r.name} title={r.name}><span className="mono">{routeLine(r)}</span><span className="muted">{testText(r.backend, isTestBackend(lane.pool, r.app))}{r.timeout ? `，超时 ${timeoutText(r.timeout)}` : ""}</span></li>
                ))}
              </ul>
              {moreRoutes}
              {routes.length === 0 && all.length > 0 ? <p className="muted">没有符合的路由。</p> : null}
            </section>
          )}
        </When>
      ) : null}
      <a className="btn btn-sm insp-solo" href={hrefOf("pool", { pool: p })}>池的全部细节</a>
      <RollbackDialog
        pool={pool}
        target={target}
        current={number !== null ? { number, release: inUse } : null}
        sub={api.sub}
        onClose={() => setTarget(null)}
        onOutcome={(o) => { setTarget(null); setOutcome(o); if (o.reload) api.reload(); }}
      />
    </>
  );
}

function BackendView({ lane, id, api }: { lane: Lane; id: string; api: BoardApi }) {
  const p = lane.pool.name;
  const b = lane.backends.find((x) => x.id === id);
  const d = api.detail(p);
  const blocks = d.blocks.kind === "ok" ? d.blocks.data.filter((x) => !x.expired && x.backend === id) : [];
  return (
    <>
      <Head where={lane.pool.kind === "ingress" ? `${p} 后面的应用` : `${p} 后面的承运商`} title={id} mark={<span className="badges"><TestMark on={isTestBackend(lane.pool, id)} />{b?.erring ? <Badge tone={b.erring.level === "action" ? "alarm" : "warn"}>{ratioText(b.erring.ratio)} 出错</Badge> : null}</span>} />
      {b?.erring ? <p>最近 15 分钟转给它的请求里 {ratioText(b.erring.ratio)} 出错或超时。请求是放行了的，问题在它那边，不在网关的限制。</p> : null}
      {b ? (
        <dl className="fields">
          <Fact name="请求">{n0(b.requests)}</Fact>
          <Fact name="放行">{n0(b.passed)}</Fact>
          <Fact name="被拦下">{n0(b.denied)}</Fact>
          <Fact name="P95 延迟">{p95Text(b)}</Fact>
          <Fact name="5xx">{n0(b.e5xx)}（{ratioText(b.e5xxRatio)}）</Fact>
        </dl>
      ) : <p className="muted">这段时间没有到它的请求。</p>}
      {blocks.length > 0 ? <section><h3>只在这里封禁的</h3><ul className="insp-list">{blocks.map((x) => <BlockItem key={x.id} b={x} pool={p} api={api} />)}</ul></section> : null}
      <Actions items={api.backendActions(lane, id)} />
      {api.canWrite && lane.pool.kind === "ingress" ? <p className="muted">把一个调用方拖到它上面，就只封这个后端。</p> : null}
    </>
  );
}

// 一层，横着看所有的池
function LayerView({ layer, api }: { layer: (typeof LAYERS)[number]["id"]; api: BoardApi }) {
  const l = LAYERS.find((x) => x.id === layer)!;
  return (
    <>
      <Head where="所有池的" title={l.name} />
      {(["ingress", "egress"] as const).filter((k) => api.lanes.some((x) => x.pool.kind === k)).map((k) => (
        <p key={k}><strong>{k === "ingress" ? "入口" : "出站"}：</strong>{l.about[k]}</p>
      ))}
      {api.lanes.map((lane) => <LayerPool key={lane.pool.name} layer={layer} lane={lane} api={api} />)}
    </>
  );
}
function LayerPool({ layer, lane, api }: { layer: string; lane: Lane; api: BoardApi }) {
  const p = lane.pool.name;
  const d = api.detail(p);
  const pick = (label: string, right: string, s: Sel) => (
    <li key={label}><button type="button" className="insp-pick" onClick={() => api.select(s)}><span className="clip-fill">{label}</span><span>{right}</span></button></li>
  );
  let rows: ReactNode[] = [];
  if (layer === "callers") rows = lane.callers.map((c) => pick(api.nameOf(p, c.id), n0(c.requests), { type: "caller", pool: p, id: c.id }));
  else if (layer === "backends") rows = lane.backends.map((b) => pick(testText(b.id, isTestBackend(lane.pool, b.id)), `P95 ${p95Text(b)}`, { type: "backend", pool: p, id: b.id }));
  else if (layer === "gate") rows = outcomeParts(lane.outcome).map((o) => pick(o.word, n0(o.count), { type: "gate", pool: p }));
  else rows = [pick(lane.pool.keeper.release ? `发布 #${lane.pool.keeper.release.id}` : "不知道在用的发布", d.routes.kind === "ok" ? `${d.routes.data.length} 条路由` : "读不到路由", { type: "routes", pool: p })];
  return (
    <section>
      <h3>{p}</h3>
      {lane.known || layer === "routes" ? (rows.length ? <ul className="insp-list insp-flat">{rows}</ul> : <p className="muted">这段时间没有。</p>) : <p className="muted">{api.waiting ? "正在读流量…" : "没有流量数据。"}</p>}
    </section>
  );
}
