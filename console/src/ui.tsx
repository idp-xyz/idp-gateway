import { cloneElement, ReactElement, ReactNode, useEffect, useId, useRef, useState } from "react";
import type { Failure, PoolOverview } from "./api";
import { getSharedPool, setSharedPool, updateParams, type Page } from "./router";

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
    <span className={`badge tone-${tone}`}>
      <span aria-hidden="true">{ICON[tone]}</span>
      <span>{children}</span>
    </span>
  );
}

// ---- 提示条 ----

// 提示条：图标、一段话、可选的一个按钮。warn 与 alarm 用 role=alert，其余 role=status。
export function Notice({ tone = "ok", children, action }: { tone?: Tone; children: ReactNode; action?: ReactNode }) {
  return (
    <div className={`notice tone-${tone}`} role={tone === "warn" || tone === "alarm" ? "alert" : "status"}>
      <span className="notice-icon" aria-hidden="true">{ICON[tone]}</span>
      <div className="notice-text">{children}</div>
      {action}
    </div>
  );
}

// 写操作的结果与表单校验：话要全文可见（422 的校验信息就是给人改表单用的），所以不折叠。
export function ErrorNotice({ error }: { error: Failure | string | null }) {
  if (!error) return null;
  const message = typeof error === "string" ? error : error.message;
  return <Notice tone="alarm">{message}</Notice>;
}

// 「技术细节」：原始的错误文字收在这里，默认不展开。
export function TechDetails({ children }: { children: string }) {
  return (
    <details className="tech">
      <summary>技术细节</summary>
      <pre>{children}</pre>
    </details>
  );
}

// 读不到某一块：在那一块的位置上说一遍，给重试，原始的错误文字收进「技术细节」。
// 整个后端都没有应答（status 0）的时候页面最上面已经说过了，这里只留一行，不再重复。
export function LoadError({ what, error, onRetry }: { what: string; error: Failure | string | null; onRetry?: () => void }) {
  if (!error) return null;
  const failure = typeof error === "string" ? null : error;
  const raw = typeof error === "string" ? error : error.message;
  if (failure && failure.status === 0) {
    return (
      <p className="muted" role="status">
        {what}没有读到：控制台后端没有应答（见页面上方）。
        {onRetry ? <> <button type="button" className="btn btn-link" onClick={onRetry}>重试</button></> : null}
      </p>
    );
  }
  const why = failure ? explain(failure.status) : "";
  return (
    <div className="stack">
      <Notice
        tone="alarm"
        action={
          onRetry ? (
            <button type="button" className="btn btn-sm" onClick={onRetry}>
              重试
            </button>
          ) : undefined
        }
      >
        <strong>读不到{what}。</strong> {why}
      </Notice>
      <TechDetails>{raw}</TechDetails>
    </div>
  );
}

function explain(status: number): string {
  switch (status) {
    case 401:
      return "登录已过期，刷新页面重新登录。";
    case 403:
      return "这个账号没有读它的权限。";
    case 404:
      return "找不到：池不存在，或这个池没有配置对应的口。";
    case 502:
      return "控制台连不上它背后的服务，或那个服务答得不对。";
    default:
      return "控制台后端出错了。";
  }
}

// ---- 骨架占位：框架先出来，数据到了再填。宽度用 .pct-* 这组类，不用内联样式 ----

export function Loading({ label = "加载中…", lines = 3 }: { label?: string; lines?: number }) {
  const widths = ["pct-60", "pct-90", "pct-40", "pct-70", "pct-50"];
  return (
    <div className="panel" aria-busy="true">
      <p className="sr-only" role="status">{label}</p>
      <div aria-hidden="true">
        <span className="skeleton skeleton-tall pct-20" />
        {Array.from({ length: lines }, (_, i) => (
          <span key={i} className={`skeleton ${widths[i % widths.length]}`} />
        ))}
      </div>
    </div>
  );
}

// ---- 表单件 ----

// 标签在控件上方；提示写在控件下面，用 aria-describedby 接上（不并进标签的名字，读屏时名字短、说明另读）。
// children 必须是一个表单控件（input 或 select）。
export function Field({ label, children, hint }: { label: string; children: ReactElement<{ id?: string; "aria-describedby"?: string }>; hint?: string }) {
  const id = useId();
  return (
    <div className="field">
      <label className="field-label" htmlFor={id}>{label}</label>
      {cloneElement(children, { id, ...(hint ? { "aria-describedby": `${id}-hint` } : {}) })}
      {hint ? <span className="hint" id={`${id}-hint`}>{hint}</span> : null}
    </div>
  );
}

// 分段选择：单选组的外观。每个选项的 input 铺满自己的框，键盘用方向键换。
export function Segmented<T extends string>({ legend, name, value, options, onChange }: { legend: string; name: string; value: T; options: { id: T; label: string }[]; onChange: (v: T) => void }) {
  return (
    <fieldset className="field span-2">
      <legend className="field-label">{legend}</legend>
      <div className="segmented">
        {options.map((o) => (
          <label key={o.id} className="seg">
            <input type="radio" name={name} checked={value === o.id} onChange={() => onChange(o.id)} />
            {o.label}
          </label>
        ))}
      </div>
    </fieldset>
  );
}

