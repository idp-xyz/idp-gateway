import { FormEvent, useEffect, useRef, useState } from "react";
import { getRequests, type Failure, type LogEntry, type RequestResult, type RequestRow } from "../api";
import { hrefOf, replaceParams } from "../router";
import { Badge, ErrorNotice, ExpandableRow, Field, Notice, PoolSelect, Time, fromLocalInput, toLocalInput, type Ctx, type Tone } from "../ui";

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
  const pools = ctx.pools ?? [];
  const [pool, setPool] = useState(params.get("pool") ?? "");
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
  const [busy, setBusy] = useState(false);
  const [searched, setSearched] = useState<{ pool: string; at: Date } | null>(null);
  const first = useRef(true);

  const effectivePool = pool || pools[0]?.name || "";

  async function search(event?: FormEvent) {
    event?.preventDefault();
    setError(null);
    let from: Date, to: Date;
    if (range === "custom") {
      const f = fromLocalInput(since);
      const t = fromLocalInput(until);
      if (!f || !t) return setError("自定义时间范围要填开始和结束");
      if (t <= f) return setError("结束时间要晚于开始时间");
      if (t.getTime() - f.getTime() > MAX_RANGE_MS) return setError("时间范围最多 7 天");
      from = f;
      to = t;
    } else {
      to = new Date();
      from = new Date(to.getTime() - (PRESETS.find((p) => p.id === range)?.ms ?? 3600_000));
    }
    if (!effectivePool) return setError("没有可查的池");
    replaceParams("requests", {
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

  // 池清单到了之后，若链接里带着筛选条件就直接查一次；否则等人点「查询」。
  useEffect(() => {
    if (!first.current || pools.length === 0) return;
    first.current = false;
    if (params.get("pool") || params.get("subject") || params.get("decision_id")) void search();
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
    <div>
      <form onSubmit={(e) => void search(e)} className="filters" aria-label="请求筛选">
        <PoolSelect pools={pools} value={effectivePool} onChange={setPool} />
        <fieldset className="field">
          <legend>时间范围</legend>
          <div className="row">
            {PRESETS.map((p) => (
              <label key={p.id} className="inline">
                <input type="radio" name="range" checked={range === p.id} onChange={() => pickRange(p.id)} /> {p.label}
              </label>
            ))}
            <label className="inline">
              <input type="radio" name="range" checked={range === "custom"} onChange={() => pickRange("custom")} /> 自定义
            </label>
          </div>
        </fieldset>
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
        <div className="actions">
          <button type="submit" className="primary" disabled={busy || !effectivePool}>
            {busy ? "查询中…" : "查询"}
          </button>
        </div>
      </form>
      <ErrorNotice error={error} />
      {result ? (
        <>
          <p role="status">
            {result.requests.length} 条，新的在前。池 {searched?.pool}，查于 <Time iso={searched?.at.toISOString()} />。
          </p>
          {result.truncated ? <Notice tone="warn">命中的比这里列出的多（truncated），更早的被略去了。缩小时间范围或加筛选条件。</Notice> : null}
          {result.missing_days.length > 0 ? (
            <Notice tone="warn">这几天没有日志文件（日志收集程序没在听，或已过期）：{result.missing_days.join("、")}。这些天的请求查不到，不代表没有请求。</Notice>
          ) : (
            <p className="muted">missing_days：无</p>
          )}
          <RequestTable rows={result.requests} canBlock={ctx.canWrite && poolKind === "ingress"} pool={searched?.pool ?? ""} />
        </>
      ) : null}
    </div>
  );
}

function RequestTable({ rows, canBlock, pool }: { rows: RequestRow[]; canBlock: boolean; pool: string }) {
  if (rows.length === 0) return <p>没有符合条件的请求。</p>;
  return (
    <div className="table-wrap">
      <table className="requests">
        <thead>
          <tr>
            <th scope="col">时间</th>
            <th scope="col">方法</th>
            <th scope="col">路径</th>
            <th scope="col">状态</th>
            <th scope="col">调用方</th>
            <th scope="col">租户</th>
            <th scope="col">后端</th>
            <th scope="col">耗时</th>
            <th scope="col">判定</th>
            <th scope="col">
              <span className="sr-only">操作</span>
            </th>
          </tr>
        </thead>
        <tbody>
          {rows.map((row, i) => {
            const status = row.gateway?.status ?? row.decisions[0]?.status;
            const subject = pick(row, "subject");
            const dur = row.gateway?.duration_ms;
            return (
              <ExpandableRow
                key={i}
                colSpan={10}
                detail={row}
                extra={
                  canBlock && subject ? (
                    <a href={hrefOf("blocks", { pool, kind: "subject", value: subject })}>封禁此调用方</a>
                  ) : null
                }
                cells={
                  <>
                    <td>
                      <Time iso={pick(row, "ts")} />
                    </td>
                    <td>{pick(row, "method") || "—"}</td>
                    <td className="path">{pick(row, "path") || "—"}</td>
                    <td>{status ? <Badge tone={statusTone(status)}>{status}</Badge> : "—"}</td>
                    <td>{subject || "—"}</td>
                    <td>{pick(row, "tenant") || "—"}</td>
                    <td>{pick(row, "backend") || "—"}</td>
                    <td>{dur !== undefined ? `${dur} ms` : "—"}</td>
                    <td>
                      {row.decisions.length === 0 ? <span className="muted">无判定行</span> : row.decisions.map((d, j) => <Decision key={j} d={d} />)}
                      {!row.gateway ? <div className="muted">只有判定行，没有网关行</div> : null}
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

function Decision({ d }: { d: LogEntry }) {
  const deny = d.result !== undefined && d.result !== "ALLOW";
  return (
    <div>
      <Badge tone={d.result === undefined ? "unknown" : deny ? "warn" : "ok"}>{d.result ?? "—"}</Badge>
      {d.reason ? <> {d.reason}</> : null}
      {d.refused_by ? <span className="muted">（拒绝的规则：{d.refused_by}）</span> : null}
    </div>
  );
}
