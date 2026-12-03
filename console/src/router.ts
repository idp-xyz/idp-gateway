import { useEffect, useState } from "react";

// 用 URL 的 hash：静态服务器只认 /ops/ 这一个页面，换路径会 404；hash 不经过服务器，链接也能分享。
export const PAGES = ["overview", "requests", "blocks", "limits", "changes", "egress"] as const;
export type Page = (typeof PAGES)[number];
export type Route = { page: Page; params: URLSearchParams };

export function parseHash(hash: string): Route {
  const raw = hash.replace(/^#\/?/, "");
  const [name, query = ""] = raw.split("?", 2);
  const page = (PAGES as readonly string[]).includes(name) ? (name as Page) : "overview";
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

// 页面自己改筛选条件时用：换地址但不触发 hashchange，页面不重载。
export function replaceParams(page: Page, params: Record<string, string | undefined>) {
  window.history.replaceState(null, "", hrefOf(page, params));
}
