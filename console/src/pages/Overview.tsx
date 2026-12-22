import { useCallback, useEffect, useState } from "react";
import { getOverview, type AttentionItem, type Failure, type Overview as OverviewData, type PoolOverview } from "../api";
import { hrefOf, updateParams } from "../router";
import { attentionLink, attentionText, poolState, POOL_STATE_TEXT } from "../wording";
import { Badge, LoadError, Loading, Notice, Segmented, TechDetails, Time, Trunc, ago, fmtTime, formInProgress, isNarrow, type Ctx } from "../ui";
import { certTone, limiterLine } from "../poolinfo";
import { Traffic } from "./overview/Traffic";
import { Backends } from "./overview/Backends";
import { Board } from "./overview/map/Board";
import { STATE_TONE } from "./overview/map/parts";
import { availability, RANGES, rangeOf, type RangeId } from "./overview/traffic";
import { useStats } from "./overview/useStats";
import { VerdictSpace } from "./overview/Verdict";

const REFRESH_MS = 30_000;
// 一开始展开哪几个池要看有没有请求：等流量数字，最多等这么久，到了还没有就先画图
const STATS_WAIT_MS = 1_000;

export function Overview({ ctx, params }: { ctx: Ctx; params: URLSearchParams }) {
  // 图还是表格：写在地址里（view=table）
  const [view, setView] = useState<"map" | "table">(params.get("view") === "table" ? "table" : "map");
  // tick：总览每读成一次加一，图上的封禁、额度、停用跟着重读；manual：人点了「立即刷新」，发布和路由也重读
  const [tick, setTick] = useState(0);
  const [manual, setManual] = useState(0);
  // 流量数字的时间范围写在地址里（range=15m、1h、24h）；流量读不到不影响总览的其余部分。
  const [range, setRange] = useState<RangeId>(rangeOf(params.get("range")));
  // round 每刷新一次加一：流量（所有池的、选中的那个池的）跟着重读
  const [round, setRound] = useState(0);
  const traffic = useStats({ range }, round);
  function pickRange(r: RangeId) {
    setRange(r);
    updateParams("overview", { range: r === "1h" ? undefined : r });
  }
  const [data, setData] = useState<OverviewData | null>(null);
  const [error, setError] = useState<Failure | null>(null);
  const [at, setAt] = useState<string>("");
  const [auto, setAuto] = useState(true);
  const [paused, setPaused] = useState(false);

  const load = useCallback(async () => {
    const r = await getOverview();
    if (!r.ok) {
      setError(r);
      return;
    }
    setError(null);
    setData(r.data);
    setAt(new Date().toISOString());
    setTick((n) => n + 1);
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  // 图画出来之后就不再退回「正在读取」
  const [waited, setWaited] = useState(false);
  useEffect(() => {
    const id = window.setTimeout(() => setWaited(true), STATS_WAIT_MS);
    return () => window.clearTimeout(id);
  }, []);
  const [drawn, setDrawn] = useState(false);
  if (!drawn && data && (traffic.stats || traffic.error || waited)) setDrawn(true);
  const shown = drawn ? data : null;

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
      setRound((n) => n + 1);
    }, REFRESH_MS);
    return () => window.clearInterval(id);
  }, [auto, load]);

  const attention = data?.attention ?? [];
  const pools = data?.pools ?? [];
  // 读不到看守的池：同一件事只说一遍。「需要处理」里已经有「看守读不到」的就不再另说。
  const unreadable = pools.filter((p) => p.keeper.health === "unreachable" && !attention.some((i) => i.pool === p.name && i.kind === "keeper_down"));
  const withErrors = pools.filter((p) => p.keeper_error);

  // 图上没有数字的时候为什么：整句只在下面「流量」里说一遍，这里只指过去
  const usable = traffic.stats ? availability(traffic.stats) : null;
  const missing = traffic.stats ? (usable && !usable.ok ? "没有流量数据，图上只有结构；原因见下面的「流量」。" : "") : traffic.error ? "流量数字没有读到，图上只有结构。" : "";

  return (
    <div className="stack">
      <div className="toolbar overview-bar">
        {shown ? (
          <Segmented legend="看成" name="overview-view" value={view} onChange={(v) => { setView(v); updateParams("overview", { view: v === "table" ? v : undefined }); }} options={[{ id: "map", label: "分层图" }, { id: "table", label: "表格" }]} />
        ) : null}
        {traffic.error?.status === 404 && !traffic.stats ? null : (
          <Segmented legend="时间范围" name="traffic-range" value={range} onChange={pickRange} options={RANGES.map((r) => ({ id: r.id, label: r.label }))} />
        )}
        <span className="refresh">
          <span role="status">更新于 {at ? fmtTime(at) : "—"}{paused ? "（正在填写表单，暂停刷新）" : ""}</span>
          <label className="check">
            <input type="checkbox" checked={auto} onChange={(e) => setAuto(e.target.checked)} /> 每 30 秒自动刷新
          </label>
          <button type="button" className="btn" onClick={() => { setManual((n) => n + 1); void load(); setRound((n) => n + 1); }}>
            立即刷新
          </button>
        </span>
      </div>
      <LoadError what="总览" error={error} onRetry={() => void load()} />
      {!shown && !error ? <><VerdictSpace /><Loading label="正在读取总览" lines={4} /></> : null}
      {shown ? (
        <>
          {unreadable.length > 0 ? (
            <Notice tone="alarm">
              <strong>读不到 {unreadable.map((p) => p.name).join("、")} 的状态。</strong> 控制台连不上{unreadable.length > 1 ? "这些池" : "这个池"}的看守，相应的地方写「读不到」，别的池照常显示。每 30 秒会再试一次。
            </Notice>
          ) : null}
          <Board
            ctx={ctx}
            data={shown}
            stats={traffic.stats}
            statsError={traffic.error}
            staleAt={error ? at : undefined}
            statsMissing={missing}
            view={view}
            tick={tick}
            manual={manual}
            sel={params.get("sel")}
            range={range}
            attentionPanel={<AttentionList items={attention} pools={pools} />}
            table={<><PoolTable pools={pools} attention={attention} generatedAt={shown.generated_at} />{traffic.stats ? <Backends s={traffic.stats} range={range} /> : null}</>}
            traffic={(pool) => <Traffic all={traffic} pool={pool} count={pools.length} range={range} round={round} />}
          />
          {withErrors.length > 0 ? <TechDetails>{withErrors.map((p) => `${p.name}：${p.keeper_error}`).join("\n")}</TechDetails> : null}
        </>
      ) : null}
    </div>
  );
}

