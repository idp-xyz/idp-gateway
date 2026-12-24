// 在页面上建客户账号（docs/adr/ADR-0044.md 决定 3）：只有控制台接上了代建程序、登录的是操作员才有；没有就还是给一条在服务器上跑的命令。
// 密钥只来一次：只放在这个网页的内存里（换到别的页再回来还在），不进 localStorage，刷新或关掉就没了。
import { useEffect, useRef, useState, type FormEvent } from "react";
import { createClient, type Failure, type MadeClient, type NewClient } from "../../api";
import { CopyButton, Field, Modal, Notice, TechDetails } from "../../ui";
import { lookup } from "../../wording";
import { ExpiredNotice } from "../../writeui";

const REASON_MAX = 512;
const bytes = (s: string) => new TextEncoder().encode(s).length;

export type Made = MadeClient & { name: string };
let kept: { pool: string; made: Made } | null = null;
export const keptFor = (pool: string): Made | null => (kept?.pool === pool ? kept.made : null);

// 没建成时接着怎么办；没写的码只说原因。
const TODO: Record<string, string> = {
  tenant_exists: "是同一家，就让管服务器的人把它写进允许的公司里；不是，就换个名字。",
  name_taken: "换一个名字，或者在调用方页看看是不是已经接过了。",
  audience_not_allowed: "去掉不该给的应用，或者让管服务器的人把它加进允许的范围。",
  tenant_not_allowed: "刷新页面，重新选公司。",
  not_created: "过一会儿再试一次。",
  maybe_created: "先看下面的详情，再决定要不要重试。",
  downstream_unreachable: "先在调用方页或 Gatekeeper 里看有没有这个名字，没有再重试。",
};

type Ask = Omit<NewClient, "reason">;

export function Create({ ask, company, lacks, made, onMade }: { ask: Ask; company: string; lacks: string[]; made: Made | null; onMade: (made: Made | null) => void }) {
  const [open, setOpen] = useState(false);
  const [failure, setFailure] = useState<Failure | null>(null);
  const [busy, setBusy] = useState(false);
  const result = useRef<HTMLDivElement>(null);
  // 刷新、关掉之前浏览器问一句：密钥还没收起来
  useEffect(() => {
    if (!made) return;
    const hold = (e: BeforeUnloadEvent) => e.preventDefault();
    window.addEventListener("beforeunload", hold);
    return () => window.removeEventListener("beforeunload", hold);
  }, [made]);
  const finish = (next: Made | null, wrong: Failure | null) => {
    if (next) onMade(next);
    setFailure(wrong);
    setOpen(false);
    // 框关了之后焦点落在结果上
    window.setTimeout(() => result.current?.focus(), 0);
  };
  const code = typeof failure?.body.error === "string" ? failure.body.error : "";
  const detail = typeof failure?.body.detail === "string" ? failure.body.detail : "";
  return (
    <section className="panel stack" aria-labelledby="ob-2">
      <div className="out-head">
        <h2 id="ob-2">2　建账号</h2>
        {made ? null : lacks.length ? <span className="muted">还差：{lacks.join("、")}</span> : <button type="button" className="btn btn-primary" onClick={() => setOpen(true)}>建账号…</button>}
      </div>
      <div ref={result} tabIndex={-1} className="stack result-box" role="status">
        {made ? <Handover made={made} /> : null}
        {failure && !made ? (
          <Notice tone="alarm">
            <strong>{code === "maybe_created" || code === "downstream_unreachable" || !failure.status ? "不知道建没建成。" : "没有建。"}</strong> {code ? `${lookup("console_error", code).text}。` : `${failure.message}。`}{TODO[code] ?? ""}
            {detail ? <TechDetails>{detail}</TechDetails> : null}
          </Notice>
        ) : null}
      </div>
      {made ? (
        <div className="row"><button type="button" className="btn" onClick={() => { kept = null; onMade(null); }}>密钥已经收好，从这里清掉</button></div>
      ) : (
        <ul className="notes-list">
          <li>在 Gatekeeper 里建一个只能调上面勾的应用的客户端，建完当场取一次令牌验证，不通就删掉。</li>
          <li>密钥只显示一次，准备好交给客户的办法再点。</li>
          <li>谁建的、为什么，记在修改记录里，不记密钥。</li>
        </ul>
      )}
      <Modal open={open} onClose={() => setOpen(false)} title={`给「${ask.name}」建账号`} busy={busy}>
        {open ? <Confirm ask={ask} company={company} busy={busy} setBusy={setBusy} onClose={() => setOpen(false)} onDone={finish} /> : null}
      </Modal>
    </section>
  );
}

