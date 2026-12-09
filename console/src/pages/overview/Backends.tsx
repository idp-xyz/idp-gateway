// 总览的后端表：每个池每个后端一行，请求数、5xx 比例、P95。「没有判定」那一项是没有判定行（没匹配路由的 404、没过令牌的 401）
// 或判定行里没有写后端的请求，不是一个叫这个名字的后端。
import type { StatsReport } from "../../api";
import { hrefOf } from "../../router";
import { availability, n0 } from "./traffic";
import type { RangeId } from "./traffic";

export function Backends({ s, range }: { s: StatsReport; range: RangeId }) {
  // 日志收集没在跑时这些数不是「现在」的数：不列，原因在上面的流量里说过。
  if (!availability(s).ok) return null;
  const poolKind = (name: string) => s.pools.find((p) => p.name === name)?.kind;
  const ratio = (v: number) => (v === 0 ? "0%" : v < 0.001 ? "不到 0.1%" : `${(v * 100).toFixed(v < 0.1 ? 1 : 0)}%`);
  return (
    <section aria-labelledby="backends-h" className="stack">
      <div className="panel-title">
        <h2 id="backends-h">后端</h2>
        <small>入口池是限流判定里的后端，出站池是承运商；5xx 比例是网关答 5xx 的请求占这个后端全部请求的比例</small>
      </div>
      {s.backends.length === 0 ? (
        <p className="empty">这段时间没有请求。</p>
      ) : (
        <div className="panel panel-flush table-wrap">
          <table>
            <caption className="sr-only">每个池每个后端一行</caption>
            <thead>
              <tr>
                <th scope="col">后端</th>
                <th scope="col">池</th>
                <th scope="col" className="num">请求</th>
                <th scope="col" className="num">5xx 比例</th>
                <th scope="col" className="num">P95</th>
              </tr>
            </thead>
            <tbody>
              {s.backends.map((b) => (
                <tr key={b.pool + (b.backend ?? "\0")} data-backend={b.backend ?? ""}>
                  <td>
                    {b.backend === null ? (
                      <>
                        <span>没有判定</span>
                        <span className="cell-sub">没走到判定的请求：没匹配路由的 404、没过令牌的 401，或判定行里没写后端</span>
                      </>
                    ) : poolKind(b.pool) === "ingress" ? (
                      <a href={hrefOf("requests", { pool: b.pool, backend: b.backend, range: range === "1h" ? undefined : range })}>{b.backend}</a>
                    ) : (
                      <span title="出站请求按承运商记，请求页还不能按它筛">{b.backend}</span>
                    )}
                  </td>
                  <td>{b.pool}</td>
                  <td className="num">{n0(b.requests)}</td>
                  <td className="num">{ratio(b.gateway_5xx_ratio)}</td>
                  <td className="num">{b.p95_ms === null ? "—" : b.p95_capped ? "超过 10 秒" : `${n0(Math.round(b.p95_ms))} ms`}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {s.backends_truncated ? <p className="muted">只列了请求最多的 100 行。</p> : null}
    </section>
  );
}
