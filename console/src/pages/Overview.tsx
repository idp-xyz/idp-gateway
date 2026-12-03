import { useCallback, useEffect, useState } from "react";
import { getBlocks, getOverview, type Block, type Failure, type Health, type PoolOverview } from "../api";
import { hrefOf } from "../router";
import { Badge, ErrorNotice, Time, ago, fmtTime, formInProgress, type Ctx, type Tone } from "../ui";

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
    <div>
      <div className="row toolbar">
        <span role="status">更新于 {at ? fmtTime(at) : "—"}{paused ? "（正在填写表单，暂停刷新）" : ""}</span>
        <button type="button" onClick={() => void load()}>
          立即刷新
        </button>
        <label className="inline">
          <input type="checkbox" checked={auto} onChange={(e) => setAuto(e.target.checked)} /> 每 30 秒自动刷新
        </label>
      </div>
      <ErrorNotice error={error} />
      {pools && pools.length === 0 ? <p>池清单是空的。</p> : null}
      <div className="cards">{pools?.map((p) => <PoolCard key={p.name} pool={p} old={old[p.name]} />)}</div>
    </div>
  );
}

function PoolCard({ pool, old }: { pool: PoolOverview; old?: Block[] }) {
  const k = pool.keeper;
  const h = HEALTH[k.health] ?? { tone: "unknown" as Tone, text: k.health };
  return (
    <section className="card" aria-labelledby={`pool-${pool.name}`}>
      <h3 id={`pool-${pool.name}`}>
        {pool.name} <small>{pool.kind === "ingress" ? "入口池" : "出站池"}</small>
      </h3>
      <p>
        <Badge tone={h.tone}>{h.text}</Badge>
      </p>
      {pool.keeper_error ? <p className="notice notice-warn">看守：{pool.keeper_error}</p> : null}
      <dl>
        <dt>看守的状态</dt>
        <dd>{k.condition ?? "—"}</dd>
        <dt>最近一次对账</dt>
        <dd>
          {k.reconcile_outcome ?? "—"}
          {k.last_reconcile_at ? (
            <>
              ，<Time iso={k.last_reconcile_at} />（{ago(k.last_reconcile_at)}）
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
              <code>{k.release.id}</code>，快照 <code>{k.release.snapshot.slice(0, 12)}</code>，自 <Time iso={k.release.activated_at} />
            </>
          ) : (
            "无"
          )}
        </dd>
      </dl>

      <h4>证书</h4>
      {pool.certificates_error ? <p className="notice notice-warn">读证书目录失败：{pool.certificates_error}</p> : null}
      {pool.certificates.length === 0 ? (
        <p>没有证书文件。</p>
      ) : (
        <table>
          <thead>
            <tr>
              <th scope="col">文件</th>
              <th scope="col">到期</th>
              <th scope="col">剩余</th>
            </tr>
          </thead>
          <tbody>
            {pool.certificates.map((c) => {
              const tone = c.error ? "unknown" : certTone(c.days_left);
              return (
                <tr key={c.file}>
                  <td title={c.subject}>{c.file}</td>
                  <td>{c.error ? <span className="muted">{c.error}</span> : <Time iso={c.not_after} />}</td>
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
        </table>
      )}

      {pool.kind === "ingress" ? <LimiterPart pool={pool} old={old} /> : null}
    </section>
  );
}

function LimiterPart({ pool, old }: { pool: PoolOverview; old?: Block[] }) {
  const l = pool.limiter;
  if (!l) return <p className="notice notice-warn">没有限流服务的信息。</p>;
  const stale = l.blocks_older_than_7_days ?? 0;
  return (
    <>
      <h4>限流服务</h4>
      {l.reachable === false ? (
        <p className="notice notice-alarm" role="alert">
          <span aria-hidden="true">✕</span> 连不上限流服务{l.error ? `：${l.error}` : ""}
        </p>
      ) : (
        <dl>
          <dt>额度版本</dt>
          <dd>
            <code>{l.limits_version ?? "—"}</code>，{l.rules ?? "?"} 条规则，{l.buckets ?? "?"} 个桶
          </dd>
          <dt>读额度文件</dt>
          <dd>{l.last_load_error ? <Badge tone="alarm">上次读取失败，沿用旧表</Badge> : <Badge tone="ok">正常</Badge>}</dd>
          <dt>封禁</dt>
          <dd>
            <a href={hrefOf("blocks", { pool: pool.name })}>{l.active_blocks ?? "?"} 条生效中</a>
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
          <h5>封了超过 7 天的</h5>
          <table>
            <thead>
              <tr>
                <th scope="col">对象</th>
                <th scope="col">封禁时间</th>
                <th scope="col">理由</th>
              </tr>
            </thead>
            <tbody>
              {old.map((b) => (
                <tr key={b.id}>
                  <td>
                    {b.kind === "subject" ? "调用方" : "租户"} {b.value}
                    {b.backend ? `（${b.backend}）` : ""}
                  </td>
                  <td>
                    <Time iso={b.at} />
                  </td>
                  <td>{b.reason}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </>
      ) : null}
    </>
  );
}
