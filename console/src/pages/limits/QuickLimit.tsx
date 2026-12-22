// 就地给一个调用方单独的额度：只问「多久、几次、为什么」。规则的名字、按谁计数、和共用规则的关系替人定好，并写在确认之前。
// 已经有一条只管它的规则时，改的就是那一条。要按后端、按租户、限连发次数，去完整的表单（RuleForm.tsx）。
import { FormEvent, useEffect, useState } from "react";
import { getLimits, upsertRule, type Failure, type LimitRule, type LimitTable } from "../../api";
import { hrefOf } from "../../router";
import { limitLine, rateText } from "../../wording";
import { classifyWrite, type WriteProblem } from "../../writes";
import { ExpiredNotice, ProblemNotice } from "../../writeui";
import { Field, LoadError, Loading, Modal, Notice, Segmented } from "../../ui";
import { RESET_NOTE } from "./RulesTab";

export type LimitTarget = { pool: string; id: string; name: string };
type Win = "60" | "3600" | "86400";
const WINDOWS: { id: Win; label: string }[] = [{ id: "60", label: "每分钟" }, { id: "3600", label: "每小时" }, { id: "86400", label: "每天" }];

export function QuickLimit({ target, onClose, onFinished }: { target: LimitTarget | null; onClose: () => void; onFinished: (text: string, p: WriteProblem | null) => void }) {
  const [busy, setBusy] = useState(false);
  return (
    <Modal open={!!target} onClose={onClose} title={target ? `给 ${target.name} 单独限额` : "单独限额"} busy={busy}>
      {target ? <Load key={target.pool + target.id} t={target} busy={busy} setBusy={setBusy} onClose={onClose} onFinished={onFinished} /> : null}
    </Modal>
  );
}

type Props = { t: LimitTarget; busy: boolean; setBusy: (b: boolean) => void; onClose: () => void; onFinished: (text: string, p: WriteProblem | null) => void };

function Load(p: Props) {
  const [table, setTable] = useState<LimitTable | null>(null);
  const [error, setError] = useState<Failure | null>(null);
  const load = async () => {
    const r = await getLimits(p.t.pool);
    if (r.ok) setTable(r.data);
    setError(r.ok ? null : r);
    return r.ok ? r.data : null;
  };
  useEffect(() => {
    void load();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);
  if (error) return <LoadError what="额度表" error={error} onRetry={() => void load()} />;
  if (!table) return <Loading label="正在读取额度表" lines={3} />;
  return <Form {...p} table={table} reload={load} />;
}

// 只管这一个调用方、不带别的条件的那条
export const ownRule = (rules: LimitRule[], id: string) => rules.find((r) => r.match?.subject === id && !r.match.tenant && !r.match.backend);
// 名字要一眼看得出管谁，又不能和现有的重
export function newRuleId(rules: LimitRule[], id: string): string {
  const base = `subject-${/^[0-9a-f]{8}-/.test(id) ? id.slice(0, 8) : id.slice(0, 40)}`;
  for (let n = 1; ; n++) {
    const name = n === 1 ? base : `${base}-${n}`;
    if (!rules.some((r) => r.id === name)) return name;
  }
}

function Form({ t, table, reload, busy, setBusy, onClose, onFinished }: Props & { table: LimitTable; reload: () => Promise<LimitTable | null> }) {
  const own = ownRule(table.rules, t.id);
  const [win, setWin] = useState<Win>(WINDOWS.find((w) => w.id === String(own?.window_seconds))?.id ?? "60");
  const [max, setMax] = useState(own && WINDOWS.some((w) => w.id === String(own.window_seconds)) ? String(own.max_requests) : "");
  // 按调用方计数的共用规则：新的一条代替它们，还是再加一道
  const shared = table.rules.filter((r) => !r.match && r.key_dimensions.includes("subject"));
  const [mode, setMode] = useState<"replace" | "add">(own && !own.replaces?.length && shared.length ? "add" : "replace");
  const [reason, setReason] = useState("");
  const [problem, setProblem] = useState<WriteProblem | null>(null);
  const [expired, setExpired] = useState(false);
  const n = Number(max);
  const good = Number.isInteger(n) && n >= 1;

  async function send(e: FormEvent) {
    e.preventDefault();
    setProblem(null);
    if (!good || !reason.trim()) return;
    const replaces = [...new Set([...(own?.replaces ?? []).filter((r) => !shared.some((s) => s.id === r)), ...(mode === "replace" ? shared.map((r) => r.id) : [])])];
    const rule: LimitRule = { id: own?.id ?? newRuleId(table.rules, t.id), key_dimensions: own?.key_dimensions ?? ["subject"], max_requests: n, window_seconds: Number(win), match: { subject: t.id }, ...(replaces.length ? { replaces } : {}) };
    setBusy(true);
    const r = await upsertRule({ pool: t.pool, rule, expected_version: table.version, reason: reason.trim() });
    setBusy(false);
    setExpired(!r.ok && r.status === 401);
    if (!r.ok && r.status === 401) return;
    if (r.ok) return onFinished(`${t.name} 现在是${limitLine(rule)}，立即生效（规则「${rule.id}」）。`, null);
    const p = classifyWrite(r, "单独限额");
    // 别人刚改过、或数不合规矩：什么也没改，框留着接着改；别的结局回到页面上说
    if (p.kind !== "conflict" && p.kind !== "invalid") return onFinished("", p);
    setProblem(p);
    if (p.kind === "conflict") await reload();
  }

  return (
    <form onSubmit={(e) => void send(e)} className="stack" aria-label="单独限额">
      <p className="muted">池 {t.pool}，编号 <span className="mono id-line">{t.id}</span></p>
      {own ? <Notice tone="unknown">它已经有一条自己的规则「{own.id}」：{limitLine(own)}。保存就是改这一条{own.burst !== undefined ? "，原来单独写的连发次数会去掉" : ""}。</Notice> : null}
      <Segmented legend="按多长时间算" name="quick-window" value={win} onChange={setWin} options={WINDOWS} />
      <Field label="最多几次">
        <input type="number" min={1} step={1} value={max} required data-autofocus="true" onChange={(e) => setMax(e.target.value)} />
      </Field>
      {shared.length > 0 ? (
        <Segmented legend={`和共用的规则（${shared.map((r) => `${r.id}：${limitLine(r)}`).join("；")}）`} name="quick-mode" value={mode} onChange={setMode} options={[{ id: "replace", label: "代替它，只按这里的算" }, { id: "add", label: "两条都算，先到先拦" }]} />
      ) : null}
      <Field label="理由（必填，会记进修改记录）">
        <input value={reason} maxLength={512} required onChange={(e) => setReason(e.target.value)} />
      </Field>
      <div className="effects" role="status">
        <h3>点「确认限额」之后</h3>
        <ul>
          <li>{good ? `${t.name}：${rateText(n, Number(win))}，超过的请求得到 429。` : "填好次数，这里写出上限。"}</li>
          <li>{RESET_NOTE}</li>
        </ul>
      </div>
      <ProblemNotice problem={problem} />
      <ExpiredNotice show={expired} again="确认限额" />
      <div className="form-actions">
        <a className="link-inline form-more" href={hrefOf("rule", own ? { pool: t.pool, id: own.id, back: window.location.hash } : { pool: t.pool, subject: t.id, back: window.location.hash })}>按后端、限连发等更多选项</a>
        <button type="button" className="btn" disabled={busy} onClick={onClose}>取消</button>
        <button type="submit" className="btn btn-danger" disabled={busy}>确认限额</button>
      </div>
    </form>
  );
}
