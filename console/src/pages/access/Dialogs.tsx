// 接口权限的三个框：选给谁单独设、保存之前看清多了少了什么、去掉单独设的那一项。写的只有后两个，都要理由。
import { FormEvent, useState } from "react";
import { removeGrant, setGrant, type Grant } from "../../api";
import { Combo } from "../../combo";
import { Field, Modal, Notice, Segmented } from "../../ui";
import { spaced } from "../../wording";
import { classifyWrite, type WriteProblem } from "../../writes";
import { ExpiredNotice } from "../../writeui";
import { n0 } from "../overview/traffic";
import { openCount, toRoutes, type Change, type Iface, type Target, type Used } from "./model";
import type { Who } from "./who";

type Finished = (text: string, p: WriteProblem | null) => void;
const LISTED = 12;

export function Interfaces({ items, label }: { items: Iface[]; label: string }) {
  const [all, setAll] = useState(false);
  return (
    <div className="access-diff">
      <h3>{label}</h3>
      <ul>
        {(all ? items : items.slice(0, LISTED)).map((i) => <li key={i.key} className="mono">{i.method} {i.path}</li>)}
      </ul>
      {items.length > LISTED && !all ? <button type="button" className="btn btn-link" onClick={() => setAll(true)}>还有 {items.length - LISTED} 个，全列出来</button> : null}
    </div>
  );
}

export function ChooseWho({ open, who, onClose, onPick }: { open: boolean; who: Who; onClose: () => void; onPick: (t: Target) => void }) {
  return (
    <Modal open={open} onClose={onClose} title="给谁单独设">
      {open ? <Choose who={who} onClose={onClose} onPick={onPick} /> : null}
    </Modal>
  );
}
function Choose({ who, onClose, onPick }: { who: Who; onClose: () => void; onPick: (t: Target) => void }) {
  const [kind, setKind] = useState<"subject" | "tenant">("subject");
  const [value, setValue] = useState("");
  const list = kind === "subject" ? who.callers : who.companies;
  return (
    <form
      className="stack"
      aria-label="给谁单独设"
      onSubmit={(e) => {
        e.preventDefault();
        if (value.trim()) onPick({ kind, value: value.trim() });
      }}
    >
      <Segmented legend="设给" name="access-kind" value={kind} onChange={(k) => { setKind(k); setValue(""); }} options={[{ id: "subject", label: "一个客户" }, { id: "tenant", label: "一家公司" }]} />
      <Field key={kind} label={kind === "subject" ? "哪个客户（打名字就能找）" : "哪家公司"} hint={kind === "subject" ? "客户的系统，一个客户端编号" : "它名下所有的客户端都按这一项，自己单独设过的除外"}>
        <Combo value={value} onChange={setValue} choices={list} unknown={kind === "subject" ? "名单里没有这个客户，会原样当编号用" : "最近 7 天的请求里没有这家公司，会原样当编号用"} required />
      </Field>
      <p className="muted">选好之后先看它现在能调哪些，改好、确认了才生效。</p>
      <div className="form-actions">
        <button type="button" className="btn" onClick={onClose}>取消</button>
        <button type="submit" className="btn btn-primary">看它能调哪些</button>
      </div>
    </form>
  );
}

export type Saving = { pool: string; app: string; target: Target; name: string; keys: ReadonlySet<string>; change: Change; version: string; entry: Grant | undefined; restricted: boolean; total: number };

