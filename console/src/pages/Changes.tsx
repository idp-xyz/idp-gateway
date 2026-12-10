// 修改记录：一件事一行，按本地日期分组（ADR-0032 决策 12）。用 /v1/changes 的 events；records 页面不再用。
// 种类、谁在页面上筛（读到的这一批里），池与条数是请求的参数；四项都写进地址。
import { useCallback, useEffect, useMemo, useState } from "react";
import { getChanges, type ChangeEvent, type Failure } from "../api";
import { updateParams } from "../router";
import { CHANGE_KINDS, changeKind, describeEvent, lookup, type ChangeKind } from "../wording";
import { Badge, Field, LoadError, Loading, Notice, PoolSelect, Segmented, Trunc, fmtClock, type Ctx, type Tone } from "../ui";
import { dayKey, dayLabel } from "../time";

const RESULT_TONE: Record<string, Tone> = { ok: "ok", refused: "warn", failed: "alarm", forbidden: "unknown", unknown: "unknown" };
type KindFilter = "all" | ChangeKind;
const KIND_OPTIONS: { id: KindFilter; label: string }[] = [{ id: "all", label: "全部" }, ...CHANGE_KINDS];

export function Changes({ ctx, params }: { ctx: Ctx; params: URLSearchParams }) {
  const [pool, setPool] = useState(params.get("pool") ?? "");
  const [kind, setKind] = useState<KindFilter>(KIND_OPTIONS.find((o) => o.id === params.get("kind"))?.id ?? "all");
  const [who, setWho] = useState(params.get("who") ?? "");
  const [limit, setLimit] = useState(params.get("limit") ?? "50");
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
    updateParams("changes", { pool, kind: kind === "all" ? "" : kind, who, limit });
  }, [pool, kind, who, limit]);

  const subs = useMemo(() => {
    const s = new Set((events ?? []).map((e) => e.sub));
    if (who) s.add(who);
    return [...s].sort();
  }, [events, who]);
  const shown = useMemo(
    () => (events ?? []).filter((e) => (kind === "all" || changeKind(e.operation) === kind) && (!who || e.sub === who)),
    [events, kind, who],
  );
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

  return (
    <div className="stack">
      <form className="panel" aria-label="修改记录筛选" onSubmit={(e) => e.preventDefault()}>
        <div className="form-grid">
          <Segmented
            legend="种类"
            name="change-kind"
            value={kind}
            onChange={setKind}
            options={KIND_OPTIONS}
          />
          <PoolSelect pools={ctx.pools ?? []} value={pool} onChange={setPool} allLabel="全部池" />
          <Field label="谁">
            <select value={who} onChange={(e) => setWho(e.target.value)}>
              <option value="">所有人</option>
              {subs.map((s) => (
                <option key={s} value={s}>{s}</option>
              ))}
            </select>
          </Field>
          <Field label="最多几条">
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
      {events && shown.length === 0 ? <p className="empty">没有记录。</p> : null}
      {groups.map((g) => (
        <section key={g.key} aria-label={g.label} className="panel panel-flush">
          <div className="panel-title"><h2>{g.label}</h2></div>
          <ol className="events">
            {g.items.map((e, i) => (
              <EventRow key={g.key + i} ev={e} />
            ))}
          </ol>
        </section>
      ))}
      {events ? <p className="muted">记录不会自动删除。</p> : null}
    </div>
  );
}

function EventRow({ ev }: { ev: ChangeEvent }) {
  const t = describeEvent(ev);
  const res = lookup("console_result", ev.result);
  const tone = RESULT_TONE[ev.result] ?? "unknown";
  return (
    <li className="event" data-operation={ev.operation} data-result={ev.result}>
      <time className="event-time" dateTime={ev.time} title={ev.time}>{fmtClock(ev.time)}</time>
      <div className="event-main">
        <div>
          <span className="event-who"><Trunc value={ev.sub} size="sm" /></span> <span className="event-what">{t.what}</span>
        </div>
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
        <details className="raw">
          <summary>原始记录</summary>
          <pre>{JSON.stringify({ console_record: ev.console_record, limiter_record: ev.limiter_record }, null, 2)}</pre>
        </details>
      </div>
      <div className="event-side">
        <Badge tone={tone}>{res.known ? res.text : `${res.raw}（未收录）`}</Badge>
        {ev.via_console ? null : <Badge tone="warn">不是经控制台改的</Badge>}
        {ev.pool ? <span className="muted">{ev.pool}</span> : null}
      </div>
    </li>
  );
}
