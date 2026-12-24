// 修改记录：谁、什么时候、把什么从什么改成了什么（ADR-0032 决策 12）。用 /v1/changes 的 events；records 页面不用。
// 池与时间段是请求的参数，这一段里的全部读回来（一次 500 条，接着在后面读完）；种类、结果、谁、找什么在读到的里面筛，所以条数是准的。
// 按时间排时按本地日期分组。条件、排序、页码都写进地址。
// 「看正文」是查看、不是改动，量又大，不算在「所有改动」里，单独一个种类。
import { useCallback, useEffect, useMemo, useState } from "react";
import { getChanges, type ChangeEvent, type ChangesResult, type Failure } from "../api";
import { csvName, csvTime, timeHead } from "../csv";
import { useCallerNames, usePeople } from "../names";
import { ANY, RECORD_PRESETS, rangeParams, readRange, windowOf, type Range } from "../range";
import { hrefOf, updateParams, useParam } from "../router";
import { DataTable, TIME_ORDER, columnsOf } from "../table/DataTable";
import { useRange } from "../table/useRange";
import { useTableState, type Sorts } from "../table/useTableState";
import { CHANGE_KINDS, changeKind, describeEvent, eventObject, lookup, type ChangeKind } from "../wording";
import { Badge, Chips, CopyButton, ExportButton, Field, Filters, LoadError, Loading, NoMatch, Notice, Person, PoolSelect, SearchBox, Time, type Ctx, type Tone } from "../ui";
import { dayKey, dayLabel } from "../time";

const RESULT_TONE: Record<string, Tone> = { ok: "ok", refused: "warn", failed: "alarm", forbidden: "unknown", unknown: "unknown" };
type KindFilter = "all" | ChangeKind;
const KIND_OPTIONS: { id: KindFilter; label: string }[] = [{ id: "all", label: "所有改动" }, ...CHANGE_KINDS];
const inKind = (e: ChangeEvent, k: KindFilter) => (k === "all" ? changeKind(e.operation) !== "reveal" : changeKind(e.operation) === k);
// 一次读几条；读口一次最多就是这么多
const CHUNK = 500;
const SORTS: Sorts = { at: "down", who: "up", pool: "up" };
// 旧链接里的「最近几天」
const OLD_DAYS: Record<string, string> = { "1": "24h", "7": "7d", "30": "30d" };

type Read = { events: ChangeEvent[]; total: number; unavailable: string[]; cut: NonNullable<ChangesResult["cut_short"]>; done: boolean };
const col = columnsOf<ChangeEvent>();

