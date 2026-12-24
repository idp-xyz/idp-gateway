// 帮助文章的读法（ADR-0043 决定 6）：文件头、几种块、行内标记，和搜索。不依赖 React，tests/help.spec.ts 直接引用。
export type Inline =
  | { t: "text"; text: string }
  | { t: "bold"; parts: Inline[] }
  | { t: "ui"; parts: Inline[] }
  | { t: "code"; text: string }
  | { t: "term"; name: string }
  | { t: "link"; href: string; parts: Inline[] };
export type Block =
  | { t: "h"; level: 2 | 3; id: string; parts: Inline[] }
  | { t: "p" | "note"; parts: Inline[] }
  | { t: "list"; ordered: boolean; items: Inline[][] };
export type Article = { slug: string; title: string; summary: string; keywords: string; group: string; pages: string[]; blocks: Block[] };

// 分组在帮助页上的次序。
export const GROUPS = ["从这里开始", "查问题", "管调用方和额度", "发布与应用", "证书、数据与告警", "每一页怎么用", "参考"];

// 链接只认页内地址和别的文章；别的写法原样当文字。
const INLINE = /\*\*(.+?)\*\*|`([^`]+)`|\[\[([^\]]+)\]\]|\[([^\]]+)\]\(((?:#\/|help:)[^)\s]*)\)|「([^「」]+)」/g;

export function inline(text: string): Inline[] {
  const out: Inline[] = [];
  let at = 0;
  for (const m of text.matchAll(INLINE)) {
    if (m.index > at) out.push({ t: "text", text: text.slice(at, m.index) });
    if (m[1] !== undefined) out.push({ t: "bold", parts: inline(m[1]) });
    else if (m[2] !== undefined) out.push({ t: "code", text: m[2] });
    else if (m[3] !== undefined) out.push({ t: "term", name: m[3] });
    else if (m[4] !== undefined) out.push({ t: "link", href: m[5], parts: inline(m[4]) });
    else out.push({ t: "ui", parts: inline(m[6]) });
    at = m.index + m[0].length;
  }
  if (at < text.length) out.push({ t: "text", text: text.slice(at) });
  return out;
}

export function blocks(body: string): Block[] {
  const out: Block[] = [];
  // 正在攒的一段：段落和提示框是一行行文字，列表是一项项
  type Open = { t: "p"; text: string } | { t: "note"; text: string } | { t: "list"; ordered: boolean; items: string[] } | null;
  let open = null as Open;
  // 中文换行接起来不加空格，两头都是西文才加
  const join = (a: string, b: string) => (/[!-~]$/.test(a) && /^[!-~]/.test(b) ? `${a} ${b}` : a + b);
  const flush = () => {
    if (open?.t === "list") out.push({ t: "list", ordered: open.ordered, items: open.items.map(inline) });
    else if (open) out.push({ t: open.t, parts: inline(open.text) });
    open = null;
  };
  let n = 0;
  for (const raw of body.split("\n")) {
    const line = raw.trimEnd();
    const h = /^(##|###) +(.*?)(?: *\{#([\w-]+)\})?$/.exec(line);
    const item = /^(?:(-)|\d+\.) +(.*)$/.exec(line);
    const note = /^> ?(.*)$/.exec(line);
    if (!line) flush();
    else if (h) {
      flush();
      out.push({ t: "h", level: h[1] === "##" ? 2 : 3, id: h[3] ?? `h${++n}`, parts: inline(h[2]) });
    } else if (item) {
      const ordered = !item[1];
      if (open?.t !== "list" || open.ordered !== ordered) {
        flush();
        open = { t: "list", ordered, items: [] };
      }
      open.items.push(item[2]);
    } else if (open?.t === "list" && /^\s/.test(line)) {
      open.items[open.items.length - 1] = join(open.items[open.items.length - 1], line.trim());
    } else {
      const t = note ? "note" : "p";
      const text = note ? note[1] : line.trim();
      if (open?.t === t) open.text = join(open.text, text);
      else {
        flush();
        open = { t, text };
      }
    }
  }
  flush();
  return out;
}

export function article(slug: string, source: string): Article {
  const m = /^---\n([\s\S]*?)\n---\n([\s\S]*)$/.exec(source.replace(/\r\n/g, "\n"));
  const head: Record<string, string> = {};
  for (const line of (m?.[1] ?? "").split("\n")) {
    const i = line.indexOf(":");
    if (i > 0) head[line.slice(0, i).trim()] = line.slice(i + 1).trim();
  }
  return {
    slug,
    title: head.title ?? slug,
    // 一句话在列表里当纯文字显示
    summary: plain(inline(head.summary ?? "")),
    keywords: head.keywords ?? "",
    group: head.group ?? "参考",
    pages: (head.pages ?? "").split(",").map((p) => p.trim()).filter(Boolean),
    blocks: blocks(m ? m[2] : source),
  };
}

export const plain = (parts: Inline[]): string => parts.map((p) => (p.t === "text" || p.t === "code" ? p.text : p.t === "term" ? p.name : plain(p.parts))).join("");
const blockText = (b: Block) => (b.t === "list" ? b.items.map(plain) : [plain(b.parts)]);

export type Found = { article: Article; snippet: string };
// 空格分开的几个词都要有（中文按子串，西文不分大小写）。排在前面的是标题里有的，其次是一句话和关键词里有的。
export function search(articles: Article[], query: string): Found[] {
  const words = query.toLowerCase().split(/\s+/).filter(Boolean);
  if (words.length === 0) return [];
  const has = (text: string) => words.every((w) => text.toLowerCase().includes(w));
  return articles
    .map((a) => {
      const body = a.blocks.flatMap(blockText);
      const rank = has(a.title) ? 0 : has(`${a.title} ${a.summary} ${a.keywords}`) ? 1 : has([a.title, a.summary, a.keywords, ...body].join("\n")) ? 2 : 3;
      const sentences = body.flatMap((t) => t.split(/(?<=[。！？；])/));
      const snippet = sentences.find(has) ?? sentences.find((s) => words.some((w) => s.toLowerCase().includes(w))) ?? a.summary;
      return { article: a, snippet, rank };
    })
    .filter((x) => x.rank < 3)
    .sort((x, y) => x.rank - y.rank)
    .map(({ article: a, snippet }) => ({ article: a, snippet }));
}