function AttentionList({ items, pools }: { items: AttentionItem[]; pools: PoolOverview[] }) {
  const actions = items.filter((i) => i.severity === "action").length;
  const watches = items.length - actions;
  // 窄屏上先列最要紧的 3 项，不把下面的图推到几屏之外
  const [all, setAll] = useState(() => !isNarrow());
  const shown = all ? items : items.slice(0, 3);
  return (
    <section className="panel panel-flush" aria-labelledby="attn-h">
      <div className="panel-title">
        <h2 id="attn-h">需要处理</h2>
        {items.length > 0 ? (
          <small>
            {actions > 0 ? `${actions} 项要处理` : ""}
            {actions > 0 && watches > 0 ? "，" : ""}
            {watches > 0 ? `${watches} 项要留意` : ""}
          </small>
        ) : null}
      </div>
      {items.length === 0 ? (
        <p className="panel-note all-good">
          现在没有需要处理的事。
          <span className="muted">点图上的一样东西，这里换成它的详情和能做的事。</span>
        </p>
      ) : (
        <ul className="attn-list">
          {shown.map((i) => (
            <AttentionRow key={i.pool + i.kind} item={i} inbound={pools.find((p) => p.name === i.pool)?.kind === "ingress"} />
          ))}
        </ul>
      )}
      {shown.length < items.length ? <div className="panel-note"><button type="button" className="btn btn-link" onClick={() => setAll(true)}>还有 {items.length - shown.length} 项</button></div> : null}
    </section>
  );
}

