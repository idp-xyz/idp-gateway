// 请求头与正文怎么显示（ADR-0033 决策 8）：纯函数，不依赖 React 与浏览器接口，tests/bodieswords.spec.ts 直接引用它。
// 页面显示的那段文字、复制的那段文字都从这里来；后端给什么字，这里就显示什么字（个人信息的遮罩在后端，工作包 2）。

// 后端把遮住的值夹在这两个私用区字符之间（internal/opsconsole/application/mask.go）；页面据此标出来，复制时去掉。
export const MASK_START = "\uE000";
export const MASK_END = "\uE001";
export type Segment = { text: string; masked: boolean };
export function segments(text: string): Segment[] {
  const out: Segment[] = [];
  let masked = false;
  let cur = "";
  for (const ch of text) {
    if (ch === MASK_START || ch === MASK_END) {
      if (cur) out.push({ text: cur, masked });
      cur = "";
      masked = ch === MASK_START;
    } else cur += ch;
  }
  if (cur) out.push({ text: cur, masked });
  return out;
}
export const stripMarks = (t: string): string => t.replace(/[\uE000\uE001]/g, "");

export type BodyShape =
  | { kind: "json"; text: string; partial?: boolean }
  | { kind: "form"; rows: { key: string; value: string }[]; text: string }
  | { kind: "text"; text: string };

// 把一个 JSON 文本重新缩进，每个字面量（字符串、数字、true、false、null）原样保留：1.0 还是 1.0，不会变成 1。
// 调用前要已经知道它是合法的 JSON（JSON.parse 过了）。
export function indentJson(text: string): string {
  const out: string[] = [];
  let depth = 0;
  let i = 0;
  const pad = () => "  ".repeat(Math.max(0, depth));
  const n = text.length;
  while (i < n) {
    const c = text[i];
    if (c === " " || c === "\n" || c === "\r" || c === "\t") {
      i++;
    } else if (c === '"') {
      let j = i + 1;
      while (j < n && text[j] !== '"') j += text[j] === "\\" ? 2 : 1;
      out.push(text.slice(i, j + 1));
      i = j + 1;
    } else if (c === "{" || c === "[") {
      // 空的容器写成 {} 与 []
      let j = i + 1;
      while (j < n && /\s/.test(text[j])) j++;
      if (text[j] === (c === "{" ? "}" : "]")) {
        out.push(c + text[j]);
        i = j + 1;
      } else {
        depth++;
        out.push(c + "\n" + pad());
        i++;
      }
    } else if (c === "}" || c === "]") {
      depth = Math.max(0, depth - 1);
      out.push("\n" + pad() + c);
      i++;
    } else if (c === ",") {
      out.push(",\n" + pad());
      i++;
    } else if (c === ":") {
      out.push(": ");
      i++;
    } else {
      let j = i;
      while (j < n && !/[\s,:\]}]/.test(text[j])) j++;
      out.push(text.slice(i, j));
      i = j;
    }
  }
  return out.join("");
}

const decode = (s: string): string => {
  const plus = s.replace(/\+/g, " ");
  try {
    return decodeURIComponent(plus);
  } catch {
    return plus; // 被截断在 %E4%BA 中间，或本来就不是百分号编码：原样
  }
};

// 表单正文：k=v&k=v，没有空白，每一段都有 =（截断可能把最后一段截在 = 之前，那一段当作键没有值）。
function asForm(text: string, contentType: string, truncated = false): { key: string; value: string }[] | null {
  const t = text.trim();
  if (t === "" || /[\s]/.test(t.replace(/\+/g, ""))) return null;
  const declared = /urlencoded/i.test(contentType);
  let parts = t.split("&");
  // 被截的表单可以结束在一个 & 之后（下一对一个字也没有）
  if (truncated && parts.length > 1 && parts[parts.length - 1] === "") parts = parts.slice(0, -1);
  if (!parts.every((p) => p !== "" && !p.startsWith("="))) return null;
  const withEq = parts.filter((p) => p.includes("=")).length;
  const lastCut = truncated && withEq === parts.length - 1 && !parts[parts.length - 1].includes("=");
  if (!declared && withEq !== parts.length && !lastCut) return null;
  if (declared && withEq === 0) return null;
  return parts.map((p) => {
    const at = p.indexOf("=");
    return at < 0 ? { key: decode(p), value: "" } : { key: decode(p.slice(0, at)), value: decode(p.slice(at + 1)) };
  });
}

export function contentTypeOf(headers: Record<string, string | string[]> | undefined): string {
  const v = headers?.["content-type"];
  return Array.isArray(v) ? (v[0] ?? "") : (v ?? "");
}

// 一段正文显示成什么：JSON 缩进后显示，表单拆成键值行，其余按文字。
// 被截断的 JSON 不是合法的 JSON：truncated 为真时照样缩进（缩进器不要求文字是完整的），标 partial；不为真时按文字。
export function shapeOf(text: string, contentType = "", truncated = false): BodyShape {
  const t = text.trim();
  if (t.startsWith("{") || t.startsWith("[")) {
    try {
      JSON.parse(t);
      return { kind: "json", text: indentJson(t) };
    } catch {
      if (truncated) return { kind: "json", text: indentJson(t), partial: true };
    }
  }
  const rows = asForm(text, contentType, truncated);
  if (rows) return { kind: "form", rows, text: rows.map((r) => `${r.key}: ${r.value}`).join("\n") };
  return { kind: "text", text };
}

export const KIND_WORD: Record<BodyShape["kind"], string> = { json: "JSON", form: "表单", text: "文字" };

// 一个头的值：重复的头是一组值。
export const valuesOf = (v: string | string[]): string[] => (Array.isArray(v) ? v : [v]);

// 头显示成复制用的文字：一行一个，缩短的在最后，值照存下来的样子。
export function headersText(headers: Record<string, string | string[]>, masked: { name: string; value: string }[]): string {
  const plain = Object.entries(headers).flatMap(([k, v]) => valuesOf(v).map((x) => `${k}: ${x}`));
  return [...plain, ...masked.map((m) => `${m.name}: ${m.value}`)].join("\n");
}

// 字节数写成人看的：1024 以内写字节，再往上 KB、MB（1 KB = 1024 字节）。
export function fmtSize(n: number): string {
  if (n < 1024) return `${n} 字节`;
  if (n < 1024 * 1024) return `${Number((n / 1024).toFixed(n < 10 * 1024 ? 1 : 0))} KB`;
  return `${(n / 1024 / 1024).toFixed(2)} MB`;
}

// 头的记录可能被网关这一路的上限截过吗？文件里没有「被截」的标记，只能看存下来的长度：syslog 一路的 req_h 全文至多 500 个字符、
// req_h_masked 至多 1100 个（internal/routecompile/domain/bodylog.go 的 headerPlainChars、headerMaskedChars），被截的正好停在上限上。
// OTLP 一路的上限是 65536，到不了。所以只有存下来的文字长到贴着 syslog 的上限才可能被截；贴着上限的 OTLP 池的头也会被说「可能」，
// 要分清得有一个「头被截」的标记（流水线一边要在 bodies 文件的 side 里写它），在那之前这句话只在贴着上限时出现。
export function headersMayBeCut(headers: Record<string, string | string[]>, masked: { name: string; value: string }[]): boolean {
  const plain = Object.entries(headers).flatMap(([k, v]) => valuesOf(v).map((x) => `${k}: ${x}`)).join("\n").length;
  const shortened = masked.map((m) => `${m.name}: ${m.value}`).join("\n").length;
  return (plain >= 470 && plain <= 520) || (shortened >= 1030 && shortened <= 1110);
}
