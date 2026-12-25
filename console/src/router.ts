import { useEffect, useState, useSyncExternalStore } from "react";

// 用 URL 的 hash：静态服务器只认 /ops/ 这一个页面，换路径会 404；hash 不经过服务器，链接也能分享。
// 页面（ADR-0032 工作包 1、2）：首页和它带着走的三件事（home、trouble、stop、publish，ADR-0044）、总览、请求（出站审计并在里面）、调用方、接口（routes，ADR-0042）、接入客户（callers/onboard，ADR-0041）、接口权限（callers/access，ADR-0045）、限流与封禁（limits，三个标签）、添加与修改额度规则（limits/rule）、池、修改记录、
// 谁能用控制台（roles）、帮助（help，ADR-0043）。旧书签在 LEGACY 里指到新页：#/blocks 是限流与封禁的封禁标签，#/audit 与 #/egress 是请求页的第一个出站池；
// #/limits 原来是额度，现在没写 tab 时落在额度规则标签，所以原样有效。以后合并页面时在 LEGACY 里加一行，不要删旧名。
export const PAGES = ["home", "trouble", "stop", "publish", "overview", "requests", "callers", "routes", "onboard", "access", "limits", "rule", "pool", "changes", "roles", "help"] as const;
export type Page = (typeof PAGES)[number];
export type Route = { page: Page; params: URLSearchParams };

// 地址里的名字；rule 在地址里写成 limits/rule。
const NAME: Record<Page, string> = {
  home: "home", trouble: "trouble", stop: "stop", publish: "publish",
  overview: "overview", requests: "requests", callers: "callers", routes: "routes", onboard: "callers/onboard", access: "callers/access", limits: "limits", rule: "limits/rule", pool: "pool", changes: "changes", roles: "roles", help: "help",
};
const BY_NAME = new Map(PAGES.map((p) => [NAME[p], p] as const));

// 旧名到现名，带上要补的参数；rewrite 把旧参数改成新参数。
const LEGACY: Record<string, { page: Page; params: Record<string, string>; rewrite?: (p: URLSearchParams) => void }> = {
  blocks: { page: "limits", params: { tab: "blocks" } },
  // 出站审计并进请求页：kind=egress 是「第一个出站池」（路由不知道池的清单，请求页读到清单后换成 pool=…并去掉 kind）。
  egress: { page: "requests", params: { kind: "egress" }, rewrite: auditToRequests },
  audit: { page: "requests", params: { kind: "egress" }, rewrite: auditToRequests },
};

// 出站审计的旧参数：trace_id、decision_id 成了搜索词（q；两个都有时 trace id 是搜索词，判定编号留作精确的 decision_id 条件，
// 请求页照旧支持它）；outcome 成了结果类别（DENY 是被拦下，ALLOW 是成功；别的值对不上，丢掉）；limit 是 page_size 的旧名。
export function auditToRequests(p: URLSearchParams) {
  const trace = (p.get("trace_id") ?? "").trim();
  const decision = (p.get("decision_id") ?? "").trim();
  p.delete("trace_id");
  if (trace && !p.get("q")) p.set("q", trace);
  else if (decision && !p.get("q")) {
    p.set("q", decision);
    p.delete("decision_id");
  }
  const outcome = (p.get("outcome") ?? "").trim().toUpperCase();
  p.delete("outcome");
  if (!p.get("class")) {
    if (outcome === "DENY") p.set("class", "blocked");
    else if (outcome === "ALLOW") p.set("class", "ok");
  }
}

export function parseHash(hash: string): Route & { legacy?: boolean } {
  const raw = hash.replace(/^#\/?/, "");
  const [name, query = ""] = raw.split("?", 2);
  const params = new URLSearchParams(query);
  const known = BY_NAME.get(name);
  if (known) return { page: known, params };
  const old = LEGACY[name];
  if (old) {
    old.rewrite?.(params);
    for (const [k, v] of Object.entries(old.params)) if (!params.has(k)) params.set(k, v);
    return { page: old.page, params, legacy: true };
  }
  return { page: "home", params: new URLSearchParams() };
}

export function hrefOf(page: Page, params?: Record<string, string | undefined>): string {
  const q = new URLSearchParams();
  for (const [k, v] of Object.entries(params ?? {})) if (v) q.set(k, v);
  const s = q.toString();
  return `#/${NAME[page]}${s ? "?" + s : ""}`;
}

// 地址是页面的唯一来源。地址被别人改了（手改 # 后面的内容、点只换参数的链接、前进后退）都会触发 hashchange：
// rev 加一，App 用它当各页的 key，页面按新地址重新挂载，页面里的池、标签、筛选条件都从新地址读。
// 页面自己选了东西写回地址（updateParams，replaceState，不触发 hashchange）只更新 params，rev 不变，页面不重挂载。
export type RouteState = Route & { rev: number };
let rev = 0;
const routeSetters = new Set<(r: RouteState) => void>();
const snapshot = (): RouteState => ({ ...read(), rev });

export function useRoute(): RouteState {
  const [route, setRoute] = useState(snapshot);
  useEffect(() => {
    const on = () => {
      rev++;
      setRoute(snapshot());
    };
    window.addEventListener("hashchange", on);
    routeSetters.add(setRoute);
    // 挂载之前地址可能已经被改过（写回地址发生在挂载的 effect 里）。
    setRoute(snapshot());
    return () => {
      window.removeEventListener("hashchange", on);
      routeSetters.delete(setRoute);
    };
  }, []);
  return route;
}

// 读地址；旧书签顺手把地址栏改成新的写法（书签下次打开就是新的）。
function read(): Route {
  const r = parseHash(window.location.hash);
  if (r.legacy) {
    const q: Record<string, string> = {};
    r.params.forEach((v, k) => (q[k] = v));
    window.history.replaceState(null, "", hrefOf(r.page, q));
  }
  return { page: r.page, params: r.params };
}

// 页面自己改筛选条件时用：在现有的地址参数上改（undefined 或空串是删掉），换地址但不触发 hashchange，页面不重载。
export function updateParams(page: Page, patch: Record<string, string | undefined>) {
  const current = parseHash(window.location.hash);
  const next: Record<string, string | undefined> = {};
  if (current.page === page) current.params.forEach((v, k) => (next[k] = v));
  for (const [k, v] of Object.entries(patch)) next[k] = v;
  window.history.replaceState(null, "", hrefOf(page, next));
  const state = snapshot();
  routeSetters.forEach((set) => set(state));
}

// 写在地址里的一个条件（搜索词、状态之类）：开始时从地址读，改了写回去；空的和缺省的不写。
export function useParam(page: Page, params: URLSearchParams, key: string, fallback = ""): [string, (v: string) => void] {
  const [value, setValue] = useState(params.get(key) ?? fallback);
  return [
    value,
    (v) => {
      setValue(v);
      const written = v.trim();
      updateParams(page, { [key]: written === fallback ? undefined : written });
    },
  ];
}

// 条件变了、要能用「后退」回到上一个条件时用：和 updateParams 一样不触发 hashchange（页面自己管自己的状态），但写成一条新的历史，
// 参数整个换掉（不是在原有的上面改）。「后退」会触发 hashchange，页面按那个地址重新挂载、重新查。
export function pushParams(page: Page, params: Record<string, string | undefined>) {
  window.history.pushState(null, "", hrefOf(page, params));
  const state = snapshot();
  routeSetters.forEach((set) => set(state));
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
