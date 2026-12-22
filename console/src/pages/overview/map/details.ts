// 图上每个池要的细节：封禁、额度、用量（入口池）；停用的账户和操作、Fabric（出站池）；发布历史和在用的路由（都有）。
// 会被别人改的几样（封禁、额度、停用）每次总览刷新都重读；发布和路由只在在用的发布变了、或人点了刷新时重读。
// 每一样各读各的：读不到只影响它自己那一格。只读传进来的池（收起来的池不读，展开的时候再读），已经读过的那一轮不再读一遍。
import { useCallback, useEffect, useRef, useState } from "react";
import {
  getBlocks, getFabricStatus, getLimits, getLimitUsage, getOperationBans, getPoolReleases, getReleaseRoutes, getRevocations, isNotConfigured,
  type BannedOperation, type Block, type FabricStatus, type LimitTable, type LimitUsage, type PoolOverview, type PoolReleases, type PortNotConfigured, type Result, type RevokedAccount, type SnapshotRoute,
} from "../../../api";
import type { Load } from "../../pool/read";

export type PoolDetail = {
  blocks: Load<Block[]>;
  limits: Load<LimitTable>;
  usage: Load<LimitUsage>;
  accounts: Load<RevokedAccount[]>;
  bans: Load<BannedOperation[]>;
  releases: Load<PoolReleases>;
  routes: Load<SnapshotRoute[]>;
  fabric: Load<FabricStatus>;
};
const LOADING = { kind: "loading" } as const;
const NONE = { kind: "none" } as const;
export const EMPTY_DETAIL: PoolDetail = { blocks: LOADING, limits: LOADING, usage: LOADING, accounts: LOADING, bans: LOADING, releases: LOADING, routes: LOADING, fabric: LOADING };

function toLoad<T extends object, U>(r: Result<T | PortNotConfigured>, pick: (d: T) => U): Load<U> {
  if (!r.ok) return { kind: "error", failure: r };
  if (isNotConfigured(r.data)) return NONE;
  return { kind: "ok", data: pick(r.data as T) };
}
const same = <T>(x: T) => x;

export function useDetails(pools: PoolOverview[], tick: number, manual: number): [Record<string, PoolDetail>, () => void] {
  const [all, setAll] = useState<Record<string, PoolDetail>>({});
  const [again, setAgain] = useState(0);
  const alive = useRef(true);
  useEffect(() => {
    alive.current = true;
    return () => { alive.current = false; };
  }, []);
  // 同一格先后发了两次、应答倒着到的时候，只认最后发的那一次
  const serial = useRef<Record<string, number>>({});
  const patch = useCallback(async <K extends keyof PoolDetail>(pool: string, key: K, read: () => Promise<PoolDetail[K]>): Promise<PoolDetail[K] | null> => {
    const id = `${pool}/${key}`;
    const n = (serial.current[id] = (serial.current[id] ?? 0) + 1);
    const value = await read();
    if (!alive.current || serial.current[id] !== n) return null;
    setAll((prev) => ({ ...prev, [pool]: { ...(prev[pool] ?? EMPTY_DETAIL), [key]: value } }));
    return value;
  }, []);

  const seen = useRef<Record<string, string>>({});
  const first = (what: string, stamp: string) => {
    if (seen.current[what] === stamp) return false;
    seen.current[what] = stamp;
    return true;
  };

  const names = pools.map((p) => `${p.name}/${p.kind}`).join(",");
  useEffect(() => {
    for (const p of pools) {
      const n = p.name;
      if (!first(`gate/${n}`, `${tick}/${again}`)) continue;
      const inbound = p.kind === "ingress";
      void patch(n, "blocks", async () => (inbound ? toLoad(await getBlocks(n), (d) => d.blocks) : NONE));
      void patch(n, "limits", async () => (inbound ? toLoad(await getLimits(n), same) : NONE));
      void patch(n, "usage", async () => (inbound ? toLoad(await getLimitUsage(n, 50), same) : NONE));
      void patch(n, "accounts", async () => (inbound ? NONE : toLoad(await getRevocations(n), (d) => d.revoked_accounts ?? [])));
      void patch(n, "bans", async () => (inbound ? NONE : toLoad(await getOperationBans(n), (d) => d.banned_operations ?? [])));
    }
    // pools 每次刷新都是新的数组：用名字和 tick 决定什么时候重读
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [names, tick, again, patch]);

  const inUse = pools.map((p) => `${p.name}#${p.keeper.release?.id ?? ""}`).join(",");
  useEffect(() => {
    for (const p of pools) {
      const n = p.name;
      if (!first(`release/${n}`, `${p.keeper.release?.id ?? ""}/${manual}/${again}`)) continue;
      void patch(n, "fabric", async () => (p.kind === "egress" ? toLoad(await getFabricStatus(n), same) : NONE));
      // 路由等发布列表：列表读不到时路由也读不到，不必再问一次看守
      void patch(n, "releases", async () => toLoad(await getPoolReleases(n), same)).then((r) => {
        if (!r) return; // 已经有更新的一次在读了，路由由那一次管
        void patch(n, "routes", async () => {
          if (r.kind !== "ok") return r;
          return r.data.current === null ? { kind: "ok", data: [] } : toLoad(await getReleaseRoutes(n, r.data.current), (d) => d.routes);
        });
      });
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [inUse, manual, again, patch]);

  return [all, useCallback(() => setAgain((n) => n + 1), [])];
}
