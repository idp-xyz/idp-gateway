import { FormEvent, useCallback, useEffect, useState } from "react";
import { addBlock, getBlocks, removeBlock, type Block, type Failure } from "../api";
import { Badge, Confirm, ErrorNotice, Field, LoadError, Loading, Notice, PoolSelect, Time, Trunc, fromLocalInput, usePoolChoice, type Ctx } from "../ui";

const KIND_LABEL = { subject: "调用方", tenant: "租户" } as const;

export function Blocks({ ctx, params }: { ctx: Ctx; params: URLSearchParams }) {
  const [pools, pool, setPool] = usePoolChoice(ctx.pools, "ingress", params, "blocks");
  const [blocks, setBlocks] = useState<Block[] | null>(null);
  const [error, setError] = useState<Failure | null>(null);
  const [done, setDone] = useState("");

  const load = useCallback(async () => {
    if (!pool) return;
    const r = await getBlocks(pool);
    if (r.ok) {
      setError(null);
      setBlocks(r.data.blocks);
    } else {
      setBlocks(null);
      setError(r);
    }
  }, [pool]);

  useEffect(() => {
    setDone("");
    void load();
  }, [load]);

  if (ctx.pools && pools.length === 0) return <p className="empty">没有入口池。封禁只在入口池上有；出站池的撤销和操作封禁在「出站」页。</p>;

  return (
    <div className="stack">
      <div className="form-grid">
        <PoolSelect pools={pools} value={pool} onChange={setPool} />
      </div>
      {done ? <Notice>{done}</Notice> : null}
      <LoadError what="封禁表" error={error} onRetry={() => void load()} />
      {ctx.canWrite && pool ? (
        <AddForm
          key={params.toString() + pool}
          pool={pool}
          initial={{ kind: params.get("kind") === "tenant" ? "tenant" : "subject", value: params.get("value") ?? "", backend: params.get("backend") ?? "" }}
          onStart={() => setDone("")}
          onDone={(m) => {
            setDone(m);
            void load();
          }}
        />
      ) : null}
      <h2>当前的封禁</h2>
      {blocks === null && !error ? <Loading label="正在读取封禁表" lines={3} /> : null}
      {blocks === null ? null : blocks.length === 0 ? (
        <p className="empty">{pool} 上没有封禁。</p>
      ) : (
        <BlockTable
          blocks={blocks}
          canWrite={ctx.canWrite}
          pool={pool}
          onDone={(m) => {
            setDone(m);
            void load();
          }}
        />
      )}
    </div>
  );
}

function AddForm({ pool, initial, onStart, onDone }: { pool: string; initial: { kind: "subject" | "tenant"; value: string; backend: string }; onStart: () => void; onDone: (message: string) => void }) {
  const [kind, setKind] = useState(initial.kind);
  const [value, setValue] = useState(initial.value);
  const [backend, setBackend] = useState(initial.backend);
  const [expires, setExpires] = useState("");
  const [reason, setReason] = useState("");
  const [confirming, setConfirming] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<Failure | string | null>(null);

  function review(e: FormEvent) {
    e.preventDefault();
    setError(null);
    if (expires && !fromLocalInput(expires)) return setError("到期时间读不懂");
    if (expires && fromLocalInput(expires)!.getTime() <= Date.now()) return setError("到期时间要晚于现在");
    setConfirming(true);
  }

  async function send() {
    onStart();
    setBusy(true);
    const exp = fromLocalInput(expires);
    const r = await addBlock({
      pool, kind, value: value.trim(), reason: reason.trim(),
      ...(backend.trim() ? { backend: backend.trim() } : {}),
      ...(exp ? { expires_at: exp.toISOString() } : {}),
    });
    setBusy(false);
    setConfirming(false);
    if (!r.ok) {
      setError(r.status === 409 ? `这个对象已经被封了（${r.message}）。` : r);
      return;
    }
    // 500 且带 error 不会走到这里（r.ok 为假）；到这里就是已生效且已落盘。
    onDone(`已封禁 ${KIND_LABEL[kind]} ${value.trim()}，下一个请求起生效。`);
    setValue("");
    setReason("");
  }

  const scope = backend.trim() ? `在后端 ${backend.trim()} 上` : "在所有后端上";
  return (
    <form onSubmit={review} className="panel" aria-labelledby="add-block">
      <h2 id="add-block">新增封禁（池 {pool}）</h2>
      <div className="form-grid">
        <Field label="对象种类">
          <select value={kind} onChange={(e) => setKind(e.target.value as "subject" | "tenant")}>
            <option value="subject">调用方（subject）</option>
            <option value="tenant">租户（tenant）</option>
          </select>
        </Field>
        <Field label="对象的值">
          <input value={value} maxLength={256} required onChange={(e) => setValue(e.target.value)} />
        </Field>
        <Field label="只封这个后端" hint="可不填，不填就封所有后端">
          <input value={backend} maxLength={256} onChange={(e) => setBackend(e.target.value)} />
        </Field>
        <Field label="到期时间" hint="可不填，不填就不到期，要手动解封">
          <input type="datetime-local" value={expires} onChange={(e) => setExpires(e.target.value)} />
        </Field>
        <Field label="理由（必填）">
          <input value={reason} maxLength={512} required onChange={(e) => setReason(e.target.value)} />
        </Field>
      </div>
      <ErrorNotice error={error} />
      {confirming ? (
        <Confirm
          busy={busy}
          confirmLabel="确认封禁"
          onConfirm={() => void send()}
          onCancel={() => setConfirming(false)}
          message={
            <>
              立即拦截 <strong>{KIND_LABEL[kind]} {value.trim()}</strong> {scope}的所有请求，从下一个请求起生效；已经转给后端、正在进行的请求不会被切断。
              {expires ? <>到期时间 {expires.replace("T", " ")}。</> : "不设到期，要手动解封。"}理由：{reason.trim()}
            </>
          }
        />
      ) : (
        <div className="form-actions">
          <button type="submit" className="btn btn-primary">
            封禁…
          </button>
        </div>
      )}
    </form>
  );
}

