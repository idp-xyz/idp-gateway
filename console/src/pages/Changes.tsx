// 修改记录：一件事一行，按本地日期分组（ADR-0032 决策 12）。用 /v1/changes 的 events；records 页面不再用。
// 池与条数是请求的参数；种类、时间、谁、找什么在读到的这一批里筛。条件都写进地址。
// 「看正文」是查看、不是改动，量又大，默认不和改动混在一起：下面写明有几条没列，点一下就看。
import { useCallback, useEffect, useMemo, useState } from "react";
import { getChanges, type ChangeEvent, type Failure } from "../api";
import { useCallerNames, usePeople } from "../names";
import { hrefOf, updateParams } from "../router";
import { CHANGE_KINDS, changeKind, describeEvent, eventObject, lookup, type ChangeKind } from "../wording";
import { Badge, CopyButton, Field, LoadError, Loading, Notice, Person, PoolSelect, Segmented, fmtClock, type Ctx, type Tone } from "../ui";
import { dayKey, dayLabel } from "../time";

const RESULT_TONE: Record<string, Tone> = { ok: "ok", refused: "warn", failed: "alarm", forbidden: "unknown", unknown: "unknown" };
type KindFilter = "all" | ChangeKind;
const KIND_OPTIONS: { id: KindFilter; label: string }[] = [{ id: "all", label: "所有改动" }, ...CHANGE_KINDS];
const DAY = 24 * 3600_000;
const TIMES = [["", "不限"], ["1", "最近 24 小时"], ["7", "最近 7 天"], ["30", "最近 30 天"]] as const;

export function Changes({ ctx, params }: { ctx: Ctx; params: URLSearchParams }) {
  const names = useCallerNames();
  const [pool, setPool] = useState(params.get("pool") ?? "");
  const [kind, setKind] = useState<KindFilter>(KIND_OPTIONS.find((o) => o.id === params.get("kind"))?.id ?? "all");
  const [who, setWho] = useState(params.get("who") ?? "");
  const [days, setDays] = useState(TIMES.find(([d]) => d === params.get("days"))?.[0] ?? "");
  const [q, setQ] = useState(params.get("q") ?? "");
  const [limit, setLimit] = useState(params.get("limit") ?? "200");
  const [events, setEvents] = useState<ChangeEvent[] | null>(null);
  const [error, setError] = useState<Failure | null>(null);
  const [unavailable, setUnavailable] = useState<string[]>([]);

  const load = useCallback(async () => {
    const r = await getChanges({ pool, limit });
    if (r.ok) {
      setError(null);
      setEvents(r.data.events);
      setUnavailable(r.data.unavailable ?? []);
    } else {
      setEvents(null);
      setError(r);
    }
  }, [pool, limit]);
  useEffect(() => {
    void load();
  }, [load]);
  useEffect(() => {
    updateParams("changes", { pool, kind: kind === "all" ? "" : kind, who, days, q: q.trim(), limit: limit === "200" ? "" : limit });
  }, [pool, kind, who, days, q, limit]);

  const subs = useMemo(() => {
    const s = new Set((events ?? []).map((e) => e.sub));
    if (who) s.add(who);
    return [...s].sort();
  }, [events, who]);
  const { whoIs } = usePeople();
  const nameOf = useCallback((id: string) => names.find(id)?.name ?? id, [names.find]);
  // 种类之外的条件；种类单独算，好说出「看正文」有几条没列
  const matching = useMemo(() => {
    const since = days ? Date.now() - Number(days) * DAY : 0;
    const needle = q.trim().toLowerCase();
    return (events ?? []).filter((e) => {
      if (who && e.sub !== who) return false;
      if (since && Date.parse(e.time) < since) return false;
      if (!needle) return true;
      return [describeEvent(e, nameOf).what, e.target, eventObject(e)?.id, e.reason, e.sub, whoIs(e.sub), e.pool].some((t) => t?.toLowerCase().includes(needle));
    });
  }, [events, who, days, q, nameOf, whoIs]);
  const shown = useMemo(() => matching.filter((e) => (kind === "all" ? changeKind(e.operation) !== "reveal" : changeKind(e.operation) === kind)), [matching, kind]);
  const reveals = kind === "all" ? matching.length - shown.length : 0;
  const groups = useMemo(() => {
    const out: { key: string; label: string; items: ChangeEvent[] }[] = [];
    for (const e of shown) {
      const k = dayKey(e.time);
      const g = out[out.length - 1];
      if (g && g.key === k) g.items.push(e);
      else out.push({ key: k, label: dayLabel(e.time), items: [e] });
    }
    return out;
  }, [shown]);
  const full = events !== null && events.length >= Number(limit);

  return (
    <div className="stack">
      <form className="panel" aria-label="修改记录筛选" onSubmit={(e) => e.preventDefault()}>
        <div className="form-grid">
          <Segmented legend="种类" name="change-kind" value={kind} onChange={setKind} options={KIND_OPTIONS} />
          <Field label="搜索">
            <input type="search" value={q} maxLength={128} placeholder="调用方的名字或编号、规则、账户、理由" onChange={(e) => setQ(e.target.value)} />
          </Field>
          <Field label="时间">
            <select value={days} onChange={(e) => setDays(e.target.value as typeof days)}>
              {TIMES.map(([d, label]) => <option key={d} value={d}>{label}</option>)}
            </select>
          </Field>
          <PoolSelect pools={ctx.pools ?? []} value={pool} onChange={setPool} allLabel="全部池" />
          <Field label="谁">
            <select value={who} onChange={(e) => setWho(e.target.value)}>
              <option value="">所有人</option>
              {subs.map((s) => (
                <option key={s} value={s}>{whoIs(s)}</option>
              ))}
            </select>
          </Field>
          <Field label="最多读几条">
            <select value={limit} onChange={(e) => setLimit(e.target.value)}>
              {["20", "50", "100", "200"].map((n) => (
                <option key={n}>{n}</option>
              ))}
            </select>
          </Field>
        </div>
      </form>
      <LoadError what="修改记录" error={error} onRetry={() => void load()} />
      {!events && !error ? <Loading label="正在读取修改记录" lines={4} /> : null}
      {unavailable.length > 0 ? <Notice>池 {unavailable.join("、")} 的限流服务没有应答：它们的记录这一页里没有，其余是完整的。</Notice> : null}
      {reveals > 0 ? (
        <p className="muted" role="status">
          另有 {reveals} 条「看正文」的记录没有列在这里（那是查看，不是改动）。<button type="button" className="btn btn-link" onClick={() => setKind("reveal")}>看这些</button>
        </p>
      ) : null}
      {events && shown.length === 0 ? <p className="empty">没有记录。</p> : null}
      {groups.map((g) => (
        <section key={g.key} aria-label={g.label} className="panel panel-flush">
          <div className="panel-title"><h2>{g.label}</h2></div>
          <ol className="events">
            {g.items.map((e, i) => (
              <EventRow key={g.key + i} ev={e} nameOf={nameOf} pools={ctx.pools ?? []} />
            ))}
          </ol>
        </section>
      ))}
      {events ? <p className="muted">记录不会自动删除。{full ? `这里只读了最近的 ${limit} 条，更早的不在里面，搜索也搜不到。` : ""}</p> : null}
    </div>
  );
}

