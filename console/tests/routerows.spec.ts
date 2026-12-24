// 接口页的行怎么合出来，和 CSV 怎么写：纯函数，不开浏览器。
import { expect, test } from "@playwright/test";
import type { RouteStat, SnapshotRoute } from "../src/api";
import { csvName, csvTime, timeHead, toCsv } from "../src/csv";
import { appOf, inShow, joinRoutes } from "../src/pages/routes/rows";

const stat = (route: string | null, requests: number, more: Partial<RouteStat> = {}): RouteStat => ({
  pool: "p", route, backend: "shop", requests, forwarded: requests, outcome: { passed: requests, denied: 0, unrouted: 0, unchecked: 0 }, unauthenticated: 0, upstream_errors: 0, gateway_5xx: 0,
  p50_ms: 5, p95_ms: 9, p95_capped: false, trend: { requests: [], denied: [], gateway_5xx: [] }, ...more,
});
const route = (name: string, method = "GET", app?: string): SnapshotRoute => ({ name, method, path_match: "exact", path: `/${name}`, backend: "shop:443", timeout: "9s", ...(app ? { app } : {}) }) as SnapshotRoute;

test("the rows: every route of the release, with or without requests; then what had requests and is not in it; the unmatched ones are not a row", () => {
  const lines = joinRoutes([stat("orders-get", 9), stat("orders", 2), stat("old", 1), stat(null, 5)], [route("orders-get"), route("orders-post", "POST"), route("items")]);
  expect(lines.map((l) => [l.name, l.state, l.stat?.requests])).toEqual([
    ["orders-get", "now", 9],
    ["orders-post", "now", undefined],
    ["items", "now", undefined],
    ["orders", "check", 2], // 接口的名字，不带方法：只有准入检查的记录
    ["old", "gone", 1],
  ]);
  expect(lines.filter((l) => inShow(l, "idle")).map((l) => l.name)).toEqual(["orders-post", "items"]);
  expect(lines.filter((l) => inShow(l, "used"))).toHaveLength(3);
  // 统计没有列全：没有数的那几个不是没人调用，是不知道
  const some = joinRoutes([stat("orders-get", 9)], [route("orders-get"), route("items")], false);
  expect(some.map((l) => l.uncounted)).toEqual([false, true]);
  expect(some.filter((l) => inShow(l, "idle"))).toEqual([]);
  // 读不到发布：不说「没有了」，因为不知道
  expect(joinRoutes([stat("old", 1)], null).map((l) => l.state)).toEqual(["unknown"]);
  expect(appOf(joinRoutes([], [route("a", "GET", "myshop")])[0])).toBe("myshop");
  expect(appOf(joinRoutes([stat("x", 1)], null)[0])).toBe("shop");
});

test("the CSV: a BOM for Excel, CRLF, quotes doubled, and nothing a spreadsheet would run as a formula", () => {
  const text = toCsv(["路径", "数"], [["/a,b", 1], ['say "hi"', null], ["=HYPERLINK(1)", -2], ["+86", undefined], ["-1", 0], ["@x", 3], ["two\nlines", 4]]);
  expect(text.startsWith("\ufeff")).toBe(true);
  expect(text.slice(1).split("\r\n")).toEqual(["路径,数", '"/a,b",1', '"say ""hi""",', "'=HYPERLINK(1),-2", "'+86,", "'-1,0", "'@x,3", '"two\nlines",4', ""]);
  expect(csvTime(undefined)).toBe("");
  expect(csvTime("2026-12-09T10:00:00Z")).toMatch(/^2026-12-(09|10) \d\d:\d\d:\d\d$/);
  expect(timeHead("时间")).toMatch(/^时间（UTC[+-]\d\d:\d\d）$/);
  expect(csvName("请求", "ingress", new Date(2026, 11, 9, 8, 5))).toBe("请求-ingress-20261209-0805.csv");
});
