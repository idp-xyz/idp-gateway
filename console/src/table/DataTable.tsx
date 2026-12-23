// 各页共用的表：排序和分页交给 TanStack Table（只管数据和状态，不管长相），这里把它画成语义化的 <table>。
// 列头能排的是一个按钮，只有正在排的那一列有 aria-sort；排完、翻完页由一个 role=status 说一句，表本身不设 aria-live。
// 手机上放不下的列（meta.fold）并到第一格下面，写成「列名 值」，不用横着滚；能排的列在表上面另给一个下拉。
// 排序：没有数的（undefined）不管哪个方向都在最后；一样大的照后端给的次序。
import { Fragment, useEffect, useLayoutEffect, useMemo, useRef, useState, type HTMLAttributes, type ReactNode } from "react";
import {
  createColumnHelper,
  createPaginatedRowModel,
  createSortedRowModel,
  metaHelper,
  rowPaginationFeature,
  rowSortingFeature,
  tableFeatures,
  useTable,
  type ColumnDef,
  type RowData,
} from "@tanstack/react-table";
import { useNarrow } from "../ui";
import { Pager, rowsText } from "./Pager";
import type { TableState } from "./useTableState";
import { PAGE_SIZES } from "./useTableState";

export type ColumnMeta = {
  // 数字：右对齐、等宽数字
  num?: boolean;
  // 这一列每一格的类名
  className?: string;
  // 手机上并到主要的那一格下面；主要的是 main 那一列，没有写就是第一列
  fold?: boolean;
  main?: boolean;
  // 列头不是一句话时（或者列头要给读屏另写），名字写在这里
  label?: string;
  // 折到第一格下面时叫什么，不写就是列名
  foldLabel?: string;
  // 排序的两个方向怎么说：[从小到大, 从大到小]。不写就按数字（num）或文字的说法
  order?: [string, string];
  // 固定列宽的表：<col> 的类名
  col?: string;
};

export const TIME_ORDER: [string, string] = ["旧的在前", "新的在前"];
const orderText = (m: ColumnMeta | undefined, down: boolean) => (m?.order ?? (m?.num ? ["从少到多", "从多到少"] : ["从 A 到 Z", "从 Z 到 A"]))[down ? 1 : 0];

const collator = new Intl.Collator("zh-Hans", { numeric: true, sensitivity: "base" });
export const compare = (a: unknown, b: unknown): number => (typeof a === "number" && typeof b === "number" ? a - b : collator.compare(String(a), String(b)));

const features = tableFeatures({
  rowSortingFeature,
  rowPaginationFeature,
  sortedRowModel: createSortedRowModel(),
  paginatedRowModel: createPaginatedRowModel(),
  sortFns: { natural: (a, b, id) => compare(a.getValue(id), b.getValue(id)) },
  columnMeta: metaHelper<ColumnMeta>(),
});
// eslint-disable-next-line @typescript-eslint/no-explicit-any
export type Column<T extends RowData> = ColumnDef<typeof features, T, any>;
export const columnsOf = <T extends RowData>() => createColumnHelper<typeof features, T>();

// 单元格和列头的画法当普通函数调，不当组件挂：列的定义跟着选中的行、读到的名字变，当组件的话每变一次格子就整个换掉，
// 刚按过的那个按钮没了，焦点也没了。所以列的 cell 里不能用 hook。
// eslint-disable-next-line @typescript-eslint/no-explicit-any
const draw = (how: unknown, context: any): ReactNode => (typeof how === "function" ? (how as (x: any) => ReactNode)(context) : (how as ReactNode));

// 表头跟着滚的表，外框不能是横向滚动的框；内容（很长的后端名、编号）比框宽的时候宁可不跟着滚，也要能横着滚到最右边的操作。
function useFits(on: boolean) {
  const wrap = useRef<HTMLDivElement>(null);
  const [fits, setFits] = useState(true);
  useLayoutEffect(() => {
    const box = wrap.current;
    const table = box?.querySelector("table");
    if (!on || !box || !table) return;
    const measure = () => setFits(table.offsetWidth <= box.clientWidth + 1);
    measure();
    const seen = new ResizeObserver(measure);
    seen.observe(box);
    seen.observe(table);
    return () => seen.disconnect();
  }, [on]);
  return { wrap, stick: on && fits };
}

type RowAttrs = HTMLAttributes<HTMLTableRowElement> & { [data: `data-${string}`]: string | number | undefined };

