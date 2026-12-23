// 翻页条：第几条到第几条、共几条、上一页下一页、页码、每页几条。到头的那个按钮不变成 disabled（按着它翻到头的人，焦点还在上面），
// 用 aria-disabled 说它现在不能用。
import { useId, type ReactNode } from "react";
import { PAGE_SIZES } from "./useTableState";

// 页码：第一页、最后一页、现在这页和它两边各一页，中间断开的地方是 null。只断一页的不断，写出来。
export function pageList(page: number, pages: number): (number | null)[] {
  const want = [...new Set([1, page - 1, page, page + 1, pages])].filter((n) => n >= 1 && n <= pages).sort((a, b) => a - b);
  const out: (number | null)[] = [];
  for (const n of want) {
    const prev = out.at(-1);
    if (prev && n - prev === 2) out.push(n - 1);
    else if (prev && n - prev > 2) out.push(null);
    out.push(n);
  }
  return out;
}

export function Pager({ label, text, page, pages, more = false, busy = false, size, sizes = PAGE_SIZES, onPage, onSize, children }: {
  // 翻的是什么：给读屏的名字（一页上可以有几个翻页条）
  label: string;
  // 「第 1–25 条，共 132 条」
  text: ReactNode;
  page: number;
  // 现在能去的页数；more 是后面还有、但还不知道有几页
  pages: number;
  more?: boolean;
  busy?: boolean;
  size: number;
  sizes?: number[];
  onPage: (n: number) => void;
  onSize: (n: number) => void;
  children?: ReactNode;
}) {
  const id = useId();
  const prev = page > 1 && !busy;
  const next = (page < pages || more) && !busy;
  return (
    <div className="pager">
      <span className="pager-text">{text}</span>
      {children}
      <span className="pager-size">
        <label htmlFor={id}>每页</label>{" "}
        <select id={id} value={size} onChange={(e) => onSize(Number(e.target.value))}>
          {(sizes.includes(size) ? sizes : [...sizes, size].sort((a, b) => a - b)).map((n) => <option key={n} value={n}>{n} 条</option>)}
        </select>
      </span>
      <nav className="pager-nav" aria-label={`分页：${label}`}>
        <button type="button" className="btn btn-sm" aria-disabled={!prev || undefined} onClick={() => prev && onPage(page - 1)}>上一页</button>
        <span className="pager-pages">
          {pageList(page, pages).map((n, i) =>
            n === null ? <span key={`gap-${i}`} className="pager-gap" aria-hidden="true">…</span> : (
              <button key={n} type="button" className="btn btn-sm pager-page" aria-label={`第 ${n} 页`} aria-current={n === page ? "page" : undefined} onClick={() => n !== page && !busy && onPage(n)}>{n}</button>
            ),
          )}
          {more ? <span className="pager-gap" aria-hidden="true">…</span> : null}
        </span>
        {/* 手机上放不下页码，写一句 */}
        <span className="pager-now" aria-hidden="true">第 {page}{more ? "" : ` / ${pages}`} 页</span>
        <button type="button" className="btn btn-sm" aria-disabled={!next || undefined} onClick={() => next && onPage(page + 1)}>下一页</button>
      </nav>
    </div>
  );
}

export const rowsText = (from: number, to: number, total: number, unit = "条") => `第 ${from.toLocaleString("en-US")}–${to.toLocaleString("en-US")} ${unit}，共 ${total.toLocaleString("en-US")} ${unit}`;
