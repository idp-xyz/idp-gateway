import { FormEvent, useCallback, useEffect, useState } from "react";
import { getLimits, removeRule, upsertRule, type Dimension, type Failure, type LimitRule, type LimitTable } from "../api";
import { Badge, Confirm, ErrorNotice, Field, LoadError, Loading, Notice, PoolSelect, Time, Trunc, usePoolChoice, type Ctx } from "../ui";

const DIMENSIONS: { id: Dimension; label: string }[] = [
  { id: "backend", label: "后端 backend" },
  { id: "subject", label: "调用方 subject" },
  { id: "tenant", label: "租户 tenant" },
  { id: "route", label: "路由 route" },
];

// 文件的语义：速率是 max_requests / window_seconds；突发（桶容量）不写时就是 max_requests，写了不得超过它。
export function rateText(r: LimitRule): string {
  return `每 ${r.window_seconds} 秒 ${r.max_requests} 个 / 突发 ${r.burst ?? r.max_requests}`;
}

function matchText(r: LimitRule): string {
  const m = r.match;
  if (!m) return "全部（共用规则）";
  return (["backend", "subject", "tenant"] as const).filter((k) => m[k] !== undefined).map((k) => `${k}=${m[k]}`).join("，");
}

type Editing = { mode: "new" } | { mode: "edit"; rule: LimitRule };

