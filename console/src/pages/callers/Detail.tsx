// 调用方页右边（窄屏时在下面）的详情：几个数、租户与内部外部、最近出现过的后端（来源是日志，不是授权）、能做的事。
import { useEffect, useState } from "react";
import { getRequests, type Failure } from "../../api";
import type { Block } from "../../api";
import { hrefOf } from "../../router";
import { lookup } from "../../wording";
import { pick } from "../../requestwords";
import type { useCallerNames } from "../../names";
import { Badge, CopyButton, LoadError, Loading, Time } from "../../ui";
import { n0 } from "../overview/traffic";
import { Meter } from "./Meter";
import { fillText, type Closest, type Row } from "./words";

type Backends = { names: string[]; rows: number } | null;

export function CallerDetail({ row, pool, kind, names, block, closest, canWrite, since, onClose }: {
  row: Row;
  pool: string;
  kind: "ingress" | "egress";
  names: ReturnType<typeof useCallerNames>;
  block: Block | undefined;
  closest: Closest | undefined;
  canWrite: boolean;
  since: string;
  onClose: () => void;
}) {
  const n = kind === "ingress" ? names.find(row.id) : undefined;
  const [backends, setBackends] = useState<Backends>(null);
  const [error, setError] = useState<Failure | null>(null);

  // 最近出现过的后端：只有入口池的判定行里有后端；取这个调用方最近的请求，按出现的先后去重。
  useEffect(() => {
    if (kind !== "ingress") return;
    let alive = true;
    void getRequests({ pool, q: row.id, since, page_size: 50 }).then((r) => {
      if (!alive) return;
      if (!r.ok) return setError(r);
      const seen: string[] = [];
      for (const req of r.data.requests) {
        const b = pick(req, "backend");
        if (b && !seen.includes(b)) seen.push(b);
      }
      setBackends({ names: seen, rows: r.data.requests.length });
    });
    return () => {
      alive = false;
    };
  }, [pool, kind, row.id, since]);

  return (
    <aside id="caller-detail" className="panel req-detail" aria-label="调用方详情" tabIndex={0}>
      <div className="req-detail-head">
        {block ? <Badge tone="alarm">封禁中</Badge> : null}
        <button type="button" className="btn btn-sm" onClick={onClose}>收起</button>
      </div>
      <h2 className="req-title">{n ? n.name : <span className="mono">{row.id}</span>}</h2>
      <div className="row">
        <span className="mono id-line" title={row.id}>{row.id}</span>
        <CopyButton value={row.id} label={kind === "egress" ? "账户" : "调用方编号"} />
      </div>
      {kind === "ingress" && !n ? <p className="muted">名单里没有这个编号（没有登记名字）。</p> : null}

      <dl className="fields copy-always">
        <div className="kv-row"><dt>请求</dt><dd>{n0(row.requests)}</dd></div>
        <div className="kv-row"><dt>被拦下</dt><dd>{n0(row.denied)}</dd></div>
        <div className="kv-row"><dt>后端出错</dt><dd>{n0(row.gateway_5xx)}</dd></div>
        {n ? <div className="kv-row"><dt>租户</dt><dd>{n.tenant_name || "—"}</dd></div> : null}
        {n ? <div className="kv-row"><dt>类别</dt><dd>{lookup("caller_kind", n.kind).text}</dd></div> : null}
        {kind === "ingress" && closest ? (
          <div className="kv-row">
            <dt>离限额最近</dt>
            <dd>
              <Meter c={closest} />
              <span className="cell-sub">规则 {closest.rule} · {fillText(closest.bucket.seconds_to_full)}</span>
            </dd>
          </div>
        ) : null}
      </dl>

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
              <p className="muted">这段时间的请求日志里没有看到后端（只有判定行里才有后端）。这不是授权。</p>
            )
          ) : null}
        </section>
      ) : null}

      <div className="row req-actions">
        <a className="btn btn-sm" href={hrefOf("requests", { pool, q: row.id, range: "24h" })}>看它的请求</a>
        {canWrite && kind === "ingress" ? (
          block ? (
            <a className="btn btn-sm" href={hrefOf("limits", { pool, tab: "blocks" })}>到封禁表解封…</a>
          ) : (
            <a className="btn btn-sm" href={hrefOf("limits", { pool, tab: "blocks", kind: "subject", value: row.id })}>封禁此调用方…</a>
          )
        ) : null}
        {block ? <span className="muted">封于 <Time iso={block.at} short />{block.expires_at ? "，到期自动解封" : "，不自动解封"}</span> : null}
      </div>
    </aside>
  );
}
