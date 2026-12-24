// 读应用团队给的接口文档（OpenAPI 3，JSON），与网关放行的路由对上，写进给客户的网页版说明（docs/adr/ADR-0042.md）。
// 文件只在这个浏览器里读，不上传、不保存。纯函数，tests/onboardpage.spec.ts 直接测。
import type { SnapshotRoute } from "../../api";

export type FieldRow = { name: string; where: string; required: boolean; type: string; note: string };
export type Answer = { status: string; note: string; fields: FieldRow[] };
export type Operation = { method: string; path: string; group: string; summary: string; note: string; params: FieldRow[]; body: FieldRow[]; bodyType: string; example: string; answers: Answer[] };
export type ApiDoc = { title: string; version: string; base: string; operations: Operation[] };

type Json = Record<string, unknown>;
const obj = (v: unknown): Json => (v && typeof v === "object" && !Array.isArray(v) ? (v as Json) : {});
const list = (v: unknown): unknown[] => (Array.isArray(v) ? v : []);
const str = (v: unknown): string => (typeof v === "string" ? v.trim() : "");

const METHODS = ["get", "post", "put", "patch", "delete", "head", "options"];
// 一层套一层的字段写到第四层为止；自己套自己的结构只写一遍
const MAX_DEPTH = 4;
const MAX_FIELDS = 200;

// 只跟文件里面的引用；指到别的文件或网址的当作没写
function follow(root: Json, v: unknown): Json {
  let at = obj(v);
  for (let i = 0; typeof at.$ref === "string" && i < 10; i++) {
    if (!at.$ref.startsWith("#/")) return {};
    at = obj(at.$ref.slice(2).split("/").reduce<unknown>((o, k) => obj(o)[k.replaceAll("~1", "/").replaceAll("~0", "~")], root));
  }
  return at;
}

// allOf 是「都要满足」：几份的字段合在一起
function whole(root: Json, v: unknown, depth = 0): Json {
  const s = follow(root, v);
  const parts = list(s.allOf);
  if (parts.length === 0 || depth > MAX_DEPTH) return s;
  const all = [s, ...parts.map((p) => whole(root, p, depth + 1))];
  return {
    ...Object.assign({}, ...all.slice(1), s),
    properties: Object.assign({}, ...all.map((p) => obj(p.properties))),
    required: all.flatMap((p) => list(p.required)),
  };
}

function typeOf(root: Json, v: unknown, depth = 0): string {
  const s = whole(root, v);
  const choice = [...list(s.oneOf), ...list(s.anyOf)];
  if (choice.length && depth < MAX_DEPTH) return [...new Set(choice.map((c) => typeOf(root, c, depth + 1)))].join(" | ");
  const named = Array.isArray(s.type) ? s.type.filter((t) => t !== "null").join(" | ") : str(s.type);
  const base = named || (s.properties ? "object" : s.items ? "array" : list(s.enum).length ? "string" : "");
  if (base === "array") return `${(depth < MAX_DEPTH && typeOf(root, s.items, depth + 1)) || "any"}[]`;
  return base + (base && str(s.format) ? ` (${str(s.format)})` : "") || "any";
}

function noteOf(s: Json, over = ""): string {
  const values = list(s.enum).filter((x) => x !== null).map(String);
  const max = typeof s.maxLength === "number" ? `最长 ${s.maxLength}` : "";
  const said = over || str(s.description);
  return [values.length || max ? said.replace(/[.。;；]$/, "") : said, values.length ? `可以是 ${values.slice(0, 20).join("、")}${values.length > 20 ? " 等" : ""}` : "", max].filter(Boolean).join("；");
}

// 这一处引用了哪些结构（直接的，和 allOf 里的）
const refsOf = (v: unknown): string[] => [v, ...list(obj(v).allOf)].map((x) => str(obj(x).$ref)).filter(Boolean);

function fieldsOf(root: Json, v: unknown, prefix = "", depth = 1, out: FieldRow[] = [], inside: string[] = []): FieldRow[] {
  const s = whole(root, v);
  const within = [...inside, ...refsOf(v)];
  if (typeOf(root, s).endsWith("[]") && s.items) return refsOf(s.items).some((r) => within.includes(r)) ? out : fieldsOf(root, s.items, `${prefix.replace(/\.$/, "")}[].`, depth, out, within);
  const must = new Set(list(s.required));
  for (const [name, raw] of Object.entries(obj(s.properties))) {
    if (out.length >= MAX_FIELDS) break;
    const f = whole(root, raw);
    const type = typeOf(root, f);
    const again = [...refsOf(raw), ...refsOf(obj(raw).items)].some((r) => within.includes(r));
    const note = noteOf(f, str(obj(raw).description));
    out.push({ name: prefix + name, where: "", required: must.has(name), type, note: again ? [note, "里面的字段与外层相同"].filter(Boolean).join("；") : note });
    if (depth < MAX_DEPTH && !again) fieldsOf(root, raw, `${prefix}${name}.`, depth + 1, out, within);
  }
  return out;
}

