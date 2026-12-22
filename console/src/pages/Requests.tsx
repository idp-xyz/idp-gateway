// 请求（ADR-0032 决策 6、工作包 2）：打开就查所选池最近的请求，能往前翻，能按结果类别筛，一个框搜；点一行，右边（窄屏时在下面）是这一条经过了什么。
// 入口池与出站池是同一个页面：出站的行里是 gateway-authz 的判定（原来的「出站审计」并进了这里）。
// 条件全在地址里（池、时间范围、结果类别、搜索词、自定义起止，以及旧书签带来的 subject、backend、decision_id、status、page_size）：
// 改条件写一条新的历史（pushParams）并重新查，所以「后退」回到上一个条件；刷新还原；地址被别人改了页面重新挂载（router.ts）。
import { FormEvent, useEffect, useRef, useState } from "react";
import { REQUEST_CLASSES, getRequests, getStats, type Failure, type RequestClass, type RequestRow } from "../api";
import { getSharedPool, pushParams, updateParams } from "../router";
import { idOf, callerCell, listItems, markOf, mergeRows, missingDayText, noLogsAtAll, pick, rowKey, type PoolKind } from "../requestwords";
import { Badge, CopyButton, ErrorNotice, Field, LoadError, Loading, Notice, PoolScope, Segmented, Time, fmtSecond, fromLocalInput, toLocalInput, useNarrow, type Ctx } from "../ui";
import { useCallerNames } from "../names";
import { rowRef } from "../lookup";
import { useActions } from "./limits/actions";
import { RequestDetail } from "./RequestDetail";
import { Elsewhere } from "./requests/Elsewhere";

const MAX_RANGE_MS = 7 * 24 * 3600 * 1000;
const MAX_Q_BYTES = 128;
const PRESETS: { id: string; label: string; ms: number }[] = [
  { id: "15m", label: "15 分钟", ms: 15 * 60 * 1000 },
  { id: "1h", label: "1 小时", ms: 3600 * 1000 },
  { id: "24h", label: "24 小时", ms: 24 * 3600 * 1000 },
];
const CLASS_OPTIONS: { id: RequestClass | ""; label: string }[] = [
  { id: "", label: "全部" },
  { id: "ok", label: "成功" },
  { id: "blocked", label: "被拦下" },
  { id: "upstream_error", label: "后端出错" },
  { id: "unauthenticated", label: "令牌没过" },
  { id: "other", label: "其它" },
];
// 旧书签里的条件：不并进搜索词（搜索是子串匹配，旧的是精确匹配，并进去会查出别的东西），照旧当参数传给后端，页面上写明并能去掉。
const LEGACY_FILTERS = [
  ["subject", "调用方"],
  ["backend", "后端"],
  ["decision_id", "判定编号"],
  ["status", "状态码"],
] as const;

type Cond = {
  pool: string;
  range: string;
  since: string;
  until: string;
  cls: RequestClass | "";
  q: string;
  size: string;
  legacy: Record<string, string>;
};

// 直达一条请求的链接（lookup.ts 的 requestHref）里的起止是带时区的：别的时区的人打开也是同一段。页面上用本地时间。
const toLocal = (v: string) => (/Z$/.test(v) && fromLocalInput(v) ? toLocalInput(fromLocalInput(v)!) : v);

function condOf(params: URLSearchParams): Cond {
  const range = params.get("range") ?? "1h";
  const cls = params.get("class") ?? "";
  const size = params.get("page_size") ?? params.get("limit") ?? "";
  const legacy: Record<string, string> = {};
  for (const [k] of LEGACY_FILTERS) if (params.get(k)) legacy[k] = params.get(k) ?? "";
  return {
    pool: params.get("pool") ?? "",
    range: range === "custom" || PRESETS.some((p) => p.id === range) ? range : "1h",
    since: toLocal(params.get("since") ?? ""),
    until: toLocal(params.get("until") ?? ""),
    cls: (REQUEST_CLASSES as string[]).includes(cls) ? (cls as RequestClass) : "",
    q: params.get("q") ?? "",
    size: /^\d+$/.test(size) && Number(size) >= 1 && Number(size) <= 200 ? size : "",
    legacy,
  };
}

