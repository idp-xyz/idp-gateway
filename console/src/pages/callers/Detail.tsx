// 调用方页右边（窄屏时在下面）的详情：几个数、租户与内部外部、最近出现过的后端（来源是日志，不是授权）、能做的事。
import { useEffect, useState } from "react";
import { getRequests, type Failure } from "../../api";
import type { Block } from "../../api";
import { hrefOf } from "../../router";
import { MAX_DAYS } from "../../range";
import { lookup } from "../../wording";
import { pick } from "../../requestwords";
import type { useCallerNames } from "../../names";
import { Badge, CopyButton, LoadError, Loading, Person, Time, until } from "../../ui";
import type { Actions } from "../limits/actions";
import type { Row as Stopped } from "../limits/EgressTab";
import { reachOf } from "../access/model";
import { ruleName, useGrantTable } from "../access/who";
import { n0, share } from "../overview/traffic";
import { Meter } from "./Meter";
import { TrendChart, type Step } from "./Trend";
import { fillText } from "./usage";
import type { Closest, Row } from "./words";

type Backends = { names: string[]; rows: number; tenant: string } | null;

export function CallerDetail({ row, pool, kind, names, block, closest, stopped, steps, canWrite, act, range, since, until: to, onClose }: {
  row: Row;
  pool: string;
  kind: "ingress" | "egress";
  names: ReturnType<typeof useCallerNames>;
  block: Block | undefined;
  closest: Closest | undefined;
  // 出站的账户被停用了
  stopped: Stopped | undefined;
  // 走势，一段一格
  steps: Step[];
  canWrite: boolean;
  act: Actions;
  // 页面上选的时间范围：「看它的请求」看的是同一段
  range: Record<string, string | undefined>;
  since: string;
  until: string;
  onClose: () => void;
}) {
  const n = kind === "ingress" ? names.find(row.id) : undefined;
  const [backends, setBackends] = useState<Backends>(null);
  const [error, setError] = useState<Failure | null>(null);
  const [grants] = useGrantTable(pool, kind === "ingress");

  // 最近出现过的后端：只有入口池的判定行里有后端；取这个调用方最近的请求，按出现的先后去重。
  useEffect(() => {
    if (kind !== "ingress") return;
    let alive = true;
    // 统计按整小时，7 天的那一段两头取整之后可能超过读口的 7 天：起点往后挪到放得下
    const from = new Date(Math.max(Date.parse(since), Math.min(Date.parse(to), Date.now()) - MAX_DAYS * 86400_000 + 60_000)).toISOString();
    void getRequests({ pool, q: row.id, since: from, until: to, page_size: 50 }).then((r) => {
      if (!alive) return;
      if (!r.ok) return setError(r);
      const seen: string[] = [];
      for (const req of r.data.requests) {
        const b = pick(req, "backend");
        if (b && !seen.includes(b)) seen.push(b);
      }
      setBackends({ names: seen, rows: r.data.requests.length, tenant: r.data.requests.map((req) => pick(req, "tenant")).find(Boolean) ?? "" });
    });
    return () => {
      alive = false;
    };
  }, [pool, kind, row.id, since, to]);

  // 公司的那一项要先知道它是哪家公司的，那是从它的请求里看出来的
  const reach = grants.kind === "ok" && (backends || error) ? reachOf(grants.data.entries, { subject: row.id, tenant: backends?.tenant }) : null;

  const copyId = <CopyButton value={row.id} label={kind === "egress" ? "账户" : "调用方编号"} />;
  return (
    <aside id="caller-detail" className="panel req-detail" aria-label="调用方详情" tabIndex={0}>
      <div className="req-detail-head">
        {block ? <Badge tone="alarm">{block.backend ? `只封后端 ${block.backend}` : "封禁中"}</Badge> : null}
        {stopped ? <Badge tone="alarm">已停用</Badge> : null}
        <button type="button" className="btn btn-sm" onClick={onClose}>收起</button>
      </div>
      {/* 没有名字时标题就是编号，不在下面再写一遍 */}
      <h2 className={`req-title${n ? "" : " id-title copy-always"}`}>{n ? n.name : <><span className="mono">{row.id}</span> {copyId}</>}</h2>
      {n ? <div className="row copy-always"><span className="mono id-line" title={row.id}>{row.id}</span>{copyId}</div> : null}
      {kind === "ingress" && !n ? <p className="muted">名单里没有这个编号（没有登记名字）。</p> : null}

      <dl className="fields copy-always">
        <div className="kv-row"><dt>请求</dt><dd>{n0(row.requests)}</dd></div>
        <div className="kv-row"><dt>被拦下</dt><dd>{n0(row.denied)}<span className="cell-sub">占 {share(row.denied, row.requests)}</span></dd></div>
        <div className="kv-row"><dt>出错</dt><dd>{n0(row.gateway_5xx)}<span className="cell-sub">占 {share(row.gateway_5xx, row.requests)}，网关答 5xx 的</span></dd></div>
        {n ? <div className="kv-row"><dt>租户</dt><dd>{n.tenant_name || "—"}</dd></div> : null}
        {n ? <div className="kv-row"><dt>类别</dt><dd>{lookup("caller_kind", n.kind).text}</dd></div> : null}
        {kind === "ingress" && closest ? (
          <div className="kv-row">
            <dt>额度用量</dt>
            <dd>
              <Meter c={closest} />
              <span className="cell-sub">规则 {closest.rule} · {fillText(closest.bucket.seconds_to_full)}</span>
            </dd>
          </div>
        ) : null}
        {reach ? (
          <div className="kv-row">
            <dt>能调的接口</dt>
            <dd>
              {reach.map((g) => (
                <span key={g.backend} className="reach-line">{g.backend} 只开 {n0(Object.values(g.routes).reduce((sum, m) => sum + m.length, 0))} 个<span className="cell-sub">按{ruleName(g, (t) => t.value, row.id)}</span></span>
              ))}
              {reach.length ? "别的应用没有限制" : "没有限制，开放的都能调"}
            </dd>
          </div>
        ) : null}
        {block ? (
          <>
            <div className="kv-row"><dt>封禁理由</dt><dd>{block.reason || "（没有写）"}<span className="cell-sub"><Person id={block.by} /> 在 <Time iso={block.at} short /> 封的</span></dd></div>
            <div className="kv-row"><dt>到期</dt><dd>{block.expires_at ? `${until(block.expires_at)}自动解封` : "不自动解封"}</dd></div>
          </>
        ) : null}
        {stopped ? <div className="kv-row"><dt>停用理由</dt><dd>{stopped.reason || "（没有写）"}<span className="cell-sub"><Person id={stopped.by} /> 在 <Time iso={stopped.at} short /> 停的</span></dd></div> : null}
      </dl>

      <TrendChart steps={steps} />

      {kind === "ingress" ? (
        <section aria-labelledby="caller-backends-h">
          <h3 id="caller-backends-h">最近出现过的后端</h3>
          {!backends && !error ? <Loading label="正在读取最近的请求" lines={1} /> : null}
          <LoadError what="最近的请求" error={error} />
          {backends ? (
            backends.names.length > 0 ? (
              <>
                <ul className="check-list">
                  {backends.names.map((b) => <li key={b}>{b}</li>)}
                </ul>
                <p className="muted">取自最近的 {backends.rows} 条请求日志，只说明它调过这些后端，不是授权。</p>
              </>
            ) : (
              <p className="muted">这段时间的请求日志里没有看到后端。这不是授权。</p>
            )
          ) : null}
        </section>
      ) : null}

      <div className="row req-actions">
        {kind === "ingress" ? <a className="btn btn-sm" href={hrefOf("trouble", { pool, who: row.id })}>查它为什么调不通</a> : null}
        {reach ? <a className="btn btn-sm" href={hrefOf("access", { pool, app: reach.find((g) => g.value === row.id)?.backend ?? reach[0]?.backend, kind: "subject", who: row.id })}>{canWrite ? "改它能调的接口" : "看它能调的接口"}</a> : null}
        <a className="btn btn-sm" href={hrefOf("requests", { pool, q: row.id, ...range })}>看它的请求</a>
        <a className="btn btn-sm" href={hrefOf("overview", { sel: `caller:${pool}:${row.id}` })}>在图上看</a>
        {canWrite && kind === "ingress" ? (
          <>
            {block ? <button type="button" className="btn btn-sm" onClick={() => act.start({ type: "unblock", pool, block })}>解封…</button> : null}
            {!block || block.backend ? <button type="button" className="btn btn-sm" onClick={() => act.start({ type: "block", target: { pool, id: row.id, name: n?.name ?? row.id, backend: "", backends: backends?.names ?? [], recent: row.requests } })}>封禁此调用方…</button> : null}
            <button type="button" className="btn btn-sm" onClick={() => act.start({ type: "limit", target: { pool, id: row.id, name: n?.name ?? row.id } })}>单独限额…</button>
          </>
        ) : null}
        {canWrite && kind === "egress" ? (
          stopped ? <button type="button" className="btn btn-sm" onClick={() => act.start({ type: "restore", pool, row: stopped })}>恢复这个账户…</button> : <button type="button" className="btn btn-sm" onClick={() => act.start({ type: "stop", pool, kind: "account", name: row.id })}>停用这个账户…</button>
        ) : null}
      </div>
    </aside>
  );
}
