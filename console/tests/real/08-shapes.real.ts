// 对照替身与真的：把真的后端各个读口的应答存下来（test-results/real/responses/），和 tests/stub/fixtures.json 里对应的应答比形状
// （字段名、类型、可有可无）。凡是不同的，要么在 known-differences.json 里有一条理由（替身只能给固定数据、真的随数据变的那种，
// 或者后端本来就这样），要么就是错：测试把它们列出来。最后一个文件，这样前面几组测试留下的数据（封禁、规则、停用、改动记录、请求）都在。
import fs from "node:fs";
import path from "node:path";
import { expect, test, type APIRequestContext } from "@playwright/test";
import { derive } from "../stub/requests.mjs";
import { apiGet, apiPost, control, resetKeepers, setKeeper, traffic } from "./support";

const here = path.dirname(new URL(import.meta.url).pathname);
const fixtures = JSON.parse(fs.readFileSync(path.join(here, "../stub/fixtures.json"), "utf8"));
const known: Record<string, Record<string, string>> = JSON.parse(fs.readFileSync(path.join(here, "known-differences.json"), "utf8"));
const OUT = path.resolve("test-results/real/responses");

type Obs = { types: Set<string>; n: number; objects: number };
type Shape = Map<string, Obs>;
const typeOf = (v: unknown) => (v === null ? "null" : Array.isArray(v) ? "array" : typeof v);

function walk(v: unknown, p: string, shape: Shape, opaque: (p: string) => boolean) {
  const o = shape.get(p) ?? { types: new Set<string>(), n: 0, objects: 0 };
  shape.set(p, o);
  o.types.add(typeOf(v));
  o.n++;
  if (v && typeof v === "object" && !Array.isArray(v)) o.objects++;
  if (opaque(p)) return;
  if (Array.isArray(v)) for (const e of v) walk(e, p + "[]", shape, opaque);
  else if (v && typeof v === "object") for (const [k, x] of Object.entries(v)) walk(x, `${p}.${k}`, shape, opaque);
}
// 键随数据变的对象：只比它是对象，里面的键按种类另比。
// 接口权限的表：键是接口编号，不是字段名（修改记录里的 routes 是个数）
const opaque = (p: string) => p.endsWith(".facts") || p.endsWith(".match") || p === "$.entries[].routes" || /\.(before|after)\.(added|removed)$/.test(p);

const parentOf = (p: string) => (p.endsWith("[]") ? "" : p.slice(0, p.lastIndexOf(".")));
const optional = (shape: Shape, p: string) => {
  const parent = shape.get(parentOf(p));
  return !!parent && shape.get(p)!.n < parent.objects;
};

function diff(stub: Shape, real: Shape): string[] {
  const lines: string[] = [];
  const all = new Set([...stub.keys(), ...real.keys()]);
  for (const p of [...all].sort()) {
    const a = stub.get(p);
    const b = real.get(p);
    const ta = a ? [...a.types].sort().join("|") : "";
    const tb = b ? [...b.types].sort().join("|") : "";
    if (a && !b) lines.push(`ONLY_STUB ${p} ${ta}`);
    else if (!a && b) lines.push(`ONLY_REAL ${p} ${tb}`);
    else if (a && b) {
      if (ta !== tb) lines.push(`TYPE ${p} stub=${ta} real=${tb}`);
      if (p !== "$" && optional(stub, p) !== optional(real, p)) lines.push(`OPTIONAL ${p} stub=${optional(stub, p) ? "sometimes" : "always"} real=${optional(real, p) ? "sometimes" : "always"}`);
    }
  }
  return lines;
}

const merge = (into: Shape, v: unknown) => walk(v, "$", into, opaque);

// 「需要处理」每一种的 facts：真的给出的键，都在替身的同一种里有；类型一样
function factsDiff(stubItems: any[], realItems: any[]): string[] {
  const lines: string[] = [];
  const byKind = (items: any[]) => {
    const m = new Map<string, Shape>();
    for (const i of items) walk(i.facts ?? {}, "facts", (m.get(i.kind) ?? m.set(i.kind, new Map()).get(i.kind)!), () => false);
    return m;
  };
  const a = byKind(stubItems);
  const b = byKind(realItems);
  for (const [kind, shape] of b) {
    const stub = a.get(kind);
    if (!stub) {
      lines.push(`NO_STUB_KIND ${kind}`);
      continue;
    }
    for (const d of diff(stub, shape)) if (!d.startsWith("ONLY_STUB") && !d.startsWith("OPTIONAL")) lines.push(`${kind}: ${d}`);
    for (const d of diff(stub, shape)) if (d.startsWith("ONLY_STUB")) lines.push(`${kind}: ${d}`);
  }
  return lines;
}

const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

