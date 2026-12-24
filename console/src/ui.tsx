import { cloneElement, createContext, ReactElement, ReactNode, RefObject, useContext, useEffect, useId, useRef, useState, useSyncExternalStore } from "react";
import { createPortal } from "react-dom";
import { lookup, shortId, type Section } from "./wording";
import { readErrorHelp } from "./helpmap";
import { HowTo } from "./helpui";
import { usePeople } from "./names";
import type { Failure, PoolOverview, Site } from "./api";
import { download, toCsv, type Cell } from "./csv";
import { getSharedPool, setSharedPool, updateParams, type Page } from "./router";

export type Ctx = { canWrite: boolean; sub: string; site: Site; pools: PoolOverview[] | null; poolsError: string };

// ---- 时间（纯函数在 time.ts，这里转出去，页面都从 ui 引） ----
export { ago, fmtTime, fmtShort, fmtDate, fmtClock, fmtSecond, fromLocalInput, toLocalInput, until, span } from "./time";
import { fmtClock, fmtDate, fmtShort, fmtTime } from "./time";

export function Time({ iso, short = false, date = false, clock = false }: { iso?: string; short?: boolean; date?: boolean; clock?: boolean }) {
  if (!iso) return <>—</>;
  return <time dateTime={iso} title={`${fmtTime(iso)}（${iso}）`}>{clock ? fmtClock(iso) : date ? fmtDate(iso) : short ? fmtShort(iso) : fmtTime(iso)}</time>;
}

// ---- 状态标记：颜色之外一律带图标和文字 ----

export type Tone = "ok" | "warn" | "alarm" | "unknown";
const ICON: Record<Tone, string> = { ok: "✓", warn: "!", alarm: "✕", unknown: "?" };

// icon：这一个标记换一个图标（「已被取代」是正常的，不该带问号，池页的发布历史用「–」）。
export function Badge({ tone, children, icon }: { tone: Tone; children: ReactNode; icon?: string }) {
  return (
    <span className={`badge tone-${tone}`}>
      <span aria-hidden="true">{icon ?? ICON[tone]}</span>
      <span>{children}</span>
    </span>
  );
}