function paramsOf(c: Cond): Record<string, string | undefined> {
  return {
    pool: c.pool,
    range: c.range === "1h" ? undefined : c.range,
    since: c.range === "custom" ? c.since : undefined,
    until: c.range === "custom" ? c.until : undefined,
    class: c.cls || undefined,
    q: c.q || undefined,
    page_size: c.size || undefined,
    ...c.legacy,
  };
}

// 查哪一段：预设是「到现在为止的最近一段」，每次查都按现在算；自定义是填的起止。出错时返回话。
function windowOf(c: Cond): { since: Date; until: Date } | string {
  if (c.range === "custom") {
    const f = fromLocalInput(c.since);
    const t = fromLocalInput(c.until);
    if (!f || !t) return "自定义时间范围要填开始和结束";
    if (t <= f) return "结束时间要晚于开始时间";
    if (t.getTime() - f.getTime() > MAX_RANGE_MS) return "时间范围最多 7 天";
    return { since: f, until: t };
  }
  // 预设的起点取到整分钟（向下）：类别按钮上的条数来自 /v1/stats，它的范围就是向外取整到分钟的，两边范围一样条数才是同一个数。
  const until = new Date();
  const from = until.getTime() - (PRESETS.find((p) => p.id === c.range)?.ms ?? 3600_000);
  return { since: new Date(Math.floor(from / 60_000) * 60_000), until };
}

// 地址里的参数，键排好序、去掉空的：比较两个条件是不是同一个。
const canon = (p: Record<string, string | undefined>) => JSON.stringify(Object.entries(p).filter(([, v]) => v).sort(([a], [b]) => (a < b ? -1 : 1)));

function filtersOf(c: Cond, pool: string): Record<string, string | number | undefined> {
  return { pool, class: c.cls || undefined, q: c.q || undefined, page_size: c.size || undefined, ...c.legacy };
}

const REFRESH_MS = 30_000;
// 开着自动刷新去看了别的页再回来还是开着；重新打开控制台是关的
let autoOn = false;

type Loaded = {
  rows: RequestRow[];
  cursor?: string;
  scanReached: boolean;
  scanLines: number;
  missing: string[];
  since: Date;
  until: Date;
  at: Date;
};