export function Limits({ ctx, params }: { ctx: Ctx; params: URLSearchParams }) {
  const [pools, pool, setPool] = usePoolChoice(ctx.pools, "ingress", params, "limits");
  const [table, setTable] = useState<LimitTable | null>(null);
  const [error, setError] = useState<Failure | null>(null);
  const [notice, setNotice] = useState<{ tone: "ok" | "warn"; text: string } | null>(null);
  const [editing, setEditing] = useState<Editing | null>(null);
  const [removing, setRemoving] = useState<LimitRule | null>(null);

  const load = useCallback(async () => {
    if (!pool) return;
    const r = await getLimits(pool);
    if (r.ok) {
      setError(null);
      setTable(r.data);
    } else {
      setTable(null);
      setError(r);
    }
  }, [pool]);

  useEffect(() => {
    setEditing(null);
    setRemoving(null);
    setNotice(null);
    void load();
  }, [load]);

  if (ctx.pools && pools.length === 0) return <p className="empty">没有入口池。额度只在入口池上有。</p>;

  // 409：别人改过。关掉表单、重读，不带着旧版本再发一次。
  async function onConflict(r: Failure) {
    setEditing(null);
    setRemoving(null);
    setNotice({ tone: "warn", text: `别人刚改过这份额度（现在的版本是 ${String(r.body.current_version ?? "?")}），已经重新读取。请对照新的表再改一次。` });
    await load();
  }

  function done(text: string) {
    setEditing(null);
    setRemoving(null);
    setNotice({ tone: "ok", text });
    void load();
  }

  return (
    <div className="stack">
      <div className="form-grid">
        <PoolSelect pools={pools} value={pool} onChange={setPool} />
      </div>
      <LoadError what="额度表" error={error} onRetry={() => void load()} />
      {!table && !error ? <Loading label="正在读取额度表" lines={4} /> : null}
      {notice ? <Notice tone={notice.tone}>{notice.text}</Notice> : null}
      {table ? (
        <>
          <p>
            版本 <code>{table.version}</code>，读于 <Time iso={table.read_at} />，{table.rules.length} 条规则，{table.buckets} 个桶。
          </p>
          {table.last_load_error ? (
            <Notice tone="alarm">
              上次读额度文件失败，现在用的是旧表：{table.last_load_error.error}（<Time iso={table.last_load_error.at} />）
            </Notice>
          ) : (
            <p>
              <Badge tone="ok">上次读取正常</Badge>
            </p>
          )}
          <div className="panel panel-flush table-wrap">
            <table>
              <thead>
                <tr>
                  <th scope="col">规则 id</th>
                  <th scope="col">计数的维度</th>
                  <th scope="col">适用于（match；取代 replaces）</th>
                  <th scope="col">速率</th>
                  {ctx.canWrite ? (
                    <th scope="col" className="actions-cell">
                      <span className="sr-only">操作</span>
                    </th>
                  ) : null}
                </tr>
              </thead>
              <tbody>
                {table.rules.map((r) => (
                  <tr key={r.id}>
                    <td><Trunc value={r.id} size="md" copy label="规则 id" /></td>
                    <td>{r.key_dimensions.join("、")}</td>
                    <td>
                      <Trunc value={matchText(r)} size="lg" />
                      {r.replaces && r.replaces.length > 0 ? <span className="cell-sub"><Trunc value={`取代 ${r.replaces.join("、")}`} size="lg" /></span> : null}
                    </td>
                    <td>{rateText(r)}</td>
                    {ctx.canWrite ? (
                      <td className="actions-cell">
                        <button type="button" className="btn btn-sm" onClick={() => { setRemoving(null); setEditing({ mode: "edit", rule: r }); }}>
                          修改…
                        </button>
                        <button type="button" className="btn btn-sm" onClick={() => { setEditing(null); setRemoving(r); }}>
                          删除…
                        </button>
                      </td>
                    ) : null}
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          {ctx.canWrite ? (
            <div>
              <button type="button" className="btn" onClick={() => { setRemoving(null); setEditing({ mode: "new" }); }}>
                添加规则…
              </button>
            </div>
          ) : null}
          {editing && ctx.canWrite ? (
            <RuleForm
              key={editing.mode === "edit" ? editing.rule.id : "new"}
              pool={pool}
              table={table}
              editing={editing}
              onCancel={() => setEditing(null)}
              onConflict={(r) => void onConflict(r)}
              onDone={done}
            />
          ) : null}
          {removing && ctx.canWrite ? (
            <RemoveRuleForm key={removing.id} pool={pool} table={table} rule={removing} onCancel={() => setRemoving(null)} onConflict={(r) => void onConflict(r)} onDone={done} />
          ) : null}
        </>
      ) : null}
    </div>
  );
}

const RESET_NOTE = "换表之后各个桶都重置为满：正在被限速的调用方会马上重新有一整桶额度。";

function RuleForm({
  pool, table, editing, onCancel, onConflict, onDone,
}: {
  pool: string; table: LimitTable; editing: Editing; onCancel: () => void; onConflict: (r: Failure) => void; onDone: (text: string) => void;
}) {
  const orig = editing.mode === "edit" ? editing.rule : null;
  const [id, setId] = useState(orig?.id ?? "");
  const [dims, setDims] = useState<Dimension[]>(orig?.key_dimensions ?? []);
  const [max, setMax] = useState(String(orig?.max_requests ?? ""));
  const [win, setWin] = useState(String(orig?.window_seconds ?? ""));
  const [burst, setBurst] = useState(orig?.burst !== undefined ? String(orig.burst) : "");
  const [mBackend, setMBackend] = useState(orig?.match?.backend ?? "");
  const [mSubject, setMSubject] = useState(orig?.match?.subject ?? "");
  const [mTenant, setMTenant] = useState(orig?.match?.tenant ?? "");
  const [replaces, setReplaces] = useState<string[]>(orig?.replaces ?? []);
  const [reason, setReason] = useState("");
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState<Failure | string | null>(null);
  const [confirming, setConfirming] = useState(false);

  const hasMatch = !!(mBackend.trim() || mSubject.trim() || mTenant.trim());

  function build(): LimitRule | string {
    const m = Number(max), w = Number(win);
    if (!id.trim()) return "规则 id 要填";
    if (dims.length === 0) return "计数的维度至少选一个";
    if (!Number.isInteger(m) || m < 1) return "max_requests 要是正整数";
    if (!Number.isInteger(w) || w < 1) return "window_seconds 要是正整数";
    const rule: LimitRule = { id: id.trim(), key_dimensions: dims, max_requests: m, window_seconds: w };
    if (burst.trim()) {
      const b = Number(burst);
      if (!Number.isInteger(b) || b < 1 || b > m) return "突发要在 1 和 max_requests 之间";
      rule.burst = b;
    }
    if (hasMatch) {
      rule.match = {};
      if (mBackend.trim()) rule.match.backend = mBackend.trim();
      if (mSubject.trim()) rule.match.subject = mSubject.trim();
      if (mTenant.trim()) rule.match.tenant = mTenant.trim();
    }
    if (replaces.length > 0) rule.replaces = replaces;
    return rule;
  }

  function review(e: FormEvent) {
    e.preventDefault();
    const rule = build();
    if (typeof rule === "string") return setProblem(rule);
    if (editing.mode === "new" && table.rules.some((r) => r.id === rule.id)) return setProblem(`规则 ${rule.id} 已经有了；要改它请用那一行的「修改」。`);
    setProblem(null);
    setConfirming(true);
  }

  async function send() {
    const rule = build();
    if (typeof rule === "string") return;
    setBusy(true);
    const r = await upsertRule({ pool, rule, expected_version: table.version, reason: reason.trim() });
    setBusy(false);
    setConfirming(false);
    if (r.ok) return onDone(`规则 ${rule.id} 已${orig ? "修改" : "添加"}，新版本 ${String(r.data.version ?? "")}，立即生效。`);
    if (r.status === 409) return onConflict(r);
    setProblem(r); // 422 的校验信息就写在表单旁边，表单留着让人改。
  }

  const others = table.rules.filter((r) => r.id !== id.trim() && !r.match);
  const toggle = <T,>(list: T[], v: T) => (list.includes(v) ? list.filter((x) => x !== v) : [...list, v]);

  return (
    <form className="panel" onSubmit={review} aria-label={orig ? `修改规则 ${orig.id}` : "添加规则"}>
      <h2>{orig ? `修改规则 ${orig.id}` : "添加规则"}（池 {pool}，基于版本 {table.version}）</h2>
      <div className="form-grid">
        <Field label="规则 id">
          <input value={id} maxLength={256} required readOnly={!!orig} onChange={(e) => setId(e.target.value)} />
        </Field>
        <fieldset className="field span-2">
          <legend className="field-label">计数的维度（按它们的组合各记一个桶）</legend>
          <div className="check-group">
            {DIMENSIONS.map((d) => (
              <label key={d.id} className="check">
                <input type="checkbox" checked={dims.includes(d.id)} onChange={() => setDims(toggle(dims, d.id))} /> {d.label}
              </label>
            ))}
          </div>
        </fieldset>
        <Field label="max_requests" hint="每个窗口几个">
          <input type="number" min={1} value={max} required onChange={(e) => setMax(e.target.value)} />
        </Field>
        <Field label="window_seconds" hint="窗口几秒">
          <input type="number" min={1} value={win} required onChange={(e) => setWin(e.target.value)} />
        </Field>
        <Field label="突发 burst" hint="可不填。桶的容量，不填就等于 max_requests，不得超过它">
          <input type="number" min={1} value={burst} onChange={(e) => setBurst(e.target.value)} />
        </Field>
        <Field label="match 后端" hint="可不填">
          <input value={mBackend} onChange={(e) => setMBackend(e.target.value)} />
        </Field>
        <Field label="match 调用方" hint="可不填">
          <input value={mSubject} onChange={(e) => setMSubject(e.target.value)} />
        </Field>
        <Field label="match 租户" hint="可不填">
          <input value={mTenant} onChange={(e) => setMTenant(e.target.value)} />
        </Field>
        {hasMatch && others.length > 0 ? (
          <fieldset className="field span-2">
            <legend className="field-label">取代哪几条共用规则（replaces）</legend>
            <div className="check-group">
              {others.map((r) => (
                <label key={r.id} className="check">
                  <input type="checkbox" checked={replaces.includes(r.id)} onChange={() => setReplaces(toggle(replaces, r.id))} /> {r.id}
                </label>
              ))}
            </div>
          </fieldset>
        ) : null}
        <Field label="理由（必填）">
          <input value={reason} maxLength={512} required onChange={(e) => setReason(e.target.value)} />
        </Field>
      </div>
      <p className="muted section-gap">{RESET_NOTE}</p>
      <ErrorNotice error={problem} />
      {confirming ? (
        <Confirm
          busy={busy}
          confirmLabel="确认修改"
          onConfirm={() => void send()}
          onCancel={() => setConfirming(false)}
          message={<>立即把规则 <strong>{id.trim()}</strong> 改成 {Number.isInteger(Number(max)) ? `每 ${win} 秒 ${max} 个 / 突发 ${burst || max}` : ""}。{RESET_NOTE}理由：{reason.trim()}</>}
        />
      ) : (
        <div className="form-actions">
          <button type="submit" className="btn btn-primary">
            保存…
          </button>
          <button type="button" className="btn" onClick={onCancel}>
            取消
          </button>
        </div>
      )}
    </form>
  );
}

function RemoveRuleForm({
  pool, table, rule, onCancel, onConflict, onDone,
}: {
  pool: string; table: LimitTable; rule: LimitRule; onCancel: () => void; onConflict: (r: Failure) => void; onDone: (text: string) => void;
}) {
  const [reason, setReason] = useState("");
  const [busy, setBusy] = useState(false);
  const [confirming, setConfirming] = useState(false);
  const [problem, setProblem] = useState<Failure | null>(null);

  async function send() {
    setBusy(true);
    const r = await removeRule({ pool, id: rule.id, expected_version: table.version, reason: reason.trim() });
    setBusy(false);
    setConfirming(false);
    if (r.ok) return onDone(`规则 ${rule.id} 已删除，新版本 ${String(r.data.version ?? "")}。`);
    if (r.status === 409) return onConflict(r);
    setProblem(r);
  }

  return (
    <form className="panel" aria-label={`删除规则 ${rule.id}`} onSubmit={(e) => { e.preventDefault(); setConfirming(true); }}>
      <h2>删除规则 {rule.id}</h2>
      <div className="form-grid">
        <Field label="理由（必填）">
          <input value={reason} maxLength={512} required onChange={(e) => setReason(e.target.value)} />
        </Field>
      </div>
      <ErrorNotice error={problem} />
      {confirming ? (
        <Confirm busy={busy} confirmLabel="确认删除" onConfirm={() => void send()} onCancel={() => setConfirming(false)}
          message={<>立即删除规则 <strong>{rule.id}</strong>（{rateText(rule)}）。被它限制的请求不再受它限制。{RESET_NOTE}理由：{reason.trim()}</>} />
      ) : (
        <div className="form-actions">
          <button type="submit" className="btn btn-primary">删除…</button>
          <button type="button" className="btn" onClick={onCancel}>取消</button>
        </div>
      )}
    </form>
  );
}
