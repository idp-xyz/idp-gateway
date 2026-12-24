// 池页（ADR-0032 工作包 1 的状态，工作包 5 的路由、发布历史与 Fabric）：用现在读得到的数据。上游好不好的表、版本这一轮没有数据，不显示。
import { ATTENTION_HELP } from "../helpmap";
import { HowTo, Term } from "../helpui";
import { useCallback, useEffect, useRef, useState } from "react";
import { getOverview, type Failure, type Overview as OverviewData, type PoolOverview } from "../api";
import { hrefOf, updateParams } from "../router";
import { DataTable, columnsOf } from "../table/DataTable";
import { clearTable, useTableState, type Sorts } from "../table/useTableState";
import { buildChecks, CHECK_TEXT, CHECK_TONE, certTone } from "../poolinfo";
import { attentionLink, attentionText, CERT_USE, heaviest, poolState, POOL_STATE_TEXT, type PoolState } from "../wording";
import { FabricPanel } from "./pool/Fabric";
import { PoolReleasesPanels } from "./pool/Releases";
import { Badge, LoadError, Loading, PoolScope, TechDetails, Time, Trunc, ago, usePoolChoice, type Ctx, type Tone } from "../ui";

// 换了池：上一个池的筛选、排序、页码不带过去
const CLEAR = { q: undefined, state: undefined, range: undefined, since: undefined, until: undefined, routes_q: undefined, ...clearTable(), ...clearTable("routes_"), ...clearTable("cert_"), ...clearTable("fabric_") };
const STATE_TONE: Record<PoolState, Tone> = { ok: "ok", watch: "warn", action: "alarm", unreadable: "unknown" };

export function Pool({ ctx, params }: { ctx: Ctx; params: URLSearchParams }) {
  const [pools, name, setName] = usePoolChoice(ctx.pools, "any", params, "pool");
  const [data, setData] = useState<OverviewData | null>(null);
  const [error, setError] = useState<Failure | null>(null);
  // 每读一次总览加一：路由、发布历史、Fabric 这几块跟着再读（「立即刷新」是整页刷新）
  const [rev, setRev] = useState(0);

  const load = useCallback(async () => {
    const r = await getOverview();
    if (r.ok) {
      setError(null);
      setData(r.data);
      setRev((n) => n + 1);
    } else {
      setError(r);
    }
  }, []);
  useEffect(() => {
    void load();
  }, [load]);

  const pool = data?.pools.find((p) => p.name === name);
  // 从别的页直接到发布历史（at=history）：第一次读到之后滚过去；它上面的几块都是和总览一起到的，不会再把它推走
  const at = useRef(params.get("at"));
  useEffect(() => {
    if (!pool || !at.current) return;
    document.querySelector(`[data-block="${at.current === "history" ? "history" : "routes"}"]`)?.scrollIntoView();
    at.current = null;
  }, [pool]);
  return (
    <div className="stack">
      <div className="toolbar">
        <PoolScope pools={pools} value={name} onChange={(v) => { updateParams("pool", CLEAR); setName(v); }} />
        <button type="button" className="btn" onClick={() => void load()}>
          立即刷新
        </button>
        {name ? <a className="link-inline" href={hrefOf("overview", { sel: `pool:${name}` })}>在图上看</a> : null}
        {name ? <a className="link-inline" href={hrefOf("requests", { pool: name })}>看它的请求</a> : null}
        {name ? <a className="link-inline" href={hrefOf("changes", { pool: name })}>看它的修改记录</a> : null}
      </div>
      {ctx.pools && pools.length === 0 ? <p className="empty">池清单是空的。</p> : null}
      <LoadError what="池的状态" error={error} onRetry={() => void load()} />
      {!data && !error ? <Loading label="正在读取池的状态" lines={4} /> : null}
      {data && !pool && name ? <p className="empty">总览里没有池 {name}。</p> : null}
      {data && pool ? <PoolStatus pool={pool} data={data} params={params} rev={rev} canWrite={ctx.canWrite} sub={ctx.sub} /> : null}
    </div>
  );
}

