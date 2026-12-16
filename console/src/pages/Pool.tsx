// 池页（ADR-0032 工作包 1 的状态，工作包 5 的路由、发布历史与 Fabric）：用现在读得到的数据。上游好不好的表、版本这一轮没有数据，不显示。
import { useCallback, useEffect, useState } from "react";
import { getOverview, type Failure, type Overview as OverviewData, type PoolOverview } from "../api";
import { hrefOf } from "../router";
import { buildChecks, CHECK_TEXT, CHECK_TONE, certTone } from "../poolinfo";
import { attentionText, CERT_USE, heaviest, poolState, POOL_STATE_TEXT, type PoolState } from "../wording";
import { FabricPanel } from "./pool/Fabric";
import { PoolReleasesPanels } from "./pool/Releases";
import { Badge, LoadError, Loading, PoolSelect, TechDetails, Time, Trunc, ago, usePoolChoice, type Ctx, type Tone } from "../ui";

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
  return (
    <div className="stack">
      <div className="toolbar">
        <div className="form-grid"><PoolSelect pools={pools} value={name} onChange={setName} /></div>
        <button type="button" className="btn" onClick={() => void load()}>
          立即刷新
        </button>
      </div>
      {ctx.pools && pools.length === 0 ? <p className="empty">池清单是空的。</p> : null}
      <LoadError what="池的状态" error={error} onRetry={() => void load()} />
      {!data && !error ? <Loading label="正在读取池的状态" lines={4} /> : null}
      {data && !pool && name ? <p className="empty">总览里没有池 {name}。</p> : null}
      {data && pool ? <PoolStatus pool={pool} data={data} rev={rev} canWrite={ctx.canWrite} sub={ctx.sub} /> : null}
    </div>
  );
}

function PoolStatus({ pool, data, rev, canWrite, sub }: { pool: PoolOverview; data: OverviewData; rev: number; canWrite: boolean; sub: string }) {
  const state = poolState(pool, data.attention);
  const top = heaviest(pool.name, data.attention);
  const checks = buildChecks(pool, data.attention);
  const bad = checks.filter((c) => c.state === "bad").length;
  const unsure = checks.filter((c) => c.state === "unknown").length;
  const headline = top
    ? attentionText(top).title
    : state === "unreadable"
      ? "读不到这个池的看守"
      : state === "ok"
        ? "没有需要处理的事"
        : "看守的状态不是「健康」，见下面的逐项检查";
  const k = pool.keeper;
  return (
    <>
      <section className="panel pool-head" aria-label="现状">
        <Badge tone={STATE_TONE[state]}>{POOL_STATE_TEXT[state]}</Badge>
        <div>
          <div className="attn-title">{headline}</div>
          <div className="muted">
            {pool.kind === "ingress" ? "入口池" : "出站池"}。逐项检查 {checks.length} 项，{bad} 项坏{unsure ? `，${unsure} 项不知道` : ""}。
          </div>
        </div>
        <div className="muted">
          数据读于 <Time iso={data.generated_at} />
          {k.last_look_at ? <>，看守最后一次看是{ago(k.last_look_at)}</> : null}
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
      <div className="pool-grid">
        <Certificates pool={pool} />
        {pool.kind === "ingress" ? <LimiterPanel pool={pool} /> : null}
      </div>
      <PoolReleasesPanels key={`releases-${pool.name}`} pool={pool} rev={rev} canWrite={canWrite} sub={sub} />
      {pool.kind === "egress" ? <FabricPanel key={`fabric-${pool.name}`} pool={pool} rev={rev} /> : null}
      {pool.keeper_error ? <TechDetails>{pool.keeper_error}</TechDetails> : null}
      <details className="tech">
        <summary>原始记录</summary>
        <pre>{JSON.stringify(pool, null, 2)}</pre>
      </details>
    </>
  );
}

function Certificates({ pool }: { pool: PoolOverview }) {
  return (
    <section aria-labelledby="cert-h" className="panel panel-flush">
      <div className="panel-title"><h2 id="cert-h">证书</h2></div>
      {pool.certificates_error ? <p className="panel-note muted">证书目录读不了：{pool.certificates_error}</p> : null}
      {pool.certificates.length === 0 ? (
        <p className="panel-note muted">没有证书文件。</p>
      ) : (
        <div className="table-wrap">
          <table>
            <thead>
              <tr>
                <th scope="col">用来做什么</th>
                <th scope="col">到期</th>
                <th scope="col">还剩</th>
              </tr>
            </thead>
            <tbody>
              {pool.certificates.map((c) => {
                const tone = c.error ? "unknown" : certTone(c.days_left);
                const use = CERT_USE[c.file];
                return (
                  <tr key={c.file}>
                    <td title={c.subject}>
                      {/* 说明是我们自己写的固定短句，不是数据：窄了让它折行，不截断 */}
                      {use ? <span className="cert-use">{use}</span> : <span className="mono">{c.file}</span>}
                      {use ? <span className="cell-sub mono">{c.file}</span> : null}
                    </td>
                    <td>{c.error ? <Trunc value={c.error} size="md" /> : <Time iso={c.not_after} date />}</td>
                    <td>
                      {c.error ? (
                        <Badge tone="unknown">读不出</Badge>
                      ) : (
                        <Badge tone={tone}>{c.days_left !== undefined && c.days_left < 0 ? "已过期" : `${c.days_left ?? "?"} 天`}</Badge>
                      )}
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
    </section>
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
          <dt>规则、桶</dt>
          <dd>{l.rules ?? "?"} 条规则，{l.buckets ?? "?"} 个桶</dd>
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
