// 封禁、额度的表单里可以选的调用方、租户、后端：名单里登记的，加上最近 24 小时真的来过的。
// 读不到哪一样，那一样就少列几个；表单照样能原样填编号，不挡提交，所以这里不报错。
import { useEffect, useMemo, useState } from "react";
import { getPoolReleases, getReleaseRoutes, getRequests, getStats, isNotConfigured, type StatsReport } from "../../api";
import type { Choice } from "../../combo";
import { useCallerNames } from "../../names";
import { pick } from "../../requestwords";
import { lookup } from "../../wording";
import { n0 } from "../overview/traffic";

const DAY_MS = 24 * 3600_000;
const daySince = () => new Date(Date.now() - DAY_MS).toISOString();

// recent：这个调用方最近 24 小时的数；读到了而没有它，就是没来过（null）；还没读到是 undefined
export type Recent = StatsReport["callers"]["items"][number];
export type Targets = { callers: Choice[]; tenants: Choice[]; backends: Choice[]; recent: (id: string) => Recent | null | undefined };

// tenants：要选租户的时候才去读（要翻最近的请求才知道有哪些租户）
export function useTargets(pool: string, tenants: boolean): Targets {
  const names = useCallerNames();
  const [stats, setStats] = useState<StatsReport | null>(null);
  const [apps, setApps] = useState<string[]>([]);
  const [seen, setSeen] = useState<string[]>([]);
  useEffect(() => {
    if (!pool) return;
    let alive = true;
    setStats(null);
    setApps([]);
    setSeen([]);
    void getStats({ pool, since: daySince(), callers: 50 }).then((r) => alive && r.ok && setStats(r.data));
    // 没有流量的后端也要能选：从现在的发布里取
    void (async () => {
      const list = await getPoolReleases(pool, 1);
      if (!alive || !list.ok || isNotConfigured(list.data) || list.data.current === null) return;
      const routes = await getReleaseRoutes(pool, list.data.current);
      if (alive && routes.ok && !isNotConfigured(routes.data)) setApps(routes.data.routes.flatMap((r) => (r.app ? [r.app] : [])));
    })();
    return () => {
      alive = false;
    };
  }, [pool]);
  useEffect(() => {
    if (!pool || !tenants) return;
    let alive = true;
    void getRequests({ pool, since: daySince(), page_size: 200 }).then((r) => alive && r.ok && setSeen(r.data.requests.map((x) => pick(x, "tenant"))));
    return () => {
      alive = false;
    };
  }, [pool, tenants]);

  return useMemo(() => {
    const count = new Map((stats?.callers.items ?? []).flatMap((c) => (c.id && c.pool === pool ? [[c.id, c.requests] as const] : [])));
    const listed = names.state.data?.callers ?? [];
    const came = (id: string) => (count.has(id) ? `24 小时 ${n0(count.get(id)!)} 个请求` : "");
    const callers: Choice[] = [
      ...listed.map((c) => ({ id: c.subject, name: c.name, note: [c.tenant_name, lookup("caller_kind", c.kind).text, came(c.subject)].filter(Boolean).join("，") })),
      ...[...count.keys()].filter((id) => !listed.some((c) => c.subject === id)).map((id) => ({ id, note: `没有登记名字，${came(id)}` })),
    ];
    // 来得多的在前：要封、要限的多半是它们
    callers.sort((a, b) => (count.get(b.id) ?? 0) - (count.get(a.id) ?? 0));
    const flow = new Map((stats?.backends ?? []).flatMap((b) => (b.backend && b.pool === pool ? [[b.backend, b.requests] as const] : [])));
    return {
      recent: (id) => (stats ? (stats.callers.items.find((c) => c.pool === pool && c.id === id) ?? null) : undefined),
      callers,
      tenants: [...new Set(seen)].filter(Boolean).sort().map((id) => ({ id, note: "24 小时内来过" })),
      backends: [...new Set([...flow.keys(), ...apps])].sort().map((id) => ({ id, note: flow.has(id) ? `24 小时 ${n0(flow.get(id)!)} 个请求` : "24 小时没有请求" })),
    };
  }, [stats, apps, seen, names.state.data, pool]);
}