// 只用来测试的后端，名字旁边的标记。它是一种归类，不是状态，所以没有图标，也不用状态的颜色。
export function TestMark({ on = true }: { on?: boolean }) {
  return on ? <span className="badge test-mark" title="我们自己放的测试应用，不是客户在用的业务">测试用</span> : null;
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
        <strong>读不到{what}。</strong> {why} {failure ? <HowTo to={readErrorHelp(failure.status)} about={`读不到${what}`} /> : null}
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
      return "找不到：池不存在，或控制台没有接上它对应的服务。";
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

// 筛选条：每页一块，长得一样。查询马上算的页面没有提交按钮，回车不做事；children 是一行里的控件，below 是下面多出来的那几行。
export function Filters({ label, children, below, onSubmit }: { label: string; children: ReactNode; below?: ReactNode; onSubmit?: () => void }) {
  return (
    <form
      className="panel filters"
      aria-label={label}
      onSubmit={(e) => {
        e.preventDefault();
        onSubmit?.();
      }}
    >
      <div className="filters-row">{children}</div>
      {below}
    </form>
  );
}

export function SearchBox({ value, onChange, placeholder }: { value: string; onChange: (v: string) => void; placeholder: string }) {
  return (
    <div className="filters-search">
      <Field label="搜索">
        <input type="search" value={value} maxLength={128} placeholder={placeholder} onChange={(e) => onChange(e.target.value)} />
      </Field>
    </div>
  );
}

// 一排可点的选项（结果类别、状态），后面能带条数。条数对读屏是说明，不并进按钮的名字。
export function Chips<T extends string>({ label, id, value, options, approx = false, onChange }: { label: string; id: string; value: T; options: { id: T; label: string; count?: number }[]; approx?: boolean; onChange: (v: T) => void }) {
  return (
    <div className="chips" role="group" aria-label={label}>
      {options.map((o) => {
        const key = o.id || "all";
        const count = o.count !== undefined ? `${id}-count-${key}` : undefined;
        return (
          <button key={key} type="button" className="chip" aria-pressed={value === o.id} aria-describedby={count} onClick={() => onChange(o.id)}>
            {o.label}
            {o.count !== undefined ? <span className="chip-count" id={count} aria-hidden="true" data-count={key}>{approx ? "约 " : ""}{o.count.toLocaleString("en-US")}</span> : null}
          </button>
        );
      })}
    </div>
  );
}

// 筛完一条也没有：说清楚是筛没的，给一个去掉条件的按钮
export function NoMatch({ children, onClear }: { children: ReactNode; onClear: () => void }) {
  return (
    <p className="empty">
      {children} <button type="button" className="btn btn-link" onClick={onClear}>去掉筛选条件</button>
    </p>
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

// 标签页（WAI-ARIA tabs，方向键换页）。内容放在 role=tabpanel 里，aria-labelledby 指到当前的标签（TabPanel）。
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
          aria-controls={current === t.id ? `panel-${t.id}` : undefined}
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

export function TabPanel({ id, children }: { id: string; children: ReactNode }) {
  return (
    <div role="tabpanel" id={`panel-${id}`} aria-labelledby={`tab-${id}`} className="stack">
      {children}
    </div>
  );
}

// 顶栏里给各页放东西的位置（shell.tsx 的 PageFrame 给出那个元素）：多数页放池下拉，总览放一句结论。池是一页里所有东西的上一层，所以选池的地方每页都一样，不混在筛选条件里。
export const ScopeSlot = createContext<HTMLElement | null>(null);
export function TopbarSlot({ children }: { children: ReactNode }) {
  const slot = useContext(ScopeSlot);
  return slot ? createPortal(children, slot) : null;
}
export function PoolScope(props: { pools: PoolOverview[]; value: string; onChange: (v: string) => void }) {
  return <TopbarSlot><PoolSelect {...props} /></TopbarSlot>;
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

type Size = "sm" | "md" | "lg" | "id";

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

// 操作者：有名字写名字，编号在提示里；没有名字写编号。给了 size 就按那个宽度截断（表格里），没给就是一句话里的几个字，长编号只写开头。
export function Person({ id, size }: { id?: string; size?: Size }) {
  const { whoIs } = usePeople();
  if (!id) return <>—</>;
  const name = whoIs(id);
  return <span className={size ? `trunc trunc-${size}` : undefined} data-person={id} title={name === id ? id : `${name}，编号 ${id}`}>{name === id && !size ? shortId(id) : name}</span>;
}

// 复制按钮：能用键盘（是个 button），结果用 aria-live 念出来。剪贴板接口只在安全上下文里有；没有时（或被拒）
// 退到选中前面那段文字，让人自己按 Ctrl+C，并说明。
// words：复制的是一整段时，按钮写成看得见的字，名字里不念内容；from 是不能自动复制时要选中的那一块。
export function CopyButton({ value, label = "值", words, from }: { value: string; label?: string; words?: string; from?: RefObject<HTMLElement> }) {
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
      const text = from?.current ?? ref.current?.previousElementSibling;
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
      <button ref={ref} type="button" className={words ? "btn btn-sm" : "copy"} data-state={state} {...(words ? {} : { "aria-label": `复制${label}：${value}`, title: `复制${label}` })} onClick={() => void copy()}>
        {words ? (state === "done" ? "已复制" : words) : null}
        {words ? null : state === "done" ? (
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

// 把现在列着的（所有页）存成 CSV。表里写成比例的，文件里写个数。
export function ExportButton({ name, head, rows, disabled = false }: { name: () => string; head: string[]; rows: () => Cell[][]; disabled?: boolean }) {
  return <button type="button" className="btn" disabled={disabled} onClick={() => download(name(), toCsv(head, rows()), "text/csv")}>导出 CSV</button>;
}

// 对照表里的码：认得的写成话（原始的码放在 title 里），不认得的原样显示并带一个看得见的「未收录」标记，不悄悄吞掉。
export function CodeText({ section, code }: { section: Section; code?: string }) {
  if (!code) return <>—</>;
  const l = lookup(section, code);
  if (l.known) return <span title={l.raw}>{l.text}</span>;
  return (
    <span className="unlisted" title={`对照表里没有这个码：${l.raw}`}>
      <span className="mono">{l.raw}</span> <span className="badge tone-warn"><span aria-hidden="true">!</span> 未收录</span>
    </span>
  );
}

// 确认框：原生 <dialog> 的 showModal()，焦点留在框里、Esc 关闭、背景不可点都是浏览器自带的；关掉之后焦点回到打开它的那个按钮（也是原生的）。
// open 由父组件管；框关着时不渲染里面的内容，所以每次打开都是一份新的表单。busy 时 Esc 不关（请求在路上）。
export function Modal({ open, onClose, title, busy = false, children }: { open: boolean; onClose: () => void; title: string; busy?: boolean; children: ReactNode }) {
  const ref = useRef<HTMLDialogElement>(null);
  const id = useId();
  // 框的开关由父组件的状态说了算：Esc 不让浏览器直接关，而是通知父组件，由状态变化再关（关的时候焦点照样回到打开它的按钮）；
  // 浏览器自己关了（比如连按两次 Esc）而状态还说开着时，close 事件把状态同步过来。
  const openRef = useRef(open);
  openRef.current = open;
  useEffect(() => {
    const el = ref.current;
    if (!el) return;
    if (open && !el.open) {
      el.showModal();
      // 哪个控件先拿焦点由内容说了算（data-autofocus）；没有就是浏览器的默认：框里第一个能聚焦的。
      el.querySelector<HTMLElement>("[data-autofocus]")?.focus();
    }
    if (!open && el.open) el.close();
  }, [open]);
  return (
    <dialog
      ref={ref}
      className="modal"
      aria-labelledby={id}
      onCancel={(e) => {
        e.preventDefault();
        if (!busy) onClose();
      }}
      onClose={() => {
        const el = ref.current;
        if (openRef.current && el && !el.open) onClose();
      }}
    >
      {open ? (
        <div className="modal-body">
          <h2 id={id}>{title}</h2>
          {children}
        </div>
      ) : null}
    </dialog>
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
// 窄屏（手机）：表格少几列、图一开始收着。宽度变了跟着变
const NARROW = "(max-width: 46rem)";
export const isNarrow = () => window.matchMedia(NARROW).matches;
function useMedia(query: string): boolean {
  return useSyncExternalStore(
    (cb) => {
      const m = window.matchMedia(query);
      m.addEventListener("change", cb);
      return () => m.removeEventListener("change", cb);
    },
    () => window.matchMedia(query).matches,
  );
}
export const useNarrow = () => useMedia(NARROW);
// 很宽的屏上表格多给几列，不是把两列拉开
export const useAtLeast = (rem: number) => useMedia(`(min-width: ${rem}rem)`);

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