export function DataTable<T extends RowData>({ label, caption = label, columns, data, rowId, state, className, rowProps, before, after, foot, unit = "条", pager, sticky = true }: {
  // 表的名字：翻页条、排序下拉用；caption 是给读屏的一句，不写就是它
  label: string;
  caption?: string;
  // columns 与 data 的引用要稳（写在组件外面，或者 useMemo），不然每次渲染都重算
  columns: Column<T>[];
  data: T[];
  rowId: (row: T) => string;
  state: TableState;
  className?: string;
  rowProps?: (row: T, index: number) => RowAttrs;
  // 在一行之前、之后插的行（分日的小标题、展开的详情）
  before?: (row: T, prev: T | undefined, cols: number) => ReactNode;
  after?: (row: T, cols: number) => ReactNode;
  // 不参加排序和分页的行（没有调用方的那一行、合计）
  foot?: (cols: number) => ReactNode;
  unit?: string;
  // 自己管翻页的（请求页用游标往前翻）：data 就是这一页，翻页条由调用的人给
  pager?: ReactNode;
  // 宽屏上表头跟着滚
  sticky?: boolean;
}) {
  const narrow = useNarrow();
  const { sorts, sort } = state;
  const { wrap, stick } = useFits(sticky);
  const own = pager === undefined;
  const folded = useMemo(() => (narrow ? columns.filter((c) => c.meta?.fold) : []), [columns, narrow]);
  const defs = useMemo(
    () => columns.filter((c) => !folded.includes(c)).map((c) => ({ ...c, enableSorting: !!c.id && c.id in sorts, sortDescFirst: sorts[c.id ?? ""] === "down", sortFn: "natural" as const, sortUndefined: "last" as const })),
    [columns, folded, sorts],
  );
  // 折起来的列也要能拿来排：排序在全部的列上算
  const hidden = useMemo(() => columns.filter((c) => c.id === sort.by && folded.includes(c)).map((c) => ({ ...c, enableSorting: true, sortFn: "natural" as const, sortUndefined: "last" as const })), [columns, folded, sort.by]);
  const all = useMemo(() => [...defs, ...hidden] as Column<T>[], [defs, hidden]);
  const pages = own ? Math.max(1, Math.ceil(data.length / state.size)) : 1;
  const page = Math.min(state.page, pages);
  const sorting = useMemo(() => (sort.by in sorts ? [{ id: sort.by, desc: sort.down }] : []), [sort.by, sort.down, sorts]);
  const pagination = useMemo(() => (own ? { pageIndex: page - 1, pageSize: state.size } : { pageIndex: 0, pageSize: Math.max(1, data.length) }), [own, page, state.size, data.length]);

  const said = useRef(false);
  const [say, setSay] = useState("");
  const top = useRef<HTMLDivElement>(null);
  const nameOf = (c: Column<T> | undefined) => c?.meta?.label ?? (typeof c?.header === "string" ? c.header : "");

  const table = useTable({
    features,
    columns: all,
    data,
    getRowId: (row: T) => rowId(row),
    state: { sorting, pagination },
    enableSortingRemoval: false,
    enableMultiSort: false,
    autoResetPageIndex: false,
    onSortingChange: (u) => {
      const next = (typeof u === "function" ? u(sorting) : u)[0];
      if (!next) return;
      said.current = true;
      state.setSort({ by: next.id, down: next.desc });
    },
  });

  // 排完、翻完才说；自己变的（刷新、换条件）不说
  function go(n: number) {
    said.current = true;
    state.setPage(n);
    // 翻页条在下面：翻过去之后从这一页的头开始看
    if (top.current && top.current.getBoundingClientRect().top < 0) top.current.scrollIntoView({ block: "start" });
  }
  useEffect(() => {
    if (!said.current) return;
    said.current = false;
    const column = columns.find((c) => c.id === sort.by);
    const by = nameOf(column);
    setSay(`${by ? `按${by}排，${orderText(column?.meta, sort.down)}，` : ""}第 ${page} 页，共 ${pages} 页`);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sort.by, sort.down, page, pages]);

  const rows = table.getRowModel().rows;
  const cols = defs.length;
  const from = (page - 1) * state.size + 1;
  const main = defs.find((c) => c.meta?.main)?.id ?? defs[0]?.id;
  const isHidden = (id: string) => hidden.some((c) => c.id === id);
  const foldSorts = folded.filter((c) => c.id && c.id in sorts);
  return (
    <div className="data-table" ref={top}>
      {foldSorts.length > 0 ? (
        <label className="fold-sort">
          <span className="field-label">排序</span>{" "}
          <select value={`${sort.by} ${sort.down ? "down" : "up"}`} aria-label={`${label}的排序`} onChange={(e) => {
            const [by, dir] = e.target.value.split(" ");
            said.current = true;
            state.setSort({ by, down: dir === "down" });
          }}>
            {sort.by in sorts ? null : <option value={`${sort.by} ${sort.down ? "down" : "up"}`}>原来的次序</option>}
            {columns.filter((c) => c.id && c.id in sorts).flatMap((c) => (sorts[c.id!] === "down" ? [true, false] : [false, true]).map((down) => (
              <option key={`${c.id} ${down}`} value={`${c.id} ${down ? "down" : "up"}`}>{nameOf(c)}，{orderText(c.meta, down)}</option>
            )))}
          </select>
        </label>
      ) : null}
      <div className={stick ? "table-wrap is-sticky" : "table-wrap"} ref={wrap}>
        <table className={[className, narrow ? "is-narrow" : ""].filter(Boolean).join(" ") || undefined}>
          <caption className="sr-only">{caption}</caption>
          {columns.some((c) => c.meta?.col) ? <colgroup>{defs.map((c) => <col key={c.id} className={c.meta?.col} />)}</colgroup> : null}
          <thead>
            {table.getHeaderGroups().map((g) => (
              <tr key={g.id}>
                {g.headers.filter((h) => !isHidden(h.column.id)).map((h) => {
                  const on = h.column.getIsSorted();
                  const cls = [h.column.columnDef.meta?.num ? "num" : "", h.column.columnDef.meta?.className ?? ""].filter(Boolean).join(" ") || undefined;
                  return (
                    <th key={h.id} scope="col" className={cls} aria-sort={on ? (on === "desc" ? "descending" : "ascending") : undefined}>
                      {h.column.getCanSort() ? (
                        <button type="button" className="th-sort" onClick={h.column.getToggleSortingHandler()}>
                          {draw(h.column.columnDef.header, h.getContext())}
                          <span aria-hidden="true" className="th-arrow">{on ? (on === "desc" ? "↓" : "↑") : "↕"}</span>
                        </button>
                      ) : draw(h.column.columnDef.header, h.getContext())}
                    </th>
                  );
                })}
              </tr>
            ))}
          </thead>
          <tbody>
            {rows.map((row, i) => (
              <Fragment key={row.id}>
                {before?.(row.original, rows[i - 1]?.original, cols)}
                <tr {...rowProps?.(row.original, i)}>
                  {row.getAllCells().filter((c) => !isHidden(c.column.id)).map((c) => {
                    const m = c.column.columnDef.meta;
                    return (
                      <td key={c.id} className={[m?.num ? "num" : "", m?.className ?? ""].filter(Boolean).join(" ") || undefined}>
                        {draw(c.column.columnDef.cell, c.getContext())}
                        {c.column.id === main && folded.length > 0 ? <Folded columns={folded} row={row.original} nameOf={nameOf} /> : null}
                      </td>
                    );
                  })}
                </tr>
                {after?.(row.original, cols)}
              </Fragment>
            ))}
            {foot?.(cols)}
          </tbody>
        </table>
      </div>
      <span className="sr-only" role="status">{say}</span>
      {!own ? pager : data.length > PAGE_SIZES[0] ? (
        <Pager label={label} page={page} pages={pages} size={state.size} onPage={go} onSize={(n) => { said.current = true; state.setSize(n); }} text={rowsText(from, Math.min(data.length, from + state.size - 1), data.length, unit)} />
      ) : null}
    </div>
  );
}

// 手机上折到第一格下面的那些列。单元格的画法就是列自己的 cell，只给它要用到的那两样（row.original 与 getValue）。
function Folded<T extends RowData>({ columns, row, nameOf }: { columns: Column<T>[]; row: T; nameOf: (c: Column<T>) => string }) {
  return (
    <div className="folded">
      {columns.map((c) => {
        const value = () => ("accessorFn" in c && c.accessorFn ? c.accessorFn(row, 0) : "accessorKey" in c ? row[c.accessorKey as keyof T] : undefined);
        // eslint-disable-next-line @typescript-eslint/no-explicit-any
        const content = typeof c.cell === "function" ? (c.cell as (x: any) => ReactNode)({ row: { original: row }, getValue: value }) : String(value() ?? "—");
        const name = c.meta?.foldLabel ?? nameOf(c);
        return <div key={c.id} className={name ? "folded-item" : "folded-item is-bare"}>{name ? <span className="muted">{name}</span> : null} <div className="folded-value">{content}</div></div>;
      })}
    </div>
  );
}
