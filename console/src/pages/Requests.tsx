// 请求（ADR-0032 决策 6、工作包 2）：打开就查所选池最近的请求，能一页一页往前翻，能按结果类别筛，一个框搜；点一行，右边（窄屏时在下面）是这一条经过了什么。
// 入口池与出站池是同一个页面：出站的行里是 gateway-authz 的判定（原来的「出站审计」并进了这里）。
// 条件全在地址里（池、时间范围、结果类别、搜索词、自定义起止，以及旧书签带来的 subject、backend、decision_id、status、page_size）：
// 改条件写一条新的历史（pushParams）并重新查，所以「后退」回到上一个条件；刷新还原；地址被别人改了页面重新挂载（router.ts）。
// 翻页：读口给的是游标，只能往前接着要，所以翻过的页留在手里，往回翻不用再读；第几页也写在地址里，从别的页退回来还是那一页（刷新回到第一页）。
import { useEffect, useMemo, useRef, useState } from "react";
import { REQUEST_CLASSES, getRequests, getStats, type Failure, type RequestClass, type RequestRow } from "../api";
import { getSharedPool, pushParams, updateParams } from "../router";
import { idOf, callerCell, listItems, markOf, missingDayText, noLogsAtAll, pick, rowKey, type ListItem, type PoolKind } from "../requestwords";
import { Badge, Chips, CopyButton, ErrorNotice, Filters, LoadError, Loading, Notice, PoolScope, Time, fmtSecond, toLocalInput, useAtLeast, useNarrow, type Ctx } from "../ui";
import { TRAFFIC_PRESETS, isLive, rangeParams, readRange, windowOf, type Range } from "../range";
import { DataTable, columnsOf, type Column } from "../table/DataTable";
import { Pager } from "../table/Pager";
import { useRange } from "../table/useRange";
import { PAGE_SIZES, PLAIN, type TableState } from "../table/useTableState";
import { useCallerNames } from "../names";
import { rowRef } from "../lookup";
import { useActions } from "./limits/actions";
import { RequestDetail } from "./RequestDetail";
import { Elsewhere } from "./requests/Elsewhere";
import { ExportRequests } from "./requests/ExportRequests";
import { testText } from "../wording";

const MAX_RANGE_MS = 7 * 24 * 3600 * 1000;
const MAX_Q_BYTES = 128;
const DEFAULT_RANGE = "1h";
const DEFAULT_SIZE = 50;
const SIZES = [...PAGE_SIZES, 200];
const CLASS_OPTIONS: { id: RequestClass | ""; label: string }[] = [
  { id: "", label: "全部" },
  { id: "ok", label: "成功" },
  { id: "blocked", label: "被拦下" },
  { id: "upstream_error", label: "后端出错" },
  { id: "unauthenticated", label: "令牌没过" },
  { id: "other", label: "其它" },
];
// 旧书签里的条件，和从接口页带来的那一个接口：不并进搜索词（搜索是子串匹配，这些是精确匹配，并进去会查出别的东西），当参数传给后端，页面上写明并能去掉。
const LEGACY_FILTERS = [
  ["subject", "调用方"],
  ["backend", "后端"],
  ["decision_id", "准入编号"],
  ["status", "状态码"],
  ["route", "接口"],
  ["no_route", "没匹配到路由"],
] as const;

type Cond = {
  pool: string;
  range: Range;
  cls: RequestClass | "";
  q: string;
  size: string;
  legacy: Record<string, string>;
};

function condOf(params: URLSearchParams): Cond {
  const cls = params.get("class") ?? "";
  const size = params.get("page_size") ?? params.get("limit") ?? "";
  const legacy: Record<string, string> = {};
  for (const [k] of LEGACY_FILTERS) if (params.get(k)) legacy[k] = params.get(k) ?? "";
  // 这两个不能一起问；no_route 只有「是」
  if (legacy.route || legacy.no_route !== "true") delete legacy.no_route;
  return {
    pool: params.get("pool") ?? "",
    range: readRange(params, TRAFFIC_PRESETS, DEFAULT_RANGE),
    cls: (REQUEST_CLASSES as string[]).includes(cls) ? (cls as RequestClass) : "",
    q: params.get("q") ?? "",
    size: /^\d+$/.test(size) && Number(size) >= 1 && Number(size) <= 200 ? size : "",
    legacy,
  };
}

