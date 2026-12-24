// 接口页的行：现在的发布里有哪些接口，和这段时间它们各来了多少请求，合成一张表。纯函数，tests/routerows.spec.ts 直接引用。
// 统计里的 route 就是发布里那条路由的名字；一个接口收几种方法时，发布里每种方法一条（<接口>-get、<接口>-post）。
import type { RouteStat, SnapshotRoute } from "../../api";

// now：现在的发布里有。gone：来过请求，现在的发布里已经没有了。
// check：只有准入检查的记录、没有网关的记录，说不出是哪种方法（名字是接口的，不带方法）。unknown：读不到现在的发布，不知道还在不在。
export type RouteState = "now" | "gone" | "check" | "unknown";
// uncounted：统计里只列了请求多的那些，没有列到它，所以说不出它有没有请求。
export type RouteLine = { name: string; route?: SnapshotRoute; stat?: RouteStat; state: RouteState; uncounted: boolean };

const KEEPS_METHOD = /-(get|head|post|put|patch|delete|options)$/;

// complete 为假：接口太多，统计没有列全。
export function joinRoutes(stats: RouteStat[], routes: SnapshotRoute[] | null, complete = true): RouteLine[] {
  const byName = new Map(stats.flatMap((s) => (s.route === null ? [] : [[s.route, s] as const])));
  const lines: RouteLine[] = (routes ?? []).map((r) => ({ name: r.name, route: r, stat: byName.get(r.name), state: "now", uncounted: !complete && !byName.has(r.name) }));
  const known = new Set(lines.map((l) => l.name));
  const parents = new Set([...known].flatMap((n) => (KEEPS_METHOD.test(n) ? [n.replace(KEEPS_METHOD, "")] : [])));
  for (const [name, stat] of byName) if (!known.has(name)) lines.push({ name, stat, state: routes === null ? "unknown" : parents.has(name) ? "check" : "gone", uncounted: false });
  return lines;
}

export type Show = "" | "used" | "idle" | "errors";
export const inShow = (l: RouteLine, s: Show): boolean =>
  s === "used" ? !!l.stat?.requests : s === "idle" ? !l.stat?.requests && !l.uncounted : s === "errors" ? !!l.stat?.gateway_5xx : true;

// 属于哪个应用：发布里写的；发布里没有的，用统计里最后见到的后端
export const appOf = (l: RouteLine): string => l.route?.app ?? l.stat?.backend ?? "";
