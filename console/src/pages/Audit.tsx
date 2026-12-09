// 出站审计：gateway-authz 的审计记录（原来「出站」页的上半）。工作包 2 会把它并进请求排查，在那之前留着这个入口。
import { FormEvent, useCallback, useEffect, useState } from "react";
import { getAudit, type AuditRecord, type Failure } from "../api";
import { hrefOf, updateParams } from "../router";
import { CodeText, Field, LoadError, Loading, Time, Trunc, type Ctx } from "../ui";

export function Audit({ params }: { ctx: Ctx; params: URLSearchParams }) {
  const [traceID, setTraceID] = useState(params.get("trace_id") ?? "");
  const [decisionID, setDecisionID] = useState(params.get("decision_id") ?? "");
  const [outcome, setOutcome] = useState(params.get("outcome") ?? "");
  const [limit, setLimit] = useState(params.get("limit") ?? "50");
  const [records, setRecords] = useState<AuditRecord[] | null>(null);
  const [error, setError] = useState<Failure | null>(null);

  const load = useCallback(
    async (e?: FormEvent) => {
      e?.preventDefault();
      updateParams("audit", { trace_id: traceID.trim(), decision_id: decisionID.trim(), outcome: outcome.trim(), limit });
      const r = await getAudit({ limit, trace_id: traceID.trim(), decision_id: decisionID.trim(), outcome: outcome.trim() });
      if (r.ok) {
        setError(null);
        setRecords(r.data.records);
      } else {
        setRecords(null);
        setError(r);
      }
    },
    [limit, traceID, decisionID, outcome],
  );
  useEffect(() => {
    void load();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  return (
    <div className="stack">
      <p>
        gateway-authz 对出站请求做的判定，新的在前。出站池上能停的是承运商账户和操作，在「限流与封禁」里：
        <a className="link-inline" href={hrefOf("limits", { tab: "egress" })}>去出站停用</a>。
      </p>
      <form className="panel" onSubmit={(e) => void load(e)} aria-label="审计筛选">
        <div className="form-grid">
          <Field label="trace id"><input value={traceID} onChange={(e) => setTraceID(e.target.value)} /></Field>
          <Field label="判定编号"><input value={decisionID} onChange={(e) => setDecisionID(e.target.value)} /></Field>
          <Field label="结果" hint="写原始的值，比如 DENY"><input value={outcome} onChange={(e) => setOutcome(e.target.value)} /></Field>
          <Field label="最多几条">
            <select value={limit} onChange={(e) => setLimit(e.target.value)}>
              {["20", "50", "100", "200"].map((n) => <option key={n}>{n}</option>)}
            </select>
          </Field>
        </div>
        <div className="form-actions"><button type="submit" className="btn btn-primary">查询</button></div>
      </form>
      <LoadError what="审计记录" error={error} onRetry={() => void load()} />
      {!records && !error ? <Loading label="正在读取审计记录" lines={3} /> : null}
      {records && records.length === 0 ? <p className="empty">没有符合条件的记录。</p> : null}
      {records && records.length > 0 ? (
        <div className="panel panel-flush table-wrap">
          <table>
            <caption className="sr-only">最近的审计记录，新的在前</caption>
            <thead>
              <tr>
                <th scope="col">时间</th><th scope="col">结果（原因）</th><th scope="col">账户（租户）</th>
                <th scope="col">操作</th><th scope="col">判定编号（trace id）</th>
              </tr>
            </thead>
            <tbody>
              {records.map((r, i) => (
                <tr key={i}>
                  <td><Time iso={r.timestamp} /></td>
                  <td>
                    <span className="clip"><CodeText section="authz_result" code={r.outcome} /></span>
                    {/* 判定行的 reason 是原因码；撤销与封禁的改动行里 reason 是操作员写的话，原样给出 */}
                    {r.reason ? (
                      <span className="cell-sub clip">
                        {r.event_type === "egress_decision" ? <CodeText section="authz_reason" code={r.reason} /> : <Trunc value={r.reason} size="md" />}
                      </span>
                    ) : null}
                  </td>
                  <td>
                    <Trunc value={r.account} size="md" copy label="账户" />
                    {r.tenant ? <span className="cell-sub"><Trunc value={r.tenant} size="sm" /></span> : null}
                  </td>
                  <td><Trunc value={r.operation_id} size="md" copy label="操作" /></td>
                  <td>
                    <Trunc value={r.decision_id} size="md" copy label="判定编号" />
                    {r.trace_id ? <span className="cell-sub"><Trunc value={r.trace_id} size="md" copy label="trace id" /></span> : null}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : null}
    </div>
  );
}