// 一段时间里的全部：先给第一批，后面的接着读；读到一半断了，读到的留着。
function useEvents(pool: string, range: Range) {
  const [read, setRead] = useState<Read | null>(null);
  const [error, setError] = useState<Failure | null>(null);
  const [nonce, setNonce] = useState(0);
  const key = JSON.stringify([pool, range]);
  useEffect(() => {
    let alive = true;
    setRead(null);
    setError(null);
    void (async () => {
      const w = windowOf(range, RECORD_PRESETS);
      const ask = { pool, since: w.since?.toISOString(), limit: CHUNK };
      const first = await getChanges({ ...ask, until: range.id === "custom" ? w.until?.toISOString() : undefined });
      if (!alive) return;
      if (!first.ok) return setError(first);
      let events = first.data.events;
      const rest = { total: first.data.total, unavailable: first.data.unavailable ?? [], cut: first.data.cut_short ?? [] };
      const done = () => events.length >= rest.total;
      setRead({ ...rest, events, done: done() });
      while (!done()) {
        // 上界用第一次应答里的：读的时候又来了新的，后面的不会被挤动
        const r = await getChanges({ ...ask, until: first.data.until, offset: events.length });
        if (!alive) return;
        if (!r.ok) return setError(r);
        if (r.data.events.length === 0) break;
        events = [...events, ...r.data.events];
        setRead({ ...rest, events, done: done() });
      }
      setRead({ ...rest, events, done: true });
    })();
    return () => {
      alive = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key, nonce]);
  return { read, error, retry: useCallback(() => setNonce((n) => n + 1), []) };
}

export function Changes({ ctx, params }: { ctx: Ctx; params: URLSearchParams }) {
  const names = useCallerNames();
  const { whoIs } = usePeople();
  const [pool, setPool] = useParam("changes", params, "pool");
  const [rawKind, setKind] = useParam("changes", params, "kind", "all");
  const kind = KIND_OPTIONS.find((o) => o.id === rawKind)?.id ?? "all";
  const [who, setWho] = useParam("changes", params, "who");
  const [result, setResult] = useParam("changes", params, "result");
  const [q, setQ] = useParam("changes", params, "q");
  const [range, setRange] = useState<Range>(() => {
    const old = OLD_DAYS[params.get("days") ?? ""];
    return old ? { id: old, from: "", to: "" } : readRange(params, RECORD_PRESETS, ANY.id);
  });
  const pickRange = (r: Range) => {
    setRange(r);
    updateParams("changes", rangeParams(r, ANY.id));
  };
  useEffect(() => {
    // 旧链接换成新的写法
    if (params.has("days") || params.has("limit")) updateParams("changes", { days: undefined, limit: undefined, ...rangeParams(range, ANY.id) });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);
  const time = useRange({ name: "change-range", presets: RECORD_PRESETS, value: range, onChange: pickRange, limits: { bounded: false } });

  const { read, error, retry } = useEvents(pool, range);
  const events = read?.events;
  const nameOf = useCallback((id: string) => names.find(id)?.name ?? id, [names.find]);
  const [open, setOpen] = useState<ReadonlySet<ChangeEvent>>(new Set());

  const people = useMemo(() => [...new Set([...(events ?? []).map((e) => e.sub), ...(who ? [who] : [])])].sort((a, b) => whoIs(a).localeCompare(whoIs(b), "zh-Hans")), [events, who, whoIs]);
  const results = useMemo(() => [...new Set([...(events ?? []).map((e) => e.result as string), ...(result ? [result] : [])])], [events, result]);
  // 种类之外的条件都符合的：种类按钮上的条数数的是它
  const matching = useMemo(() => {
    const needle = q.trim().toLowerCase();
    return (events ?? []).filter((e) => {
      if ((who && e.sub !== who) || (result && e.result !== result)) return false;
      if (!needle) return true;
      return [describeEvent(e, nameOf).what, e.target, eventObject(e)?.id, e.reason, e.sub, whoIs(e.sub), e.pool].some((t) => t?.toLowerCase().includes(needle));
    });
  }, [events, who, result, q, nameOf, whoIs]);
  const shown = useMemo(() => matching.filter((e) => inKind(e, kind)), [matching, kind]);
  const state = useTableState({ page: "changes", params, sorts: SORTS, by: "at", size: 50, resetKey: JSON.stringify([pool, kind, who, result, q, range]) });

  const poolNames = (ctx.pools ?? []).map((p) => p.name).join("\n");
  const columns = useMemo(() => {
    const known = new Set(poolNames.split("\n"));
    return col.columns([
      col.accessor((e) => Date.parse(e.time), {
        id: "at",
        header: "时间",
        meta: { className: "event-time nw", fold: true, order: TIME_ORDER },
        cell: ({ row: { original: e } }) => <Time iso={e.time} clock />,
      }),
      col.accessor((e) => whoIs(e.sub), { id: "who", header: "谁", meta: { fold: true }, cell: ({ row: { original: e } }) => <span className="event-who"><Person id={e.sub} size="sm" /></span> }),
      col.display({ id: "what", header: "改了什么", meta: { className: "wrap event-main", main: true }, cell: ({ row: { original: e } }) => <What ev={e} nameOf={nameOf} /> }),
      col.display({ id: "reason", header: "理由", meta: { className: "wrap event-reason", fold: true }, cell: ({ row: { original: e } }) => (e.operation === "request.body.reveal" ? "—" : e.reason || "（没有写）") }),
      col.accessor((e) => e.pool, { id: "pool", header: "池", meta: { fold: true }, cell: ({ row: { original: e } }) => e.pool ?? "—" }),
      col.display({
        id: "result",
        header: "结果",
        meta: { className: "event-side" },
        cell: ({ row: { original: e } }) => {
          const res = lookup("console_result", e.result);
          return (
            <span className="badges">
              <Badge tone={RESULT_TONE[e.result] ?? "unknown"}>{res.known ? res.text : `${res.raw}（未收录）`}</Badge>
              {e.via_console ? null : <Badge tone="warn">不是经控制台改的</Badge>}
            </span>
          );
        },
      }),
      col.display({
        id: "do",
        header: () => <span className="sr-only">去看</span>,
        meta: { className: "actions-cell", fold: true },
        cell: ({ row: { original: e } }) => {
          const on = open.has(e);
          return (
            <span className="row-actions">
              {/* 清单里已经没有的池：链接过去是空的，不给 */}
              {e.pool && known.has(e.pool) ? <Links ev={e} pool={e.pool} nameOf={nameOf} /> : null}
              <button type="button" className="btn btn-link" aria-expanded={on} onClick={() => setOpen((s) => { const n = new Set(s); if (on) n.delete(e); else n.add(e); return n; })}>原始记录</button>
            </span>
          );
        },
      }),
    ]);
  }, [whoIs, nameOf, poolNames, open]);

  const clear = () => {
    setKind("all");
    setWho("");
    setResult("");
    setQ("");
  };
  const byDay = state.sort.by === "at";
  // 没有打开「在页面上建客户账号」的控制台不会有这一种，就不摆一个永远是 0 的
  const kinds = KIND_OPTIONS.filter((o) => o.id !== "client" || kind === "client" || ctx.site.onboarding || matching.some((e) => inKind(e, "client")));
  return (
    <div className="stack">
      <Filters label="修改记录筛选" below={time.row}>
        <SearchBox value={q} onChange={setQ} placeholder="调用方的名字或编号、规则、账户、理由" />
        {time.picker}
        <PoolSelect pools={ctx.pools ?? []} value={pool} onChange={setPool} allLabel="全部池" />
        <Field label="谁">
          <select value={who} onChange={(e) => setWho(e.target.value)}>
            <option value="">所有人</option>
            {people.map((s) => <option key={s} value={s}>{whoIs(s)}</option>)}
          </select>
        </Field>
        <Field label="结果">
          <select value={result} onChange={(e) => setResult(e.target.value)}>
            <option value="">不限</option>
            {results.map((r) => <option key={r} value={r}>{lookup("console_result", r).text}</option>)}
          </select>
        </Field>
        {/* 还没读完时不给：存下来的会少掉更早的 */}
        <ExportButton
          name={() => csvName("修改记录", pool)}
          disabled={!read?.done || shown.length === 0}
          head={[timeHead("时间"), "谁", "谁的编号", "池", "改了什么", "对象的编号", "改之前", "改之后", "理由", "结果", "经控制台"]}
          rows={() => shown.map((e) => {
            const t = describeEvent(e, nameOf);
            return [csvTime(e.time), whoIs(e.sub), e.sub, e.pool, t.what, eventObject(e)?.id ?? e.target, t.diff?.before ?? t.removed, t.diff?.after, e.reason, lookup("console_result", e.result).text, e.via_console ? "是" : "否"];
          })}
        />
      </Filters>
      <Chips label="种类" id="change-kind" value={kind} onChange={setKind} options={kinds.map((o) => ({ ...o, count: read ? matching.filter((e) => inKind(e, o.id)).length : undefined }))} />
      <LoadError what={read ? "更早的修改记录" : "修改记录"} error={error} onRetry={retry} />
      {!read && !error ? <Loading label="正在读取修改记录" lines={4} /> : null}
      {read && read.unavailable.length > 0 ? <Notice>池 {read.unavailable.join("、")} 的限流服务没有应答：不经控制台改的和改前改后的值，这一页里没有它们的，其余是完整的。</Notice> : null}
      {read && !read.done && !error ? <p className="muted" role="status">正在读更早的：已读 {read.events.length.toLocaleString("en-US")} 条，这段时间一共 {read.total.toLocaleString("en-US")} 条。</p> : null}
      {read && read.events.length === 0 ? <p className="empty">{range.id === ANY.id ? "没有记录。" : "这段时间没有记录。"}</p> : null}
      {read && read.events.length > 0 && shown.length === 0 ? <NoMatch onClear={clear}>没有符合条件的记录。</NoMatch> : null}
      {shown.length > 0 ? (
        <div className="panel panel-flush">
          <DataTable
            label="修改记录"
            className="events"
            columns={columns}
            data={shown}
            rowId={(e) => keyOf(e)}
            state={state}
            rowProps={(e) => ({ className: "event", "data-operation": e.operation, "data-result": e.result })}
            before={(e, prev, cols) => (byDay && (!prev || dayKey(prev.time) !== dayKey(e.time)) ? <tr className="day-row"><td colSpan={cols}>{dayLabel(e.time)}</td></tr> : null)}
            after={(e, cols) => (open.has(e) ? <tr className="detail-row raw"><td colSpan={cols}><pre>{JSON.stringify({ console_record: e.console_record, limiter_record: e.limiter_record }, null, 2)}</pre></td></tr> : null)}
          />
        </div>
      ) : null}
      {read ? (
        <div className="muted notes">
          <p>记录不会自动删除。「看正文」是查看，不算改动，要看点它自己的按钮。</p>
          {read.cut.map((c) => (
            <p key={c.source + (c.pool ?? "")} data-cut={c.source}>
              {c.source === "console" ? <>一次最多读最近 4,000 行，早于 <Time iso={c.before} /> 的没有读。</> : <>池 {c.pool} 的限流服务只给到 <Time iso={c.before} />：更早的改动照样列着，只是没有改前改后的值。</>}
            </p>
          ))}
        </div>
      ) : null}
    </div>
  );
}

// 同一刻可以有两件事，记录里没有编号：时间加上内容，在这一批里是唯一的
const keys = new WeakMap<ChangeEvent, string>();
let serial = 0;
function keyOf(e: ChangeEvent): string {
  let k = keys.get(e);
  if (!k) keys.set(e, (k = `${e.time}#${++serial}`));
  return k;
}

function What({ ev, nameOf }: { ev: ChangeEvent; nameOf: (id: string) => string }) {
  const t = describeEvent(ev, nameOf);
  const o = eventObject(ev);
  return (
    <>
      <span className="event-what">{t.what}</span>
      {o?.type === "caller" && nameOf(o.id) !== o.id ? <span className="cell-sub cell"><span>编号</span> <span className="mono id-line">{o.id}</span><CopyButton value={o.id} label="编号" /></span> : null}
      {t.diff ? (
        <span className="event-diff">
          <span>{t.diff.before}</span> <span aria-hidden="true">→</span><span className="sr-only"> 改成 </span> <span>{t.diff.after}</span>
        </span>
      ) : null}
      {t.removed ? <span className="event-diff">删除前：{t.removed}</span> : null}
      {t.note ? (
        <span className="cell-sub">
          {t.note.text}
          {t.note.unknownCode ? <> <span className="badge tone-warn" title={`对照表里没有这个码：${t.note.unknownCode}`}><span aria-hidden="true">!</span> 未收录</span> <span className="mono">{t.note.unknownCode}</span></> : null}
        </span>
      ) : null}
    </>
  );
}

function Links({ ev, pool, nameOf }: { ev: ChangeEvent; pool: string; nameOf: (id: string) => string }) {
  const o = eventObject(ev);
  if (!o) return null;
  return (
    <>
      {o.type === "caller" || o.type === "account" ? <a className="link-inline" href={hrefOf("overview", { sel: `caller:${pool}:${o.id}` })}>在图上看<span className="sr-only">：{nameOf(o.id)}</span></a> : null}
      {o.type === "release" ? <a className="link-inline" href={hrefOf("pool", { pool, at: "history" })}>看发布历史<span className="sr-only">：{pool}</span></a> : null}
      {o.type === "rule" ? <a className="link-inline" href={hrefOf("limits", { pool, tab: "rules" })}>看额度规则<span className="sr-only">：{o.id}</span></a> : null}
      {o.type !== "release" ? <a className="link-inline" href={hrefOf("requests", { pool, q: o.id, range: "24h", class: o.type === "rule" ? "blocked" : undefined })}>{o.type === "rule" ? "被它拦下的请求" : "看它的请求"}<span className="sr-only">：{nameOf(o.id)}</span></a> : null}
    </>
  );
}
