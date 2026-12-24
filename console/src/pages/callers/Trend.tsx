// 一个调用方的走势（GET /v1/stats 的 callers.items[].trend）：表里一小条，详情里一张带刻度的图。数都是计数文件里有的，按整小时。
// null 是不知道（日志收集没在听，或者那一小时它并进了「其余」），画成一道虚线，不画成 0。
import type { CallerTrend } from "../../api";
import { DataTable, TIME_ORDER, columnsOf } from "../../table/DataTable";
import { PLAIN } from "../../table/useTableState";
import { Time, fmtShort } from "../../ui";
import { granularityText, n0, niceMax, ticksOf } from "../overview/traffic";

export type Step = { at: string; hours: number; requests: number | null; denied: number; errors: number; last: boolean };
// 少于这么多格画出来看不出走势，只说一句话
export const TREND_MIN = 3;

export function stepsOf(trend: CallerTrend | undefined, from: string, stepSeconds: number | null, changing: boolean): Step[] {
  if (!trend || !stepSeconds) return [];
  const start = Date.parse(from);
  return trend.requests.map((n, i) => ({
    at: new Date(start + i * stepSeconds * 1000).toISOString(),
    hours: stepSeconds / 3600,
    requests: n,
    denied: trend.denied[i] ?? 0,
    errors: trend.gateway_5xx[i] ?? 0,
    // 最后一格可能还没过完
    last: changing && i === trend.requests.length - 1,
  }));
}

// 被拦下也可能答 5xx，两样会有重的：高度最多到请求数为止，准确的数在文字里分开写
const troubled = (s: Step) => Math.min(s.requests ?? 0, s.denied + s.errors);
const stepTitle = (s: Step) =>
  `${fmtShort(s.at)} 起 ${s.hours} 小时：${s.requests === null ? "不知道" : `请求 ${n0(s.requests)}，被拦下 ${n0(s.denied)}，出错 ${n0(s.errors)}${s.last ? "（还没过完）" : ""}`}`;

function Bars({ steps, max, height, titles }: { steps: Step[]; max: number; height: number; titles: boolean }) {
  return (
    <>
      {steps.map((s, i) => {
        const x = i * 10 + 1;
        const cls = s.last ? " bar-pending" : "";
        const all = ((s.requests ?? 0) / max) * height;
        const bad = (troubled(s) / max) * height;
        return (
          <g key={s.at}>
            {titles ? <title>{stepTitle(s)}</title> : null}
            {titles ? <rect className="bar-hit" x={i * 10} y={0} width={10} height={height} /> : null}
            {s.requests === null ? <line className="bar-unknown" x1={x} x2={x + 8} y1={height - 0.5} y2={height - 0.5} vectorEffect="non-scaling-stroke" /> : null}
            {s.requests === 0 ? <rect className="bar-zero" x={x} y={height - 0.8} width={8} height={0.8} /> : null}
            {all - bad > 0 ? <rect className={`bar-ok${cls}`} x={x} y={height - all + bad} width={8} height={all - bad} /> : null}
            {bad > 0 ? <rect className={`bar-other${cls}`} x={x} y={height - all} width={8} height={bad} /> : null}
          </g>
        );
      })}
    </>
  );
}

const peakOf = (steps: Step[]) => steps.reduce<Step | null>((a, s) => ((s.requests ?? 0) > (a?.requests ?? 0) ? s : a), null);
function trendText(steps: Step[]): string {
  const peak = peakOf(steps);
  if (!peak) return "这段时间没有请求";
  return `${granularityText(peak.hours * 3600)}的请求数，最多的一段是 ${fmtShort(peak.at)} 起的 ${n0(peak.requests ?? 0)} 个`;
}

// 表里的一小条：每个调用方各按自己的最大值画，看的是起伏，不拿来比谁多
export function Spark({ steps }: { steps: Step[] }) {
  if (steps.length < TREND_MIN) return <span className="muted" title={`不到 ${TREND_MIN} 段，看不出走势；时间选长一点就有`}>—</span>;
  const text = trendText(steps);
  const max = Math.max(1, peakOf(steps)?.requests ?? 1);
  return (
    <svg className="spark" viewBox={`0 0 ${steps.length * 10} 24`} preserveAspectRatio="none" role="img" aria-label={text}>
      <title>{text}</title>
      <Bars steps={steps} max={max} height={24} titles={false} />
    </svg>
  );
}

const col = columnsOf<Step>();
const COLUMNS = col.columns([
  col.display({ id: "at", header: "从", meta: { className: "nw", label: "时间", order: TIME_ORDER }, cell: ({ row }) => <Time iso={row.original.at} short /> }),
  col.display({ id: "requests", header: "请求", meta: { num: true }, cell: ({ row: { original: s } }) => (s.requests === null ? "不知道" : n0(s.requests)) }),
  col.display({ id: "denied", header: "被拦下", meta: { num: true }, cell: ({ row: { original: s } }) => (s.requests === null ? "—" : n0(s.denied)) }),
  col.display({ id: "errors", header: "出错", meta: { num: true }, cell: ({ row: { original: s } }) => (s.requests === null ? "—" : n0(s.errors)) }),
]);

// whose：这是谁的走势；crowd：除了日志收集没在听，还有什么会让一段不知道
export function TrendChart({ steps, whose = "这个调用方", crowd = "那时调用方太多，它并进了「其余」" }: { steps: Step[]; whose?: string; crowd?: string }) {
  const H = 100;
  const max = niceMax(Math.max(1, peakOf(steps)?.requests ?? 1));
  const unknown = steps.filter((s) => s.requests === null).length;
  return (
    <section className="trend" aria-labelledby="trend-h">
      <div className="field-head">
        <h3 id="trend-h">走势</h3>
        {steps.length >= TREND_MIN ? <small className="muted">{granularityText(steps[0].hours * 3600)}一根柱</small> : null}
      </div>
      {steps.length < TREND_MIN ? <p className="muted">按整小时统计，这段时间不到 {TREND_MIN} 段，看不出走势。时间选「24 小时」或更长就有。</p> : (
        <>
          <ul className="legend" aria-label="走势的图例">
            <li><span className="swatch swatch-ok" aria-hidden="true" />请求</li>
            <li><span className="swatch swatch-other" aria-hidden="true" />其中被拦下或出错</li>
          </ul>
          <div className="chart-body">
            <div className="chart-y" aria-hidden="true">{ticksOf(max).map((t) => <span key={t}>{n0(t)}</span>)}</div>
            <svg className="chart-svg" viewBox={`0 0 ${steps.length * 10} ${H}`} preserveAspectRatio="none" role="img" aria-label={`${trendText(steps)}；数字在下面的表格里`}>
              <line className="chart-grid" x1="0" x2={steps.length * 10} y1={H / 2} y2={H / 2} vectorEffect="non-scaling-stroke" />
              <Bars steps={steps} max={max} height={H} titles />
            </svg>
          </div>
          <div className="chart-x" aria-hidden="true"><span>{fmtShort(steps[0].at)}</span><span>{fmtShort(steps[steps.length - 1].at)}</span></div>
          {unknown > 0 ? <p className="muted">虚线的 {unknown} 段不知道有多少：日志收集没有在听，或者{crowd}。</p> : null}
          <details className="tech chart-table">
            <summary>用表格看</summary>
            <DataTable label="走势" caption={`${whose}每一段的请求数`} columns={COLUMNS} data={steps} rowId={(s) => s.at} state={PLAIN} sticky={false} />
          </details>
        </>
      )}
    </section>
  );
}