// 标签页（WAI-ARIA tabs，方向键换页）。这一轮还没有页面用它：1b 的限流与封禁页是它的第一个用处。
export function Tabs({ label, tabs, current, onChange }: { label: string; tabs: { id: string; label: string }[]; current: string; onChange: (id: string) => void }) {
  function onKey(e: React.KeyboardEvent<HTMLButtonElement>, i: number) {
    const step = e.key === "ArrowRight" ? 1 : e.key === "ArrowLeft" ? -1 : 0;
    if (!step) return;
    e.preventDefault();
    const next = tabs[(i + step + tabs.length) % tabs.length];
    onChange(next.id);
    document.getElementById(`tab-${next.id}`)?.focus();
  }
  return (
    <div className="tabs" role="tablist" aria-label={label}>
      {tabs.map((t, i) => (
        <button
          key={t.id}
          type="button"
          id={`tab-${t.id}`}
          role="tab"
          className="tab"
          aria-selected={current === t.id}
          tabIndex={current === t.id ? 0 : -1}
          onClick={() => onChange(t.id)}
          onKeyDown={(e) => onKey(e, i)}
        >
          {t.label}
        </button>
      ))}
    </div>
  );
}

export function PoolSelect({ pools, value, onChange, allLabel }: { pools: PoolOverview[]; value: string; onChange: (v: string) => void; allLabel?: string }) {
  return (
    <Field label="池">
      <select
        value={value}
        onChange={(e) => {
          // 记下这次的选择：别的页的导航链接带着它，换页之后还是这个池。
          if (e.target.value) setSharedPool(e.target.value);
          onChange(e.target.value);
        }}
      >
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

// ---- 表格里的长值：一行不折，省略号，完整值在 title 里并能复制 ----

type Size = "sm" | "md" | "lg";

export function Trunc({ value, size = "md", copy = false, label }: { value?: string; size?: Size; copy?: boolean; label?: string }) {
  if (!value) return <>—</>;
  return (
    <span className="cell">
      <span className={`trunc trunc-${size}`} title={value}>
        {value}
      </span>
      {copy ? <CopyButton value={value} label={label} /> : null}
    </span>
  );
}

// 复制按钮：能用键盘（是个 button），结果用 aria-live 念出来。剪贴板接口只在安全上下文里有；没有时（或被拒）
// 退到选中前面那段文字，让人自己按 Ctrl+C，并说明。
export function CopyButton({ value, label = "值" }: { value: string; label?: string }) {
  const [state, setState] = useState<"idle" | "done" | "failed">("idle");
  const ref = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    if (state === "idle") return;
    const id = window.setTimeout(() => setState("idle"), 2500);
    return () => window.clearTimeout(id);
  }, [state]);

  async function copy() {
    try {
      await navigator.clipboard.writeText(value);
      setState("done");
    } catch {
      const text = ref.current?.previousElementSibling;
      if (text) {
        const range = document.createRange();
        range.selectNodeContents(text);
        const sel = window.getSelection();
        sel?.removeAllRanges();
        sel?.addRange(range);
      }
      setState("failed");
    }
  }

  return (
    <>
      <button ref={ref} type="button" className="copy" data-state={state} aria-label={`复制${label}：${value}`} title={`复制${label}`} onClick={() => void copy()}>
        {state === "done" ? (
          <span aria-hidden="true">✓</span>
        ) : state === "failed" ? (
          <span aria-hidden="true">!</span>
        ) : (
          <svg viewBox="0 0 16 16" aria-hidden="true" focusable="false">
            <rect x="5.5" y="5.5" width="8" height="8" rx="1.5" />
            <path d="M10.5 3.5v-.5a1.5 1.5 0 0 0-1.5-1.5H4A1.5 1.5 0 0 0 2.5 3v5A1.5 1.5 0 0 0 4 9.5h.5" />
          </svg>
        )}
      </button>
      <span className="sr-only" role="status">
        {state === "done" ? "已复制" : state === "failed" ? "不能自动复制，已选中，按 Ctrl+C" : ""}
      </span>
    </>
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
        <button type="button" className="btn btn-danger" disabled={busy} onClick={onConfirm}>
          {confirmLabel}
        </button>
        <button type="button" className="btn" disabled={busy} onClick={onCancel}>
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
          <button type="button" className="btn btn-link" aria-expanded={open} onClick={() => setOpen(!open)}>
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

// 选池：先看地址里的 pool，再看最近选过的（换页时带过来的），在这一页要的种类里找，找不到就用这一页的第一个。
// 用到的池写回地址，所以链接能直接分享。
export function usePoolChoice(pools: PoolOverview[] | null, kind: "ingress" | "egress" | "any", params: URLSearchParams, page: Page): [PoolOverview[], string, (v: string) => void] {
  const list = (pools ?? []).filter((p) => kind === "any" || p.kind === kind);
  const [chosen, setChosen] = useState(params.get("pool") ?? getSharedPool());
  const value = list.some((p) => p.name === chosen) ? chosen : (list[0]?.name ?? "");
  useEffect(() => {
    if (value && new URLSearchParams(window.location.hash.split("?")[1] ?? "").get("pool") !== value) updateParams(page, { pool: value });
  }, [value, page]);
  return [list, value, setChosen];
}