function AttentionRow({ item, inbound }: { item: AttentionItem; inbound: boolean }) {
  const t = attentionText(item);
  const link = attentionLink(item, inbound);
  const action = item.severity === "action";
  return (
    <li className="attn" data-kind={item.kind}>
      <span className="attn-level">
        <Badge tone={action ? "alarm" : "warn"}>{action ? "要处理" : "要留意"}</Badge>
      </span>
      <div className="attn-body">
        <div className="attn-title">{t.title}</div>
        {t.consequence ? <div className="attn-consequence">{t.consequence}</div> : null}
        {t.list ? (
          <ul className="attn-list-items">
            {t.list.map((x) => (
              <li key={x}>{x}</li>
            ))}
          </ul>
        ) : null}
        {t.detail ? <div className="muted attn-detail">{t.detail}</div> : null}
        {item.since ? (
          <div className="muted attn-detail">
            {item.since_is_lower_bound ? "至少从 " : "从 "}
            <Time iso={item.since} /> 起（{ago(item.since)}）
            {item.since_is_lower_bound ? "。控制台手里最早的记录是这个时间，事情可能更早就开始了。" : ""}
          </div>
        ) : null}
      </div>
      <a className="link-inline" href={hrefOf(link.page, link.params)}>
        {link.label}
      </a>
    </li>
  );
}

function PoolTable({ pools, attention, generatedAt }: { pools: PoolOverview[]; attention: AttentionItem[]; generatedAt: string }) {
  if (pools.length === 0) return <p className="empty">池清单是空的。</p>;
  return (
    <section aria-labelledby="pools-h" className="stack">
      <div className="panel-title">
        <h2 id="pools-h">池</h2>
        <small>数据读于 <Time iso={generatedAt} />，到这一刻为止</small>
      </div>
      <div className="panel panel-flush table-wrap">
        <table>
          <caption className="sr-only">每个池一行：状态、在用的发布、最近到期的证书、限流服务</caption>
          <thead>
            <tr>
              <th scope="col">池</th>
              <th scope="col">状态</th>
              <th scope="col">在用的发布</th>
              <th scope="col">最近到期的证书</th>
              <th scope="col">限流服务</th>
            </tr>
          </thead>
          <tbody>
            {pools.map((p) => {
              const state = poolState(p, attention);
              const down = p.keeper.health === "unreachable";
              const rel = p.keeper.release;
              const near = p.nearest_certificate;
              return (
                <tr key={p.name}>
                  <td>
                    <a href={hrefOf("pool", { pool: p.name })}>{p.name}</a>
                    <span className="cell-sub">{p.kind === "ingress" ? "入口池" : "出站池"}</span>
                  </td>
                  <td>
                    <Badge tone={STATE_TONE[state]}>{POOL_STATE_TEXT[state]}</Badge>
                  </td>
                  <td>
                    {down ? (
                      <span className="muted">读不到</span>
                    ) : rel ? (
                      <>
                        <span title={`快照 ${rel.snapshot}`}>#{rel.id}</span>
                        <span className="cell-sub">{ago(rel.activated_at)}生效</span>
                      </>
                    ) : (
                      <span className="muted" title="看守的指标里没有发布这一项">没有记录</span>
                    )}
                  </td>
                  <td>
                    {p.certificates_error ? (
                      <span className="muted">读不到</span>
                    ) : near ? (
                      <>
                        <Badge tone={certTone(near.days_left)}>{near.days_left < 0 ? "已过期" : `${near.days_left} 天`}</Badge>
                        <span className="cell-sub"><Trunc value={near.file} size="md" /></span>
                      </>
                    ) : (
                      "—"
                    )}
                  </td>
                  <td>{p.kind === "ingress" ? <LimiterCell pool={p} /> : <span className="muted">—</span>}</td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
    </section>
  );
}

function LimiterCell({ pool }: { pool: PoolOverview }) {
  const l = pool.limiter;
  if (!l) return <span className="muted">没有信息</span>;
  if (l.reachable === false) return <span className="muted">读不到</span>;
  const line = limiterLine(l);
  return (
    <>
      {line.rules}
      <span className="cell-sub">
        <a className="link-inline" href={hrefOf("limits", { pool: pool.name, tab: "blocks" })}>{line.blocks}</a>
      </span>
    </>
  );
}
