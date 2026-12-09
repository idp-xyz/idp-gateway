import { useEffect, useState, useSyncExternalStore } from "react";

// 用 URL 的 hash：静态服务器只认 /ops/ 这一个页面，换路径会 404；hash 不经过服务器，链接也能分享。
// 页面名这一轮仍是原来的六个（ADR-0032 工作包 1a），所以 #/overview、#/requests、#/blocks、#/limits、#/changes、#/egress
// 的旧书签原样有效；以后合并页面时在 LEGACY 里加一行把旧名指到新名，不要删旧名。
export const PAGES = ["overview", "requests", "blocks", "limits", "changes", "egress"] as const;
export type Page = (typeof PAGES)[number];
export type Route = { page: Page; params: URLSearchParams };

// 旧名到现名；现在没有要改名的。
const LEGACY: Record<string, Page> = {};

export function parseHash(hash: string): Route {
  const raw = hash.replace(/^#\/?/, "");
  const [name, query = ""] = raw.split("?", 2);
  const known = (PAGES as readonly string[]).includes(name) ? (name as Page) : undefined;
  const page = known ?? LEGACY[name] ?? "overview";
  return { page, params: new URLSearchParams(query) };
}

export function hrefOf(page: Page, params?: Record<string, string | undefined>): string {
  const q = new URLSearchParams();
  for (const [k, v] of Object.entries(params ?? {})) if (v) q.set(k, v);
  const s = q.toString();
  return `#/${page}${s ? "?" + s : ""}`;
}

export function useRoute(): Route {
  const [route, setRoute] = useState(() => parseHash(window.location.hash));
  useEffect(() => {
    const on = () => setRoute(parseHash(window.location.hash));
    window.addEventListener("hashchange", on);
    return () => window.removeEventListener("hashchange", on);
  }, []);
  return route;
}

// 页面自己改筛选条件时用：在现有的地址参数上改（undefined 或空串是删掉），换地址但不触发 hashchange，页面不重载。
export function updateParams(page: Page, patch: Record<string, string | undefined>) {
  const current = parseHash(window.location.hash);
  const next: Record<string, string | undefined> = {};
  if (current.page === page) current.params.forEach((v, k) => (next[k] = v));
  for (const [k, v] of Object.entries(patch)) next[k] = v;
  window.history.replaceState(null, "", hrefOf(page, next));
}

// ---- 池的选择：写进地址，换页时保留 ----
// 地址里的 pool 是真相；这里记下「最近一次选的池」，导航链接带着它，别的页打开时就是同一个池。
// 页面发现这个池不是自己要的种类（出站页收到入口池）时用自己的第一个池，并不改这里的记忆。
let sharedPool = "";
const listeners = new Set<() => void>();

export function setSharedPool(name: string) {
  if (name === sharedPool) return;
  sharedPool = name;
  listeners.forEach((l) => l());
}
export function useSharedPool(): string {
  return useSyncExternalStore(
    (cb) => {
      listeners.add(cb);
      return () => listeners.delete(cb);
    },
    () => sharedPool,
  );
}
export function getSharedPool(): string {
  return sharedPool;
}
