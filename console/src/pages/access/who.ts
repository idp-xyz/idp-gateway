// 接口权限页上的人：客户的名字、公司的名字、谁是哪家公司的。名单里没有公司的编号，请求日志里有，两边按客户对上。
import { useCallback, useEffect, useMemo, useState } from "react";
import { getGrants, getRequestPage, getStats, type Grant, type GrantTable, type RouteStat } from "../../api";
import type { Choice } from "../../combo";
import { useCallerNames } from "../../names";
import { pick } from "../../requestwords";
import { lookup, spaced } from "../../wording";
import { n0 } from "../overview/traffic";
import { useRead, type Load } from "../pool/read";
import type { Target } from "./model";

const WEEK_MS = 7 * 24 * 3600_000 - 60_000;
export const weekAgo = () => new Date(Date.now() - WEEK_MS).toISOString();
export const ROWS = 200;

export const EVERYONE: Target = { kind: "default", value: "" };
export const EVERYONE_NAME = "没有单独设的客户";

export const asTarget = (g: Grant): Target => ({ kind: g.kind, value: g.value ?? "" });
// 某一项在话里怎么叫。mine：说的是哪个客户，它自己的那一项就说「它自己的」
export const ruleName = (g: Grant | undefined, nameOf: (t: Target) => string, mine = "") =>
  !g ? "没有限制" : g.kind === "default" ? `「${EVERYONE_NAME}」那一项` : g.kind === "tenant" ? `它公司（${nameOf(asTarget(g))}）的那一项` : g.value === mine ? "它自己的那一项" : `${spaced(nameOf(asTarget(g)))}的那一项`;

// 别的页要看一眼接口权限：没有打开（404）当作没有，那一块不显示
export function useGrantTable(pool: string, enabled = true, rev = 0): [Load<GrantTable>, () => void] {
  const [table, retry] = useRead<GrantTable>(() => getGrants(pool), [pool, rev], enabled && pool !== "");
  return [table.kind === "error" && table.failure.status === 404 ? { kind: "none" } : table, retry];
}

export type Who = {
  nameOf: (t: Target) => string;
  // 这个客户是哪家公司的（公司的编号）；看不出来是空串
  tenantOf: (subject: string) => string;
  callers: Choice[];
  companies: Choice[];
  // 最近 7 天每个接口来了多少请求，不分是谁；还没读到、读不到是 null
  routes: RouteStat[] | null;
};

export function useWho(pool: string): Who {
  const names = useCallerNames();
  const [seen, setSeen] = useState<Map<string, string>>(new Map());
  const [came, setCame] = useState<Map<string, number>>(new Map());
  const [routes, setRoutes] = useState<RouteStat[] | null>(null);
  useEffect(() => {
    if (!pool) return;
    let alive = true;
    setSeen(new Map());
    setCame(new Map());
    setRoutes(null);
    // 读不到只是少几个名字、少一列数，表单照样能原样填编号
    void getRequestPage({ pool, since: weekAgo(), page_size: ROWS }).then((r) => {
      if (alive && r.ok) setSeen(new Map(r.data.requests.flatMap((x) => (pick(x, "subject") && pick(x, "tenant") ? [[pick(x, "subject"), pick(x, "tenant")] as const] : []))));
    });
    void getStats({ pool, since: weekAgo(), callers: 50, routes: "true" }).then((r) => {
      if (!alive || !r.ok) return;
      setCame(new Map(r.data.callers.items.flatMap((c) => (c.id && c.pool === pool ? [[c.id, c.requests] as const] : []))));
      setRoutes(r.data.routes?.items.filter((i) => i.pool === pool) ?? null);
    });
    return () => {
      alive = false;
    };
  }, [pool]);

  const listed = names.state.data?.callers;
  const find = names.find;
  const company = useCallback((tenant: string) => {
    for (const [subject, t] of seen) if (t === tenant && find(subject)?.tenant_name) return find(subject)!.tenant_name;
    return "";
  }, [seen, find]);
  return useMemo(() => {
    const note = (id: string) => (came.has(id) ? `7 天 ${n0(came.get(id)!)} 个请求` : "");
    const callers: Choice[] = [
      ...(listed ?? []).map((c) => ({ id: c.subject, name: c.name, note: [c.tenant_name, lookup("caller_kind", c.kind).text, note(c.subject)].filter(Boolean).join("，") })),
      ...[...came.keys()].filter((id) => !listed?.some((c) => c.subject === id)).map((id) => ({ id, note: `没有登记名字，${note(id)}` })),
    ].sort((a, b) => (came.get(b.id) ?? 0) - (came.get(a.id) ?? 0));
    return {
      nameOf: (t) => (t.kind === "default" ? EVERYONE_NAME : (t.kind === "subject" ? find(t.value)?.name : company(t.value)) || t.value),
      tenantOf: (subject) => seen.get(subject) ?? "",
      callers,
      companies: [...new Set(seen.values())].sort().map((id) => ({ id, name: company(id) || undefined, note: "7 天内来过" })),
      routes,
    };
  }, [listed, came, seen, find, company, routes]);
}