function PoolStatus({ pool, params, data, rev, canWrite, sub }: { pool: PoolOverview; params: URLSearchParams; data: OverviewData; rev: number; canWrite: boolean; sub: string }) {
  const state = poolState(pool, data.attention);
  const top = heaviest(pool.name, data.attention);
  const checks = buildChecks(pool, data.attention);
  const bad = checks.filter((c) => c.state === "bad").length;
  const unsure = checks.filter((c) => c.state === "unknown").length;
  const headline = top
    ? attentionText(top).title
    : state === "unreadable"
      ? "读不到这个池的守护程序"
      : state === "ok"
        ? "没有需要处理的事"
        : "守护程序的状态不正常，见下面的逐项检查";
  // 去处就是这一页的不再给链接
  const target = top ? attentionLink(top, pool.kind === "ingress") : null;
  const link = target && target.page !== "pool" ? target : null;
  const k = pool.keeper;
  // 有证书快到期、过期或读不出时证书排到前面；都好就在最下面
  const expiring = !!pool.certificates_error || pool.certificates.some((c) => c.error || certTone(c.days_left) !== "ok");
  const boxes = (
    <div className="pool-grid">
      <Certificates key={pool.name} pool={pool} params={params} expiring={expiring} />
      {pool.kind === "ingress" ? (
        <div className="stack">
          <LimiterPanel pool={pool} />
          {pool.certificates.length > 0 ? (
            <section className="panel panel-flush" aria-labelledby="renew-h">
              <div className="panel-title"><h2 id="renew-h">证书怎么续</h2></div>
              <Renew pool={pool} expiring={expiring} />
            </section>
          ) : null}
        </div>
      ) : null}
    </div>
  );
  return (
    <>
      <section className="panel pool-head" aria-label="现状">
        <Badge tone={STATE_TONE[state]}>{POOL_STATE_TEXT[state]}</Badge>
        <div>
          <div className="attn-title">{headline}{link ? <> <a className="link-inline" href={hrefOf(link.page, link.params)}>{link.label}</a></> : null}{top ? <> <HowTo to={ATTENTION_HELP[top.kind]} about={headline} /></> : null}</div>
          <div className="muted">
            <Term name={pool.kind === "ingress" ? "入口池" : "出站池"} />。逐项检查 {checks.length} 项，{bad} 项坏{unsure ? `，${unsure} 项不知道` : ""}。
          </div>
        </div>
        <div className="muted">
          数据读于 <Time iso={data.generated_at} />
          {k.last_look_at ? <>，<Term name="守护程序" />最后一次检查是 {ago(k.last_look_at)}</> : null}
        </div>
      </section>

      <section aria-labelledby="chk-h" className="panel panel-flush">
        <div className="panel-title"><h2 id="chk-h">逐项检查</h2></div>
        <ul className="checks">
          {checks.map((c) => (
            <li key={c.id} className="check-row" data-check={c.id} data-state={c.state}>
              <span className="check-mark"><Badge tone={CHECK_TONE[c.state]}>{CHECK_TEXT[c.state]}</Badge></span>
              <span className="check-name">{c.name}</span>
              <span className="check-text" title={c.raw}>{c.text}</span>
            </li>
          ))}
        </ul>
      </section>
      {expiring ? boxes : null}
      <PoolReleasesPanels key={`releases-${pool.name}`} pool={pool} params={params} rev={rev} canWrite={canWrite} sub={sub} />
      <FabricPanel key={`fabric-${pool.name}`} pool={pool} params={params} rev={rev} />
      {expiring ? null : boxes}
      {pool.keeper_error ? <TechDetails>{pool.keeper_error}</TechDetails> : null}
      <details className="tech">
        <summary>原始记录</summary>
        <pre>{JSON.stringify(pool, null, 2)}</pre>
      </details>
    </>
  );
}

type Certificate = PoolOverview["certificates"][number];
const CERT_SORTS: Sorts = { use: "up", left: "up" };
const certCol = columnsOf<Certificate>();
const CERT_COLUMNS = certCol.columns([
  certCol.accessor((c) => CERT_USE[c.file] ?? c.file, {
    id: "use",
    header: "用来做什么",
    cell: ({ row: { original: c } }) => {
      const use = CERT_USE[c.file];
      return (
        <span title={c.subject}>
          {/* 说明是我们自己写的固定短句，不是数据：窄了让它折行，不截断 */}
          {use ? <span className="cert-use">{use}</span> : <span className="mono">{c.file}</span>}
          {use ? <span className="cell-sub mono">{c.file}</span> : null}
        </span>
      );
    },
  }),
  certCol.display({ id: "until", header: "到期", meta: { className: "nw" }, cell: ({ row: { original: c } }) => (c.error ? <Trunc value={c.error} size="md" /> : <Time iso={c.not_after} date />) }),
  // 读不出的也要人去看：和最急的排在一起
  certCol.accessor((c) => (c.error ? -Infinity : c.days_left), {
    id: "left",
    header: "还剩",
    cell: ({ row: { original: c } }) => (c.error ? <Badge tone="unknown">读不出</Badge> : <Badge tone={certTone(c.days_left)}>{c.days_left !== undefined && c.days_left < 0 ? "已过期" : `${c.days_left ?? "?"} 天`}</Badge>),
  }),
]);

