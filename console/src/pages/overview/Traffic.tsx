// 总览上的流量数字（ADR-0032 工作包 3 的页面）：时间范围、四个数、每分钟请求量的图、调用最多的调用方。
// 数据来自 GET /v1/stats（gateway-logd 落盘的计数）：没有数据时写「没有数据」和原因，不写 0；真的 0 就是 0。
import { useId } from "react";
import type { Failure, StatsReport } from "../../api";
import { hrefOf } from "../../router";
import { useCallerNames } from "../../names";
import { Loading, LoadError, Notice, Segmented, Time, fmtClock, fmtShort } from "../../ui";
import { RANGES, availability, barTitle, barsOf, blockedLine, dataUntil, gapRuns, granularityText, n0, niceMax, pct, ticksOf, type Bar, type RangeId } from "./traffic";

export type TrafficState = { stats: StatsReport | null; error: Failure | null };

export function Traffic({ state, range, onRange, onRetry }: { state: TrafficState; range: RangeId; onRange: (r: RangeId) => void; onRetry: () => void }) {
  const { stats, error } = state;
  // 控制台没有配流量读口（404）：一句话，不是出错。
  if (error && error.status === 404 && !stats) {
    return (
      <section className="panel" aria-labelledby="traffic-h">
        <h2 id="traffic-h">流量</h2>
        <p className="muted" data-state="not-configured">这个控制台没有配置流量数字（没有接日志收集的目录），所以这里没有流量。</p>
      </section>
    );
  }
  return (
    <section className="stack" aria-labelledby="traffic-h">
      <div className="panel-title traffic-head">
        <h2 id="traffic-h">流量</h2>
        <Segmented legend="时间范围" name="traffic-range" value={range} onChange={onRange} options={RANGES.map((r) => ({ id: r.id, label: r.label }))} />
      </div>
      {error && !stats ? <LoadError what="流量数字" error={error} onRetry={onRetry} /> : null}
      {error && stats ? <p className="muted" role="status">流量数字这一次没刷新成功，下面是上一次读到的。<button type="button" className="btn btn-link" onClick={onRetry}>重试</button></p> : null}
      {!stats && !error ? <Loading label="正在读取流量数字" lines={3} /> : null}
      {stats ? <Body s={stats} /> : null}
    </section>
  );
}

function Body({ s }: { s: StatsReport }) {
  const avail = availability(s);
  const until = dataUntil(s);
  const bars = barsOf(s);
  const missingMinutes = Math.round(bars.filter((b) => b.gap).reduce((a, b) => a + b.seconds, 0) / 60);
  const partial = missingMinutes > 0 && avail.ok;
  return (
    <>
      {!avail.ok ? (
        <Notice tone="warn">
          <strong>没有数据。</strong> {avail.reason}。下面的数字不是 0，是不知道。
        </Notice>
      ) : null}
      <Kpis s={s} avail={avail.ok} reason={avail.ok ? "" : avail.reason} until={until} />
      {partial ? (
        <p className="muted" role="status">
          这段时间里有 {n0(missingMinutes)} 分钟日志收集没有在听（图里的缺口），数字只含有数据的分钟。
        </p>
      ) : null}
      <div className="traffic-split">
        <Chart s={s} bars={bars} />
        <Callers s={s} />
      </div>
    </>
  );
}

function Kpis({ s, avail, reason, until }: { s: StatsReport; avail: boolean; reason: string; until: string | null }) {
  const sum = s.summary;
  const note = (
    <span className="kpi-until">
      {until ? <>数据到 {fmtClock(until)}</> : "没有记录的时刻"}
      {avail && sum.changing ? "，最近几分钟还会变" : ""}
    </span>
  );
  const blocked = sum.classes ? sum.classes.blocked + sum.classes.unauthenticated : 0;
  const forwardedNone = sum.forwarded === 0;
  const p95 = sum.latency.p95_ms;
  const tile = (id: string, label: string, value: string | null, sub: string, hint?: string) => (
    <div className="kpi" data-kpi={id}>
      <div className="kpi-label">{label}</div>
      {value === null ? (
        <div className="kpi-value kpi-nodata" title={reason}>没有数据</div>
      ) : (
        <div className="kpi-value">{value}</div>
      )}
      <div className="kpi-sub">{value === null ? "原因见上面的说明" : sub}</div>
      {hint && value !== null ? <div className="kpi-sub">{hint}</div> : null}
      <div className="kpi-note">{note}</div>
    </div>
  );
  const reqs = avail ? (sum.requests as number) : null;
  const ok = sum.classes?.ok ?? 0;
  return (
    <div className="kpis" role="group" aria-label="流量的四个数">
      {tile("requests", "请求数", reqs === null ? null : n0(reqs), reqs === 0 ? "这段时间确实没有请求" : "包括被拦下的")}
      {tile("success", "成功的比例", reqs === null ? null : pct(ok, reqs), "按 HTTP 状态算：200 到 399 且没被拦下")}
      {tile(
        "p95",
        "P95 延迟",
        reqs === null ? null : forwardedNone || p95 === null ? "—" : sum.latency.p95_capped ? "超过 10 秒" : `${n0(Math.round(p95))} ms`,
        forwardedNone || p95 === null ? "没有转给后端的请求" : `只算转给后端的请求${sum.latency.p50_ms !== null ? `；P50 ${n0(Math.round(sum.latency.p50_ms))} ms` : ""}`,
      )}
      {tile("blocked", "被拦下的", reqs === null ? null : n0(blocked), blocked === 0 ? "没有被拦下的请求" : blockedLine(s) || "限流、封禁、授权拒绝、令牌没过")}
    </div>
  );
}

