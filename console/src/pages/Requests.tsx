import { FormEvent, useEffect, useRef, useState } from "react";
import { getRequests, type Failure, type LogEntry, type RequestResult, type RequestRow } from "../api";
import { hrefOf, updateParams } from "../router";
import { decisionSection } from "../wording";
import { Badge, CodeText, ErrorNotice, ExpandableRow, Field, LoadError, Loading, Notice, PoolSelect, Segmented, Time, Trunc, fromLocalInput, toLocalInput, usePoolChoice, type Ctx, type Tone } from "../ui";

const MAX_RANGE_MS = 7 * 24 * 3600 * 1000;
const PRESETS: { id: string; label: string; ms: number }[] = [
  { id: "15m", label: "15 分钟", ms: 15 * 60 * 1000 },
  { id: "1h", label: "1 小时", ms: 3600 * 1000 },
  { id: "24h", label: "24 小时", ms: 24 * 3600 * 1000 },
];

function statusTone(s?: number): Tone {
  if (!s) return "unknown";
  if (s >= 500) return "alarm";
  if (s >= 400) return "warn";
  return "ok";
}

// 一行请求要的字段：网关行没有的（入口的 backend 在限流服务的行里）从判定行里补。
function pick(row: RequestRow, key: keyof LogEntry): string {
  const from = [row.gateway, ...row.decisions];
  for (const e of from) {
    const v = e?.[key];
    if (v !== undefined && v !== null && v !== "") return String(v);
  }
  return "";
}