function Confirm({ ask, company, busy, setBusy, onClose, onDone }: { ask: Ask; company: string; busy: boolean; setBusy: (b: boolean) => void; onClose: () => void; onDone: (made: Made | null, wrong: Failure | null) => void }) {
  const [reason, setReason] = useState("");
  const [blank, setBlank] = useState(false);
  const [expired, setExpired] = useState(false);
  const input = useRef<HTMLInputElement>(null);
  const long = bytes(reason.trim()) > REASON_MAX;
  async function send(e: FormEvent) {
    e.preventDefault();
    if (long) return;
    if (!reason.trim()) {
      setBlank(true);
      input.current?.focus();
      return;
    }
    setBusy(true);
    const r = await createClient({ ...ask, reason: reason.trim() });
    // 先放进内存再管页面：等的时候换了页，回来还看得到密钥
    const made = r.ok ? { ...r.data, name: ask.name } : null;
    if (made) kept = { pool: ask.pool, made };
    setBusy(false);
    setExpired(!r.ok && r.status === 401);
    if (!r.ok && r.status === 401) return;
    onDone(made, r.ok ? null : r);
  }
  return (
    <form className="stack" aria-label="建账号" aria-busy={busy} noValidate onSubmit={(e) => void send(e)}>
      <dl className="kv">
        <dt>公司</dt>
        <dd>{company}{ask.new_tenant ? "（新建）" : ""}</dd>
        <dt>能调的应用</dt>
        <dd>{ask.apps.join("、")}</dd>
      </dl>
      <Field label="理由（必填，会记进修改记录）">
        <input ref={input} value={reason} required disabled={busy} data-autofocus="true" aria-invalid={blank || long ? true : undefined} onChange={(e) => { setReason(e.target.value); setBlank(false); }} />
      </Field>
      {blank ? <Notice tone="alarm">要写理由。它会记进修改记录。</Notice> : null}
      {long ? <Notice tone="alarm">理由太长，缩短一些。</Notice> : null}
      <ExpiredNotice show={expired} again="建账号" />
      {busy ? <p role="status">正在建，一般几秒，最多一分多钟。不要关掉这个网页。</p> : null}
      <div className="form-actions">
        <button type="button" className="btn" disabled={busy} onClick={onClose}>取消</button>
        <button type="submit" className="btn btn-primary" disabled={busy || long}>建账号</button>
      </div>
    </form>
  );
}

function Handover({ made }: { made: Made }) {
  return (
    <>
      <Notice><strong>「{made.name}」的账号建好了。</strong> 令牌已经试过，取得到。</Notice>
      <dl className="fields copy-always">
        <div className="kv-row"><dt>公司</dt><dd>{made.tenant_name}</dd></div>
        <div className="kv-row"><dt>client_id</dt><dd><span className="mono id-line">{made.client_id}</span><CopyButton value={made.client_id} label="client_id" /></dd></div>
        <div className="kv-row"><dt>client_secret</dt><dd><span className="mono id-line">{made.client_secret}</span><CopyButton value={made.client_secret} label="client_secret" /></dd></div>
      </dl>
      <Notice tone="warn"><strong>密钥只有这一次。</strong> 现在就复制，单独交给客户，不和下面的说明放在一起。刷新或关掉这个网页就再也看不到，只能重新换一个。</Notice>
      {made.listed ? null : <p className="muted">名单没有更新成：调用方页明天才显示它的名字，之前只有编号。</p>}
      {made.audit_written === false ? <Notice tone="warn">账号建好了，但修改记录没有写成，请自己记一笔是谁、什么时候、为什么建的。</Notice> : null}
    </>
  );
}