// 一个正文有几种写法时取 JSON 的，没有就取第一种
function content(root: Json, v: unknown): { type: string; schema: unknown; example: string } | null {
  const kinds = Object.entries(obj(v));
  const [type, raw] = kinds.find(([k]) => /json/i.test(k)) ?? kinds[0] ?? [];
  if (!type) return null;
  const media = obj(raw);
  const first = follow(root, Object.values(obj(media.examples))[0]).value;
  const example = media.example ?? first ?? whole(root, media.schema).example;
  return { type, schema: media.schema, example: example === undefined ? "" : typeof example === "string" ? example : JSON.stringify(example, null, 2) };
}

const WHERE: Record<string, string> = { path: "路径", query: "查询", header: "请求头", cookie: "Cookie" };

function operation(root: Json, method: string, path: string, item: Json, op: Json): Operation {
  const params = new Map<string, FieldRow>();
  for (const raw of [...list(item.parameters), ...list(op.parameters)]) {
    const p = follow(root, raw);
    const name = str(p.name);
    // 令牌的头由网关收，写在「取令牌」里，不在每个接口再写一遍
    if (!name || (p.in === "header" && /^authorization$/i.test(name))) continue;
    const schema = whole(root, p.schema);
    params.set(`${String(p.in)} ${name}`, { name, where: WHERE[str(p.in)] ?? str(p.in), required: p.required === true, type: typeOf(root, schema), note: noteOf(schema, str(p.description)) });
  }
  const body = content(root, follow(root, op.requestBody).content);
  const answers = Object.entries(obj(op.responses)).map(([status, raw]): Answer => {
    const r = follow(root, raw);
    const c = content(root, r.content);
    return { status: status === "default" ? "其余" : status, note: str(r.description), fields: c ? fieldsOf(root, c.schema) : [] };
  });
  return {
    method: method.toUpperCase(),
    path,
    group: str(list(op.tags)[0]),
    summary: str(op.summary) || str(item.summary),
    note: str(op.description) || str(item.description),
    params: [...params.values()],
    body: body ? fieldsOf(root, body.schema) : [],
    bodyType: body?.type ?? "",
    example: body?.example ?? "",
    answers,
  };
}

// 读不懂时返回一句话：错在哪里、怎么办
export function readOpenApi(text: string): ApiDoc | string {
  let root: Json;
  try {
    root = obj(JSON.parse(text));
  } catch {
    return "不是 JSON。YAML 格式的先转成 JSON 再选";
  }
  if (!/^3\./.test(str(root.openapi))) return "不是 OpenAPI 3 的文件，里面没有 openapi: 3.x";
  const operations = Object.entries(obj(root.paths)).flatMap(([path, raw]) => {
    const item = follow(root, raw);
    return METHODS.filter((m) => item[m] !== undefined).map((m) => operation(root, m, path, item, obj(item[m])));
  });
  if (operations.length === 0) return "里面一个接口也没有";
  let base = "";
  try {
    base = new URL(str(obj(list(root.servers)[0]).url) || "/", "https://x.invalid").pathname.replace(/\/+$/, "");
  } catch {
    // 地址写得不对就当没写，路径照样能对上
  }
  const info = obj(root.info);
  return { title: str(info.title), version: str(info.version), base, operations };
}

// 说明里写着内部地址的接口。应用自动生成的文档常把开发时的例子（localhost）带出来，发给客户之前要改掉。
const INSIDE = /\b(?:localhost|127\.\d+\.\d+\.\d+|10\.\d+\.\d+\.\d+|192\.168\.\d+\.\d+|172\.(?:1[6-9]|2\d|3[01])\.\d+\.\d+|[a-z0-9-]+\.(?:internal|svc|lan))\b/i;
export const naming = (ops: Operation[]): Operation[] => ops.filter((op) => INSIDE.test(JSON.stringify(op)));

const segments = (path: string) => path.replace(/\/+$/, "").split("/");
const isVariable = (s: string) => /^\{.*\}$/.test(s);

function covers(r: SnapshotRoute, path: string): boolean {
  const want = segments(r.path);
  const got = segments(path);
  if (r.path_match === "prefix" ? got.length < want.length : got.length !== want.length) return false;
  // 网关那一段是变量，文档里写什么都行；网关写死的，文档里要一样
  return want.every((s, i) => (r.path_match === "template" && isVariable(s) ? got[i] !== "" : s === got[i]));
}
const takes = (r: SnapshotRoute, method: string) => r.method === "" || r.method.split(", ").includes(method);

export type Matched = { shown: Operation[]; closed: number; bare: SnapshotRoute[] };

// 文档里的接口与网关放行的路由对上：shown 是两边都有的（路径换成应用下的），closed 是文档里有、网关没放行的个数，bare 是放行了、文档里没写的。
export function matchRoutes(doc: ApiDoc | null, routes: SnapshotRoute[], app: string): Matched {
  const mine = routes.filter((r) => r.app === app);
  const covered = new Set<SnapshotRoute>();
  const shown: Operation[] = [];
  for (const op of doc?.operations ?? []) {
    const full = doc!.base + op.path;
    const ways = [...new Set([full, op.path, full.startsWith(`/${app}/`) ? full.slice(app.length + 1) : full])];
    const path = ways.find((p) => mine.some((r) => takes(r, op.method) && covers(r, p)));
    if (path === undefined) continue;
    for (const r of mine) if (takes(r, op.method) && covers(r, path)) covered.add(r);
    shown.push({ ...op, path });
  }
  return { shown, closed: (doc?.operations.length ?? 0) - shown.length, bare: mine.filter((r) => !covered.has(r)) };
}
