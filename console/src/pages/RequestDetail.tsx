// 请求页右边（窄屏时在列表下面）的详情：这一条请求的结果、一句话的结论、经过了什么、字段、能做的事、原始记录。
// 只用这一条的数据：没有逐步的耗时，没有「令牌有效」这一步（requestwords.ts 说明了原因）。
import { forwardRef } from "react";
import type { RequestRow } from "../api";
import { hrefOf } from "../router";
import { fieldsOf, journeyOf, markOf, pick, statusOf, verdictOf, type PoolKind, type Tone } from "../requestwords";
import type { useCallerNames } from "../names";
import { decisionSection, lookup } from "../wording";
import { requestHelp } from "../helpmap";
import { HowTo, Term } from "../helpui";
import { Badge, CodeText, CopyButton, Time } from "../ui";
import { requestHref } from "../lookup";
import type { Actions } from "./limits/actions";
import { RequestBodies } from "./RequestBodies";
import { blockFor, denyOf, Remedy, useGate } from "./requests/Remedy";

const rowId = (r: RequestRow) => `${r.at}|${r.gateway?.req_id ?? ""}`;
const DOT: Record<Tone, string> = { ok: "✓", warn: "!", alarm: "✕", unknown: "○" };

export const RequestDetail = forwardRef<HTMLElement, {
  row: RequestRow | null;
  kind: PoolKind;
  pool: string;
  testBackends?: string[];
  canWrite: boolean;
  act: Actions;
  // 封禁、额度或停用改过之后加一：重读「现在是什么在拦着它」
  rev: number;
  onReread: () => void;
  names: ReturnType<typeof useCallerNames>;
  onSearch: (q: string) => void;
}>(function RequestDetail({ row, kind, pool, testBackends, canWrite, act, rev, onReread, names, onSearch }, ref) {
  const gate = useGate(pool, kind, row, rev);
  // 没选中时不占地方：整个列表宽度留给路径
  if (!row) return null;
  const mark = markOf(row, kind);
  const verdict = verdictOf(row, kind);
  const journey = journeyOf(row, kind);
  const deny = denyOf(row);
  const help = requestHelp(row, deny?.reason, `${decisionSection(deny?.source, kind)}_reason`, statusOf(row));
  const fields = fieldsOf(row, kind, testBackends);
  const method = row.gateway?.method ?? "";
  const path = row.gateway?.path ?? "";
  const subject = pick(row, "subject");
  // 入口池的调用方在名单里就多一行名字（编号那一行照旧，能复制）
  const named = kind === "ingress" ? names.find(subject) : undefined;
  const backend = pick(row, "backend");
  const nameOf = (id: string) => (kind === "ingress" ? names.find(id)?.name : undefined) ?? id;
  // 图上的「调用方」：入口是调用方，出站是账户
  const onMap = kind === "egress" ? pick(row, "account") : subject;
  // 封禁表读到（或读不到）之后才给「封禁」还是「解封」：先给一个再换掉，手快的人会点错
  const block = gate.blocks.kind === "ok" ? blockFor(gate.blocks.data, row) : undefined;
  const settled = gate.blocks.kind === "ok" || gate.blocks.kind === "error";
  const link = new URL(requestHref(pool, row), window.location.href).href;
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
          "只有准入检查的记录，没有网关的记录"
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
      {help ? <div><HowTo to={help} about={mark.text} /></div> : null}

      <Remedy row={row} pool={pool} gate={gate} canWrite={canWrite} nameOf={nameOf} start={act.start} retry={onReread} />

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
            <dt>{f.label === "准入编号" ? <Term name="准入编号">{f.label}</Term> : f.label}</dt>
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
        {onMap ? <a className="btn btn-sm" href={hrefOf("overview", { sel: `caller:${pool}:${onMap}` })}>在图上看</a> : null}
        <button type="button" className="btn btn-sm" onClick={() => act.copy(link)}>复制这条的链接</button>
        {canWrite && kind === "ingress" && subject && settled && !block ? (
          <button type="button" className="btn btn-sm" onClick={() => act.start({ type: "block", target: { pool, id: subject, name: nameOf(subject), backend: "", backends: backend ? [backend] : [], recent: null } })}>封禁此调用方…</button>
        ) : null}
        {canWrite && block && denyOf(row)?.reason !== "CALLER_BLOCKED" ? (
          <button type="button" className="btn btn-sm" onClick={() => act.start({ type: "unblock", pool, block })}>解封…</button>
        ) : null}
      </div>
      {block && denyOf(row)?.reason !== "CALLER_BLOCKED" ? <p className="muted">{Date.parse(block.at) > Date.parse(row.at) ? "这条请求之后，它被封禁了" : "它现在封禁着"}：{block.reason}</p> : null}

      <details className="raw">
        <summary>原始记录（JSON）</summary>
        <pre>{JSON.stringify({ gateway: row.gateway, decisions: row.decisions }, null, 2)}</pre>
      </details>
    </aside>
  );
});