function BlockTable({ blocks, canWrite, pool, onDone }: { blocks: Block[]; canWrite: boolean; pool: string; onDone: (m: string) => void }) {
  const [removing, setRemoving] = useState<Block | null>(null);
  return (
    <>
      <div className="panel panel-flush table-wrap">
        <table>
          <thead>
            <tr>
              <th scope="col">对象（后端）</th>
              <th scope="col">理由（谁封的 · 时间）</th>
              <th scope="col">到期</th>
              <th scope="col">状态</th>
              {canWrite ? (
                <th scope="col" className="actions-cell">
                  <span className="sr-only">操作</span>
                </th>
              ) : null}
            </tr>
          </thead>
          <tbody>
            {blocks.map((b) => (
              <tr key={b.id} className={b.expired ? "dim" : undefined}>
                <td>
                  <span className="cell">
                    <span className="muted">{KIND_LABEL[b.kind] ?? b.kind}</span>
                    <Trunc value={b.value} size="md" copy label="对象" />
                  </span>
                  <span className="cell-sub">{b.backend ? `只封后端 ${b.backend}` : "所有后端"}</span>
                </td>
                <td>
                  <Trunc value={b.reason} size="lg" />
                  <span className="cell-sub">
                    <span className="cell">
                      <Trunc value={b.by} size="sm" /> · <Time iso={b.at} />
                    </span>
                  </span>
                </td>
                <td>{b.expires_at ? <Time iso={b.expires_at} /> : "不到期"}</td>
                <td>
                  {b.expired ? <Badge tone="unknown">已过期</Badge> : <Badge tone="alarm">拦截中</Badge>}
                  {b.expired ? <span className="cell-sub">不再拦截</span> : null}
                </td>
                {canWrite ? (
                  <td className="actions-cell">
                    <button type="button" className="btn btn-sm" onClick={() => setRemoving(b)}>
                      解封…
                    </button>
                  </td>
                ) : null}
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {removing ? (
        <RemoveForm
          key={removing.id}
          pool={pool}
          block={removing}
          onCancel={() => setRemoving(null)}
          onDone={(m) => {
            setRemoving(null);
            onDone(m);
          }}
        />
      ) : null}
    </>
  );
}

function RemoveForm({ pool, block, onCancel, onDone }: { pool: string; block: Block; onCancel: () => void; onDone: (m: string) => void }) {
  const [reason, setReason] = useState("");
  const [confirming, setConfirming] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<Failure | null>(null);

  async function send() {
    setBusy(true);
    const r = await removeBlock({ pool, id: block.id, reason: reason.trim() });
    setBusy(false);
    if (!r.ok) {
      setConfirming(false);
      setError(r);
      return;
    }
    onDone(`已解封 ${KIND_LABEL[block.kind]} ${block.value}。`);
  }

  return (
    <form
      className="panel"
      aria-label="解封"
      onSubmit={(e) => {
        e.preventDefault();
        setConfirming(true);
      }}
    >
      <h2>解封 {KIND_LABEL[block.kind]} {block.value}</h2>
      <div className="form-grid">
        <Field label="理由（必填）">
          <input value={reason} maxLength={512} required onChange={(e) => setReason(e.target.value)} />
        </Field>
      </div>
      <ErrorNotice error={error} />
      {confirming ? (
        <Confirm
          busy={busy}
          confirmLabel="确认解封"
          onConfirm={() => void send()}
          onCancel={() => setConfirming(false)}
          message={<>解除对 <strong>{KIND_LABEL[block.kind]} {block.value}</strong>{block.backend ? `（后端 ${block.backend}）` : ""} 的封禁：从下一个请求起不再被拦截。理由：{reason.trim()}</>}
        />
      ) : (
        <div className="form-actions">
          <button type="submit" className="btn btn-primary">
            解封…
          </button>
          <button type="button" className="btn" onClick={onCancel}>
            取消
          </button>
        </div>
      )}
    </form>
  );
}
