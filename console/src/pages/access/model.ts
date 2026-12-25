// 接口权限（docs/adr/ADR-0045.md）的规则：一个客户现在按哪一项、能调哪些、改了之后多了少了什么。
// 接口按「接口编号加方法」算：同一条路径的查和改是两个接口，和接口页数的一样。纯函数，tests/accessmodel.spec.ts 直接测。
import type { Grant, GrantKind, GrantRoutes, RequestRow, RouteStat, SnapshotRoute } from "../../api";
import { pick } from "../../requestwords";

export type Iface = { key: string; id: string; method: string; path: string; name: string };
export type Target = { kind: GrantKind; value: string };

const METHODS = ["GET", "HEAD", "OPTIONS", "POST", "PUT", "PATCH", "DELETE"];
const READS = new Set(["GET", "HEAD", "OPTIONS"]);
export const isRead = (i: Pick<Iface, "method">) => READS.has(i.method);
export const keyOf = (id: string, method: string) => `${id} ${method}`;
const byMethod = (a: string, b: string) => METHODS.indexOf(a) - METHODS.indexOf(b) || (a < b ? -1 : a > b ? 1 : 0);

// 一个应用在发布里的接口，照路径和方法排。
export function ifacesOf(routes: SnapshotRoute[], app: string): Iface[] {
  const out = new Map<string, Iface>();
  for (const r of routes) {
    if (r.app !== app || !r.route_id) continue;
    for (const method of r.method.split(", ").filter(Boolean)) {
      const key = keyOf(r.route_id, method);
      if (!out.has(key)) out.set(key, { key, id: r.route_id, method, path: `${r.path.replaceAll("{*}", "{…}")}${r.path_match === "prefix" ? "…" : ""}`, name: r.name });
    }
  }
  return [...out.values()].sort((a, b) => (a.path < b.path ? -1 : a.path > b.path ? 1 : byMethod(a.method, b.method)));
}
// 旧的守护程序不给接口编号：有接口、一个编号也没有。
export const withoutIds = (routes: SnapshotRoute[]) => routes.some((r) => r.app) && !routes.some((r) => r.route_id);

// 权限表里开着的，和写回去的样子。
export const keysOf = (routes: GrantRoutes): Set<string> => new Set(Object.entries(routes).flatMap(([id, methods]) => methods.map((m) => keyOf(id, m))));
export function toRoutes(keys: Iterable<string>): GrantRoutes {
  const out: GrantRoutes = {};
  for (const key of [...keys].sort()) {
    const at = key.lastIndexOf(" ");
    (out[key.slice(0, at)] ??= []).push(key.slice(at + 1));
  }
  return out;
}
// 权限表里开着、现在的发布里已经没有的：应用撤下了，或者换了路径。留着不碍事，回来时照旧能调。
export function goneFrom(keys: Iterable<string>, ifaces: Iface[]): Iface[] {
  const known = new Set(ifaces.map((i) => i.key));
  return [...keys].filter((k) => !known.has(k)).sort().map((key) => {
    const at = key.lastIndexOf(" ");
    return { key, id: key.slice(0, at), method: key.slice(at + 1), path: key.slice(0, at), name: key.slice(0, at) };
  });
}

export const sameTarget = (g: Pick<Grant, "kind" | "value">, t: Target) => g.kind === t.kind && (g.value ?? "") === t.value;
export const entryOf = (entries: Grant[], app: string, t: Target) => entries.find((g) => g.backend === app && sameTarget(g, t));

// 一个请求按哪一项：客户自己的、公司的、没有单独设的那一项，只看头一个有的，不合在一起。都没有是 undefined：全部能调。
export function closest(entries: Grant[], app: string, who: { subject?: string; tenant?: string }): Grant | undefined {
  const find = (kind: GrantKind, value: string | undefined) => (value ? entryOf(entries, app, { kind, value }) : undefined);
  return find("subject", who.subject) ?? find("tenant", who.tenant) ?? entryOf(entries, app, { kind: "default", value: "" });
}
// 某一项去掉之后轮到谁
export const nextAfter = (entries: Grant[], app: string, t: Target, tenant: string): Grant | undefined =>
  t.kind === "default" ? undefined : closest(entries, app, t.kind === "subject" ? { tenant } : {});

