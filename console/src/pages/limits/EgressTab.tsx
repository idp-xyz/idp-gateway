// 出站停用标签：出站池上停用的承运商账户和操作，一张表。「停用…」开表单（种类、值、理由）并在框里写明后果，恢复是确认框加理由。
import { FormEvent, useCallback, useEffect, useState } from "react";
import { changeOperationBan, changeRevocation, getOperationBans, getRevocations, type BannedOperation, type Failure, type Outcome, type RevokedAccount } from "../../api";
import { hrefOf } from "../../router";
import { classifyWrite, type WriteProblem } from "../../writes";
import { ExpiredNotice, WriteResult } from "../../writeui";
import { Field, LoadError, Loading, Modal, Person, Segmented, Time, Trunc, ago, type Ctx } from "../../ui";

export type Kind = "account" | "operation";
export type Row = { kind: Kind; name: string; reason: string; by: string; at: string };
export const WORD: Record<Kind, string> = { account: "账户", operation: "操作" };

export function EgressTab({ ctx, pool }: { ctx: Ctx; pool: string }) {
  const [accounts, setAccounts] = useState<RevokedAccount[] | null>(null);
  const [bans, setBans] = useState<BannedOperation[] | null>(null);
  const [accError, setAccError] = useState<Failure | null>(null);
  const [banError, setBanError] = useState<Failure | null>(null);
  const [done, setDone] = useState("");
  const [problem, setProblem] = useState<WriteProblem | null>(null);
  const [stopping, setStopping] = useState(false);
  const [restoring, setRestoring] = useState<Row | null>(null);

  const load = useCallback(async () => {
    const [a, b] = await Promise.all([getRevocations(pool), getOperationBans(pool)]);
    if (a.ok) {
      setAccError(null);
      setAccounts(a.data.revoked_accounts ?? []);
    } else {
      setAccounts(null);
      setAccError(a);
    }
    if (b.ok) {
      setBanError(null);
      setBans(b.data.banned_operations ?? []);
    } else {
      setBans(null);
      setBanError(b);
    }
  }, [pool]);
  useEffect(() => {
    void load();
  }, [load]);

  function finished(text: string, p: WriteProblem | null) {
    setDone(text);
    setProblem(p);
    if (!p || p.reread) void load();
  }

  const rows: Row[] = [
    ...(accounts ?? []).map((r) => ({ kind: "account" as const, name: r.account_id, reason: r.reason, by: r.revoked_by, at: r.revoked_at })),
    ...(bans ?? []).map((r) => ({ kind: "operation" as const, name: r.operation_id, reason: r.reason, by: r.banned_by, at: r.banned_at })),
  ];
  const loading = !accError && !banError && (accounts === null || bans === null);

  return (
    <>
      <p>出站池上能停的是承运商账户和操作；按调用方封禁只在入口池上有。停用从下一个请求起生效，每一次都记进修改记录。被拒绝的请求在「请求」页里：<a className="link-inline" href={hrefOf("requests", { pool, class: "blocked" })}>看 {pool} 上被拦下的请求</a>。</p>
      <WriteResult done={done} problem={problem} />
      <LoadError what="停用的账户" error={accError} onRetry={() => void load()} />
      <LoadError what="停用的操作" error={banError} onRetry={() => void load()} />
      {loading ? <Loading label="正在读取停用表" lines={2} /> : null}
      {ctx.canWrite ? (
        <div>
          <button type="button" className="btn btn-primary" onClick={() => setStopping(true)}>
            停用…
          </button>
        </div>
      ) : null}
      {accounts && bans && rows.length === 0 ? <p className="empty">{pool} 上没有停用的账户和操作。</p> : null}
      {rows.length > 0 ? (
        <div className="panel panel-flush table-wrap">
          <table>
            <caption className="sr-only">停用的账户和操作</caption>
            <thead>
              <tr>
                <th scope="col">种类</th>
                <th scope="col">名字</th>
                <th scope="col">原因</th>
                <th scope="col">谁 · 时间</th>
                {ctx.canWrite ? (
                  <th scope="col" className="actions-cell">
                    <span className="sr-only">恢复</span>
                  </th>
                ) : null}
              </tr>
            </thead>
            <tbody>
              {rows.map((r) => (
                <tr key={r.kind + r.name}>
                  <td>{WORD[r.kind]}</td>
                  <td><Trunc value={r.name} size="lg" copy label={WORD[r.kind]} /></td>
                  <td><Trunc value={r.reason} size="lg" /></td>
                  <td>
                    <Person id={r.by} size="sm" />
                    <span className="cell-sub"><Time iso={r.at} />（{ago(r.at)}）</span>
                  </td>
                  {ctx.canWrite ? (
                    <td className="actions-cell">
                      <button type="button" className="btn btn-sm" onClick={() => setRestoring(r)}>
                        恢复…
                      </button>
                    </td>
                  ) : null}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : null}
      <StopDialog
        pool={pool}
        open={stopping}
        onClose={() => setStopping(false)}
        onFinished={(t, p) => {
          setStopping(false);
          finished(t, p);
        }}
      />
      <RestoreDialog
        pool={pool}
        row={restoring}
        onClose={() => setRestoring(null)}
        onFinished={(t, p) => {
          setRestoring(null);
          finished(t, p);
        }}
      />
    </>
  );
}

// 结局写成话：changed 为假是「本来就是这个状态」。
function outcomeLine(o: Outcome, verb: "stop" | "restore", kind: Kind, name: string): string {
  const w = WORD[kind];
  const was = o.changed === false ? (verb === "stop" ? "，它本来就是停用的，没有变化" : "，它本来就没有被停用，没有变化") : "";
  return verb === "stop" ? `已停用${w} ${name}：它的下一个请求起被拒绝${was}。` : `已恢复${w} ${name}：它的下一个请求起可以通过${was}。`;
}

async function send(pool: string, kind: Kind, name: string, stop: boolean, reason: string) {
  return kind === "account"
    ? changeRevocation({ pool, account_id: name, revoked: stop, reason })
    : changeOperationBan({ pool, operation_id: name, banned: stop, reason });
}

// initial：从总览的图上来的时候，对象已经选好了，焦点直接落在理由上。
export function StopDialog({ pool, open, initial, onClose, onFinished }: { pool: string; open: boolean; initial?: { kind: Kind; name: string }; onClose: () => void; onFinished: (t: string, p: WriteProblem | null) => void }) {
  const [kind, setKind] = useState<Kind>("account");
  const [name, setName] = useState("");
  const [reason, setReason] = useState("");
  const [busy, setBusy] = useState(false);
  const [expired, setExpired] = useState(false);
  useEffect(() => {
    if (open) {
      if (initial) setKind(initial.kind);
      setName(initial?.name ?? "");
      setReason("");
      setExpired(false);
    }
  }, [open, initial?.kind, initial?.name]);

  async function submit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    const r = await send(pool, kind, name.trim(), true, reason.trim());
    setBusy(false);
    setExpired(!r.ok && r.status === 401);
    if (!r.ok && r.status === 401) return;
    if (!r.ok) return onFinished("", classifyWrite(r, "停用"));
    onFinished(outcomeLine(r.data, "stop", kind, name.trim()), null);
  }

  return (
    <Modal open={open} onClose={onClose} title={`停用账户或操作（池 ${pool}）`} busy={busy}>
      <form onSubmit={(e) => void submit(e)} className="stack" aria-label="停用账户或操作">
        <Segmented legend="停用的是" name="stop-kind" value={kind} onChange={setKind} options={[{ id: "account", label: "账户" }, { id: "operation", label: "操作" }]} />
        <Field label={kind === "account" ? "账户 id" : "操作 id"}>
          <input value={name} maxLength={256} required data-autofocus={initial ? undefined : "true"} onChange={(e) => setName(e.target.value)} />
        </Field>
        <Field label="理由（必填，会记进修改记录）">
          <input value={reason} maxLength={512} required data-autofocus={initial ? "true" : undefined} onChange={(e) => setReason(e.target.value)} />
        </Field>
        <div className="effects" role="status">
          <h3>点「确认停用」之后会发生什么</h3>
          <ul>
            <li>
              {kind === "account"
                ? `承运商账户 ${name.trim() || "（账户 id）"} 在池 ${pool} 里的下一个请求起被拒绝。`
                : `操作 ${name.trim() || "（操作 id）"} 在池 ${pool} 里的下一个请求起被拒绝。`}
            </li>
            <li>正在进行的请求不会被切断。要让它通过，用表里的「恢复…」。</li>
          </ul>
        </div>
        <ExpiredNotice show={expired} again="确认停用" />
        <div className="form-actions">
          <button type="button" className="btn" disabled={busy} onClick={onClose}>
            取消
          </button>
          <button type="submit" className="btn btn-danger" disabled={busy}>
            确认停用
          </button>
        </div>
      </form>
    </Modal>
  );
}

export function RestoreDialog({ pool, row, onClose, onFinished }: { pool: string; row: Row | null; onClose: () => void; onFinished: (t: string, p: WriteProblem | null) => void }) {
  const [reason, setReason] = useState("");
  const [busy, setBusy] = useState(false);
  const [expired, setExpired] = useState(false);
  useEffect(() => {
    setReason("");
    setExpired(false);
  }, [row?.name]);

  async function submit(e: FormEvent) {
    e.preventDefault();
    if (!row) return;
    setBusy(true);
    const r = await send(pool, row.kind, row.name, false, reason.trim());
    setBusy(false);
    setExpired(!r.ok && r.status === 401);
    if (!r.ok && r.status === 401) return;
    if (!r.ok) return onFinished("", classifyWrite(r, "恢复"));
    onFinished(outcomeLine(r.data, "restore", row.kind, row.name), null);
  }

  return (
    <Modal open={!!row} onClose={onClose} title={row ? `恢复${WORD[row.kind]} ${row.name}` : "恢复"} busy={busy}>
      {row ? (
        <form onSubmit={(e) => void submit(e)} className="stack" aria-label="恢复">
          <p>
            点「确认恢复」之后：{WORD[row.kind]} <strong>{row.name}</strong> 在池 {pool} 里的下一个请求起可以通过，不再被拒绝。
          </p>
          <Field label="理由（必填，会记进修改记录）">
            <input value={reason} maxLength={512} required data-autofocus="true" onChange={(e) => setReason(e.target.value)} />
          </Field>
          <ExpiredNotice show={expired} again="确认恢复" />
          <div className="form-actions">
            <button type="button" className="btn" disabled={busy} onClick={onClose}>
              取消
            </button>
            <button type="submit" className="btn btn-primary" disabled={busy}>
              确认恢复
            </button>
          </div>
        </form>
      ) : null}
    </Modal>
  );
}
