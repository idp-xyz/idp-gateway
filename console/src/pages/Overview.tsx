import { useCallback, useEffect, useState } from "react";
import { getBlocks, getOverview, type Block, type Failure, type Health, type PoolOverview } from "../api";
import { hrefOf } from "../router";
import { Badge, LoadError, Loading, Notice, TechDetails, Time, Trunc, ago, fmtTime, formInProgress, type Ctx, type Tone } from "../ui";

const REFRESH_MS = 30_000;
const WEEK_MS = 7 * 24 * 3600 * 1000;

const HEALTH: Record<Health, { tone: Tone; text: string }> = {
  healthy: { tone: "ok", text: "健康" },
  unhealthy: { tone: "alarm", text: "不健康" },
  unknown: { tone: "unknown", text: "未知（看守没有给出状态）" },
  stale: { tone: "warn", text: "过期（看守太久没有查看）" },
  unreachable: { tone: "alarm", text: "连不上看守" },
};

// 证书：不足 7 天告警，不足 30 天提醒；已过期按告警。
export function certTone(days: number | undefined): Tone {
  if (days === undefined) return "unknown";
  if (days < 7) return "alarm";
  if (days < 30) return "warn";
  return "ok";
}

export function Overview({ ctx }: { ctx: Ctx }) {
  void ctx;
  const [pools, setPools] = useState<PoolOverview[] | null>(null);
  const [error, setError] = useState<Failure | null>(null);
  const [at, setAt] = useState<string>("");
  const [old, setOld] = useState<Record<string, Block[]>>({});
  const [auto, setAuto] = useState(true);
  const [paused, setPaused] = useState(false);

  const load = useCallback(async () => {
    const r = await getOverview();
    if (!r.ok) {
      setError(r);
      return;
    }
    setError(null);
    setPools(r.data.pools);
    setAt(new Date().toISOString());
    // 超过 7 天的封禁：总览只给个数，名单要读封禁表自己筛。
    const next: Record<string, Block[]> = {};
    await Promise.all(
      r.data.pools
        .filter((p) => p.kind === "ingress" && (p.limiter?.blocks_older_than_7_days ?? 0) > 0)
        .map(async (p) => {
          const b = await getBlocks(p.name);
          if (b.ok) {
            next[p.name] = b.data.blocks.filter((x) => !x.expired && Date.now() - new Date(x.at).getTime() > WEEK_MS);
          }
        }),
    );
    setOld(next);
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  useEffect(() => {
    if (!auto) return;
    const id = window.setInterval(() => {
      // 有表单正在填就跳过这一轮，不然填到一半的内容被刷掉。
      if (formInProgress() || document.hidden) {
        setPaused(true);
        return;
      }
      setPaused(false);
      void load();
    }, REFRESH_MS);
    return () => window.clearInterval(id);
  }, [auto, load]);

  return (
    <div className="stack">
      <div className="toolbar">
        <span role="status">更新于 {at ? fmtTime(at) : "—"}{paused ? "（正在填写表单，暂停刷新）" : ""}</span>
        <button type="button" className="btn" onClick={() => void load()}>
          立即刷新
        </button>
        <label className="check">
          <input type="checkbox" checked={auto} onChange={(e) => setAuto(e.target.checked)} /> 每 30 秒自动刷新
        </label>
      </div>
      <LoadError what="总览" error={error} onRetry={() => void load()} />
      {!pools && !error ? <Loading label="正在读取总览" lines={4} /> : null}
      {pools && pools.length === 0 ? <p className="empty">池清单是空的。</p> : null}
      <div className="cards">{pools?.map((p) => <PoolCard key={p.name} pool={p} old={old[p.name]} />)}</div>
    </div>
  );
}

function PoolCard({ pool, old }: { pool: PoolOverview; old?: Block[] }) {
  const k = pool.keeper;
  const h = HEALTH[k.health] ?? { tone: "unknown" as Tone, text: k.health };
  return (
    <section className="panel" aria-labelledby={`pool-${pool.name}`}>
      <h2 id={`pool-${pool.name}`} className="panel-title">
        {pool.name} <small>{pool.kind === "ingress" ? "入口池" : "出站池"}</small>
      </h2>
      <p className="section-gap">
        <Badge tone={h.tone}>{h.text}</Badge>
      </p>
      {/* 看守读不到：上面的标记已经说了「连不上看守」，这里只收起原始的错误文字，不再说第二遍 */}
      {pool.keeper_error ? <TechDetails>{pool.keeper_error}</TechDetails> : null}
      <dl className="kv section-gap">
        <dt>看守的状态</dt>
        <dd>{k.condition ?? "—"}</dd>
        <dt>最近一次对账</dt>
        <dd>
          {k.reconcile_outcome ?? "—"}
          {k.last_reconcile_at ? (
            <>
              ，<span className="nw"><Time iso={k.last_reconcile_at} /></span> <span className="nw">（{ago(k.last_reconcile_at)}）</span>
            </>
          ) : null}
        </dd>
        <dt>最近一次查看</dt>
        <dd>
          {k.last_look_at ? <Time iso={k.last_look_at} /> : "—"}
          {k.last_look_failed ? <> <Badge tone="alarm">查看失败</Badge></> : null}
        </dd>
        <dt>在用的发布</dt>
        <dd>
          {k.release ? (
            <>
              <code>{k.release.id}</code>，快照 <code>{k.release.snapshot.slice(0, 12)}</code>，自 <span className="nw"><Time iso={k.release.activated_at} /></span>
            </>
          ) : (
            "无"
          )}
        </dd>
      </dl>

      <h3>证书</h3>
      {pool.certificates_error ? <LoadError what="证书目录" error={pool.certificates_error} /> : null}
      {pool.certificates.length === 0 ? (
        <p className="empty">没有证书文件。</p>
      ) : (
        <div className="table-wrap"><table>
          <thead>
            <tr>
              <th scope="col">文件（到期）</th>
              <th scope="col">剩余</th>
            </tr>
          </thead>
          <tbody>
            {pool.certificates.map((c) => {
              const tone = c.error ? "unknown" : certTone(c.days_left);
              return (
                <tr key={c.file}>
                  <td title={c.subject}>
                    {c.file}
                    <span className="cell-sub">{c.error ? <Trunc value={c.error} size="md" /> : <Time iso={c.not_after} />}</span>
                  </td>
                  <td>
                    {c.error ? (
                      <Badge tone="unknown">读不出</Badge>
                    ) : (
                      <Badge tone={tone}>
                        {c.days_left !== undefined && c.days_left < 0 ? "已过期" : `${c.days_left ?? "?"} 天`}
                        {tone === "alarm" ? "（告警）" : tone === "warn" ? "（注意）" : ""}
                      </Badge>
                    )}
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table></div>
      )}

      {pool.kind === "ingress" ? <LimiterPart pool={pool} old={old} /> : null}
    </section>
  );
}

function LimiterPart({ pool, old }: { pool: PoolOverview; old?: Block[] }) {
  const l = pool.limiter;
  if (!l) return <Notice tone="warn">没有限流服务的信息。</Notice>;
  const stale = l.blocks_older_than_7_days ?? 0;
  return (
    <>
      <h3 className="section-gap">限流服务</h3>
      {l.reachable === false ? (
        <LoadError what="限流服务的状态" error={l.error ?? "没有应答"} />
      ) : (
        <dl className="kv">
          <dt>额度版本</dt>
          <dd>
            <code>{l.limits_version ?? "—"}</code>，{l.rules ?? "?"} 条规则，{l.buckets ?? "?"} 个桶
          </dd>
          <dt>读额度文件</dt>
          <dd>{l.last_load_error ? <Badge tone="alarm">上次读取失败，沿用旧表</Badge> : <Badge tone="ok">正常</Badge>}</dd>
          <dt>封禁</dt>
          <dd>
            <a className="link-inline" href={hrefOf("blocks", { pool: pool.name })}>{l.active_blocks ?? "?"} 条生效中</a>
            {stale > 0 ? (
              <>
                {" "}
                <Badge tone="warn">{stale} 条超过 7 天</Badge>
              </>
            ) : null}
          </dd>
        </dl>
      )}
      {l.last_load_error ? <pre>{JSON.stringify(l.last_load_error, null, 2)}</pre> : null}
      {old && old.length > 0 ? (
        <>
          <h3 className="section-gap">封了超过 7 天的</h3>
          <div className="table-wrap"><table>
            <thead>
              <tr>
                <th scope="col">对象（封禁时间）</th>
                <th scope="col">理由</th>
              </tr>
            </thead>
            <tbody>
              {old.map((b) => (
                <tr key={b.id}>
                  <td>
                    {b.kind === "subject" ? "调用方" : "租户"} <Trunc value={b.value} size="sm" copy label="对象" />
                    {b.backend ? `（${b.backend}）` : ""}
                    <span className="cell-sub"><Time iso={b.at} /></span>
                  </td>
                  <td><Trunc value={b.reason} size="md" /></td>
                </tr>
              ))}
            </tbody>
          </table></div>
        </>
      ) : null}
    </>
  );
}