// used 是跟着读的，不在点开的那一刻定下来：点得比日志读得快时，也要等到「它最近还在调」
export function SaveDialog({ saving, used, onClose, onFinished }: { saving: Saving | null; used: Used | null; onClose: () => void; onFinished: Finished }) {
  const [busy, setBusy] = useState(false);
  return (
    <Modal open={!!saving} onClose={onClose} title={saving ? `${spaced(saving.name)}在 ${saving.app} 能调的接口` : "接口权限"} busy={busy}>
      {saving ? <Save s={saving} used={used} busy={busy} setBusy={setBusy} onClose={onClose} onFinished={onFinished} /> : null}
    </Modal>
  );
}
function Save({ s, used, busy, setBusy, onClose, onFinished }: { s: Saving; used: Used | null; busy: boolean; setBusy: (b: boolean) => void; onClose: () => void; onFinished: Finished }) {
  const [reason, setReason] = useState("");
  const [expired, setExpired] = useState(false);
  const { added, removed } = s.change;
  // 关掉的里面有它最近还在调的：保存之后那些请求马上得到 403，要先看见
  const inUse = removed.filter((i) => (used?.get(i.key)?.calls ?? 0) > 0);

  async function send(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    const r = await setGrant({ pool: s.pool, kind: s.target.kind, ...(s.target.value ? { value: s.target.value } : {}), backend: s.app, routes: toRoutes(s.keys), expected_version: s.version, reason: reason.trim() });
    setBusy(false);
    setExpired(!r.ok && r.status === 401);
    if (!r.ok && r.status === 401) return;
    if (!r.ok) return onFinished("", classifyWrite(r, "改接口权限"));
    onFinished(`已保存：${spaced(s.name)}在 ${s.app} 能调 ${n0(s.keys.size)} 个接口，从下一个请求起生效。`, null);
  }

  return (
    <form onSubmit={(e) => void send(e)} className="stack" aria-label="保存接口权限">
      {s.keys.size === 0 ? <Notice tone="alarm">一个也没有勾：{spaced(s.name)}调 {s.app} 的任何接口都会得到 403。</Notice> : null}
      {inUse.length ? (
        <Notice tone="warn">
          <strong>关掉的里面有 {n0(inUse.length)} 个{s.target.kind === "default" ? "最近 7 天有人在调" : "它最近还在调"}：</strong>{inUse.slice(0, 3).map((i) => `${i.method} ${i.path}`).join("，")}{inUse.length > 3 ? " 等" : ""}。{s.target.kind === "default" ? "调的人里可能有单独设过的，他们不受影响；别的" : "保存之后"}会得到 403。
        </Notice>
      ) : null}
      {removed.length && !used ? <p className="muted">还不知道关掉的这些最近有没有人在调：请求日志没有读到。</p> : null}
      {removed.length ? <Interfaces items={removed} label={`关掉 ${n0(removed.length)} 个`} /> : null}
      {added.length ? <Interfaces items={added} label={`新开 ${n0(added.length)} 个`} /> : null}
      {!removed.length && !added.length ? <p>能调的和现在一样，只是从此按它自己的这一项，别处再改不影响它。</p> : null}
      <Field label="理由（必填，会记进修改记录）">
        <input value={reason} maxLength={512} required data-autofocus="true" onChange={(e) => setReason(e.target.value)} />
      </Field>
      <div className="effects">
        <h3>保存之后</h3>
        <ul>
          <li>从下一个请求起，没勾的得到 403，不扣额度；勾上的照常。</li>
          {s.target.kind === "default" ? <li>管所有没有单独设过的客户，包括以后新接的。</li> : null}
          {s.target.kind === "tenant" ? <li>管这家公司的所有客户端，自己单独设过的除外。</li> : null}
          {!s.restricted ? <li>以后新发布的接口不会自动开给{s.target.kind === "default" ? "他们" : "它"}，要用再来勾。</li> : null}
        </ul>
      </div>
      <ExpiredNotice show={expired} again="确认保存" />
      <div className="form-actions">
        <button type="button" className="btn" disabled={busy} onClick={onClose}>取消</button>
        <button type="submit" className={removed.length ? "btn btn-danger" : "btn btn-primary"} disabled={busy}>确认保存</button>
      </div>
    </form>
  );
}

export type Removing = { pool: string; app: string; target: Target; name: string; version: string; next: Grant | undefined; nextName: string; total: number; ifaces: Iface[]; change: Change };

export function RemoveDialog({ removing, onClose, onFinished }: { removing: Removing | null; onClose: () => void; onFinished: Finished }) {
  const [busy, setBusy] = useState(false);
  return (
    <Modal open={!!removing} onClose={onClose} title={removing?.target.kind === "default" ? `去掉 ${removing.app} 的限制` : `${spaced(removing?.name ?? "")}不再单独设`} busy={busy}>
      {removing ? <Remove r={removing} busy={busy} setBusy={setBusy} onClose={onClose} onFinished={onFinished} /> : null}
    </Modal>
  );
}
function Remove({ r, busy, setBusy, onClose, onFinished }: { r: Removing; busy: boolean; setBusy: (b: boolean) => void; onClose: () => void; onFinished: Finished }) {
  const [reason, setReason] = useState("");
  const [expired, setExpired] = useState(false);
  const { added, removed } = r.change;
  async function send(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    const out = await removeGrant({ pool: r.pool, kind: r.target.kind, ...(r.target.value ? { value: r.target.value } : {}), backend: r.app, expected_version: r.version, reason: reason.trim() });
    setBusy(false);
    setExpired(!out.ok && out.status === 401);
    if (!out.ok && out.status === 401) return;
    if (!out.ok) return onFinished("", classifyWrite(out, "去掉这一项"));
    onFinished(r.target.kind === "default" ? `已去掉：没有单独设的客户又能调 ${r.app} 的全部接口了。` : `已去掉：${spaced(r.name)}以后按${r.nextName}。`, null);
  }
  return (
    <form onSubmit={(e) => void send(e)} className="stack" aria-label="去掉这一项">
      <p>
        {r.next ? <>之后按{r.nextName}：能调 {n0(openCount(r.next, r.ifaces))} / {n0(r.total)} 个。</> : <>之后没有限制：{r.app} 开放的 {n0(r.total)} 个接口都能调，以后新发布的也能调。</>}
      </p>
      {added.length ? <Interfaces items={added} label={`多能调 ${n0(added.length)} 个`} /> : null}
      {removed.length ? <Interfaces items={removed} label={`不能再调 ${n0(removed.length)} 个`} /> : null}
      <Field label="理由（必填，会记进修改记录）">
        <input value={reason} maxLength={512} required data-autofocus="true" onChange={(e) => setReason(e.target.value)} />
      </Field>
      <ExpiredNotice show={expired} again="确认去掉" />
      <div className="form-actions">
        <button type="button" className="btn" disabled={busy} onClick={onClose}>取消</button>
        <button type="submit" className="btn btn-danger" disabled={busy}>确认去掉</button>
      </div>
    </form>
  );
}