// 一个客户在哪些应用上受限制，按的是哪一项；没有写到的应用全部能调
export function reachOf(entries: Grant[], who: { subject?: string; tenant?: string }): Grant[] {
  return [...new Set(entries.map((g) => g.backend))].sort().flatMap((app) => closest(entries, app, who) ?? []);
}

export const mayCall = (g: Grant | undefined, r: Pick<SnapshotRoute, "route_id" | "method">): boolean =>
  !g || !r.route_id || r.method.split(", ").every((m) => g.routes[r.route_id!]?.includes(m));

// 在现在的发布里开着几个
export const openCount = (g: Grant | undefined, ifaces: Iface[]): number => (g ? ifaces.filter((i) => g.routes[i.id]?.includes(i.method)).length : ifaces.length);

export type Change = { added: Iface[]; removed: Iface[] };
export function changeOf(before: ReadonlySet<string>, after: ReadonlySet<string>, ifaces: Iface[]): Change {
  const all = [...ifaces, ...goneFrom(new Set([...before, ...after]), ifaces)];
  return { added: all.filter((i) => after.has(i.key) && !before.has(i.key)), removed: all.filter((i) => before.has(i.key) && !after.has(i.key)) };
}

// 分组：去掉大家都有的开头几段（/api/v1），按下一段分，比如 products、orders。
export type Group = { id: string; start: string; items: Iface[] };
// 一组里有哪些：同一条路径只写一次，方法并在一起；组名那一截（start）已经写在前面，只写后面的。只有一个接口就写全
export function peek({ items, start }: Group): string {
  const by = new Map<string, string[]>();
  for (const i of items) by.set(i.path, [...(by.get(i.path) ?? []), i.method]);
  return [...by].map(([path, methods]) => `${methods.join("/")} ${items.length > 1 && path.startsWith(start) ? path.slice(start.length) : path}`.trim()).join("，");
}
const segments = (path: string) => path.split("/").filter(Boolean);
export function groupsOf(ifaces: Iface[]): Group[] {
  const paths = ifaces.map((i) => segments(i.path));
  let shared = 0;
  while (paths.length > 0 && paths.every((p) => p.length > shared + 1 && !p[shared].startsWith("{") && p[shared] === paths[0][shared])) shared++;
  const by = new Map<string, Iface[]>();
  for (const [n, i] of ifaces.entries()) {
    const id = paths[n][shared] ?? "/";
    by.set(id, [...(by.get(id) ?? []), i]);
  }
  const start = (id: string) => `/${[...(paths[0]?.slice(0, shared) ?? []), id].join("/")}`;
  return [...by].map(([id, items]) => ({ id, start: start(id), items })).sort((a, b) => (a.id < b.id ? -1 : 1));
}

// 最近调过哪些：tried 是没开通被拒的次数，calls 是别的。日志里的接口编号在准入检查那一行，方法在网关那一行。
export type Used = Map<string, { calls: number; tried: number }>;
export function usedBy(rows: RequestRow[], app: string): Used {
  const out: Used = new Map();
  for (const row of rows) {
    const d = row.decisions.find((x) => x.route && x.backend === app);
    const method = pick(row, "method");
    if (!d?.route || !method) continue;
    const key = keyOf(d.route, method);
    const one = out.get(key) ?? { calls: 0, tried: 0 };
    if (d.reason === "ROUTE_NOT_ALLOWED") one.tried++;
    else one.calls++;
    out.set(key, one);
  }
  return out;
}
// 所有人合起来的，从统计里来：统计按发布里的名字数。
export function usedByAll(stats: RouteStat[], ifaces: Iface[]): Used {
  const byName = new Map(ifaces.map((i) => [i.name, i.key]));
  return new Map(stats.flatMap((s) => {
    const key = s.route ? byName.get(s.route) : undefined;
    return key && s.requests > 0 ? [[key, { calls: s.requests, tried: 0 }] as const] : [];
  }));
}
