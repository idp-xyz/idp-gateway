// 导出成 CSV：在浏览器里写好、存下来，不经过后端，所以文件里只有这个人在页面上本来就看得到的东西。
// 纯函数加一个下载；tests/csv.spec.ts 直接引用。
import { fmtTime } from "./time";

export type Cell = string | number | null | undefined;

// 表格软件会把 = + - @ 开头的格子当公式算，而路径、理由这些是别人写得进来的：前面加一个单引号，只当文字。数字不用。
const cellOf = (v: Cell): string => {
  if (v === null || v === undefined) return "";
  if (typeof v === "number") return String(v);
  const text = /^[=+\-@\t\r]/.test(v) ? `'${v}` : v;
  return /[",\r\n]/.test(text) ? `"${text.replaceAll('"', '""')}"` : text;
};

// 开头的 BOM 让 Excel 按 UTF-8 读，不然中文是乱码；换行照 RFC 4180 用 CRLF。
export const toCsv = (head: string[], rows: Cell[][]): string => "\ufeff" + [head, ...rows].map((r) => r.map(cellOf).join(",") + "\r\n").join("");

const two = (n: number) => String(n).padStart(2, "0");
// 本地时间，表格软件认得、排得了序；是哪个时区写在列头上（timeHead）
export const csvTime = (iso: string | undefined): string => (iso ? fmtTime(iso) : "");
export function timeHead(name: string, now = new Date()): string {
  const off = -now.getTimezoneOffset();
  return `${name}（UTC${off < 0 ? "-" : "+"}${two(Math.floor(Math.abs(off) / 60))}:${two(Math.abs(off) % 60)}）`;
}

// 文件名：是什么、哪个池、什么时候导的
export const csvName = (what: string, pool: string, now = new Date()): string =>
  `${[what, pool].filter(Boolean).join("-")}-${now.getFullYear()}${two(now.getMonth() + 1)}${two(now.getDate())}-${two(now.getHours())}${two(now.getMinutes())}.csv`;

export function download(name: string, text: string, type = "text/plain") {
  const href = URL.createObjectURL(new Blob([text], { type: `${type};charset=utf-8` }));
  const a = document.createElement("a");
  a.href = href;
  a.download = name;
  a.click();
  window.setTimeout(() => URL.revokeObjectURL(href), 10_000);
}
