// 一张表的排序、第几页、每页几条：写在地址里（sort、dir、page、size），刷新、后退、发给别人都还是它。
// 一页上有几张表时各用各的前缀（prefix）。筛选条件变了（resetKey 变了）回到第一页。
import { useEffect, useRef, useState } from "react";
import { updateParams, type Page } from "../router";

export const PAGE_SIZES = [10, 25, 50, 100];
// 能排的列，和第一次点它时先从哪头开始（数量先看大的，名字先看 A）。地址里不认得的列名当没写。
export type Sorts = Record<string, "up" | "down">;
export type Sort = { by: string; down: boolean };

export type TableState = {
  sorts: Sorts;
  sort: Sort;
  page: number;
  size: number;
  setSort: (s: Sort) => void;
  setPage: (n: number) => void;
  setSize: (n: number) => void;
};

const KEYS = ["sort", "dir", "page", "size"] as const;
// 不排序、不分页的表（就几行的），或者次序和分页归别人管的
export const PLAIN: TableState = { sorts: {}, sort: { by: "", down: false }, page: 1, size: 1000, setSort: () => {}, setPage: () => {}, setSize: () => {} };

// 换了标签、换了池：上一张表的排序和页码不带过去
export const clearTable = (prefix = ""): Record<string, undefined> => Object.fromEntries(KEYS.map((k) => [prefix + k, undefined]));

export function useTableState({ page: where, params, sorts, by, size: defaultSize = 25, prefix = "", resetKey = "" }: {
  page: Page;
  params: URLSearchParams;
  sorts: Sorts;
  // 缺省按哪一列排；空串是照后端给的次序
  by: string;
  size?: number;
  prefix?: string;
  resetKey?: string;
}): TableState {
  const get = (k: string) => params.get(prefix + k);
  const first = (id: string) => sorts[id] === "down";
  const [sort, setSort] = useState<Sort>(() => {
    const id = get("sort");
    const known = id && id in sorts ? id : by;
    const dir = get("dir");
    return { by: known, down: dir === "down" || dir === "up" ? dir === "down" : first(known) };
  });
  const [page, setPage] = useState(() => Math.max(1, Math.floor(Number(get("page"))) || 1));
  const [size, setSizeRaw] = useState(() => (PAGE_SIZES.includes(Number(get("size"))) ? Number(get("size")) : defaultSize));
  // 条件变了：这一次渲染就按第一页画，不先画一次旧页码
  const [seen, setSeen] = useState(resetKey);
  if (seen !== resetKey) {
    setSeen(resetKey);
    setPage(1);
  }
  const written = useRef("");
  useEffect(() => {
    const next = {
      [`${prefix}sort`]: sort.by === by ? undefined : sort.by,
      [`${prefix}dir`]: sort.down === first(sort.by) ? undefined : sort.down ? "down" : "up",
      [`${prefix}page`]: page > 1 ? String(page) : undefined,
      [`${prefix}size`]: size === defaultSize ? undefined : String(size),
    };
    const key = JSON.stringify(next);
    // 刚挂上来时地址里就是这些，不用写一遍
    if (written.current !== key && written.current !== "") updateParams(where, next);
    written.current = key;
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sort, page, size]);
  return {
    sorts,
    sort,
    page,
    size,
    setSort: (s) => {
      setSort(s);
      setPage(1);
    },
    setPage,
    // 换每页条数：第一条看着的还在眼前
    setSize: (n) => {
      setPage(Math.floor(((page - 1) * size) / n) + 1);
      setSizeRaw(n);
    },
  };
}