function Chart({ s, bars }: { s: StatsReport; bars: Bar[] }) {
  const patternId = useId().replace(/:/g, "");
  const n = bars.length;
  const max = niceMax(Math.max(1, ...bars.map((b) => (b.requests ?? 0))));
  const H = 100;
  const gaps = gapRuns(bars);
  const anyData = bars.some((b) => b.requests !== null);
  const label = `${granularityText(s.granularity_seconds)}的请求量柱状图，共 ${n} 根柱${gaps.length ? `，其中有 ${gaps.length} 段没有数据` : ""}；数字在下面的表格里`;
  const ticks = ticksOf(max);
  const times = n > 0 ? [0, 1, 2, 3].map((k) => bars[Math.min(n - 1, Math.round(((n - 1) * k) / 3))]) : [];
  return (
    <section className="panel chart" aria-labelledby="chart-h">
      <div className="panel-title">
        <h3 id="chart-h">请求量</h3>
        <small>{granularityText(s.granularity_seconds)}一根柱</small>
      </div>
      <ul className="legend" aria-label="图例">
        <li><span className="swatch swatch-ok" aria-hidden="true" />成功</li>
        <li><span className="swatch swatch-other" aria-hidden="true" />其余（被拦下或出错）</li>
        <li><span className="swatch swatch-pending" aria-hidden="true" />浅色带虚线：还没定下来，会变</li>
        <li><span className="swatch swatch-gap" aria-hidden="true" />斜线：没有数据（日志收集没在听）</li>
      </ul>
      <div className="chart-body">
        <div className="chart-y" aria-hidden="true">
          {ticks.map((t) => <span key={t}>{n0(Math.round(t))}</span>)}
        </div>
        <svg className="chart-svg" viewBox={`0 0 ${Math.max(1, n) * 10} ${H}`} preserveAspectRatio="none" role="img" aria-label={label}>
          <defs>
            <pattern id={patternId} width="6" height="6" patternUnits="userSpaceOnUse" patternTransform="rotate(45)">
              <line className="gap-hatch" x1="0" y1="0" x2="0" y2="6" />
            </pattern>
          </defs>
          <line className="chart-grid" x1="0" x2={n * 10} y1={H / 2} y2={H / 2} vectorEffect="non-scaling-stroke" />
          {bars.map((b, i) => {
            const x = i * 10 + 1;
            const key = b.at;
            if (b.gap) {
              return (
                <g key={key}>
                  <title>{barTitle(b)}</title>
                  <rect className="bar-gap" x={x - 1} y={0} width={10} height={H} fill={`url(#${patternId})`} />
                </g>
              );
            }
            if (b.requests === null) return <g key={key}><title>{barTitle(b)}</title></g>;
            const okH = (b.ok / max) * H;
            const otherH = (b.other / max) * H;
            const cls = b.settled ? "" : " bar-pending";
            return (
              <g key={key}>
                <title>{barTitle(b)}</title>
                {b.requests === 0 ? <rect className="bar-zero" x={x} y={H - 0.8} width={8} height={0.8} /> : null}
                {b.ok > 0 ? <rect className={`bar-ok${cls}`} x={x} y={H - okH} width={8} height={okH} /> : null}
                {b.other > 0 ? <rect className={`bar-other${cls}`} x={x} y={H - okH - otherH} width={8} height={otherH} /> : null}
              </g>
            );
          })}
        </svg>
      </div>
      <div className="chart-x" aria-hidden="true">
        {times.map((b, i) => <span key={i}>{fmtClock(b.at)}</span>)}
      </div>
      {gaps.length > 0 ? (
        <ul className="chart-gaps" aria-label="没有数据的时间段">
          {gaps.map((g) => (
            <li key={g.from}>没有数据：{fmtShort(g.from)} 到 {fmtShort(g.to)}（日志收集没在听，不是 0）</li>
          ))}
        </ul>
      ) : null}
      {!anyData ? <p className="muted">这段时间一个点也没有数据。</p> : null}
      <details className="tech chart-table">
        <summary>看成表格</summary>
        <div className="table-wrap chart-table-wrap">
          <table>
            <caption className="sr-only">{granularityText(s.granularity_seconds)}的请求量</caption>
            <thead>
              <tr>
                <th scope="col">从</th>
                <th scope="col" className="num">请求</th>
                <th scope="col" className="num">成功</th>
                <th scope="col" className="num">其余</th>
                <th scope="col">说明</th>
              </tr>
            </thead>
            <tbody>
              {bars.map((b) => (
                <tr key={b.at}>
                  <td className="nw"><Time iso={b.at} short /></td>
                  <td className="num">{b.requests === null ? "没有数据" : n0(b.requests)}</td>
                  <td className="num">{b.requests === null ? "—" : n0(b.ok)}</td>
                  <td className="num">{b.requests === null ? "—" : n0(b.other)}</td>
                  <td>{b.gap ? "日志收集没在听" : b.justNow ? "刚过去，还没有算出来" : [b.settled ? "" : "还会变", b.partial ? "没有听满" : ""].filter(Boolean).join("，")}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </details>
    </section>
  );
}

function Callers({ s }: { s: StatsReport }) {
  const c = s.callers;
  const down = !availability(s).ok;
  const items = down ? [] : c.items.slice(0, 5);
  const route = (pool: string, id: string) => hrefOf("requests", { pool, q: id });
  // 名字只对入口池的调用方（subject）有：出站池的是账户，不在名单里
  const names = useCallerNames();
  const kindOf = (pool: string) => s.pools.find((p) => p.name === pool)?.kind;
  const nameOf = (i: { pool: string; id: string | null }) => (kindOf(i.pool) === "ingress" ? names.find(i.id) : undefined);
  return (
    <section className="panel panel-flush" aria-labelledby="callers-h">
      <div className="panel-title">
        <h3 id="callers-h">调用最多的调用方</h3>
        <small>按整小时统计</small>
      </div>
      {items.length === 0 ? (
        <p className="panel-note muted">{down || s.summary.requests === null ? "没有数据。" : "这段时间没有调用方。"}</p>
      ) : (
        <div className="table-wrap">
          <table>
            <caption className="sr-only">调用最多的前五个调用方</caption>
            <thead>
              <tr>
                <th scope="col">调用方</th>
                <th scope="col" className="num">请求</th>
                <th scope="col" className="num">被拦下</th>
              </tr>
            </thead>
            <tbody>
              {items.map((i) => (
                <tr key={i.pool + (i.id ?? "")}>
                  <td>
                    {i.id === null ? (
                      <span title="令牌里没有调用方，或判定行里没有账户">没有调用方</span>
                    ) : (
                      <a href={route(i.pool, i.id)} className="clip-fill caller-link" title={nameOf(i) ? `在请求页查 ${nameOf(i)!.name}（编号 ${i.id}）` : `在请求页查 ${i.id}`}>{nameOf(i)?.name ?? i.id}</a>
                    )}
                    <span className="cell-sub">{i.pool}{nameOf(i) ? <> · 编号 <span className="trunc trunc-sm" title={i.id ?? undefined}>{i.id}</span></> : ""}{i.subject && i.subject !== i.id ? ` · 发起：${i.subject}` : ""}</span>
                  </td>
                  <td className="num">{n0(i.requests)}</td>
                  <td className="num">{n0(i.denied)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      <div className="panel-note callers-foot muted">
        {!down && c.other && c.other.requests > 0 ? <p>其余调用方共 {n0(c.other.requests)} 个请求（被拦下 {n0(c.other.denied)}）：每小时超过上限的部分并在一起，累计 {n0(c.other.merged_callers)} 个。</p> : null}
        {!down && (c.truncated || c.items.length > 5) ? <p>另有调用方没有列出。</p> : null}
        <p>名字来自调用方名单，名单里没有的显示编号（去「调用方」页看名单的状态）。{c.changing ? "最近一个小时还没过完，会变。" : ""}</p>
      </div>
    </section>
  );
}