async function exercise(request: APIRequestContext, seen: Record<string, unknown[]>) {
  // 写的成功应答也是页面要读的（版本、结果）：记在「POST …」名下
  const post = async (path: string, body: unknown) => {
    const r = await apiPost(request, `/${path}`, body);
    expect(r.status, `POST ${path} ${JSON.stringify(r.body).slice(0, 200)}`).toBe(200);
    (seen[`POST ${path}`] ??= []).push(r.body);
    return r.body;
  };
  const get = async (name: string, p: string) => {
    const r = await apiGet(request, p);
    expect(r.status, `${name} ${p}`).toBe(200);
    (seen[name] ??= []).push(r.body);
    return r.body;
  };
  // 有各种封禁在的时候读一遍
  await post("blocks", { pool: "ingress", kind: "tenant", value: "shape-tenant", backend: "orders", expires_at: new Date(Date.now() + 3600_000).toISOString(), reason: "shape: block with expiry" });
  await post("blocks", { pool: "ingress", kind: "subject", value: "shape-subject", reason: "shape: block without expiry" });
  const blocks = await get("blocks", "/blocks?pool=ingress");
  // 没有重复的：409 的那一次留一条没改成的记录
  await apiPost(request, "/blocks", { pool: "ingress", kind: "subject", value: "shape-subject", reason: "shape: duplicate" });
  // 额度：带 match 与 replaces 的规则、改它、删它
  const table = await get("limits", "/limits?pool=ingress");
  const rule = { id: "shape-rule", key_dimensions: ["subject"], max_requests: 30, window_seconds: 60, burst: 10, match: { tenant: "shape-tenant" }, replaces: ["default-per-subject"] };
  const up = await post("limits/upsert_rule", { pool: "ingress", rule, expected_version: table.version, reason: "shape: add rule" });
  const up2 = await post("limits/upsert_rule", { pool: "ingress", rule: { ...rule, max_requests: 20 }, expected_version: up.version, reason: "shape: edit rule" });
  await apiPost(request, "/limits/upsert_rule", { pool: "ingress", rule, expected_version: table.version, reason: "shape: stale" });
  // 没写 burst 的规则：真的限流服务照原样存、照原样读出来
  const up3 = await post("limits/upsert_rule", { pool: "ingress", rule: { id: "shape-noburst", key_dimensions: ["backend"], max_requests: 7, window_seconds: 1, match: { backend: "shape-backend" } }, expected_version: up2.version, reason: "shape: no burst" });
  await get("limits", "/limits?pool=ingress");
  const rm = await post("limits/remove_rule", { pool: "ingress", id: "shape-rule", expected_version: up3.version, reason: "shape: remove rule" });
  await post("limits/remove_rule", { pool: "ingress", id: "shape-noburst", expected_version: rm.version, reason: "shape: remove rule 2" });
  // 接口权限（ADR-0045）：设一家公司的、读、去掉
  const grants = await get("grants", "/grants?pool=ingress");
  const set = await post("grants/set", { pool: "ingress", kind: "tenant", value: "shape-tenant", backend: "orders", routes: { "shape-route": ["GET", "POST"] }, expected_version: grants.version, reason: "shape: open two" });
  const rest = await post("grants/set", { pool: "ingress", kind: "default", backend: "shape-backend", routes: {}, expected_version: set.version, reason: "shape: nobody else" });
  await get("grants", "/grants?pool=ingress");
  const gone = await post("grants/remove", { pool: "ingress", kind: "tenant", value: "shape-tenant", backend: "orders", expected_version: rest.version, reason: "shape: remove the entry" });
  await post("grants/remove", { pool: "ingress", kind: "default", backend: "shape-backend", expected_version: gone.version, reason: "shape: remove the default" });
  // 出站：停用的账户与操作在的时候读一遍；不认识的账户
  await post("revocations", { pool: "wanbexpress", account_id: "acct-1", revoked: true, reason: "shape: revoke" });
  await post("operation-bans", { pool: "wanbexpress", operation_id: "tracking.get", banned: true, reason: "shape: ban" });
  await get("revocations", "/revocations?pool=wanbexpress");
  await get("operation-bans", "/operation-bans?pool=wanbexpress");
  await traffic(request, [{ pool: "wanbexpress", operation: "tracking.get" }, { subject: "shape-subject", tenant: "t1", backend: "orders", route: "orders-get" }]);
  await apiPost(request, "/revocations", { pool: "wanbexpress", account_id: "acct-unknown", revoked: true, reason: "shape: unknown account" });
  await post("revocations", { pool: "wanbexpress", account_id: "acct-1", revoked: false, reason: "shape: restore" });
  await post("operation-bans", { pool: "wanbexpress", operation_id: "tracking.get", banned: false, reason: "shape: unban" });
  for (const b of blocks.blocks.filter((x: any) => String(x.value).startsWith("shape-"))) await post("blocks/remove", { pool: "ingress", id: b.id, reason: "shape: unblock" });
  await get("revocations", "/revocations?pool=wanbexpress");
  await get("operation-bans", "/operation-bans?pool=wanbexpress");
  await get("blocks", "/blocks?pool=ingress");
  // 只有判定行、没有网关行的（网关的行没到），和只有网关行、没有判定的（没走到限流服务，比如没有匹配的路由）：直接往日志收集程序灌
  const now = new Date().toISOString();
  await control(request, "/logs", [
    { tag: "ingress.gateway-limiter", text: JSON.stringify({ time: now, level: "INFO", msg: "ingress limit", decision_id: "dec-shape-orphan", status: 403, result: "DENY", reason: "CALLER_BLOCKED", block_id: "blk-x", backend: "orders", route_id: "r", subject: "shape-orphan", tenant: "t1" }) },
    { tag: "ingress.agentgateway", text: `${now}\tinfo\trequest listener=https http.method=GET http.status=404 http.path="/no/such/route" duration=1ms` },
    { tag: "ingress.gateway-limiter", text: JSON.stringify({ time: now, level: "WARN", msg: "ingress limit refused", decision_id: "dec-shape-refused", caller: "spiffe://idp.xyz/other", status: 401, result: "DENY", reason: "GATEWAY_WORKLOAD_UNAUTHENTICATED" }) },
  ]);
  await sleep(800);
  await get("requests", "/requests?pool=ingress&limit=200");
  // 只有判定行的（没有网关行）现在在普通查询里也出现；按判定编号查照旧
  await get("requests", "/requests?pool=ingress&decision_id=dec-shape-orphan");
  await get("requests", "/requests?pool=ingress&decision_id=dec-shape-refused");
  await get("requests", "/requests?pool=wanbexpress&limit=200");
  // 流量数字：所有池、一个池、一个自定义的范围（早已有请求的那几组测试之后）
  await get("stats", "/stats?callers=50&caller_trend=true&routes=true");
  await get("stats", `/stats?pool=ingress&routes=true&since=${encodeURIComponent(new Date(Date.now() - 6 * 3600_000).toISOString())}`);
  await get("stats", "/stats?pool=wanbexpress&callers=50&routes=true");
  await get("audit", "/audit?limit=200");
  await get("changes", "/changes?limit=200");
  await get("changes", "/changes?limit=200&pool=wanbexpress");
  await get("roles", "/roles");
  await get("me", "/me");
}

