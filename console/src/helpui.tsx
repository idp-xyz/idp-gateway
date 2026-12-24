// 页面上指向帮助的几样东西：「怎么处理」、难懂的词、标题旁的按钮和右侧面板。文章本身在 help/，用到时才读。
import { useEffect, useId, useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { backHelp, closeHelp, openHelp, spotOf, useHelpLib, useHelpTrail } from "./helpstore";

export const HelpMissing = ({ failed }: { failed: boolean }) => (
  <p className="muted" role="status">{failed ? "帮助内容没有读到，刷新页面再试。" : "正在读帮助…"}</p>
);

// about：读屏时说清楚是哪一件事的处理办法
export function HowTo({ to, about }: { to: string | null | undefined; about?: string }) {
  if (!to) return null;
  return (
    // 读屏名字带上是哪一件；写在属性里，页面上的字不重复一遍
    <button type="button" className="btn btn-link howto" aria-haspopup="dialog" aria-label={about ? `怎么处理：${about}` : undefined} onClick={() => openHelp(spotOf(to))}>
      怎么处理
    </button>
  );
}

export function PageHelpButton({ page }: { page: string }) {
  return (
    <button type="button" className="btn btn-sm page-help" aria-haspopup="dialog" onClick={() => openHelp({ page })}>
      <span aria-hidden="true">?</span>
      <span className="page-help-text">这一页怎么用</span>
    </button>
  );
}

export function HelpPanel() {
  const trail = useHelpTrail();
  const spot = trail[trail.length - 1];
  const { lib, failed } = useHelpLib(!!spot);
  const ref = useRef<HTMLDialogElement>(null);
  const open = !!spot;
  // layout effect：要赶在面板里的文章挪焦点之前打开，关着的框里焦点落不下去
  useLayoutEffect(() => {
    const el = ref.current;
    if (!el) return;
    if (open && !el.open) el.showModal();
    if (!open && el.open) el.close();
  }, [open]);
  useEffect(() => {
    window.addEventListener("hashchange", closeHelp);
    return () => window.removeEventListener("hashchange", closeHelp);
  }, []);
  return (
    <dialog
      ref={ref}
      className="help-panel"
      aria-label="帮助"
      onCancel={(e) => { e.preventDefault(); closeHelp(); }}
      onClose={() => { if (!ref.current?.open) closeHelp(); }}
      onClick={(e) => { if (e.target === ref.current) closeHelp(); }}
    >
      {spot ? (
        <div className="help-panel-body">
          <div className="help-panel-bar">
            {trail.length > 1 ? <button type="button" className="btn btn-sm" onClick={backHelp}>返回</button> : null}
            <span className="help-panel-name" aria-hidden="true">帮助</span>
            <button type="button" className="btn btn-sm help-panel-close" autoFocus onClick={closeHelp}>关闭</button>
          </div>
          {lib ? <lib.PanelArticle key={trail.length} spot={spot} deeper={trail.length > 1} /> : <HelpMissing failed={failed} />}
        </div>
      ) : null}
    </dialog>
  );
}

// 弹出的解释放在按钮下面（靠下时放上面）。位置写在一张构造出来的样式表里：CSP 不许内联 style。
let sheet: CSSStyleSheet | undefined;
function place(id: string, anchor: Element) {
  if (!sheet) {
    sheet = new CSSStyleSheet();
    document.adoptedStyleSheets = [...document.adoptedStyleSheets, sheet];
  }
  const r = anchor.getBoundingClientRect();
  const width = document.documentElement.clientWidth;
  const left = Math.max(8, Math.min(r.left, width - 8 - Math.min(320, width - 16)));
  const side = r.bottom > window.innerHeight * 0.65 ? `bottom: ${window.innerHeight - r.top + 4}px` : `top: ${r.bottom + 4}px`;
  sheet.replaceSync(`[data-term="${id}"] { left: ${left}px; ${side}; }`);
}

export function Term({ name, children }: { name: string; children?: ReactNode }) {
  const id = useId();
  const button = useRef<HTMLButtonElement>(null);
  const pop = useRef<HTMLSpanElement>(null);
  const [open, setOpen] = useState(false);
  const { lib, failed } = useHelpLib(open);
  useEffect(() => {
    const el = pop.current;
    if (!el) return;
    const before = (e: Event) => {
      const opening = (e as ToggleEvent).newState === "open";
      if (opening && button.current) place(id, button.current);
      setOpen(opening);
    };
    el.addEventListener("beforetoggle", before);
    return () => el.removeEventListener("beforetoggle", before);
  }, [id]);
  useEffect(() => {
    if (!open) return;
    const hide = () => pop.current?.hidePopover();
    window.addEventListener("scroll", hide, { capture: true, passive: true });
    window.addEventListener("resize", hide);
    return () => {
      window.removeEventListener("scroll", hide, { capture: true });
      window.removeEventListener("resize", hide);
    };
  }, [open]);
  return (
    <>
      <button ref={button} type="button" className="term" aria-expanded={open} {...{ popovertarget: id }}>{children ?? name}</button>
      <span ref={pop} id={id} className="term-pop" data-term={id} {...{ popover: "auto" }} role="note">
        {open ? (lib ? <lib.TermBody name={name} close={() => pop.current?.hidePopover()} /> : <HelpMissing failed={failed} />) : null}
      </span>
    </>
  );
}
