// 请求页右边（窄屏时在列表下面）的详情：这一条请求的结果、一句话的结论、经过了什么、字段、能做的事、原始记录。
// 只用这一条的数据：没有逐步的耗时，没有「令牌有效」这一步（requestwords.ts 说明了原因）。
import { forwardRef } from "react";
import type { RequestRow } from "../api";
import { hrefOf } from "../router";
import { fieldsOf, journeyOf, markOf, pick, verdictOf, type PoolKind, type Tone } from "../requestwords";
import type { useCallerNames } from "../names";
import { lookup } from "../wording";
import { Badge, CodeText, CopyButton, Time } from "../ui";
import { RequestBodies } from "./RequestBodies";

const rowId = (r: RequestRow) => `${r.at}|${r.gateway?.req_id ?? ""}`;
const DOT: Record<Tone, string> = { ok: "✓", warn: "!", alarm: "✕", unknown: "○" };

export const RequestDetail = forwardRef<HTMLElement, {
  row: RequestRow | null;
  kind: PoolKind;
  pool: string;
  canBlock: boolean;
  names: ReturnType<typeof useCallerNames>;
  onSearch: (q: string) => void;
}>(function RequestDetail({ row, kind, pool, canBlock, names, onSearch }, ref) {
  // 没选中时不占地方：整个列表宽度留给路径
  if (!row) return null;
  const mark = markOf(row, kind);
  const verdict = verdictOf(row, kind);
  const journey = journeyOf(row, kind);
  const fields = fieldsOf(row, kind);
  const method = row.gateway?.method ?? "";
  const path = row.gateway?.path ?? "";
  const subject = pick(row, "subject");
  // 入口池的调用方在名单里就多一行名字（编号那一行照旧，能复制）
  const named = kind === "ingress" ? names.find(subject) : undefined;
  const backend = pick(row, "backend");
  return (
    <aside id="request-detail" ref={ref} className="panel req-detail" aria-label="请求详情" tabIndex={0}>
      <div className="req-detail-head">
        <Badge tone={mark.tone}>{mark.text}</Badge>
        <Time iso={row.at} />
      </div>
      <h2 className="req-title">
        {path ? (
          <>
            <span className="mono">{method || "—"}</span> <span className="mono req-full">{path}</span>
            <CopyButton value={path} label="路径" />
          </>
        ) : (
          "只有判定行，没有网关行"
        )}
      </h2>
      <p className="verdict">
        {verdict.text}
        {verdict.unlisted ? (
          <>
            {" "}原因码：<CodeText section="request_mark" code={verdict.unlisted} />
          </>
        ) : null}
      </p>

      <section aria-labelledby="journey-h">
        <h3 id="journey-h">这个请求经过了什么</h3>
        {journey.note ? <p className="muted section-gap">{journey.note}</p> : null}
        <ol className="steps">
          {journey.steps.map((s) => (
            <li key={s.key} className="step" data-step={s.key}>
              <span className={`step-dot tone-${s.tone}`} aria-hidden="true">{DOT[s.tone]}</span>
              <div className="step-body">
                <div className="step-title">{s.title}</div>
                {s.text || s.reason ? (
                  <div className="step-text">
                    {s.reason ? <CodeText section={s.reason.section} code={s.reason.code} /> : null}
                    {s.reason && s.text ? "；" : null}
                    {s.text}
                  </div>
                ) : null}
              </div>
            </li>
          ))}
        </ol>
      </section>

      <dl className="fields copy-always">
        {named ? (
          <div className="kv-row">
            <dt>名字</dt>
            <dd>{named.name}{named.tenant_name ? ` · ${named.tenant_name}` : ""} · {lookup("caller_kind", named.kind).text}</dd>
          </div>
        ) : null}
        {fields.map((f) => (
          <div key={f.label} className="kv-row">
            <dt>{f.label}</dt>
            <dd>
              <span className={f.mono ? "mono" : undefined}>{f.value}</span>
              {f.copy ? <CopyButton value={f.value} label={f.copy} /> : null}
            </dd>
          </div>
        ))}
      </dl>

      <RequestBodies key={rowId(row)} row={row} pool={pool} />

      <div className="row req-actions">
        {subject ? <button type="button" className="btn btn-sm" onClick={() => onSearch(subject)}>只看这个调用方</button> : null}
        {backend ? <button type="button" className="btn btn-sm" onClick={() => onSearch(backend)}>只看这个后端</button> : null}
        {row.trace_id ? <button type="button" className="btn btn-sm" onClick={() => onSearch(row.trace_id ?? "")}>按 trace id 找</button> : null}
        {canBlock && subject ? (
          <a className="btn btn-sm" href={hrefOf("limits", { pool, tab: "blocks", kind: "subject", value: subject })}>封禁此调用方…</a>
        ) : null}
      </div>

      <details className="raw">
        <summary>原始记录（JSON）</summary>
        <pre>{JSON.stringify({ gateway: row.gateway, decisions: row.decisions }, null, 2)}</pre>
      </details>
    </aside>
  );
});