function paramsOf(c: Cond): Record<string, string | undefined> {
  return {
    pool: c.pool,
    ...rangeParams(c.range, DEFAULT_RANGE),
    class: c.cls || undefined,
    q: c.q || undefined,
    page_size: c.size || undefined,
    ...c.legacy,
  };
}

// 查哪一段，写成读口要的样子；自定义的没有填全时是 null（表单上会说）。
function askOf(r: Range): { since: Date; until: Date } | null {
  const w = windowOf(r, TRAFFIC_PRESETS);
  return w.since && w.until && w.since < w.until ? { since: w.since, until: w.until } : null;
}

// 地址里的参数，键排好序、去掉空的：比较两个条件是不是同一个。
const canon = (p: Record<string, string | undefined>) => JSON.stringify(Object.entries(p).filter(([, v]) => v).sort(([a], [b]) => (a < b ? -1 : 1)));

function filtersOf(c: Cond, pool: string): Record<string, string | number | undefined> {
  return { pool, class: c.cls || undefined, q: c.q || undefined, page_size: c.size || undefined, ...c.legacy };
}

const REFRESH_MS = 30_000;
// 开着自动刷新去看了别的页再回来还是开着；重新打开控制台是关的
let autoOn = false;

// 一页。cursor 是接着往更早处要用的，没有就是到头了；读口一次读的日志有上限，到了上限这一页可能还没装满。
type Sheet = { rows: RequestRow[]; cursor?: string; scanReached: boolean; scanLines: number };
type Loaded = { sheets: Sheet[]; missing: string[]; since: Date; until: Date; at: Date };
// 离开这一页的时候翻到了哪里：退回来（地址里有 page）照原样摆出来
let left: { key: string; data: Loaded; sheet: number } | null = null;

