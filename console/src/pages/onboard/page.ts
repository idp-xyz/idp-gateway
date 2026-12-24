// 给客户的说明，网页版（docs/adr/ADR-0042.md）：一个文件，没有脚本，不连任何地址，双击就能看，也能打印。
// 接口从在用的发布里来；应用给了接口文档（openapi.ts）的，再写上参数、正文和应答。纯函数，tests/onboardpage.spec.ts 直接测。
import type { LimitRule, SnapshotRoute } from "../../api";
import { matchRoutes, type ApiDoc, type FieldRow, type Operation } from "./openapi";
import { NOTES, facts, publicPath, shellQuote, type Draft } from "./text";

const MARKS: Record<string, string> = { "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" };
export const escapeHtml = (s: string) => s.replace(/[&<>"']/g, (c) => MARKS[c]);
const e = escapeHtml;

const STYLE = `
:root{color-scheme:light dark;--bg:#fff;--soft:#f1f5f5;--line:#cfd9da;--text:#12221f;--dim:#50636a;--mark:#0b5870}
@media (prefers-color-scheme:dark){:root{--bg:#0f1a1d;--soft:#182629;--line:#33474d;--text:#e4ecec;--dim:#a6b7bb;--mark:#7cc4da}}
*{box-sizing:border-box}
body{margin:0;background:var(--bg);color:var(--text);font:16px/1.65 system-ui,"PingFang SC","Microsoft YaHei","Noto Sans CJK SC",sans-serif}
a{color:var(--mark)}
:focus-visible{outline:3px solid var(--mark);outline-offset:2px}
.page{display:grid;grid-template-columns:minmax(0,1fr);max-width:84rem;margin:0 auto;padding:1.5rem 1rem 4rem;gap:0 3rem}
header{border-bottom:2px solid var(--mark);margin-bottom:1rem}
h1{font-size:1.75rem;line-height:1.3;margin:0 0 .25rem}
h2{font-size:1.375rem;margin:2.5rem 0 .5rem}
h3{font-size:1.125rem;margin:2rem 0 .5rem}
h4{font-size:1.0625rem;margin:2rem 0 .5rem}
.op-name{font-size:1rem;margin:0;overflow-wrap:anywhere}
.part{font-size:.875rem;margin:1rem 0 .25rem;color:var(--dim)}
p{margin:.5rem 0;max-width:48rem}
.dim{color:var(--dim)}
nav ul{list-style:none;margin:0;padding:0}
nav a{display:block;padding:.25rem 0;text-decoration:none;overflow-wrap:anywhere;font-size:.875rem;line-height:1.5}
nav a:hover{text-decoration:underline}
nav ul ul{padding-left:.75rem;border-left:1px solid var(--line)}
nav summary{padding:.25rem 0;font-size:.875rem;line-height:1.5;cursor:pointer;overflow-wrap:anywhere}
code,pre{font-family:ui-monospace,Consolas,Menlo,monospace;font-size:.875rem}
pre{background:var(--soft);border:1px solid var(--line);border-radius:4px;padding:.75rem 1rem;overflow-x:auto;margin:.5rem 0;line-height:1.55}
.op{border-top:1px solid var(--line);padding:1.25rem 0}
.op-name code{font-size:1rem}
.verb{display:inline-block;min-width:4.5em;color:var(--mark);font-weight:700}
.wide{overflow-x:auto}
table{border-collapse:collapse;width:100%;font-size:.875rem;line-height:1.5}
th,td{text-align:left;vertical-align:top;padding:.375rem .75rem .375rem 0;border-bottom:1px solid var(--line)}
th{color:var(--dim);font-weight:600;white-space:nowrap}
th:last-child,td:last-child{min-width:6.5rem;overflow-wrap:anywhere}
main>h2:first-child{margin-top:.75rem}
@media (min-width:64rem){
.page{grid-template-columns:17rem minmax(0,1fr)}
header{grid-column:1/-1}
nav{position:sticky;top:1rem;align-self:start;max-height:calc(100vh - 2rem);overflow-y:auto}
}
@media print{nav{display:none}.page{display:block;padding:0}pre{white-space:pre-wrap}.op,tr,pre{break-inside:avoid}}
`;

const pre = (lines: string[], label: string) => `<pre tabindex="0" role="region" aria-label="${e(label)}"><code>${e(lines.join("\n"))}</code></pre>`;
const para = (text: string, cls = "") => (text ? `<p${cls ? ` class="${cls}"` : ""}>${e(text).replace(/\n+/g, "<br>")}</p>` : "");
function grid(head: string[], rows: string[][], label: string, code: number[] = [0]) {
  // 整列都空的不留列头
  const cols = head.map((_, i) => i).filter((i) => rows.some((r) => r[i]));
  return `<div class="wide" tabindex="0" role="region" aria-label="${e(label)}"><table><thead><tr>${cols.map((i) => `<th scope="col">${e(head[i])}</th>`).join("")}</tr></thead><tbody>${rows
    .map((r) => `<tr>${cols.map((i) => `<td>${code.includes(i) && r[i] ? `<code>${e(r[i])}</code>` : e(r[i])}</td>`).join("")}</tr>`)
    .join("")}</tbody></table></div>`;
}
const rowsOf = (fields: FieldRow[]) => fields.map((f) => [f.name, f.where, f.type, f.required ? "必填" : "", f.note]);
const FIELD_HEAD = ["名字", "在哪里", "类型", "必填", "说明"];

function curlOf(op: Operation, url: string): string[] {
  const query = op.params.filter((p) => p.where === "查询" && p.required).map((p) => `${encodeURIComponent(p.name)}={${p.name}}`);
  const headers = op.params.filter((p) => p.where === "请求头" && p.required).map((p) => `  -H ${shellQuote(`${p.name}: {${p.name}}`)} \\`);
  return [
    `curl -sS${op.method === "GET" ? "" : op.method === "HEAD" ? " -I" : ` -X ${op.method}`} -H "Authorization: Bearer $TOKEN" \\`,
    ...headers,
    ...(op.bodyType ? [`  -H ${shellQuote(`Content-Type: ${op.bodyType}`)} \\`, `  --data-binary ${op.example ? shellQuote(op.example) : "@body.json"} \\`] : []),
    `  ${shellQuote(url + (query.length ? `?${query.join("&")}` : ""))}`,
  ];
}

// 网关会删掉的请求头不写给客户：写了他也送不到。X-Request-Id 由网关自己给（ADR-0038），客户送的不算。名单读不出时照文档写。
const arrives = (a: Draft["apps"][number], p: FieldRow) =>
  p.where !== "请求头" || !a.forwarded_headers || (a.forwarded_headers.includes(p.name.toLowerCase()) && !(a.json_errors && /^x-request-id$/i.test(p.name)));

// 接口多、文档自己又分了类的，按类排，目录里一类一折；少的不分。没写类的排在最后。
const MANY = 12;
function groupsOf(shown: Operation[]): [string, Operation[]][] {
  const groups = new Map<string, Operation[]>();
  for (const op of shown) groups.set(op.group, [...(groups.get(op.group) ?? []), op]);
  if (shown.length <= MANY || groups.size < 2) return [["", shown]];
  return [...groups].sort(([a], [b]) => Number(a === "") - Number(b === "")).map(([name, ops]) => [name || "其他", ops]);
}

// 放到网站上给所有客户看的一版：不写是哪个客户，限额只写对谁都一样的（只管某个租户、某个调用方的不写）。
export const sitePage = (d: Pick<Draft, "apps" | "base" | "token">, routes: SnapshotRoute[], rules: LimitRule[] | null, docs: Record<string, ApiDoc> = {}, today = new Date()): string =>
  handoutPage({ ...d, name: "", tenant: "", admin: "" }, routes, rules, docs, today);

export function handoutPage(d: Draft, routes: SnapshotRoute[], rules: LimitRule[] | null, docs: Record<string, ApiDoc> = {}, today = new Date()): string {
  const f = facts(d, routes, rules);
  const contents: string[] = [];
  const body: string[] = [];
  d.apps.forEach((a, n) => {
    const doc = docs[a.app] ?? null;
    const { shown: found, bare } = matchRoutes(doc, routes, a.app);
    const shown = found.map((op) => ({ ...op, params: op.params.filter((p) => arrives(a, p)) }));
    const id = `app-${n + 1}`;
    const items: string[] = [];
    body.push(`<h3 id="${id}">${e(doc?.title || a.app)}</h3>`, para(`${doc?.version ? `版本 ${doc.version}。` : ""}地址以 ${d.base}/${a.app} 开头，取令牌时受众写 ${a.audiences.join(" 或 ")}。`, "dim"), a.forwarded_headers ? para(`除了令牌，只有这些请求头会转给应用：${a.forwarded_headers.filter((h) => !a.json_errors || h !== "x-request-id").join("、")}。别的会被去掉。`, "dim") : "");
    let i = 0;
    const write = (op: Operation, level: 4 | 5) => {
      const at = `${id}-${++i}`;
      const name = `${op.method} /${a.app}${op.path}`;
      const part = (words: string) => `<h${level + 1} class="part">${e(words)}</h${level + 1}>`;
      body.push(
        `<section class="op" aria-labelledby="${at}"><h${level} class="op-name" id="${at}"><span class="verb">${e(op.method)}</span> <code>/${e(a.app + op.path)}</code></h${level}>`,
        op.summary ? `<p><strong>${e(op.summary)}</strong></p>` : "",
        op.note !== op.summary ? para(op.note) : "",
        op.params.length ? `${part("参数")}${grid(FIELD_HEAD, rowsOf(op.params), `${name} 的参数`)}` : "",
        op.body.length ? `${part(`请求的正文（${op.bodyType}）`)}${grid(FIELD_HEAD, rowsOf(op.body), `${name} 的正文`)}` : "",
        `${part("例子")}${pre(curlOf(op, `${d.base}/${a.app}${op.path}`), `${name} 的例子`)}`,
        op.answers.length ? `${part("应答")}${grid(["状态码", "说明"], op.answers.map((r) => [r.status, r.note]), `${name} 的应答`)}` : "",
        ...op.answers.filter((r) => r.fields.length && /^2/.test(r.status)).map((r) => `${part(`${r.status} 的正文`)}${grid(FIELD_HEAD, rowsOf(r.fields), `${name} 应答 ${r.status} 的正文`)}`),
        "</section>",
      );
      return `<li><a href="#${at}">${e(op.summary || name)}</a></li>`;
    };
    groupsOf(shown).forEach(([group, ops], g) => {
      if (!group) return void items.push(...ops.map((op) => write(op, 4)));
      body.push(`<h4 id="${id}-g${g + 1}">${e(group)}</h4>`);
      items.push(`<li><details><summary>${e(group)}（${ops.length}）</summary><ul>${ops.map((op) => write(op, 5)).join("")}</ul></details></li>`);
    });
    if (bare.length) {
      const seen = new Set<string>();
      const rows = bare
        .map((r) => [r.method || "任何方法", publicPath(r)])
        .filter((r) => !seen.has(r.join(" ")) && seen.add(r.join(" ")))
        .sort((x, y) => x[1].localeCompare(y[1], "en") || x[0].localeCompare(y[0], "en"));
      if (shown.length) body.push(`<h4>还可以调的</h4>`);
      body.push(grid(["方法", "路径"], rows, `${a.app} 的接口`, [0, 1]));
      if (rows.some((r) => r[1].includes("{…}"))) body.push(para("{…} 换成实际的编号。", "dim"));
    }
    if (!shown.length && !bare.length) body.push(para("可以调的接口见另外给你们的接口文档。"));
    contents.push(`<li><a href="#${id}">${e(doc?.title || a.app)}</a>${items.length ? `<ul>${items.join("")}</ul>` : ""}</li>`);
  });
  const title = d.name ? `${d.name}：接口接入说明` : "接口文档";
  const date = `${today.getFullYear()} 年 ${today.getMonth() + 1} 月 ${today.getDate()} 日`;
  return `<!DOCTYPE html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'">
<meta name="robots" content="noindex">
<title>${e(title)}</title>
<style>${STYLE}</style>
</head>
<body>
<div class="page">
<header><h1>${e(title)}</h1>${para(`写于 ${date}，接口以这一天放行的为准。`, "dim")}</header>
<nav aria-label="目录"><ul><li><a href="#token">取令牌</a></li><li><a href="#call">调接口</a><ul>${contents.join("")}</ul></li><li><a href="#limits">限额</a></li><li><a href="#errors">出错时</a></li></ul></nav>
<main>
<h2 id="token">取令牌</h2>
${para(NOTES.secret)}
${pre(f.tokenCall, "取令牌的命令")}
${para(NOTES.token)}
${f.audiences.length > 1 ? para(NOTES.audience) + grid(["应用", "受众"], f.audiences, "各应用的受众", [0, 1]) : ""}
<h2 id="call">调接口</h2>
${para("每个请求都带上令牌：")}
${pre(f.call, "调接口的例子")}
${body.join("\n")}
<h2 id="limits">限额</h2>
${f.limits.length ? `<ul>${f.limits.map((l) => `<li>${e(l)}</li>`).join("")}</ul>` : para("以我们另外告诉你们的为准。")}
${d.name ? "" : para("另外约定过限额的，以约定的为准。")}
${para(NOTES.limit)}
<h2 id="errors">出错时</h2>
${f.json ? para(NOTES.shape) + pre([NOTES.sample], "报错的样子") + grid(["code", "状态码", "意思"], f.errors, "网关的报错") + para(NOTES.traced) : grid(["状态码", "意思"], f.errors, "网关的报错") + para(NOTES.untraced)}
</main>
</div>
</body>
</html>
`;
}