function EventRow({ ev, nameOf, pools }: { ev: ChangeEvent; nameOf: (id: string) => string; pools: NonNullable<Ctx["pools"]> }) {
  const t = describeEvent(ev, nameOf);
  const res = lookup("console_result", ev.result);
  const tone = RESULT_TONE[ev.result] ?? "unknown";
  const o = eventObject(ev);
  // 清单里已经没有的池：链接过去是空的，不给
  const pool = pools.some((p) => p.name === ev.pool) ? ev.pool : undefined;
  return (
    <li className="event" data-operation={ev.operation} data-result={ev.result}>
      <time className="event-time" dateTime={ev.time} title={ev.time}>{fmtClock(ev.time)}</time>
      <div className="event-main">
        <div>
          <span className="event-who"><Person id={ev.sub} size="sm" /></span> <span className="event-what">{t.what}</span>
        </div>
        {o?.type === "caller" && nameOf(o.id) !== o.id ? <div className="muted cell">编号 <span className="mono id-line">{o.id}</span><CopyButton value={o.id} label="编号" /></div> : null}
        {t.diff ? (
          <div className="event-diff">
            <span>{t.diff.before}</span> <span aria-hidden="true">→</span> <span>改成</span> <span>{t.diff.after}</span>
          </div>
        ) : null}
        {t.removed ? <div className="event-diff">删除前：{t.removed}</div> : null}
        {ev.operation === "request.body.reveal" ? null : <div className="muted">理由：{ev.reason || "（没有写）"}</div>}
        {t.note ? (
          <div className="muted">
            {t.note.text}
            {t.note.unknownCode ? <> <span className="badge tone-warn" title={`对照表里没有这个码：${t.note.unknownCode}`}><span aria-hidden="true">!</span> 未收录</span> <span className="mono">{t.note.unknownCode}</span></> : null}
          </div>
        ) : null}
        <div className="event-foot">
        {o && pool ? (
          <div className="cell-links">
            {o.type === "caller" || o.type === "account" ? <a className="link-inline" href={hrefOf("overview", { sel: `caller:${pool}:${o.id}` })}>在图上看<span className="sr-only">：{nameOf(o.id)}</span></a> : null}
            {o.type === "release" ? <a className="link-inline" href={hrefOf("pool", { pool, at: "history" })}>看发布历史<span className="sr-only">：{pool}</span></a> : null}
            {o.type === "rule" ? <a className="link-inline" href={hrefOf("limits", { pool, tab: "rules" })}>看额度规则<span className="sr-only">：{o.id}</span></a> : null}
            {o.type !== "release" ? <a className="link-inline" href={hrefOf("requests", { pool, q: o.id, range: "24h", class: o.type === "rule" ? "blocked" : undefined })}>{o.type === "rule" ? "被它拦下的请求" : "看它的请求"}<span className="sr-only">：{nameOf(o.id)}</span></a> : null}
          </div>
        ) : null}
        <details className="raw">
          <summary>原始记录</summary>
          <pre>{JSON.stringify({ console_record: ev.console_record, limiter_record: ev.limiter_record }, null, 2)}</pre>
        </details>
        </div>
      </div>
      <div className="event-side">
        <Badge tone={tone}>{res.known ? res.text : `${res.raw}（未收录）`}</Badge>
        {ev.via_console ? null : <Badge tone="warn">不是经控制台改的</Badge>}
        {ev.pool ? <span className="muted">{ev.pool}</span> : null}
      </div>
    </li>
  );
}