export function Requests({ ctx, params }: { ctx: Ctx; params: URLSearchParams }) {
  const [pools, effectivePool, setPool] = usePoolChoice(ctx.pools, "any", params, "requests");
  const [range, setRange] = useState(params.get("range") ?? "1h");
  const [since, setSince] = useState(params.get("since") ?? "");
  const [until, setUntil] = useState(params.get("until") ?? "");
  const [subject, setSubject] = useState(params.get("subject") ?? "");
  const [backend, setBackend] = useState(params.get("backend") ?? "");
  const [status, setStatus] = useState(params.get("status") ?? "");
  const [decisionID, setDecisionID] = useState(params.get("decision_id") ?? "");
  const [limit, setLimit] = useState(params.get("limit") ?? "50");
  const [result, setResult] = useState<RequestResult | null>(null);
  const [error, setError] = useState<Failure | string | null>(null);
  const [formError, setFormError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [searched, setSearched] = useState<{ pool: string; at: Date } | null>(null);
  const first = useRef(true);

  async function search(event?: FormEvent) {
    event?.preventDefault();
    setError(null);
    setFormError(null);
    let from: Date, to: Date;
    if (range === "custom") {
      const f = fromLocalInput(since);
      const t = fromLocalInput(until);
      if (!f || !t) return setFormError("自定义时间范围要填开始和结束");
      if (t <= f) return setFormError("结束时间要晚于开始时间");
      if (t.getTime() - f.getTime() > MAX_RANGE_MS) return setFormError("时间范围最多 7 天");
      from = f;
      to = t;
    } else {
      to = new Date();
      from = new Date(to.getTime() - (PRESETS.find((p) => p.id === range)?.ms ?? 3600_000));
    }
    if (!effectivePool) return setFormError("没有可查的池");
    updateParams("requests", {
      pool: effectivePool, range, subject, backend, status, decision_id: decisionID, limit,
      since: range === "custom" ? since : undefined, until: range === "custom" ? until : undefined,
    });
    setBusy(true);
    const r = await getRequests({
      pool: effectivePool, since: from.toISOString(), until: to.toISOString(),
      subject: subject.trim(), backend: backend.trim(), status: status.trim(), decision_id: decisionID.trim(), limit,
    });
    setBusy(false);
    if (!r.ok) {
      setResult(null);
      return setError(r);
    }
    setResult(r.data);
    setSearched({ pool: effectivePool, at: new Date() });
  }

  // 池清单到了之后，若链接里带着筛选条件（调用方、判定编号，或上一次查询留下的 pool 加 range）就直接查一次；
  // 只有导航带来的 pool 不算：那样等人点「查询」。
  useEffect(() => {
    if (!first.current || pools.length === 0) return;
    first.current = false;
    if ((params.get("pool") && params.get("range")) || params.get("subject") || params.get("decision_id")) void search();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [pools.length]);

  function pickRange(id: string) {
    setRange(id);
    if (id === "custom" && !since) {
      const now = new Date();
      setUntil(toLocalInput(now));
      setSince(toLocalInput(new Date(now.getTime() - 3600_000)));
    }
  }

  const poolKind = pools.find((p) => p.name === effectivePool)?.kind;

  return (
    <div className="stack">
      <form onSubmit={(e) => void search(e)} className="panel" aria-label="请求筛选">
        <div className="form-grid">
          <PoolSelect pools={pools} value={effectivePool} onChange={setPool} />
          <Segmented
            legend="时间范围"
            name="range"
            value={range}
            onChange={pickRange}
            options={[...PRESETS.map((p) => ({ id: p.id, label: p.label })), { id: "custom", label: "自定义" }]}
          />
          {range === "custom" ? (
            <>
              <Field label="开始（本地时间）">
                <input type="datetime-local" value={since} onChange={(e) => setSince(e.target.value)} required />
              </Field>
              <Field label="结束（本地时间）" hint="最长 7 天">
                <input type="datetime-local" value={until} onChange={(e) => setUntil(e.target.value)} required />
              </Field>
            </>
          ) : null}
          <Field label="调用方（subject）">
            <input value={subject} maxLength={256} onChange={(e) => setSubject(e.target.value)} />
          </Field>
          <Field label="后端（backend）">
            <input value={backend} maxLength={256} onChange={(e) => setBackend(e.target.value)} />
          </Field>
          <Field label="状态码">
            <input type="number" min={100} max={599} value={status} onChange={(e) => setStatus(e.target.value)} />
          </Field>
          <Field label="判定编号（decision id）">
            <input value={decisionID} maxLength={256} onChange={(e) => setDecisionID(e.target.value)} />
          </Field>
          <Field label="最多几条">
            <select value={limit} onChange={(e) => setLimit(e.target.value)}>
              {["20", "50", "100", "200"].map((n) => (
                <option key={n}>{n}</option>
              ))}
            </select>
          </Field>
        </div>
        {formError ? <div className="section-gap"><ErrorNotice error={formError} /></div> : null}
        <div className="form-actions">
          <button type="submit" className="btn btn-primary" disabled={busy || !effectivePool}>
            {busy ? "查询中…" : "查询"}
          </button>
        </div>
      </form>
      <LoadError what="请求记录" error={error} onRetry={() => void search()} />
      {busy && !result ? <Loading label="正在查询" lines={4} /> : null}
      {result ? (
        <>
          <p role="status">
            {result.requests.length} 条，新的在前。池 {searched?.pool}，查于 <Time iso={searched?.at.toISOString()} />。
          </p>
          {result.truncated ? <Notice tone="warn">命中的比这里列出的多（truncated），更早的被略去了。缩小时间范围或加筛选条件。</Notice> : null}
          {result.missing_days.length > 0 ? (
            <Notice tone="warn">这几天没有日志文件（日志收集程序没在听，或已过期）：{result.missing_days.join("、")}。这些天的请求查不到，不代表没有请求。</Notice>
          ) : null}
          <RequestTable rows={result.requests} canBlock={ctx.canWrite && poolKind === "ingress"} pool={searched?.pool ?? ""} poolKind={poolKind} />
        </>
      ) : null}
    </div>
  );
}

function RequestTable({ rows, canBlock, pool, poolKind }: { rows: RequestRow[]; canBlock: boolean; pool: string; poolKind?: string }) {
  if (rows.length === 0) return <p className="empty">没有符合条件的请求。</p>;
  return (
    <div className="panel panel-flush table-wrap">
      <table className="requests">
        <thead>
          <tr>
            <th scope="col">时间</th>
            <th scope="col">请求（方法、路径；后端、耗时）</th>
            <th scope="col">结果（状态码；判定）</th>
            <th scope="col">调用方（租户）</th>
            <th scope="col" className="actions-cell">
              <span className="sr-only">操作</span>
            </th>
          </tr>
        </thead>
        <tbody>
          {rows.map((row, i) => {
            const status = row.gateway?.status ?? row.decisions[0]?.status;
            const subject = pick(row, "subject");
            const dur = row.gateway?.duration_ms;
            const backend = pick(row, "backend");
            const meta = [backend, dur !== undefined ? `${dur} ms` : ""].filter(Boolean).join(" · ");
            return (
              <ExpandableRow
                key={i}
                colSpan={5}
                detail={row}
                extra={
                  canBlock && subject ? (
                    <a className="btn btn-sm" href={hrefOf("limits", { pool, tab: "blocks", kind: "subject", value: subject })}>封禁此调用方</a>
                  ) : null
                }
                cells={
                  <>
                    <td>
                      <Time iso={pick(row, "ts")} />
                    </td>
                    <td>
                      <span className="cell">
                        <span className="mono">{pick(row, "method") || "—"}</span>
                        <Trunc value={pick(row, "path")} size="md" copy label="路径" />
                      </span>
                      {meta ? <span className="cell-sub">{meta}</span> : null}
                    </td>
                    <td>
                      {status ? <Badge tone={statusTone(status)}>{status}</Badge> : "—"}
                      {row.decisions.length === 0 ? <span className="cell-sub">无判定行</span> : row.decisions.map((d, j) => <Decision key={j} d={d} kind={poolKind} />)}
                      {!row.gateway ? <span className="cell-sub">只有判定行，没有网关行</span> : null}
                    </td>
                    <td>
                      <Trunc value={subject} size="md" copy label="调用方" />
                      {pick(row, "tenant") ? <span className="cell-sub">{pick(row, "tenant")}</span> : null}
                    </td>
                  </>
                }
              />
            );
          })}
        </tbody>
      </table>
    </div>
  );
}

// 判定行：「结果 · 原因（拒绝的规则：…）」一行小字，码换成话（wording.json），认不得的原样显示并带「未收录」；原始的码在 title 里。
function Decision({ d, kind }: { d: LogEntry; kind?: string }) {
  const side = decisionSection(d.source, kind);
  return (
    <span className="cell-sub decision">
      <CodeText section={side === "limiter" ? "limiter_result" : "authz_result"} code={d.result} />
      {d.reason ? <> · <CodeText section={side === "limiter" ? "limiter_reason" : "authz_reason"} code={d.reason} /></> : null}
      {d.refused_by ? `（拒绝的规则：${d.refused_by}）` : ""}
    </span>
  );
}
