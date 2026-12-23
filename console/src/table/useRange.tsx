// 选时间段：一排预设加「自定义」，两边各一个箭头往前、往后挪一整段；自定义时下面多一行，填起止或者一按「今天、昨天、本周」。
// 填的先是草稿，按「应用」（或回车）才算；填错的写在那一格下面，不去查。起止用浏览器自己的 datetime-local：能打字，能弹日历。
import { useEffect, useId, useState, type ReactNode } from "react";
import { Segmented } from "../ui";
import { CUSTOM, MAX_DAYS, QUICK, checkRange, quickRange, shiftRange, toCustom, type Limits, type Preset, type Range, type RangeError } from "../range";

export type RangeControl = {
  // 放在筛选那一行里的
  picker: ReactNode;
  // 自定义时放在下面的那一行；不是自定义时是 null
  row: ReactNode;
  // 把草稿定下来：填得不对就写明并给 null；不是自定义时就是现在这个。整张表单一起提交时用。
  commit: () => Range | null;
};

export function useRange({ legend = "时间范围", name, presets, value, onChange, limits, shift = true, own = true }: {
  legend?: string;
  name: string;
  presets: Preset[];
  value: Range;
  onChange: (r: Range) => void;
  limits: Limits;
  // 两边的箭头
  shift?: boolean;
  // 自己带一个「应用」；整张表单有提交按钮的不要
  own?: boolean;
}): RangeControl {
  const id = useId();
  const [from, setFrom] = useState(value.from);
  const [to, setTo] = useState(value.to);
  const [bad, setBad] = useState<RangeError | null>(null);
  useEffect(() => {
    setFrom(value.from);
    setTo(value.to);
    setBad(null);
  }, [value.id, value.from, value.to]);

  function commit(): Range | null {
    if (value.id !== CUSTOM) return value;
    const next = { id: CUSTOM, from, to };
    const wrong = checkRange(next, limits);
    setBad(wrong);
    if (wrong) document.getElementById(`${id}-${wrong.field}`)?.focus();
    return wrong ? null : next;
  }
  const apply = () => {
    const next = commit();
    if (next) onChange(next);
  };
  const back = shift ? shiftRange(value, presets, -1) : null;
  const on = shift ? shiftRange(value, presets, 1) : null;
  const step = (to: Range | null, label: string, sign: string) => (
    <button type="button" className="btn range-step" aria-label={label} title={label} aria-disabled={!to || undefined} onClick={() => to && onChange(to)}>
      <span aria-hidden="true">{sign}</span>
    </button>
  );
  const picker = (
    <div className={shift ? "range has-steps" : "range"}>
      <Segmented
        legend={legend}
        name={name}
        value={value.id}
        onChange={(v) => onChange(v === CUSTOM ? toCustom(value, presets) : { id: v, from: "", to: "" })}
        options={[...presets.map((p) => ({ id: p.id, label: p.label })), { id: CUSTOM, label: "自定义" }]}
      />
      {shift ? <>{step(back, "往前一段", "‹")}{step(on, "往后一段", "›")}</> : null}
    </div>
  );
  const input = (field: "from" | "to", label: string, v: string, set: (v: string) => void) => (
    <div className="field">
      <label className="field-label" htmlFor={`${id}-${field}`}>{label}</label>
      <input
        id={`${id}-${field}`}
        type="datetime-local"
        value={v}
        aria-invalid={bad?.field === field || undefined}
        aria-describedby={`${id}-note`}
        onChange={(e) => set(e.target.value)}
        onKeyDown={(e) => {
          if (e.key !== "Enter" || !own) return;
          e.preventDefault();
          apply();
        }}
      />
    </div>
  );
  const row = value.id === CUSTOM ? (
    <div className="range-row" role="group" aria-label={`自定义${legend}`}>
      {input("from", "开始（本地时间）", from, setFrom)}
      {input("to", "结束（本地时间）", to, setTo)}
      {own ? <button type="button" className="btn btn-primary" onClick={apply}>应用</button> : null}
      <div className="range-quick">
        {QUICK.filter((x) => !limits.bounded || x.id !== "month").map((x) => (
          <button key={x.id} type="button" className="btn btn-sm" onClick={() => onChange(quickRange(x.id))}>{x.label}</button>
        ))}
      </div>
      <p id={`${id}-note`} className={bad ? "range-note is-bad" : "range-note"} role={bad ? "alert" : undefined}>
        {bad ? bad.text : limits.bounded ? `最长 ${MAX_DAYS} 天，到分。` : "哪一头空着，那一头就不限。"}
      </p>
    </div>
  ) : null;
  return { picker, row, commit };
}
