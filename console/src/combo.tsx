// 能打字也能选的输入框：打名字、编号的一部分，从列表里挑一个；列表里没有的编号照样能原样填（名单不全的时候也封得了人）。
// value 永远是编号；框里写的是人看得懂的那个（挑的时候是名字），另一个写在下面，两样都看得见。
// 不用 <datalist>：各家浏览器列出来的东西不一样（有的只有名字、有的只有编号），也没法说「这个名字有两个」。
// 键盘照 WAI-ARIA 的 combobox + listbox，和 palette.tsx 一样：焦点一直在输入框里，上下键选、回车定、Esc 收起列表。
import { useEffect, useId, useMemo, useRef, useState } from "react";

export type Choice = { id: string; name?: string; note?: string };
const AT_MOST = 50;

export function Combo({ id, "aria-describedby": describedBy, value, onChange, choices, unknown, maxLength = 256, required = false }: {
  id?: string;
  "aria-describedby"?: string;
  value: string;
  onChange: (id: string) => void;
  choices: Choice[];
  // 列表里没有这个编号时说的话
  unknown: string;
  maxLength?: number;
  required?: boolean;
}) {
  const [text, setText] = useState(value);
  const [open, setOpen] = useState(false);
  const [at, setAt] = useState(-1);
  const input = useRef<HTMLInputElement>(null);
  const list = useId();

  const called = (name: string) => choices.filter((c) => c.name?.toLowerCase() === name.trim().toLowerCase());
  // 打的是编号就是它；整个名字打对了、又只有一个叫这个的，也认；别的原样当编号
  const resolve = (t: string): string => {
    const raw = t.trim();
    if (choices.some((c) => c.id === raw)) return raw;
    const same = called(raw);
    return same.length === 1 ? same[0].id : raw;
  };
  const twins = !choices.some((c) => c.id === text.trim()) && called(text).length > 1 ? called(text).length : 0;

  // 外面改了（提交之后清空、地址里带来的）就跟着改；名单后来才读到，打好的名字再认一次
  useEffect(() => {
    if (resolve(text) !== value) setText(value);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [value]);
  useEffect(() => {
    const now = resolve(text);
    if (now !== value) onChange(now);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [choices]);
  // 两个人同名时不知道说的是谁：不让提交，免得拿名字当编号发出去
  useEffect(() => {
    input.current?.setCustomValidity(twins ? `有 ${twins} 个叫这个名字的，请从列表里选一个` : "");
  }, [twins]);

  const hit = choices.find((c) => c.id === value);
  const found = useMemo(() => {
    // 已经选定了一个：再点开时列全部，不是只剩它自己
    const words = hit && (text === hit.name || text === hit.id) ? [] : text.trim().toLowerCase().split(/\s+/).filter(Boolean);
    return choices.filter((c) => words.every((w) => `${c.name ?? ""} ${c.id} ${c.note ?? ""}`.toLowerCase().includes(w)));
  }, [choices, text, hit]);
  const shown = found.slice(0, AT_MOST);
  const showing = open && shown.length > 0;
  useEffect(() => {
    if (showing && at >= 0) document.getElementById(`${list}-${at}`)?.scrollIntoView({ block: "nearest" });
  }, [showing, at, list]);

  function pick(c: Choice) {
    setText(c.name && called(c.name).length === 1 ? c.name : c.id);
    onChange(c.id);
    setOpen(false);
    setAt(-1);
  }
  function onKey(e: React.KeyboardEvent) {
    if (e.nativeEvent.isComposing) return;
    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      if (shown.length === 0) return;
      e.preventDefault();
      const step = e.key === "ArrowDown" ? 1 : -1;
      setAt(showing ? (at + step + shown.length + (at < 0 && step < 0 ? 1 : 0)) % shown.length : step > 0 ? 0 : shown.length - 1);
      setOpen(true);
    } else if (e.key === "Enter" && showing && shown[at]) {
      e.preventDefault();
      pick(shown[at]);
    } else if (e.key === "Escape" && showing) {
      e.preventDefault();
      e.stopPropagation();
      setOpen(false);
      setAt(-1);
    }
  }

  let line = "";
  if (twins) line = `有 ${twins} 个叫这个名字的，请从列表里选一个。`;
  else if (value && hit) line = text.trim() === hit.id ? [hit.name, hit.note].filter(Boolean).join("，") : `编号 ${hit.id}`;
  else if (value) line = unknown;
  return (
    <div className="combo">
      <input
        ref={input}
        id={id}
        role="combobox"
        aria-autocomplete="list"
        aria-expanded={showing}
        aria-controls={showing ? list : undefined}
        aria-activedescendant={showing && at >= 0 ? `${list}-${at}` : undefined}
        aria-describedby={[describedBy, `${list}-line`].filter(Boolean).join(" ")}
        autoComplete="off"
        spellCheck={false}
        maxLength={maxLength}
        required={required}
        value={text}
        onChange={(e) => { setText(e.target.value); onChange(resolve(e.target.value)); setOpen(true); setAt(-1); }}
        onClick={() => setOpen(true)}
        onKeyDown={onKey}
        onBlur={() => { setOpen(false); setAt(-1); }}
      />
      {showing ? (
        <div id={list} role="listbox" aria-label="可以选的" className="combo-list">
          {shown.map((c, n) => (
            // 按下去的时候焦点不离开输入框，不然列表先收起来，点不着
            <div key={c.id} id={`${list}-${n}`} role="option" aria-selected={n === at} className="combo-item" onPointerDown={(e) => e.preventDefault()} onClick={() => pick(c)}>
              <span className={c.name ? undefined : "mono"}>{c.name ?? c.id}</span>
              <span className="cell-sub">{c.name ? <span className="mono">{c.id}</span> : null}{c.name && c.note ? "，" : ""}{c.note}</span>
            </div>
          ))}
          {found.length > shown.length ? <p className="combo-more" aria-hidden="true">还有 {found.length - shown.length} 个，接着打字缩小范围</p> : null}
        </div>
      ) : null}
      <span className="hint combo-line" id={`${list}-line`} role="status">{line}</span>
    </div>
  );
}
