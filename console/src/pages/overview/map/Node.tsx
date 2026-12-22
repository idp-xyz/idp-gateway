// 图上的一个对象：点它在右边看详情；拖它到能放的地方；右键、「⋯」、Shift+F10 打开同一份菜单。
// 主体是 div role=button 而不是 <button>：Firefox 里 <button> 里面开始不了拖动。键盘（回车、空格）由这里补上。
import { useEffect, useId, useRef, type DragEvent, type KeyboardEvent, type ReactNode } from "react";

export type Action = { id: string; label: string; danger?: boolean; key?: string; href?: string; run?: () => void };

export function Node({ id, className = "", label, selected, tabbable, onFocusNode, onSelect, actions, menuOpen, setMenu, draggable, onDragStart, onDragEnd, port = true, children }: {
  id: string;
  className?: string;
  // 读屏念的名字：对象加要紧的数
  label: string;
  selected: boolean;
  tabbable: boolean;
  onFocusNode: (id: string) => void;
  onSelect?: () => void;
  actions: Action[];
  menuOpen: boolean;
  setMenu: (id: string | null) => void;
  draggable?: boolean;
  onDragStart?: (e: DragEvent) => void;
  onDragEnd?: () => void;
  port?: boolean;
  children: ReactNode;
}) {
  const main = useRef<HTMLDivElement>(null);
  const close = (refocus: boolean) => {
    setMenu(null);
    if (refocus) main.current?.focus();
  };
  function onKey(e: KeyboardEvent) {
    if (e.target !== e.currentTarget) return;
    if (e.key === "Enter" || e.key === " ") {
      e.preventDefault();
      if (onSelect) onSelect();
      else if (actions.length) setMenu(id);
    } else if (e.key === "ContextMenu" || (e.shiftKey && e.key === "F10")) {
      if (!actions.length) return;
      e.preventDefault();
      setMenu(id);
    } else if (!e.ctrlKey && !e.metaKey && !e.altKey) {
      // 单个字母的快捷键只在焦点落在这个对象上时有效（WCAG 2.1.4）
      const a = actions.find((x) => x.key && x.key.toLowerCase() === e.key.toLowerCase());
      if (!a) return;
      e.preventDefault();
      e.stopPropagation();
      if (a.href) window.location.hash = a.href;
      else a.run?.();
    }
  }
  return (
    <div
      className={`node-wrap ${className}`}
      data-port={port ? id : undefined}
      draggable={draggable || undefined}
      onDragStart={onDragStart}
      onDragEnd={onDragEnd}
      onContextMenu={(e) => {
        if (!actions.length) return;
        e.preventDefault();
        setMenu(id);
      }}
    >
      <div ref={main} role="button" className="node" data-node={id} aria-label={label} aria-pressed={onSelect ? selected : undefined} tabIndex={tabbable ? 0 : -1} onFocus={() => onFocusNode(id)} onClick={() => (onSelect ? onSelect() : setMenu(id))} onKeyDown={onKey}>
        {children}
      </div>
      {actions.length ? (
        <button type="button" className="node-more" aria-haspopup="menu" aria-expanded={menuOpen} aria-label={`${label.split("，")[0]}的操作`} tabIndex={tabbable ? 0 : -1} onClick={() => setMenu(menuOpen ? null : id)}>
          <svg viewBox="0 0 16 16" aria-hidden="true" focusable="false"><path d="M3.5 8h.01M8 8h.01M12.5 8h.01" /></svg>
        </button>
      ) : null}
      {menuOpen ? <Menu label={label.split("，")[0]} actions={actions} onClose={close} /> : null}
    </div>
  );
}

function Menu({ label, actions, onClose }: { label: string; actions: Action[]; onClose: (refocus: boolean) => void }) {
  const ref = useRef<HTMLDivElement>(null);
  const uid = useId();
  const closeRef = useRef(onClose);
  closeRef.current = onClose;
  useEffect(() => {
    ref.current?.querySelector<HTMLElement>("[role=menuitem]")?.focus();
    ref.current?.scrollIntoView({ block: "nearest" });
    const away = (e: PointerEvent) => {
      if (!ref.current?.parentElement?.contains(e.target as globalThis.Node)) closeRef.current(false);
    };
    document.addEventListener("pointerdown", away);
    return () => document.removeEventListener("pointerdown", away);
  }, []);
  function onKey(e: KeyboardEvent) {
    e.stopPropagation();
    const items = Array.from(ref.current?.querySelectorAll<HTMLElement>("[role=menuitem]") ?? []);
    const at = items.indexOf(document.activeElement as HTMLElement);
    const to = e.key === "ArrowDown" ? (at + 1) % items.length : e.key === "ArrowUp" ? (at - 1 + items.length) % items.length : e.key === "Home" ? 0 : e.key === "End" ? items.length - 1 : -1;
    if (to >= 0) {
      e.preventDefault();
      items[to]?.focus();
    } else if (e.key === "Escape") {
      e.preventDefault();
      onClose(true);
    } else if (e.key === "Tab") onClose(true);
  }
  return (
    <div ref={ref} id={uid} role="menu" aria-label={`${label}的操作`} className="node-menu" onKeyDown={onKey}>
      {actions.map((a) =>
        a.href ? (
          <a key={a.id} role="menuitem" tabIndex={-1} href={a.href} className="node-menu-item">
            {a.label}{a.key ? <kbd aria-hidden="true">{a.key}</kbd> : null}
          </a>
        ) : (
          // 先把焦点还给对象，再开确认框：框关上时浏览器把焦点送回这里
          <button key={a.id} type="button" role="menuitem" tabIndex={-1} className={`node-menu-item${a.danger ? " is-danger" : ""}`} onClick={() => { onClose(true); a.run?.(); }}>
            {a.label}{a.key ? <kbd aria-hidden="true">{a.key}</kbd> : null}
          </button>
        ),
      )}
    </div>
  );
}
