// 就地封禁一个调用方（总览的图、请求的详情、调用方的详情）：对象已经选好，这里补到期和理由，看清后果，再确认。
// 与「限流与封禁」页的表单是同一个写口、同一组到期选项（默认也是不自动解封）；这个框本身就是确认框：点「确认封禁」之前什么也不发。
import { FormEvent, useState } from "react";
import { addBlock } from "../../api";
import { classifyWrite, type WriteProblem } from "../../writes";
import { Field, Modal, Notice, Segmented, fromLocalInput } from "../../ui";
import { ExpiredNotice } from "../../writeui";
import { PRESETS, type Preset } from "./BlocksTab";
import { n0 } from "../overview/traffic";

export type BlockTarget = { pool: string; id: string; name: string; backend: string; backends: string[]; recent: number | null };

export function QuickBlock({ target, onClose, onFinished }: { target: BlockTarget | null; onClose: () => void; onFinished: (text: string, p: WriteProblem | null) => void }) {
  const [busy, setBusy] = useState(false);
  return (
    <Modal open={!!target} onClose={onClose} title={target ? `封禁 ${target.name}` : "封禁"} busy={busy}>
      {target ? <Form key={target.id + target.backend} t={target} busy={busy} setBusy={setBusy} onClose={onClose} onFinished={onFinished} /> : null}
    </Modal>
  );
}

function Form({ t, busy, setBusy, onClose, onFinished }: { t: BlockTarget; busy: boolean; setBusy: (b: boolean) => void; onClose: () => void; onFinished: (text: string, p: WriteProblem | null) => void }) {
  const [backend, setBackend] = useState(t.backend);
  const [preset, setPreset] = useState<Preset>("never");
  const [custom, setCustom] = useState("");
  const [reason, setReason] = useState("");
  const [error, setError] = useState("");
  const [expired, setExpired] = useState(false);
  const p = PRESETS.find((x) => x.id === preset)!;

  async function send(e: FormEvent) {
    e.preventDefault();
    let expires: string | undefined;
    if (preset === "custom") {
      const at = fromLocalInput(custom);
      if (!at || at.getTime() <= Date.now()) return setError("解封时间要晚于现在。");
      expires = at.toISOString();
    } else if (p.ms) expires = new Date(Date.now() + p.ms).toISOString();
    if (!reason.trim()) return setError("要写理由，它会记进修改记录。");
    setError("");
    setBusy(true);
    const r = await addBlock({ pool: t.pool, kind: "subject", value: t.id, reason: reason.trim(), ...(backend ? { backend } : {}), ...(expires ? { expires_at: expires } : {}) });
    setBusy(false);
    setExpired(!r.ok && r.status === 401);
    if (!r.ok && r.status === 401) return;
    if (!r.ok) return onFinished("", classifyWrite(r, "封禁"));
    onFinished(`已封禁 ${t.name}${backend ? `（只封后端 ${backend}）` : ""}，从下一个请求起生效。`, null);
  }

  return (
    <form onSubmit={(e) => void send(e)} className="stack" aria-label="封禁调用方">
      <p className="muted">池 {t.pool}，编号 <span className="mono id-line">{t.id}</span></p>
      <Field label="封到哪里">
        <select value={backend} onChange={(e) => setBackend(e.target.value)}>
          <option value="">所有后端</option>
          {[...new Set([...(t.backend ? [t.backend] : []), ...t.backends])].map((b) => <option key={b} value={b}>只封后端 {b}</option>)}
        </select>
      </Field>
      <Segmented legend="多久之后自动解封" name="quick-expiry" value={preset} onChange={setPreset} options={PRESETS.map((x) => ({ id: x.id, label: x.label }))} />
      {preset === "custom" ? (
        <Field label="解封的时间（本地时间）">
          <input type="datetime-local" value={custom} required onChange={(e) => setCustom(e.target.value)} />
        </Field>
      ) : null}
      <Field label="理由（必填，会记进修改记录）">
        <input value={reason} maxLength={512} required data-autofocus="true" onChange={(e) => setReason(e.target.value)} />
      </Field>
      <div className="effects" role="status">
        <h3>点「确认封禁」之后</h3>
        <ul>
          <li>{t.name} {backend ? `到后端 ${backend} ` : ""}的请求从下一个起全部被拒绝（403），正在进行的不会切断。</li>
          {t.recent !== null ? <li>它最近（按整小时统计）发了 {n0(t.recent)} 个请求。</li> : null}
          <li>{preset === "custom" ? "到你选的时间自动解封" : p.line}。</li>
        </ul>
      </div>
      {error ? <Notice tone="alarm">{error}</Notice> : null}
      <ExpiredNotice show={expired} again="确认封禁" />
      <div className="form-actions">
        <button type="button" className="btn" disabled={busy} onClick={onClose}>取消</button>
        <button type="submit" className="btn btn-danger" disabled={busy}>确认封禁</button>
      </div>
    </form>
  );
}