export function Requests({ ctx, params }: { ctx: Ctx; params: URLSearchParams }) {
  const names = useCallerNames();
  // 窄屏两列：时间、调用方、耗时并成请求下面的一行小字，结果不用横着滚就看得见
  const narrow = useNarrow();
  const initial = useRef(condOf(params)).current;
  const kindHint = params.get("kind");
  const [cond, setCond] = useState<Cond>(initial);
  const [draftQ, setDraftQ] = useState(initial.q);
  const [draftSince, setDraftSince] = useState(initial.since);
  const [draftUntil, setDraftUntil] = useState(initial.until);
  const [formError, setFormError] = useState<string | null>(null);
  const [nonce, setNonce] = useState(0);

  const list = ctx.pools ?? [];
  // 池：地址里的；旧的出站审计书签说「第一个出站池」（kind=egress）；再是最近选过的；都不在清单里就用第一个。
  const preferred = cond.pool || (kindHint === "egress" ? list.find((p) => p.kind === "egress")?.name : undefined) || getSharedPool();
  const pool = list.some((p) => p.name === preferred) ? preferred : (list[0]?.name ?? "");
  const poolKind: PoolKind = list.find((p) => p.name === pool)?.kind;

  useEffect(() => {
    const cur = new URLSearchParams(window.location.hash.split("?")[1] ?? "");
    if (pool && (cur.get("pool") !== pool || cur.has("kind"))) updateParams("requests", { pool, kind: undefined });
  }, [pool]);

  const [data, setData] = useState<Loaded | null>(null);
  const [phase, setPhase] = useState<"loading" | "more" | "idle">("loading");
  const [error, setError] = useState<Failure | null>(null);
  const [moreError, setMoreError] = useState<Failure | null>(null);
  const [selected, setSelected] = useState<string | null>(null);
  const seq = useRef(0);
  const focusFrom = useRef<number | null>(null);
  const detailRef = useRef<HTMLElement>(null);
  // 选中的那条写在地址里（row=判定编号）：刷新、后退、发给别人都还是它。wanted 是要在读回来的行里选中的那条
  const wanted = useRef(params.get("row") ?? "");
  const [missingRow, setMissingRow] = useState("");
  // 封禁、额度、停用在这一页就地改；改完重读「现在是什么在拦着它」
  const [gateRev, setGateRev] = useState(0);
  const act = useActions(() => setGateRev((n) => n + 1));

  // 类别按钮上的条数：同一个池、同一段时间，取 /v1/stats 的五类数。有搜索词或旧链接带来的条件时不显示（数的不是同一批）；
  // 日志收集没在跑、或范围里一个格子也没有时也不显示（没有数据）；范围里有没听到的分钟时照样显示：那些分钟里没有行，列表里也没有；范围到现在为止时最近几分钟还会变，写「约」。
  // 取不到不影响列表。
  const [counts, setCounts] = useState<{ n: Record<string, number>; approx: boolean } | null>(null);
  const [countsWhy, setCountsWhy] = useState("");
  // 自动刷新：只在「到现在为止」的范围上有意义；beat 每刷新成一次加一
  const [auto, setAuto] = useState(autoOn);
  const [paused, setPaused] = useState(false);
  const [beat, setBeat] = useState(0);
  const [fresh, setFresh] = useState(0);
  const [stale, setStale] = useState(false);
  // 选中的那条：刷新之后它不在列表里了，右边的详情也不收走
  const [kept, setKept] = useState<RequestRow | null>(null);
  const live = auto && cond.range !== "custom";
  const withCondition = !!cond.q || Object.keys(cond.legacy).length > 0;
  const countsKey = JSON.stringify([pool, cond.range, cond.since, cond.until, withCondition, nonce]);
  const countsFor = useRef("");
  useEffect(() => {
    // 自动刷新的那几次不先清掉，数字原地换
    if (countsFor.current !== countsKey) {
      setCounts(null);
      setCountsWhy("");
    }
    countsFor.current = countsKey;
    if (!pool) return;
    if (withCondition) return setCountsWhy("有搜索词或别的限定条件时，类别按钮上不显示条数");
    const win = windowOf(cond);
    if (typeof win === "string") return;
    let alive = true;
    void getStats({ pool, since: win.since.toISOString(), until: win.until.toISOString() }).then((r) => {
      if (!alive || !r.ok) return;
      const sum = r.data.summary;
      if (!r.data.collection.alive || sum.requests === null || sum.classes === null) {
        return setCountsWhy("日志收集没在跑，或这段时间没有数据时，类别按钮上不显示条数");
      }
      setCounts({ n: { "": sum.requests, ...sum.classes }, approx: sum.changing });
    });
    return () => {
      alive = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [countsKey, beat]);

  const key = JSON.stringify([pool, paramsOf(cond), nonce]);
  useEffect(() => {
    if (!pool) return;
    const mine = ++seq.current;
    setData(null);
    setError(null);
    setMoreError(null);
    setSelected(null);
    setKept(null);
    setFresh(0);
    setStale(false);
    setMissingRow("");
    const win = windowOf(cond);
    if (typeof win === "string") {
      setFormError(win);
      setPhase("idle");
      return;
    }
    setFormError(null);
    setPhase("loading");
    void getRequests({ ...filtersOf(cond, pool), since: win.since.toISOString(), until: win.until.toISOString() }).then((r) => {
      if (mine !== seq.current) return;
      setPhase("idle");
      if (!r.ok) return setError(r);
      setData({ rows: r.data.requests, cursor: r.data.next_cursor, scanReached: r.data.scan_limit_reached, scanLines: r.data.scanned_lines, missing: r.data.missing_days, since: win.since, until: win.until, at: new Date() });
      const hit = wanted.current ? r.data.requests.find((x) => rowRef(x) === wanted.current) : idOf(cond.q) && r.data.requests.length === 1 ? r.data.requests[0] : undefined;
      if (hit) {
        setSelected(rowKey(hit));
        setKept(hit);
      }
      else if (wanted.current && r.data.requests.length > 0) setMissingRow(wanted.current);
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key]);

  // 每 30 秒读一次第一页。正在改条件、开着框、在往前翻、页面在后台时跳过这一次；读不到就留着原来的列表，写明不是最新的。
  const now = useRef({ data, phase });
  now.current = { data, phase };
  const quiet = useRef(() => {});
  quiet.current = () => {
    if (document.hidden || phase !== "idle" || draftQ.trim() !== cond.q || document.querySelector("dialog[open]")) return setPaused(true);
    setPaused(false);
    const win = windowOf(cond);
    if (!pool || typeof win === "string") return;
    const mine = seq.current;
    void getRequests({ ...filtersOf(cond, pool), since: win.since.toISOString(), until: win.until.toISOString() }).then((r) => {
      // 等应答的时候人换了条件，或者点了往前翻：这一次不要了
      if (mine !== seq.current || now.current.phase !== "idle") return;
      setStale(!r.ok);
      if (!r.ok) return;
      const d = now.current.data;
      const m = mergeRows(d?.rows ?? [], r.data.requests, !!r.data.next_cursor);
      const page = { rows: m.rows, since: win.since, until: win.until, at: new Date(), cursor: r.data.next_cursor, scanReached: r.data.scan_limit_reached, scanLines: r.data.scanned_lines, missing: r.data.missing_days };
      setError(null);
      setFresh(d ? m.fresh : 0);
      setData(m.replaced || !d ? page : { ...page, cursor: d.cursor, scanReached: d.scanReached, scanLines: d.scanLines });
      setBeat((n) => n + 1);
    });
  };
  useEffect(() => {
    setPaused(false);
    if (!live) return;
    const t = window.setInterval(() => quiet.current(), REFRESH_MS);
    return () => window.clearInterval(t);
  }, [live, key]);

  // 往前翻：游标接着上一页，条件不变；加载的接在后面（后端保证不丢不重）。
  async function more() {
    if (!data?.cursor || phase !== "idle") return;
    const mine = seq.current;
    setPhase("more");
    setMoreError(null);
    const r = await getRequests({ ...filtersOf(cond, pool), cursor: data.cursor });
    if (mine !== seq.current) return;
    setPhase("idle");
    if (!r.ok) return setMoreError(r);
    focusFrom.current = data.rows.length;
    setData({ ...data, rows: [...data.rows, ...r.data.requests], cursor: r.data.next_cursor, scanReached: r.data.scan_limit_reached, scanLines: r.data.scanned_lines, missing: r.data.missing_days });
  }
  // 接上之后把焦点放到新加载的第一行，键盘和读屏的人不会停在一个消失了的按钮上。
  useEffect(() => {
    if (focusFrom.current === null) return;
    document.querySelector<HTMLElement>(`[data-row-index="${focusFrom.current}"] .req-pick`)?.focus();
    focusFrom.current = null;
  }, [data?.rows.length]);

  // 改条件：和现在的一样就只是重新查；否则写一条新的历史、换条件、重新查。
  function apply(patch: Partial<Cond>) {
    const next: Cond = { ...cond, pool, q: draftQ.trim(), since: draftSince, until: draftUntil, ...patch };
    if (new TextEncoder().encode(next.q).length > MAX_Q_BYTES) return setFormError("搜索词最长 128 个字节（大约 40 个汉字）");
    if (/[\u0000-\u001f\u007f]/.test(next.q)) return setFormError("搜索词里不能有控制字符");
    if (next.range === "custom") {
      const bad = windowOf(next);
      if (typeof bad === "string") return setFormError(bad);
    }
    setFormError(null);
    setDraftQ(next.q);
    const nextParams = paramsOf(next);
    const current = Object.fromEntries(new URLSearchParams(window.location.hash.split("?")[1] ?? ""));
    delete current.row; // 选中了哪一条不算条件
    if (canon(nextParams) === canon(current)) {
      setNonce((n) => n + 1);
      return;
    }
    wanted.current = "";
    pushParams("requests", nextParams);
    setCond(next);
  }

  function pickRange(id: string) {
    if (id === "custom") {
      const now = new Date();
      const until = draftUntil || toLocalInput(now);
      const since = draftSince || toLocalInput(new Date(now.getTime() - 3600_000));
      setDraftUntil(until);
      setDraftSince(since);
      return apply({ range: "custom", since, until });
    }
    apply({ range: id });
  }

  function select(row: RequestRow) {
    const k = rowKey(row);
    const on = selected !== k;
    setSelected(on ? k : null);
    setKept(on ? row : null);
    setMissingRow("");
    wanted.current = on ? rowRef(row) : "";
    updateParams("requests", { row: wanted.current || undefined });
    // 窄屏时详情在列表下面：选中后让它进到视野里（宽屏时它在右边，一直在）
    if (on && !window.matchMedia("(min-width: 90rem)").matches) window.requestAnimationFrame(() => detailRef.current?.scrollIntoView({ block: "nearest" }));
  }

  const selectedRow = selected ? (data?.rows.find((r) => rowKey(r) === selected) ?? kept) : null;
  const id = idOf(cond.q);
  const legacyActive = LEGACY_FILTERS.filter(([k]) => cond.legacy[k]);
  const items = data ? listItems(data.rows, data.missing, !data.cursor) : [];
  const noLogs = data ? data.rows.length === 0 && noLogsAtAll(data.since, data.until, data.missing) : false;
  const unfinished = !!data && data.scanReached && !!data.cursor;

  if (ctx.pools && list.length === 0) return <p className="empty">池清单是空的，没有可查的池。</p>;

  return (
    <div className="stack">
      {act.result}
      {act.dialogs}
      <form
        onSubmit={(e: FormEvent) => {
          e.preventDefault();
          apply({});
        }}
        className="panel"
        aria-label="请求筛选"
      >
        <div className="req-filter">
          <PoolScope pools={list} value={pool} onChange={(v) => apply({ pool: v })} />
          <div className="field req-search">
            <div className="field-head">
              <label className="field-label" htmlFor="req-q">搜索</label>
              <span className="hint" id="req-q-hint">不分大小写，按回车查询</span>
            </div>
            <input
              id="req-q"
              type="search"
              value={draftQ}
              maxLength={128}
              placeholder="调用方、租户、路径、后端、判定编号、账户、操作、trace id"
              aria-describedby="req-q-hint"
              onChange={(e) => setDraftQ(e.target.value)}
            />
          </div>
          <Segmented
            legend="时间范围"
            name="range"
            value={cond.range}
            onChange={pickRange}
            options={[...PRESETS.map((p) => ({ id: p.id, label: p.label })), { id: "custom", label: "自定义" }]}
          />
          <button type="submit" className="btn btn-primary" disabled={!pool}>
            {phase === "loading" ? "查询中…" : "查询"}
          </button>
        </div>
        {cond.range === "custom" ? (
          <div className="form-grid section-gap">
            <Field label="开始（本地时间）">
              <input type="datetime-local" value={draftSince} onChange={(e) => setDraftSince(e.target.value)} required />
            </Field>
            <Field label="结束（本地时间）" hint="最长 7 天">
              <input type="datetime-local" value={draftUntil} onChange={(e) => setDraftUntil(e.target.value)} required />
            </Field>
          </div>
        ) : null}
        {formError ? <div className="section-gap"><ErrorNotice error={formError} /></div> : null}
      </form>

      <div className="chips" role="group" aria-label="结果类别">
        {CLASS_OPTIONS.map((o) => (
          <button key={o.id || "all"} type="button" className="chip" aria-pressed={cond.cls === o.id} aria-describedby={counts ? `chip-count-${o.id || "all"}` : undefined} onClick={() => apply({ cls: o.id })}>
            {o.label}
            {counts ? <span className="chip-count" id={`chip-count-${o.id || "all"}`} aria-hidden="true" data-count={o.id || "all"}>{counts.approx ? "约 " : ""}{(counts.n[o.id] ?? 0).toLocaleString("en-US")}</span> : null}
          </button>
        ))}
      </div>
      {countsWhy ? <p className="muted chips-note" data-counts="hidden">{countsWhy}。</p> : null}

      {legacyActive.length > 0 ? (
        <div className="row">
          <span className="muted">还限定了：</span>
          {legacyActive.map(([k, label]) => (
            <button
              key={k}
              type="button"
              className="btn btn-sm"
              onClick={() => {
                const rest = { ...cond.legacy };
                delete rest[k];
                apply({ legacy: rest });
              }}
            >
              {label} {cond.legacy[k]}（去掉）
            </button>
          ))}
        </div>
      ) : null}

      <LoadError what="请求记录" error={error} onRetry={() => setNonce((n) => n + 1)} />
      {!data && !error && !formError && ((pool && phase === "loading") || (!pool && !ctx.pools && !ctx.poolsError)) ? <Loading label="正在查询" lines={5} /> : null}

      {data ? (
        <>
          <div className="row req-status muted">
            <span role="status">{noLogs ? "这段时间没有日志。" : `新的在前 · 已显示 ${data.rows.length} 条 · 池 ${pool} · 点一行看它经过了什么`}{fresh > 0 ? `。刚才又来了 ${fresh} 条` : ""}{stale ? "。刚才那次自动刷新没有读到，下面不是最新的" : ""}</span>
            {noLogs ? null : <span>查于 <Time iso={data.at.toISOString()} />{live && paused ? "（正在操作，暂停刷新）" : ""}</span>}
            {cond.range === "custom" ? null : (
              <label className="check">
                <input type="checkbox" checked={auto} onChange={(e) => { autoOn = e.target.checked; setAuto(autoOn); }} /> 每 30 秒自动刷新
              </label>
            )}
          </div>
          {data.rows.length === 0 && !unfinished && id ? <Elsewhere key={id} id={id} pools={list} /> : null}
          {missingRow ? (
            <Notice tone="unknown" action={<button type="button" className="btn btn-sm" onClick={() => { const now = new Date(); apply({ q: missingRow, cls: "", legacy: {}, range: "custom", since: toLocalInput(new Date(now.getTime() - MAX_RANGE_MS + 60_000)), until: toLocalInput(new Date(now.getTime() + 60_000)) }); }}>在 7 天里找它</button>}>
              地址里指的那条请求（<span className="mono">{missingRow}</span>）不在下面列出的这些里。
            </Notice>
          ) : null}
          {noLogs ? (
            <div className="panel no-logs">
              <h2>这段时间没有日志</h2>
              <p className="section-gap">日志收集在这段时间停过，或者日志已经过期，所以这段时间的请求查不到。<strong>没有数据不等于没有请求。</strong></p>
              <ul className="check-list section-gap">
                {data.missing.map((d) => <li key={d}>{missingDayText(d)}</li>)}
              </ul>
            </div>
          ) : (
            <div className={selectedRow ? "req-split has-detail" : "req-split"}>
              <div className="stack">
                {data.rows.length === 0 && !unfinished ? (
                  <>
                    <p className="empty">没有符合条件的请求。</p>
                    {!id && (cond.range === "15m" || cond.range === "1h") ? <div className="row"><button type="button" className="btn" onClick={() => apply({ range: "24h" })}>看最近 24 小时的</button></div> : null}
                    {data.missing.map((d) => <Notice key={d} tone="warn">{missingDayText(d)}</Notice>)}
                  </>
                ) : null}
                {data.rows.length > 0 ? (
                  <div className="panel panel-flush table-wrap">
                    <table className={narrow ? "requests is-narrow" : "requests"}>
                      <caption className="sr-only">请求，新的在前</caption>
                      <colgroup>
                        {narrow ? null : <col className="c-time" />}
                        <col className="c-request" />
                        <col className="c-result" />
                        {narrow ? null : <><col className="c-caller" /><col className="c-dur" /></>}
                      </colgroup>
                      <thead>
                        <tr>
                          {narrow ? null : <th scope="col">时间</th>}
                          <th scope="col">请求</th>
                          <th scope="col">结果</th>
                          {narrow ? null : <><th scope="col">调用方</th><th scope="col" className="num">耗时</th></>}
                        </tr>
                      </thead>
                      <tbody>
                        {items.map((it) =>
                          it.kind === "day" ? (
                            <tr key={it.key} className="day-row"><td colSpan={narrow ? 2 : 5}>{it.label}</td></tr>
                          ) : it.kind === "missing" ? (
                            <tr key={it.key} className="missing-row">
                              <td colSpan={narrow ? 2 : 5}><span aria-hidden="true">! </span>{missingDayText(it.day)}</td>
                            </tr>
                          ) : (
                            <Row key={it.key} narrow={narrow} row={it.row} index={it.index} kind={poolKind} selected={selected === rowKey(it.row)} onPick={() => select(it.row)} names={names} />
                          ),
                        )}
                      </tbody>
                    </table>
                  </div>
                ) : null}

                {phase === "more" ? <Loading label="正在加载更早的" lines={2} /> : null}
                <LoadError what="更早的请求" error={moreError} onRetry={() => void more()} />
                {unfinished ? (
                  <Notice
                    tone="warn"
                    action={<button type="button" className="btn btn-sm" disabled={phase !== "idle"} onClick={() => void more()}>继续查</button>}
                  >
                    这一次只查了一部分日志（{data.scanLines.toLocaleString("en-US")} 行），还没查完。
                    {data.rows.length === 0 ? "查过的这一部分里还没找到符合条件的，不代表后面没有。" : ""}
                  </Notice>
                ) : data.cursor ? (
                  <div className="row">
                    <button type="button" className="btn" disabled={phase !== "idle"} onClick={() => void more()}>继续加载更早的</button>
                  </div>
                ) : data.rows.length > 0 ? (
                  <p className="muted">已经到这段时间的开头。</p>
                ) : null}
              </div>
              <RequestDetail ref={detailRef} row={selectedRow} kind={poolKind} pool={pool} canWrite={ctx.canWrite} act={act} rev={gateRev} onReread={() => setGateRev((n) => n + 1)} names={names} onSearch={(q) => apply({ q })} />
            </div>
          )}
        </>
      ) : null}
    </div>
  );
}

function Row({ row, index, kind, selected, onPick, names, narrow }: { narrow: boolean; row: RequestRow; index: number; kind: PoolKind; selected: boolean; onPick: () => void; names: ReturnType<typeof useCallerNames> }) {
  const mark = markOf(row, kind);
  const caller = callerCell(row, kind);
  // 名单里有就写名字，编号放进 title；出站池的是账户，不查
  const named = kind === "ingress" ? names.find(caller.main) : undefined;
  const method = row.gateway?.method;
  const path = row.gateway?.path ?? "";
  const who = named ? named.name : caller.main || "—";
  const took = row.duration_ms !== null && row.duration_ms !== undefined ? `${row.duration_ms.toLocaleString("en-US")} ms` : "—";
  const when = <time dateTime={row.at} title={row.at}>{fmtSecond(row.at)}</time>;
  return (
    <tr className={selected ? "is-selected" : undefined} data-row-index={index}>
      {narrow ? null : <td className="nw">{when}</td>}
      <td>
        <span className="req-cell">
          <button type="button" className="req-pick" aria-pressed={selected} aria-controls={selected ? "request-detail" : undefined} title={path || undefined} onClick={onPick}>
            <span className="mono req-method">{method || "—"}</span>
            {path ? <span className="mono req-path">{path}</span> : <span className="req-path muted">只有判定行{pick(row, "route") ? ` · ${pick(row, "route")}` : ""}</span>}
          </button>
          {path && !narrow ? <CopyButton value={path} label="路径" /> : null}
        </span>
        {narrow ? <span className="cell-sub clip-fill req-more">{when} · {who} · {took}</span> : null}
      </td>
      <td>
        <Badge tone={mark.tone}>{mark.text}</Badge>
        {mark.unlisted ? (
          <span className="cell-sub unlisted-line" title={`对照表里没有这个码：${mark.unlisted}`}>
            <span className="badge tone-warn"><span aria-hidden="true">!</span> 未收录</span>
            <span className="mono clip-fill">{mark.unlisted}</span>
          </span>
        ) : null}
      </td>
      {narrow ? null : <td>
        <span className="clip-fill" title={named ? `${named.name}（编号 ${caller.main}）` : caller.main || undefined}>{who}</span>
        {caller.sub ? <span className="cell-sub clip-fill" title={caller.sub}>{caller.sub}</span> : null}
      </td>}
      {narrow ? null : <td className="num">{took}</td>}
    </tr>
  );
}
