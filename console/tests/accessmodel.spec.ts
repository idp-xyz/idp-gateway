// 接口权限的规则（src/pages/access/model.ts，docs/adr/ADR-0045.md）：按哪一项、怎么分组、多了少了什么。纯函数，不开浏览器。
import { expect, test } from "@playwright/test";
import type { Grant, RequestRow, RouteStat, SnapshotRoute } from "../src/api";
import { changeOf, closest, entryOf, goneFrom, groupsOf, ifacesOf, keysOf, mayCall, nextAfter, openCount, peek, reachOf, toRoutes, usedBy, usedByAll, withoutIds } from "../src/pages/access/model";

const route = (method: string, path: string, over: Partial<SnapshotRoute> = {}): SnapshotRoute => ({ name: `${method}-${path}`, method, path_match: "exact", path, backend: "b:1", timeout: "5s", app: "shop", route_id: `shop${path}`, ...over }) as SnapshotRoute;
const ROUTES = [route("GET", "/api/v1/products"), route("POST", "/api/v1/products"), route("GET", "/api/v1/products/{*}"), route("GET, HEAD", "/api/v1/orders"), route("DELETE", "/api/v1/orders/{*}", { path_match: "prefix" }), route("GET", "/api/v1/other", { app: "else" }), route("GET", "/health", { route_id: undefined })];
const grant = (kind: Grant["kind"], value: string, routes: Grant["routes"], backend = "shop"): Grant => ({ kind, ...(value ? { value } : {}), backend, routes, reason: "", by: "", at: "" });

test("the interfaces of one application: one per method, by path; a route without an id cannot be given", () => {
  expect(ifacesOf(ROUTES, "shop").map((i) => `${i.method} ${i.path}`)).toEqual([
    "GET /api/v1/orders", "HEAD /api/v1/orders", "DELETE /api/v1/orders/{…}…", "GET /api/v1/products", "POST /api/v1/products", "GET /api/v1/products/{…}",
  ]);
  expect(withoutIds(ROUTES)).toBe(false);
  expect(withoutIds([route("GET", "/a", { route_id: undefined })])).toBe(true);
  expect(withoutIds([])).toBe(false);
});

test("only the closest entry counts: the caller's own, the company's, then the default; none means everything", () => {
  const own = grant("subject", "a", { "shop/api/v1/orders": ["GET"] });
  const company = grant("tenant", "t", { "shop/api/v1/products": ["GET", "POST"] });
  const rest = grant("default", "", {});
  const all = [rest, company, own, grant("subject", "a", {}, "else")];
  expect(closest(all, "shop", { subject: "a", tenant: "t" })).toBe(own);
  expect(closest(all, "shop", { subject: "b", tenant: "t" })).toBe(company);
  expect(closest(all, "shop", { subject: "b" })).toBe(rest);
  expect(closest([own], "shop", { subject: "b", tenant: "" })).toBeUndefined();
  // 一个客户的编号正好和公司的一样，也不会串
  expect(closest([company], "shop", { subject: "t" })).toBeUndefined();
  expect(entryOf(all, "shop", { kind: "default", value: "" })).toBe(rest);
  expect(nextAfter(all, "shop", { kind: "subject", value: "a" }, "t")).toBe(company);
  expect(nextAfter(all, "shop", { kind: "tenant", value: "t" }, "")).toBe(rest);
  expect(nextAfter(all, "shop", { kind: "default", value: "" }, "")).toBeUndefined();
  expect(reachOf(all, { subject: "a", tenant: "t" }).map((g) => g.backend)).toEqual(["else", "shop"]);
});

test("what an entry opens: an empty one opens nothing, a route with several methods needs all of them", () => {
  const ifaces = ifacesOf(ROUTES, "shop");
  expect(openCount(undefined, ifaces)).toBe(6);
  expect(openCount(grant("default", "", {}), ifaces)).toBe(0);
  expect(openCount(grant("default", "", { "shop/api/v1/orders": ["GET"], gone: ["GET"] }), ifaces)).toBe(1);
  expect(mayCall(undefined, ROUTES[3])).toBe(true);
  expect(mayCall(grant("default", "", { "shop/api/v1/orders": ["GET"] }), ROUTES[3])).toBe(false);
  expect(mayCall(grant("default", "", { "shop/api/v1/orders": ["GET", "HEAD"] }), ROUTES[3])).toBe(true);
});

test("the ticks go back into the table as they came, and what the release no longer has is kept", () => {
  const routes = { gone: ["GET"], "shop/api/v1/orders": ["GET", "HEAD"] };
  expect(toRoutes(keysOf(routes))).toEqual(routes);
  expect(toRoutes([])).toEqual({});
  const ifaces = ifacesOf(ROUTES, "shop");
  expect(goneFrom(keysOf(routes), ifaces).map((i) => [i.id, i.method])).toEqual([["gone", "GET"]]);
  const c = changeOf(keysOf(routes), new Set(["shop/api/v1/orders GET", "shop/api/v1/products POST"]), ifaces);
  expect(c.added.map((i) => i.path)).toEqual(["/api/v1/products"]);
  expect(c.removed.map((i) => i.key)).toEqual(["shop/api/v1/orders HEAD", "gone GET"]);
});

test("groups: the segment after the part all paths share, with what is inside", () => {
  const g = groupsOf(ifacesOf(ROUTES, "shop"));
  expect(g.map((x) => [x.id, x.items.length])).toEqual([["orders", 3], ["products", 3]]);
  expect(peek(g[0])).toBe("GET/HEAD，DELETE /{…}…");
  expect(peek(g[1])).toBe("GET/POST，GET /{…}");
  const single = groupsOf(ifacesOf([route("GET", "/a/b")], "shop"));
  expect(single.map((x) => [x.id, peek(x)])).toEqual([["b", "GET /a/b"]]);
  expect(groupsOf([])).toEqual([]);
  // 开头就是变量：不当成共同的前缀
  expect(groupsOf(ifacesOf([route("GET", "/{*}/a"), route("GET", "/{*}/b")], "shop")).map((x) => x.id)).toEqual(["{…}"]);
  expect(groupsOf(ifacesOf([route("GET", "/")], "shop")).map((x) => [x.id, peek(x)])).toEqual([["/", "GET /"]]);
});

test("recent use: refused for want of permission is counted apart, other applications are left out", () => {
  const row = (backend: string, reason: string, id = "shop/api/v1/orders"): RequestRow =>
    ({ gateway: { method: "GET" }, decisions: [{ source: "gateway-limiter", backend, route: id, reason, result: reason === "WITHIN_LIMITS" ? "ALLOW" : "DENY" }] }) as unknown as RequestRow;
  const used = usedBy([row("shop", "WITHIN_LIMITS"), row("shop", "RATE_LIMITED"), row("shop", "ROUTE_NOT_ALLOWED"), row("else", "WITHIN_LIMITS"), { gateway: { method: "GET" }, decisions: [] } as unknown as RequestRow], "shop");
  expect([...used]).toEqual([["shop/api/v1/orders GET", { calls: 2, tried: 1 }]]);
  const all = usedByAll([{ route: "GET-/api/v1/products", requests: 7 }, { route: "no-such", requests: 3 }, { route: null, requests: 9 }] as unknown as RouteStat[], ifacesOf(ROUTES, "shop"));
  expect([...all]).toEqual([["shop/api/v1/products GET", { calls: 7, tried: 0 }]]);
});