export function Requests({ ctx, params }: { ctx: Ctx; params: URLSearchParams }) {
  const names = useCallerNames();
  // 窄屏两列：时间、调用方、耗时并成请求下面的一行小字，结果不用横着滚就看得见
  const narrow = useNarrow();
  const initial = useRef(condOf(params)).current;
  const kindHint = params.get("kind");
  const [cond, setCond] = useState<Cond>(initial);
  const [draftQ, setDraftQ] = useState(initial.q);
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
  // 正在看第几页，从 1 起
  const [sheet, setSheet] = useState(1);
  const size = Number(cond.size) || DEFAULT_SIZE;
  const [phase, setPhase] = useState<"loading" | "more" | "idle">("loading");
  const [error, setError] = useState<Failure | null>(null);
  const [moreError, setMoreError] = useState<Failure | null>(null);
  const [selected, setSelected] = useState<string | null>(null);
  const seq = useRef(0);
  const listRef = useRef<HTMLDivElement>(null);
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
  const live = auto && isLive(cond.range);
  const withCondition = !!cond.q || Object.keys(cond.legacy).length > 0;
  const countsKey = JSON.stringify([pool, cond.range, withCondition, nonce]);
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
    const win = askOf(cond.range);
    if (!win) return;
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

  const which = JSON.stringify([pool, paramsOf(cond)]);
  const key = `${which}#${nonce}`;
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
    const win = askOf(cond.range);
    if (!win) {
      setPhase("idle");
      time.commit();
      return;
    }
    setFormError(null);
    const page = Number(new URLSearchParams(window.location.hash.split("?")[1] ?? "").get("page"));
    if (page > 1) {
      const back = left?.key === which && left.sheet === page ? left : null;
      if (back) {
        setData(back.data);
        setSheet(back.sheet);
        const hit = wanted.current ? back.data.sheets[back.sheet - 1].rows.find((x) => rowRef(x) === wanted.current) : undefined;
        if (hit) {
          setSelected(rowKey(hit));
          setKept(hit);
        }
        setPhase("idle");
        return;
      }
      updateParams("requests", { page: undefined });
    }
    setSheet(1);
    setPhase("loading");
    void getRequests({ ...filtersOf(cond, pool), since: win.since.toISOString(), until: win.until.toISOString() }).then((r) => {
      if (mine !== seq.current) return;
      setPhase("idle");
      if (!r.ok) return setError(r);
      setData({ sheets: [{ rows: r.data.requests, cursor: r.data.next_cursor, scanReached: r.data.scan_limit_reached, scanLines: r.data.scanned_lines }], missing: r.data.missing_days, since: win.since, until: win.until, at: new Date() });
      const hit = wanted.current ? r.data.requests.find((x) => rowRef(x) === wanted.current) : idOf(cond.q) && r.data.requests.length === 1 ? r.data.requests[0] : undefined;
      if (hit) {
        setSelected(rowKey(hit));
        setKept(hit);
      }
      else if (wanted.current && r.data.requests.length > 0) setMissingRow(wanted.current);
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key]);
  useEffect(() => {
    if (data) left = { key: which, data, sheet };
    // 只跟着读到的东西走：条件刚换、旧的还没清掉的那一次不记
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [data, sheet]);

  // 每 30 秒读一次第一页。正在改条件、开着框、在看更早的页、页面在后台时跳过这一次；读不到就留着原来的列表，写明不是最新的。
  const now = useRef({ data, phase, sheet });
  now.current = { data, phase, sheet };
  const quiet = useRef(() => {});
  quiet.current = () => {
    if (document.hidden || phase !== "idle" || sheet !== 1 || draftQ.trim() !== cond.q || document.querySelector("dialog[open]")) return setPaused(true);
    setPaused(false);
    const win = askOf(cond.range);
    if (!pool || !win) return;
    const mine = seq.current;
    void getRequests({ ...filtersOf(cond, pool), since: win.since.toISOString(), until: win.until.toISOString() }).then((r) => {
      // 等应答的时候人换了条件，或者点了往前翻：这一次不要了
      if (mine !== seq.current || now.current.phase !== "idle" || now.current.sheet !== 1) return;
      setStale(!r.ok);
      if (!r.ok) return;
      const d = now.current.data;
      const had = new Set(d?.sheets[0].rows.map(rowKey));
      setError(null);
      setFresh(d ? r.data.requests.filter((x) => !had.has(rowKey(x))).length : 0);
      // 第一页换了，手里更早的那几页接不上了：不要了，再翻的时候重新读
      setData({ sheets: [{ rows: r.data.requests, cursor: r.data.next_cursor, scanReached: r.data.scan_limit_reached, scanLines: r.data.scanned_lines }], missing: r.data.missing_days, since: win.since, until: win.until, at: new Date() });
      setBeat((n) => n + 1);
    });
  };
  useEffect(() => {
    setPaused(false);
    if (!live) return;
    const t = window.setInterval(() => quiet.current(), REFRESH_MS);
    return () => window.clearInterval(t);
  }, [live, key]);
  useEffect(() => {
    if (sheet === 1) setPaused(false);
  }, [sheet]);

  function show(n: number) {
    setSheet(n);
    setMoreError(null);
    setFresh(0);
    setSelected(null);
    setKept(null);
    setMissingRow("");
    wanted.current = "";
    updateParams("requests", { page: n > 1 ? String(n) : undefined, row: undefined });
    // 翻页条在下面：翻过去之后从这一页的头开始看
    if (listRef.current && listRef.current.getBoundingClientRect().top < 0) listRef.current.scrollIntoView({ block: "start" });
  }
  // 翻到第 n 页：手里有就直接摆，没有就接着上一页的游标要（条件不变，后端保证不丢不重）。
  async function go(n: number) {
    if (!data || phase !== "idle") return;
    if (n <= data.sheets.length) return show(n);
    const cursor = data.sheets.at(-1)?.cursor;
    if (!cursor) return;
    const mine = seq.current;
    setPhase("more");
    setMoreError(null);
    const r = await getRequests({ ...filtersOf(cond, pool), cursor });
    if (mine !== seq.current) return;
    setPhase("idle");
    if (!r.ok) return setMoreError(r);
    setData({ ...data, sheets: [...data.sheets, { rows: r.data.requests, cursor: r.data.next_cursor, scanReached: r.data.scan_limit_reached, scanLines: r.data.scanned_lines }], missing: r.data.missing_days });
    show(n);
  }
  // 这一页还没装满（日志太多，读口读到上限就停了）：接着读，填在这一页里，只要还差的那几条。
  async function fill() {
    const last = data?.sheets.at(-1);
    if (!data || !last?.cursor || phase !== "idle") return;
    const mine = seq.current;
    setPhase("more");
    setMoreError(null);
    const r = await getRequests({ ...filtersOf(cond, pool), page_size: Math.max(1, size - last.rows.length), cursor: last.cursor });
    if (mine !== seq.current) return;
    setPhase("idle");
    if (!r.ok) return setMoreError(r);
    setData({ ...data, sheets: [...data.sheets.slice(0, -1), { rows: [...last.rows, ...r.data.requests], cursor: r.data.next_cursor, scanReached: r.data.scan_limit_reached, scanLines: last.scanLines + r.data.scanned_lines }], missing: r.data.missing_days });
  }

  // 改条件：和现在的一样就只是重新查；否则写一条新的历史、换条件、重新查。
  function apply(patch: Partial<Cond>) {
    const next: Cond = { ...cond, pool, q: draftQ.trim(), ...patch };
    if (new TextEncoder().encode(next.q).length > MAX_Q_BYTES) return setFormError("搜索词最长 128 个字节（大约 40 个汉字）");
    if (/[\u0000-\u001f\u007f]/.test(next.q)) return setFormError("搜索词里不能有控制字符");
    setFormError(null);
    setDraftQ(next.q);
    const nextParams = paramsOf(next);
    const current = Object.fromEntries(new URLSearchParams(window.location.hash.split("?")[1] ?? ""));
    delete current.row; // 选中了哪一条、在第几页，不算条件
    delete current.page;
    if (canon(nextParams) === canon(current)) {
      updateParams("requests", { page: undefined });
      setNonce((n) => n + 1);
      return;
    }
    wanted.current = "";
    pushParams("requests", nextParams);
    setCond(next);
  }

  const time = useRange({ name: "range", presets: TRAFFIC_PRESETS, value: cond.range, onChange: (range) => apply({ range }), limits: { bounded: true }, own: false });
  // 整张表单一起提交：搜索词和自定义的起止都按现在填的算
  function submit() {
    const range = time.commit();
    if (range) apply({ range });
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
    if (on && !window.matchMedia("(min-width: 80rem)").matches) window.requestAnimationFrame(() => detailRef.current?.scrollIntoView({ block: "nearest" }));
  }

  const page = data?.sheets[sheet - 1];
  const last = data?.sheets.at(-1);
  // 看的是手里最后一页，它后面还有没有
  const atEnd = !!data && sheet === data.sheets.length && !last?.cursor;
  const selectedRow = selected ? (page?.rows.find((r) => rowKey(r) === selected) ?? kept) : null;
  const id = idOf(cond.q);
  const legacyActive = LEGACY_FILTERS.filter(([k]) => cond.legacy[k]);
  const noLogs = data && page ? page.rows.length === 0 && noLogsAtAll(data.since, data.until, data.missing) : false;
  const unfinished = !!page && page.scanReached && !!page.cursor && page.rows.length < size;
  // 分日的小标题、没有日志的那几天：插在哪一行之前；都没有行可插的放在最后。上一页说过的缺口不再说一遍。
  const marks = useMemo(() => {
    const before = new Map<string, Mark[]>();
    let waiting: Mark[] = [];
    const top = sheet > 1 ? data?.sheets[sheet - 2].rows.at(-1)?.at : undefined;
    const missing = (data?.missing ?? []).filter((d) => !top || Date.parse(`${d}T00:00:00Z`) < Date.parse(top));
    for (const it of listItems(page?.rows ?? [], missing, atEnd)) {
      if (it.kind !== "row") waiting.push(it);
      else if (waiting.length > 0) {
        before.set(rowKey(it.row), waiting);
        waiting = [];
      }
    }
    return { before, after: waiting };
  }, [data, page, sheet, atEnd]);

  const wide = useAtLeast(120);
  const huge = useAtLeast(150);
  const nameOf = names.find;
  const testBackends = list.find((p) => p.name === pool)?.test_backends;
  const columns = useMemo(
    () => requestColumns({ narrow, wide, huge, kind: poolKind, testBackends, nameOf, selected, onPick: (row) => pickRow.current(row) }),
    [narrow, wide, huge, poolKind, testBackends, nameOf, selected],
  );
  const pickRow = useRef(select);
  pickRow.current = select;
  // 次序是读口定的（新的在前），不能排；每页几条是查询的条件
  const tableState: TableState = { ...PLAIN, size };
  const from = (data?.sheets.slice(0, sheet - 1).reduce((n, x) => n + x.rows.length, 0) ?? 0) + 1;
  const to = from + (page?.rows.length ?? 0) - 1;
  // 一共几条：翻到头了就是数出来的；没到头用类别按钮上的那个数（没有就不写）
  const total = last && !last.cursor ? data!.sheets.reduce((n, x) => n + x.rows.length, 0) : undefined;
  const about = total === undefined && counts ? Math.max(counts.n[cond.cls] ?? 0, to) : undefined;
  const span = `第 ${from.toLocaleString("en-US")}–${to.toLocaleString("en-US")} 条`;
  const pagerText = total !== undefined ? `${span}，共 ${total.toLocaleString("en-US")} 条` : about !== undefined ? `${span}，共${counts?.approx ? "约" : ""} ${about.toLocaleString("en-US")} 条` : span;

  if (ctx.pools && list.length === 0) return <p className="empty">池清单是空的，没有可查的池。</p>;

  return (
    <div className="stack">
      {act.result}
      {act.dialogs}
      <Filters
        label="请求筛选"
        onSubmit={submit}
        below={<>{time.row}{formError ? <ErrorNotice error={formError} /> : null}</>}
      >
        <PoolScope pools={list} value={pool} onChange={(v) => apply({ pool: v })} />
        <div className="field filters-search">
          <div className="field-head">
            <label className="field-label" htmlFor="req-q">搜索</label>
            <span className="hint" id="req-q-hint">不分大小写，按回车查询</span>
          </div>
          <input
            id="req-q"
            type="search"
            value={draftQ}
            maxLength={128}
            placeholder="调用方、租户、路径、后端、准入编号、账户、操作、trace id"
            aria-describedby="req-q-hint"
            onChange={(e) => setDraftQ(e.target.value)}
          />
        </div>
        {time.picker}
        <button type="submit" className="btn btn-primary" disabled={!pool}>
          {phase === "loading" ? "查询中…" : "查询"}
        </button>
      </Filters>

      <Chips label="结果类别" id="chip" value={cond.cls} approx={counts?.approx} onChange={(cls) => apply({ cls })} options={CLASS_OPTIONS.map((o) => ({ ...o, count: counts ? counts.n[o.id] ?? 0 : undefined }))} />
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
              {k === "no_route" ? label : `${label} ${cond.legacy[k]}`}（去掉）
            </button>
          ))}
        </div>
      ) : null}

      <LoadError what="请求记录" error={error} onRetry={() => setNonce((n) => n + 1)} />
      {!data && !error && !formError && ((pool && phase === "loading") || (!pool && !ctx.pools && !ctx.poolsError)) ? <Loading label="正在查询" lines={5} /> : null}

      {data ? (
        <>
          <div className="row req-status muted">
            <span role="status">{noLogs ? "这段时间没有日志。" : `新的在前 · ${sheet > 1 ? `第 ${sheet} 页，` : ""}已显示 ${page?.rows.length ?? 0} 条 · 池 ${pool} · 点一行看它经过了什么`}{fresh > 0 ? `。刚才又来了 ${fresh} 条` : ""}{stale ? "。刚才那次自动刷新没有读到，下面不是最新的" : ""}</span>
            {noLogs ? null : <span>查于 <Time iso={data.at.toISOString()} />{live && sheet > 1 ? "（在看更早的，回到第 1 页才自动刷新）" : live && paused ? "（正在操作，暂停刷新）" : ""}</span>}
            {!isLive(cond.range) ? null : (
              <label className="check">
                <input type="checkbox" checked={auto} onChange={(e) => { autoOn = e.target.checked; setAuto(autoOn); }} /> 每 30 秒自动刷新
              </label>
            )}
            {noLogs || (atEnd && total === 0) ? null : (
              <ExportRequests
                key={which}
                pool={pool}
                kind={poolKind}
                nameOf={nameOf}
                ask={() => {
                  const win = askOf(cond.range);
                  return win && { ...filtersOf(cond, pool), since: win.since.toISOString(), until: win.until.toISOString() };
                }}
              />
            )}
          </div>
          {page && page.rows.length === 0 && !unfinished && id ? <Elsewhere key={id} id={id} pools={list} /> : null}
          {missingRow ? (
            <Notice tone="unknown" action={<button type="button" className="btn btn-sm" onClick={() => { const now = new Date(); apply({ q: missingRow, cls: "", legacy: {}, range: { id: "custom", from: toLocalInput(new Date(now.getTime() - MAX_RANGE_MS + 60_000)), to: toLocalInput(new Date(now.getTime() + 60_000)) } }); }}>在 7 天里找它</button>}>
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
                {page && page.rows.length === 0 && !unfinished ? (
                  <>
                    <p className="empty">没有符合条件的请求。</p>
                    {!id && (cond.range.id === "15m" || cond.range.id === "1h") ? <div className="row"><button type="button" className="btn" onClick={() => apply({ range: { id: "24h", from: "", to: "" } })}>看最近 24 小时的</button></div> : null}
                    {data.missing.map((d) => <Notice key={d} tone="warn">{missingDayText(d)}</Notice>)}
                  </>
                ) : null}
                {page && page.rows.length > 0 ? (
                  <div className={phase === "more" ? "panel panel-flush is-old" : "panel panel-flush"} aria-busy={phase === "more" || undefined}>
                    <DataTable
                      label="请求"
                      caption="请求，新的在前"
                      className="requests"
                      columns={columns}
                      data={page.rows}
                      rowId={rowKey}
                      state={tableState}
                      rowProps={(row, i) => ({ className: selected === rowKey(row) ? "is-selected" : undefined, "data-row-index": from - 1 + i })}
                      before={(row, _prev, cols) => <MarkRows marks={marks.before.get(rowKey(row))} cols={cols} />}
                      foot={(cols) => <MarkRows marks={marks.after} cols={cols} />}
                      pager={data.sheets.length > 1 || last?.cursor || page.rows.length > SIZES[0] ? (
                        <Pager
                          label="请求"
                          text={pagerText}
                          page={sheet}
                          pages={data.sheets.length}
                          more={!!last?.cursor && !unfinished}
                          busy={phase !== "idle"}
                          size={size}
                          sizes={SIZES}
                          onPage={(n) => void go(n)}
                          onSize={(n) => apply({ size: n === DEFAULT_SIZE ? "" : String(n) })}
                        />
                      ) : null}
                    />
                  </div>
                ) : null}

                {phase === "more" ? <p className="muted" role="status">正在读更早的…</p> : null}
                <LoadError what="更早的请求" error={moreError} onRetry={() => void (unfinished ? fill() : go((data?.sheets.length ?? 0) + 1))} />
                {unfinished && page ? (
                  <Notice
                    tone="warn"
                    action={<button type="button" className="btn btn-sm" disabled={phase !== "idle"} onClick={() => void fill()}>继续查</button>}
                  >
                    这一次只查了一部分日志（{page.scanLines.toLocaleString("en-US")} 行），还没查完。
                    {page.rows.length === 0 ? "查过的这一部分里还没找到符合条件的，不代表后面没有。" : ""}
                  </Notice>
                ) : atEnd && page && page.rows.length > 0 ? (
                  <p className="muted">已经到这段时间的开头。</p>
                ) : null}
              </div>
              <RequestDetail ref={detailRef} row={selectedRow} kind={poolKind} pool={pool} testBackends={testBackends} canWrite={ctx.canWrite} act={act} rev={gateRev} onReread={() => setGateRev((n) => n + 1)} names={names} onSearch={(q) => apply({ q })} />
            </div>
          )}
        </>
      ) : null}
    </div>
  );
}

