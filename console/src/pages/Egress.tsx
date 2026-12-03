import { FormEvent, useCallback, useEffect, useState } from "react";
import { changeOperationBan, changeRevocation, getAudit, getOperationBans, getRevocations, type AuditRecord, type BannedOperation, type Failure, type Outcome, type RevokedAccount } from "../api";
import { Confirm, ErrorNotice, Field, Notice, PoolSelect, Time, usePoolChoice, type Ctx } from "../ui";

export function Egress({ ctx }: { ctx: Ctx }) {
  const [pools, pool, setPool] = usePoolChoice(ctx.pools, "egress");
  return (
    <div>
      <div className="filters">
        <PoolSelect pools={pools} value={pool} onChange={setPool} />
      </div>
      {ctx.pools && pools.length === 0 ? <p>没有出站池。</p> : null}
      <Audit />
      {pool ? <Revocations key={"rev" + pool} pool={pool} canWrite={ctx.canWrite} /> : null}
      {pool ? <OperationBans key={"ban" + pool} pool={pool} canWrite={ctx.canWrite} /> : null}
    </div>
  );
}

function Audit() {
  const [traceID, setTraceID] = useState("");
  const [decisionID, setDecisionID] = useState("");
  const [outcome, setOutcome] = useState("");
  const [limit, setLimit] = useState("50");
  const [records, setRecords] = useState<AuditRecord[] | null>(null);
  const [error, setError] = useState<Failure | null>(null);

  const load = useCallback(
    async (e?: FormEvent) => {
      e?.preventDefault();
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
    <section aria-labelledby="audit-h" className="section">
      <h3 id="audit-h">gateway-authz 审计</h3>
      <form className="filters" onSubmit={(e) => void load(e)} aria-label="审计筛选">
        <Field label="trace id"><input value={traceID} onChange={(e) => setTraceID(e.target.value)} /></Field>
        <Field label="判定编号"><input value={decisionID} onChange={(e) => setDecisionID(e.target.value)} /></Field>
        <Field label="结果"><input value={outcome} onChange={(e) => setOutcome(e.target.value)} /></Field>
        <Field label="最多几条">
          <select value={limit} onChange={(e) => setLimit(e.target.value)}>
            {["20", "50", "100", "200"].map((n) => <option key={n}>{n}</option>)}
          </select>
        </Field>
        <div className="actions"><button type="submit" className="primary">查询</button></div>
      </form>
      <ErrorNotice error={error} />
      {records && records.length === 0 ? <p>没有符合条件的记录。</p> : null}
      {records && records.length > 0 ? (
        <div className="table-wrap">
          <table>
            <caption className="sr-only">最近的审计记录，新的在前</caption>
            <thead>
              <tr>
                <th scope="col">时间</th><th scope="col">结果</th><th scope="col">原因</th><th scope="col">账户</th>
                <th scope="col">操作</th><th scope="col">租户</th><th scope="col">判定编号</th><th scope="col">trace id</th>
              </tr>
            </thead>
            <tbody>
              {records.map((r, i) => (
                <tr key={i}>
                  <td><Time iso={r.timestamp} /></td>
                  <td>{r.outcome}</td>
                  <td>{r.reason}</td>
                  <td>{r.account}</td>
                  <td>{r.operation_id}</td>
                  <td>{r.tenant}</td>
                  <td>{r.decision_id}</td>
                  <td>{r.trace_id}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : null}
    </section>
  );
}

function Revocations({ pool, canWrite }: { pool: string; canWrite: boolean }) {
  const [rows, setRows] = useState<RevokedAccount[] | null>(null);
  const [error, setError] = useState<Failure | null>(null);
  const [account, setAccount] = useState("");
  const [reason, setReason] = useState("");
  const [action, setAction] = useState<"revoke" | "restore" | null>(null);
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState<Failure | null>(null);
  const [done, setDone] = useState("");

  const load = useCallback(async () => {
    const r = await getRevocations(pool);
    if (r.ok) {
      setError(null);
      setRows(r.data.revoked_accounts ?? []);
    } else {
      setRows(null);
      setError(r);
    }
  }, [pool]);
  useEffect(() => {
    void load();
  }, [load]);

  async function send() {
    if (!action) return;
    setBusy(true);
    const r = await changeRevocation({ pool, account_id: account.trim(), revoked: action === "revoke", reason: reason.trim() });
    setBusy(false);
    setAction(null);
    if (!r.ok) return setProblem(r);
    setProblem(null);
    setDone(outcomeText(r.data));
    setReason("");
    void load();
  }

  return (
    <section aria-labelledby="rev-h" className="section">
      <h3 id="rev-h">撤销（池 {pool}）</h3>
      <ErrorNotice error={error} />
      {rows && rows.length === 0 ? <p>撤销表是空的。</p> : null}
      {rows && rows.length > 0 ? (
        <div className="table-wrap">
          <table>
            <caption className="sr-only">当前被撤销的账户</caption>
            <thead>
              <tr>
                <th scope="col">账户</th><th scope="col">撤销时间</th><th scope="col">撤销者</th><th scope="col">原因</th>
                {canWrite ? <th scope="col"><span className="sr-only">操作</span></th> : null}
              </tr>
            </thead>
            <tbody>
              {rows.map((r) => (
                <tr key={r.account_id}>
                  <td>{r.account_id}</td>
                  <td><Time iso={r.revoked_at} /></td>
                  <td>{r.revoked_by}</td>
                  <td>{r.reason}</td>
                  {canWrite ? <td><button type="button" onClick={() => setAccount(r.account_id)}>填入下面的表单</button></td> : null}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : null}
      {done ? <Notice>{done}</Notice> : null}
      {canWrite ? (
        <form className="panel" aria-label="撤销或恢复账户" onSubmit={(e) => e.preventDefault()}>
          <div className="filters">
            <Field label="账户"><input value={account} maxLength={256} required onChange={(e) => setAccount(e.target.value)} /></Field>
            <Field label="理由（必填）"><input value={reason} maxLength={512} required onChange={(e) => setReason(e.target.value)} /></Field>
          </div>
          <ErrorNotice error={problem} />
          {action ? (
            <Confirm
              busy={busy}
              confirmLabel={action === "revoke" ? "确认撤销" : "确认恢复"}
              onConfirm={() => void send()}
              onCancel={() => setAction(null)}
              message={action === "revoke" ? <>立即撤销账户 <strong>{account.trim()}</strong>：它在池 {pool} 里的下一个请求起被拒绝。理由：{reason.trim()}</> : <>恢复账户 <strong>{account.trim()}</strong>：它在池 {pool} 里的下一个请求起可以通过。理由：{reason.trim()}</>}
            />
          ) : (
            <div className="row">
              <button type="button" className="primary" onClick={() => account.trim() && reason.trim() ? setAction("revoke") : setProblem(missing())}>撤销…</button>
              <button type="button" onClick={() => account.trim() && reason.trim() ? setAction("restore") : setProblem(missing())}>恢复…</button>
            </div>
          )}
        </form>
      ) : null}
    </section>
  );
}

function missing(): Failure {
  return { ok: false, status: 0, message: "账户和理由都要填", body: {} };
}

function outcomeText(o: Outcome): string {
  const changed = o.changed === undefined ? "" : o.changed ? "，已改变" : "，本来就是这个状态";
  return `${o.outcome}${changed}`;
}

function OperationBans({ pool, canWrite }: { pool: string; canWrite: boolean }) {
  const [rows, setRows] = useState<BannedOperation[] | null>(null);
  const [error, setError] = useState<Failure | null>(null);
  const [operation, setOperation] = useState("");
  const [reason, setReason] = useState("");
  const [action, setAction] = useState<"ban" | "unban" | null>(null);
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState<Failure | null>(null);
  const [done, setDone] = useState("");

  const load = useCallback(async () => {
    const r = await getOperationBans(pool);
    if (r.ok) {
      setError(null);
      setRows(r.data.banned_operations ?? []);
    } else {
      setRows(null);
      setError(r);
    }
  }, [pool]);
  useEffect(() => {
    void load();
  }, [load]);

  async function send() {
    if (!action) return;
    setBusy(true);
    const r = await changeOperationBan({ pool, operation_id: operation.trim(), banned: action === "ban", reason: reason.trim() });
    setBusy(false);
    setAction(null);
    if (!r.ok) return setProblem(r);
    setProblem(null);
    setDone(`${operation.trim()}：${outcomeText(r.data)}`);
    setReason("");
    void load();
  }

  return (
    <section aria-labelledby="ban-h" className="section">
      <h3 id="ban-h">操作封禁（池 {pool}）</h3>
      <ErrorNotice error={error} />
      {rows && rows.length === 0 ? <p>没有被封禁的操作。</p> : null}
      {rows && rows.length > 0 ? (
        <div className="table-wrap">
          <table>
            <caption className="sr-only">当前被封禁的操作</caption>
            <thead>
              <tr>
                <th scope="col">操作</th><th scope="col">封禁时间</th><th scope="col">封禁者</th><th scope="col">原因</th>
                {canWrite ? <th scope="col"><span className="sr-only">操作</span></th> : null}
              </tr>
            </thead>
            <tbody>
              {rows.map((r) => (
                <tr key={r.operation_id}>
                  <td>{r.operation_id}</td>
                  <td><Time iso={r.banned_at} /></td>
                  <td>{r.banned_by}</td>
                  <td>{r.reason}</td>
                  {canWrite ? <td><button type="button" onClick={() => setOperation(r.operation_id)}>填入下面的表单</button></td> : null}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : null}
      {done ? <Notice>{done}</Notice> : null}
      {canWrite ? (
        <form className="panel" aria-label="封禁或解封操作" onSubmit={(e) => e.preventDefault()}>
          <div className="filters">
            <Field label="操作 id"><input value={operation} maxLength={256} required onChange={(e) => setOperation(e.target.value)} /></Field>
            <Field label="理由（必填）"><input value={reason} maxLength={512} required onChange={(e) => setReason(e.target.value)} /></Field>
          </div>
          <ErrorNotice error={problem} />
          {action ? (
            <Confirm
              busy={busy}
              confirmLabel={action === "ban" ? "确认封禁" : "确认解封"}
              onConfirm={() => void send()}
              onCancel={() => setAction(null)}
              message={action === "ban" ? <>立即封禁操作 <strong>{operation.trim()}</strong>：池 {pool} 里它的下一个请求起被拒绝。理由：{reason.trim()}</> : <>解封操作 <strong>{operation.trim()}</strong>。理由：{reason.trim()}</>}
            />
          ) : (
            <div className="row">
              <button type="button" className="primary" onClick={() => operation.trim() && reason.trim() ? setAction("ban") : setProblem({ ...missing(), message: "操作 id 和理由都要填" })}>封禁…</button>
              <button type="button" onClick={() => operation.trim() && reason.trim() ? setAction("unban") : setProblem({ ...missing(), message: "操作 id 和理由都要填" })}>解封…</button>
            </div>
          )}
        </form>
      ) : null}
    </section>
  );
}