test("the real answers have the stub's shape: every difference is listed and explained", async ({ request }) => {
  test.setTimeout(150_000);
  const seen: Record<string, unknown[]> = {};
  await exercise(request, seen);
  // 总览：在各种看守状态下各读一遍，让「需要处理」的各种事实都出现
  const overview = async () => {
    const r = await apiGet(request, "/overview");
    expect(r.status).toBe(200);
    (seen["overview"] ??= []).push(r.body);
  };
  await overview();
  for (const [pool, state] of [["ingress", "stalled"], ["wanbexpress", "unfollowed"], ["wanbexpress", "tended_down"], ["ingress", "brought_back"], ["wanbexpress", "snapshot_put_back"], ["ingress", "not_whole"], ["ingress", "unreachable"], ["ingress", "stale"]] as const) {
    await setKeeper(request, pool, state);
    await overview();
    await sleep(5500);
    await overview();
  }
  await control(request, "/cert", { days: 5 });
  await overview();
  await resetKeepers(request);

  fs.mkdirSync(OUT, { recursive: true });
  const report: Record<string, string[]> = {};
  for (const [name, list] of Object.entries(seen)) {
    fs.writeFileSync(path.join(OUT, `${name.replace(/[ /]/g, "_")}.json`), JSON.stringify(list, null, 2));
    const isPost = name.startsWith("POST ");
    const key = isPost ? `POST /v1/${name.slice(5)}` : `/v1/${name}`;
    const real: Shape = new Map();
    for (const v of list) merge(real, v);
    const stub: Shape = new Map();
    const fixed = isPost ? fixtures.post[`/v1/${name.slice(5)}`] : fixtures.get[key];
    // 请求：入口池的行与出站池的行是两份固定数据
    merge(stub, name === "requests" ? { ...fixed, requests: [...fixed.requests, ...fixtures.requests_egress].map(derive) } : fixed);
    const lines = diff(stub, real);
    if (name === "overview") {
      const realItems = (list as any[]).flatMap((o) => o.attention);
      lines.push(...factsDiff([...fixtures.get[key].attention, ...fixtures.attention_all], realItems).map((l) => `facts ${l}`));
    }
    report[key] = lines;
  }
  fs.writeFileSync(path.join(OUT, "_differences.json"), JSON.stringify(report, null, 2));

  const unexplained: string[] = [];
  const stale: string[] = [];
  for (const [key, lines] of Object.entries(report)) {
    for (const l of lines) if (!(known[key] ?? {})[l]) unexplained.push(`${key}  ${l}`);
    for (const l of Object.keys(known[key] ?? {})) if (!lines.includes(l)) stale.push(`${key}  ${l}`);
  }
  console.log(`differences found: ${Object.values(report).flat().length}, explained: ${Object.values(report).flat().length - unexplained.length}`);
  expect(unexplained, "differences between the stub and the real answers that nothing explains").toEqual([]);
  expect(stale, "known-differences.json lists a difference that is not there any more").toEqual([]);
});
