// 「接入客户」写出来的两段文字：在服务器上跑的命令、发给客户的说明（docs/adr/ADR-0041.md）。纯函数，tests/onboardtext.spec.ts 直接测。
// 里面从来没有密钥：客户端密钥只在命令写出的那个文件里。
import type { LimitRule, SnapshotApp, SnapshotRoute } from "../../api";
import { limitLine } from "../../wording";

export type Draft = {
  name: string;
  tenant: string;
  apps: SnapshotApp[];
  // 对外的地址，不带末尾的斜杠
  base: string;
  token: string;
  admin: string;
};

// 地址要完整、是 https、不带查询：它会被原样写进命令和给客户的说明。
export function cleanUrl(raw: string): string | null {
  try {
    const u = new URL(raw.trim());
    if (u.protocol !== "https:" || u.search || u.hash || u.username || u.password) return null;
    return (u.origin + u.pathname).replace(/\/+$/, "");
  } catch {
    return null;
  }
}

// 单引号里除了单引号自己什么都不展开。
export const shellQuote = (s: string) => (/^[A-Za-z0-9_.,:=@%+/-]+$/.test(s) ? s : `'${s.replace(/'/g, `'\\''`)}'`);

// 文件名只用小写字母、数字和短横；名字全是汉字时没有可用的字，写 client。
export const slugOf = (name: string) => name.toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-+|-+$/g, "").slice(0, 40) || "client";

export const audiencesOf = (apps: SnapshotApp[]) => [...new Set(apps.flatMap((a) => a.audiences))];
export const credentialsFile = (d: Pick<Draft, "name">) => `/root/idp-gateway-client-${slugOf(d.name)}.json`;

export function createCommand(d: Draft): string {
  const args = [
    `--admin-url ${shellQuote(d.admin)}`,
    `--token-url ${shellQuote(d.token)}`,
    `--tenant-id ${shellQuote(d.tenant)}`,
    `--name ${shellQuote(d.name)}`,
    ...(d.apps.length ? audiencesOf(d.apps) : ["〈受众〉"]).map((a) => `--audience ${shellQuote(a)}`),
    `--out ${shellQuote(credentialsFile(d))}`,
  ];
  return ["read -rs ADMIN_API_KEY && export ADMIN_API_KEY", `python3 gk/onboard_client.py create \\\n    ${args.join(" \\\n    ")}`, "unset ADMIN_API_KEY"].join("\n");
}

// 以后不再合作：连客户端一起删掉的命令。停在网关上只是不让它进来，账号还在。
export function revokeCommand(d: Pick<Draft, "admin" | "tenant"> & { client: string }): string {
  const args = [`--admin-url ${shellQuote(d.admin)}`, `--tenant-id ${shellQuote(d.tenant)}`, `--client-id ${shellQuote(d.client)}`];
  return ["read -rs ADMIN_API_KEY && export ADMIN_API_KEY", `python3 gk/onboard_client.py revoke \\\n    ${args.join(" \\\n    ")}`, "unset ADMIN_API_KEY"].join("\n");
}

// 对这个客户起作用的限额：只管别的调用方、别的租户、没选的应用的不算；被一条更具体的取代了的也不算。
export function limitsFor(rules: LimitRule[], tenant: string, apps: string[]): LimitRule[] {
  const mine = rules.filter((r) => !r.match?.subject && (!r.match?.tenant || r.match.tenant === tenant) && (!r.match?.backend || apps.includes(r.match.backend)));
  // 只管一个应用的规则，只在那个应用上取代别的：还选了别的应用时，被取代的那条仍然有用
  const gone = new Set(mine.filter((r) => !r.match?.backend || apps.length === 1).flatMap((r) => r.replaces ?? []));
  return mine.filter((r) => !gone.has(r.id));
}

// 站在客户那一边说一条限额：是不是只算他们自己的，按什么分开。
export function limitForCustomer(r: LimitRule): string {
  const dims = new Set(r.key_dimensions);
  const whose = dims.has("subject") ? "你们这个客户端" : dims.has("tenant") || r.match?.tenant ? "你们公司的所有客户端合计" : "所有调用方合计（不只你们）";
  const per = dims.has("route") ? "，每个接口" : dims.has("backend") && !r.match?.backend ? "，每个应用" : "";
  return `${r.match?.backend ? `应用 ${r.match.backend}：` : ""}${whose}${per}：${limitLine(r)}`;
}

// 报错的 code（ADR-0038）。测试核对它与 deploy/install/install/ingress-errors.js 里的一个不多、一个不少。
export const ERROR_CODES: { code: string; status: string; meaning: string }[] = [
  { code: "token_missing", status: "401", meaning: "没有带令牌" },
  { code: "token_expired", status: "401", meaning: "令牌过期了，重新取一个再试" },
  { code: "token_invalid", status: "401", meaning: "令牌不对，多半是受众（audience）不是这个应用的" },
  { code: "token_without_subject", status: "403", meaning: "令牌里没有写明是哪个客户端" },
  { code: "caller_blocked", status: "403", meaning: "这个客户端被停用了，联系我们" },
  { code: "route_not_allowed", status: "403", meaning: "这个接口没有对你开通，要用就联系我们" },
  { code: "api_not_found", status: "404", meaning: "地址里的应用名不对" },
  { code: "route_not_found", status: "404", meaning: "路径或方法不对，对照上面的接口" },
  { code: "body_too_large", status: "413", meaning: "请求的正文太大" },
  { code: "rate_limited", status: "429", meaning: "超过限额，等 Retry-After 秒再试" },
  { code: "bad_request", status: "400", meaning: "请求的格式读不懂" },
  { code: "service_unavailable", status: "502、503", meaning: "服务暂时连不上，稍后再试" },
  { code: "service_timeout", status: "504", meaning: "服务没有在时限内答，写操作先查结果再决定要不要重试" },
  { code: "gateway_error", status: "5xx", meaning: "网关出错，带上请求编号联系我们" },
];
const PLAIN_ERRORS = [
  ["401", "没有带令牌、令牌过期，或者受众（audience）不是这个应用的"],
  ["403", "令牌里没有写明是哪个客户端，这个客户端被停用了，或者这个接口没有对你开通"],
  ["404", "路径或方法不对，对照上面的接口"],
  ["413", "请求的正文太大"],
  ["429", "超过限额，等 Retry-After 秒再试"],
  ["502、503、504", "服务暂时连不上或没有及时答；写操作先查结果再决定要不要重试"],
];

// 快照里路径变量的名字丢了，读回来是 {*}；给人看写成 {…}。
export const publicPath = (r: SnapshotRoute) => `/${r.app}${r.path.replaceAll("{*}", "{…}")}${r.path_match === "prefix" ? "（以它开头的都可以）" : ""}`;

// 按字的编码排，不按语言的习惯：在哪台机器、哪个程序里写都是同一个次序（docs_site.py 要写得一模一样）。
export const byText = (a: string, b: string): number => (a < b ? -1 : a > b ? 1 : 0);

// 同一个路径的几个方法并成一行。
export function endpointsOf(routes: SnapshotRoute[], apps: string[]): { methods: string; path: string }[] {
  const by = new Map<string, Set<string>>();
  for (const r of routes) {
    if (!r.app || !apps.includes(r.app)) continue;
    const path = publicPath(r);
    by.set(path, new Set([...(by.get(path) ?? []), ...r.method.split(", ").filter(Boolean)]));
  }
  return [...by].map(([path, m]) => ({ path, methods: [...m].sort().join(", ") || "任何方法" })).sort((a, b) => byText(a.path, b.path));
}

// 例子用哪个接口：能照抄就跑的最好，所以先找没有变量的 GET。
export function exampleRoute(routes: SnapshotRoute[], app: string): SnapshotRoute | undefined {
  const mine = routes.filter((r) => r.app === app && r.path);
  const get = mine.filter((r) => r.method.split(", ").includes("GET"));
  return get.find((r) => r.path_match === "exact") ?? get[0] ?? mine[0];
}

const table = (rows: string[][]): string[] => {
  if (rows.length === 0) return [];
  // 汉字占两格，对齐要按格数算
  const cells = (s: string) => [...s].reduce((n, c) => n + (c.charCodeAt(0) > 0x2e7f || c === "…" ? 2 : 1), 0);
  const widths = rows[0].map((_, i) => Math.max(...rows.map((r) => cells(r[i]))));
  return rows.map((r) => `  ${r.map((c, i) => (i === r.length - 1 ? c : c + " ".repeat(widths[i] - cells(c) + 2))).join("")}`);
};

export type Facts = { audiences: string[][]; tokenCall: string[]; call: string[]; endpoints: { methods: string; path: string }[]; limits: string[]; json: boolean; errors: string[][] };
export const NOTES = {
  secret: "client_id 和 client_secret 会另外交给你们。client_secret 不要写进代码仓库，不要发到群里。",
  token: "应答里 access_token 是令牌，expires_in 是它还能用多少秒。没到期就一直用同一个，不要每个请求都取。",
  audience: "每个应用有自己的受众（audience），要各取一个令牌：",
  limit: "超过时得到 429，应答头 Retry-After 是要等的秒数。",
  shape: "网关答的错都是这个样子，应用自己答的错以应用的接口文档为准：",
  sample: `{"error":{"code":"token_expired","message":"…"},"request_id":"…"}`,
  traced: "每个应答都有 X-Request-Id 头。找我们查问题时带上它，一次就能找到那个请求。",
  untraced: "找我们查问题时，带上时间（精确到秒）、方法和路径。",
};

// 说明里的事实：文字版和网页版（page.ts）用同一份，不会各说各的。
export function facts(d: Draft, routes: SnapshotRoute[], rules: LimitRule[] | null): Facts {
  const keys = d.apps.map((a) => a.app);
  const first = d.apps[0];
  const example = first ? exampleRoute(routes, first.app) : undefined;
  const method = example?.method.split(", ").includes("GET") ? "" : example ? ` -X ${example.method.split(", ")[0]}` : "";
  const json = d.apps.length > 0 && d.apps.every((a) => a.json_errors);
  return {
    audiences: d.apps.map((a) => [a.app, a.audiences.join("、")]),
    tokenCall: [
      `curl -sS -u "$CLIENT_ID:$CLIENT_SECRET" \\`,
      `  -d grant_type=client_credentials -d audience=${first ? shellQuote(first.audiences[0] ?? "") : "〈受众〉"} \\`,
      `  ${shellQuote(d.token)}`,
    ],
    call: [`curl -sS${method} -H "Authorization: Bearer $TOKEN" \\`, `  '${d.base}${example ? publicPath({ ...example, path_match: "exact" }) : `/${first?.app ?? "〈应用〉"}/`}'`],
    endpoints: endpointsOf(routes, keys),
    limits: rules ? limitsFor(rules, d.tenant, keys).map(limitForCustomer) : [],
    json,
    errors: json ? ERROR_CODES.map((e) => [e.code, e.status, e.meaning]) : PLAIN_ERRORS,
  };
}

export function handout(d: Draft, routes: SnapshotRoute[], rules: LimitRule[] | null): string {
  const f = facts(d, routes, rules);
  const inset = (l: string) => `  ${l}`;
  return [
    `${d.name}：接口接入说明`,
    "",
    "一、取令牌",
    "",
    inset(NOTES.secret),
    "",
    ...f.tokenCall.map(inset),
    "",
    inset(NOTES.token),
    inset(NOTES.audience),
    ...(f.audiences.length ? table(f.audiences) : ["  〈还没有选应用〉"]),
    "",
    "二、调接口",
    "",
    ...f.call.map(inset),
    "",
    ...(f.endpoints.length ? [`  可以调的接口，地址都以 ${d.base} 开头${f.endpoints.some((e) => e.path.includes("{…}")) ? "；{…} 换成实际的编号" : ""}：`, ...table(f.endpoints.map((e) => [e.methods, e.path]))] : ["  可以调的接口见另外给你们的接口文档。"]),
    "",
    "三、限额",
    "",
    ...(f.limits.length ? f.limits.map(inset) : ["  以我们另外告诉你们的为准。"]),
    inset(NOTES.limit),
    "",
    "四、出错时",
    "",
    ...(f.json ? [inset(NOTES.shape), inset(NOTES.sample), "", ...table(f.errors), "", inset(NOTES.traced)] : [...table(f.errors), "", inset(NOTES.untraced)]),
    "",
  ].join("\n");
}