function Certificates({ pool, params, expiring }: { pool: PoolOverview; params: URLSearchParams; expiring: boolean }) {
  // 快到期的在前
  const state = useTableState({ page: "pool", params, sorts: CERT_SORTS, by: "left", prefix: "cert_" });
  return (
    <section aria-labelledby="cert-h" className="panel panel-flush">
      <div className="panel-title"><h2 id="cert-h">证书</h2></div>
      {pool.certificates_error ? <p className="panel-note muted">证书目录读不了：{pool.certificates_error}</p> : null}
      {pool.certificates.length === 0 ? (
        <p className="panel-note muted">没有证书文件。</p>
      ) : (
        <DataTable label="证书" columns={CERT_COLUMNS} data={pool.certificates} rowId={(c) => c.file} state={state} sticky={false} />
      )}
      {pool.kind === "ingress" ? null : <Renew pool={pool} expiring={expiring} />}
    </section>
  );
}

// 证书怎么续。入口池放在右边限流服务的下面（证书表比它高，下面不空一块），出站池就在证书表下面。
function Renew({ pool, expiring }: { pool: PoolOverview; expiring: boolean }) {
  if (pool.certificates.length === 0) return null;
  return (
    <div className="panel-note muted" data-block="renew">
      <p>证书没有东西会自动去续，控制台也续不了，要在服务器上重签。</p>
      {expiring ? (
        <details className="how">
          <summary>怎么重签</summary>
          <ol className="how-to">
            <li>停守护程序：<span className="mono">systemctl stop &lt;池名&gt;-keep.service</span>。它开着时下一步会拒绝。</li>
            <li>跑 <span className="mono">install.sh &lt;site.env&gt; certs-renew</span>：不到 30 天到期的一起重签，留下旧的一份，再把用到它们的容器一个一个重启，最后重启网关，并核对对外出示的已经是新的。中途断了，重跑会接着做完。</li>
            <li>再启动守护程序：<span className="mono">systemctl start &lt;池名&gt;-keep.service</span>。</li>
          </ol>
          <p>容器重启时经过它的请求会失败，三种池的演练里，一次续期加起来都不到 3 秒。要换回旧的，用 <span className="mono">certs-restore</span> 加上一步说的那个目录。</p>
          <p><span className="mono">ca.crt</span> 和 <span className="mono">ops-ca.crt</span> 不在里面：换了它们，下面签的证书要全部重做。</p>
          <p><strong>这套步骤在开发机上完整演练过，还没有在真机上做过。</strong></p>
        </details>
      ) : null}
    </div>
  );
}

function LimiterPanel({ pool }: { pool: PoolOverview }) {
  const l = pool.limiter;
  return (
    <section aria-labelledby="lim-h" className="panel">
      <h2 id="lim-h">限流服务</h2>
      {!l ? (
        <p className="muted">总览里没有这个池限流服务的信息。</p>
      ) : l.reachable === false ? (
        <LoadError what="限流服务的状态" error={l.error ?? "没有应答"} />
      ) : (
        <dl className="kv">
          <dt>额度版本</dt>
          <dd><code>{l.limits_version ?? "—"}</code></dd>
          <dt>规则</dt>
          <dd>{l.rules ?? "?"} 条，正在分别计数的有 {l.buckets ?? "?"} 个</dd>
          <dt>封禁</dt>
          <dd>
            <a className="link-inline" href={hrefOf("limits", { pool: pool.name, tab: "blocks" })}>{l.active_blocks ?? "?"} 条生效中</a>
            {(l.blocks_older_than_7_days ?? 0) > 0 ? <> <Badge tone="warn">{l.blocks_older_than_7_days} 条超过 7 天</Badge></> : null}
          </dd>
          <dt>读额度文件</dt>
          <dd>{l.last_load_error ? <Badge tone="alarm">上次读取失败，沿用旧表</Badge> : <Badge tone="ok">正常</Badge>}</dd>
        </dl>
      )}
      {l?.last_load_error ? <pre>{JSON.stringify(l.last_load_error, null, 2)}</pre> : null}
    </section>
  );
}