type Mark = Exclude<ListItem, { kind: "row" }>;
function MarkRows({ marks, cols }: { marks: Mark[] | undefined; cols: number }) {
  return (
    <>
      {marks?.map((m) => m.kind === "day" ? (
        <tr key={m.key} className="day-row"><td colSpan={cols}>{m.label}</td></tr>
      ) : (
        <tr key={m.key} className="missing-row"><td colSpan={cols}><span aria-hidden="true">! </span>{missingDayText(m.day)}</td></tr>
      ))}
    </>
  );
}

const col = columnsOf<RequestRow>();

// 窄屏两列：时间、调用方、耗时并成请求下面的一行小字；很宽的屏上路径用不完：1920 起多给后端（出站是操作）和路由，2400 起再多给判定编号。
function requestColumns({ narrow, wide, huge, kind, testBackends = [], nameOf, selected, onPick }: { narrow: boolean; wide: boolean; huge: boolean; kind: PoolKind; testBackends?: string[]; nameOf: ReturnType<typeof useCallerNames>["find"]; selected: string | null; onPick: (row: RequestRow) => void }): Column<RequestRow>[] {
  const when = (row: RequestRow) => <time dateTime={row.at} title={row.at}>{fmtSecond(row.at)}</time>;
  const took = (row: RequestRow) => (row.duration_ms !== null && row.duration_ms !== undefined ? `${row.duration_ms.toLocaleString("en-US")} ms` : "—");
  // 名单里有就写名字，编号放进 title；出站池的是账户，不查
  const who = (row: RequestRow) => {
    const caller = callerCell(row, kind);
    const named = kind === "ingress" ? nameOf(caller.main) : undefined;
    return { ...caller, named, text: named ? named.name : caller.main || "—" };
  };
  const plain = (id: string, header: string, cls: string, text: (row: RequestRow) => string) =>
    col.display({ id, header, meta: { col: cls }, cell: ({ row: { original: r } }) => <span className="clip-fill" title={text(r) || undefined}>{text(r) || "—"}</span> });
  const request = col.display({
    id: "request",
    header: "请求",
    meta: { col: "c-request" },
    cell: ({ row: { original: row } }) => {
      const on = selected === rowKey(row);
      const method = row.gateway?.method;
      const path = row.gateway?.path ?? "";
      return (
        <>
          <span className="req-cell">
            <button type="button" className="req-pick" aria-pressed={on} aria-controls={on ? "request-detail" : undefined} title={path || undefined} onClick={() => onPick(row)}>
              <span className="mono req-method">{method || "—"}</span>
              {path ? <span className="mono req-path">{path}</span> : <span className="req-path muted">只有准入检查的记录{pick(row, "route") ? ` · ${pick(row, "route")}` : ""}</span>}
            </button>
            {path && !narrow ? <CopyButton value={path} label="路径" /> : null}
          </span>
          {narrow ? <span className="cell-sub clip-fill req-more">{when(row)} · {who(row).text} · {took(row)}</span> : null}
        </>
      );
    },
  });
  const result = col.display({
    id: "result",
    header: "结果",
    meta: { col: "c-result" },
    cell: ({ row: { original: row } }) => {
      const mark = markOf(row, kind);
      return (
        <>
          <Badge tone={mark.tone}>{mark.text}</Badge>
          {mark.unlisted ? (
            <span className="cell-sub unlisted-line" title={`对照表里没有这个码：${mark.unlisted}`}>
              <span className="badge tone-warn"><span aria-hidden="true">!</span> 未收录</span>
              <span className="mono clip-fill">{mark.unlisted}</span>
            </span>
          ) : null}
        </>
      );
    },
  });
  if (narrow) return col.columns([request, result]);
  return col.columns([
    col.display({ id: "at", header: "时间", meta: { col: "c-time", className: "nw" }, cell: ({ row }) => when(row.original) }),
    request,
    result,
    ...(wide ? [
      kind === "egress" ? plain("operation", "操作", "c-backend", (r) => pick(r, "operation_id")) : plain("backend", "后端", "c-backend", (r) => testText(pick(r, "backend"), testBackends.includes(pick(r, "backend")))),
      plain("route", "路由", "c-route", (r) => pick(r, "route")),
    ] : []),
    ...(huge ? [col.display({
      id: "decision",
      header: "准入编号",
      meta: { col: "c-decision" },
      cell: ({ row: { original: r } }) => {
        const id = pick(r, "decision_id");
        return id ? <span className="req-cell"><span className="mono clip-fill" title={id}>{id}</span><CopyButton value={id} label="准入编号" /></span> : "—";
      },
    })] : []),
    col.display({
      id: "caller",
      header: kind === "egress" ? "账户" : "调用方",
      meta: { col: "c-caller" },
      cell: ({ row: { original: row } }) => {
        const c = who(row);
        // 操作已经自成一列时，账户下面不再写一遍
        const sub = wide && kind === "egress" ? "" : c.sub;
        return (
          <>
            <span className="clip-fill" title={c.named ? `${c.named.name}（编号 ${c.main}）` : c.main || undefined}>{c.text}</span>
            {sub ? <span className="cell-sub clip-fill" title={sub}>{sub}</span> : null}
          </>
        );
      },
    }),
    col.display({ id: "took", header: "耗时", meta: { col: "c-dur", num: true }, cell: ({ row }) => took(row.original) }),
  ]);
}
