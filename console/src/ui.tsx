import { ReactNode, useEffect, useRef, useState } from "react";
import type { Failure, PoolOverview } from "./api";

export type Ctx = { canWrite: boolean; pools: PoolOverview[] | null; poolsError: string };

// ---- 时间 ----

const pad = (n: number) => String(n).padStart(2, "0");

// 本地时间到秒；原始的 ISO 串放在 title 里，对日志时用。
export function fmtTime(iso?: string): string {
  if (!iso) return "—";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}

export function Time({ iso }: { iso?: string }) {
  if (!iso) return <>—</>;
  return <time dateTime={iso} title={iso}>{fmtTime(iso)}</time>;
}

export function ago(iso?: string, now = Date.now()): string {
  if (!iso) return "";
  const t = new Date(iso).getTime();
  if (Number.isNaN(t)) return "";
  const s = Math.max(0, Math.round((now - t) / 1000));
  if (s < 90) return `${s} 秒前`;
  if (s < 5400) return `${Math.round(s / 60)} 分钟前`;
  if (s < 129600) return `${Math.round(s / 3600)} 小时前`;
  return `${Math.round(s / 86400)} 天前`;
}

// datetime-local 的值（本地时间、无时区）与 ISO 互转。
export function toLocalInput(d: Date): string {
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
}
export function fromLocalInput(v: string): Date | null {
  if (!v) return null;
  const d = new Date(v);
  return Number.isNaN(d.getTime()) ? null : d;
}

// ---- 状态标记：颜色之外一律带图标和文字 ----

export type Tone = "ok" | "warn" | "alarm" | "unknown";
const ICON: Record<Tone, string> = { ok: "✓", warn: "!", alarm: "✕", unknown: "?" };

export function Badge({ tone, children }: { tone: Tone; children: ReactNode }) {
  return (
    <span className={`badge badge-${tone}`}>
      <span aria-hidden="true">{ICON[tone]}</span> {children}
    </span>
  );
}

// ---- 错误、提示 ----

export function ErrorNotice({ error }: { error: Failure | string | null }) {
  if (!error) return null;
  const message = typeof error === "string" ? error : error.message;
  return (
    <p className="notice notice-alarm" role="alert">
      <span aria-hidden="true">✕</span> {message}
    </p>
  );
}

export function Notice({ tone = "ok", children }: { tone?: Tone; children: ReactNode }) {
  return (
    <p className={`notice notice-${tone}`} role={tone === "ok" ? "status" : "alert"}>
      <span aria-hidden="true">{ICON[tone]}</span> {children}
    </p>
  );
}

// ---- 表单件 ----

export function Field({ label, children, hint }: { label: string; children: ReactNode; hint?: string }) {
  return (
    <label className="field">
      <span className="field-label">{label}</span>
      {children}
      {hint ? <span className="hint">{hint}</span> : null}
    </label>
  );
}

export function PoolSelect({ pools, value, onChange, allLabel }: { pools: PoolOverview[]; value: string; onChange: (v: string) => void; allLabel?: string }) {
  return (
    <Field label="池">
      <select value={value} onChange={(e) => onChange(e.target.value)}>
        {allLabel ? <option value="">{allLabel}</option> : null}
        {pools.map((p) => (
          <option key={p.name} value={p.name}>
            {p.name}（{p.kind === "ingress" ? "入口" : "出站"}）
          </option>
        ))}
      </select>
    </Field>
  );
}

// 写动作前的确认：把「点下去会发生什么」再写一遍，确认之前什么也不发。
export function Confirm({ message, confirmLabel, busy, onConfirm, onCancel }: { message: ReactNode; confirmLabel: string; busy: boolean; onConfirm: () => void; onCancel: () => void }) {
  const ref = useRef<HTMLDivElement>(null);
  useEffect(() => {
    ref.current?.focus();
  }, []);
  return (
    <div className="confirm" role="alertdialog" aria-label="请确认" tabIndex={-1} ref={ref}>
      <p>{message}</p>
      <div className="row">
        <button type="button" className="danger" disabled={busy} onClick={onConfirm}>
          {confirmLabel}
        </button>
        <button type="button" disabled={busy} onClick={onCancel}>
          取消
        </button>
      </div>
    </div>
  );
}

// 可展开的表格行：展开的那一行把后端给的整条记录原样列出来。
export function ExpandableRow({ cells, extra, detail, colSpan }: { cells: ReactNode; extra?: ReactNode; detail: unknown; colSpan: number }) {
  const [open, setOpen] = useState(false);
  return (
    <>
      <tr>
        {cells}
        <td className="actions-cell">
          {extra}
          <button type="button" className="link" aria-expanded={open} onClick={() => setOpen(!open)}>
            {open ? "收起" : "详情"}
          </button>
        </td>
      </tr>
      {open ? (
        <tr className="detail-row">
          <td colSpan={colSpan}>
            <pre>{JSON.stringify(detail, null, 2)}</pre>
          </td>
        </tr>
      ) : null}
    </>
  );
}

// 表单里有焦点（正在填）时返回 true：自动刷新要让路。
export function formInProgress(): boolean {
  const el = document.activeElement;
  return !!el && el !== document.body && !!el.closest("form, [role=alertdialog]");
}

export function usePoolChoice(pools: PoolOverview[] | null, kind: "ingress" | "egress", initial?: string): [PoolOverview[], string, (v: string) => void] {
  const list = (pools ?? []).filter((p) => p.kind === kind);
  const [chosen, setChosen] = useState(initial ?? "");
  const value = list.some((p) => p.name === chosen) ? chosen : (list[0]?.name ?? "");
  return [list, value, setChosen];
}
