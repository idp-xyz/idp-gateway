// 分层图的模型：纯函数，直接测（src/pages/overview/map/model.ts）。
import { expect, test } from "@playwright/test";
import type { AttentionItem, PoolOverview, StatsReport } from "../src/api";
import { accepts, buildLanes, flowWidth, laneFlows, MAX_WIDTH, openAtFirst, parseSel, quietPools, routeGroups, selKey, stack, type Drag, type Sel } from "../src/pages/overview/map/model";

const pool = (name: string, kind: "ingress" | "egress") => ({ name, kind, keeper: {} }) as unknown as PoolOverview;
const back = (p: string, backend: string | null, requests: number, forwarded: number) => ({ pool: p, backend, requests, forwarded, outcome: backend === null ? { passed: 0, denied: 4, unrouted: 5, unchecked: 1 } : { passed: forwarded, denied: requests - forwarded, unrouted: 0, unchecked: 0 }, gateway_5xx: 0, gateway_5xx_ratio: 0, p95_ms: 10, p95_capped: false });
const call = (p: string, id: string | null, requests: number) => ({ pool: p, id, requests, denied: 0, gateway_5xx: 0 });
const stats = {
  backends: [back("in", "orders", 60, 50), back("in", "items", 30, 30), back("in", null, 10, 0), back("out", "carrier", 5, 5)],
  callers: { items: [call("in", "a", 100), call("in", "b", 60), call("in", null, 20), call("in", "c", 10), call("in", "d", 6), call("in", "e", 4), call("out", "acct", 5)] },
  pools: [{ name: "in", log_configured: true, no_data: false }, { name: "out", log_configured: true, no_data: false }],
} as unknown as StatsReport;

test("lanes: ingress first, callers capped with the rest counted, the requests that reached no backend are parts of the gate, not a backend - and the parts add up", () => {
  const [a, b] = buildLanes([pool("out", "egress"), pool("in", "ingress")], stats, true);
  expect(a.pool.name).toBe("in");
  expect(b.pool.name).toBe("out");
  expect(a.callers.map((c) => c.id)).toEqual(["a", "b", "c", "d"]);
  expect(a).toMatchObject({ known: true, moreCallers: 1, moreRequests: 4, nameless: 20, requests: 100, outcome: { passed: 80, denied: 14, unrouted: 5, unchecked: 1 } });
  expect(Object.values(a.outcome).reduce((x, y) => x + y, 0)).toBe(a.requests);
  expect(a.backends.map((x) => x.id)).toEqual(["orders", "items"]);
});

test("no usable numbers is 'not known', never zeros that look measured", () => {
  for (const l of [...buildLanes([pool("in", "ingress")], stats, false), ...buildLanes([pool("in", "ingress")], null, false)]) expect(l).toMatchObject({ known: false, callers: [], backends: [] });
  const noLog = { ...stats, pools: [{ name: "in", log_configured: false, no_data: false }] } as unknown as StatsReport;
  expect(buildLanes([pool("in", "ingress")], noLog, true)[0].known).toBe(false);
});

test("edges: only what the counts say - never from a caller to a backend - and what goes in is not wider than what is there", () => {
  const [lane] = buildLanes([pool("in", "ingress")], stats, true);
  const flows = laneFlows(lane);
  for (const f of flows) expect(`${f.from.split(":")[0]}>${f.to.split(":")[0]}`).toMatch(/^(caller>gate|gate>routes|routes>backend)$/);
  // 调用方的整小时合计是 200，池的总数是 100：线按一半画
  expect(flows.filter((f) => f.from.startsWith("caller")).map((f) => f.value)).toEqual([50, 30, 5, 3]);
  expect(flows.find((f) => f.to === "routes:in")?.value).toBe(80);
});

test("line widths keep the order, stay in bounds, and stack without overlap", () => {
  const w = [0, 1, 10, 100, 1000].map((v) => flowWidth(v, 1000));
  expect(w[0]).toBe(1);
  expect(w.at(-1)).toBe(MAX_WIDTH);
  expect([...w].sort((a, b) => a - b)).toEqual(w);
  const at = stack([4, 6, 2], 50, 2);
  expect(at).toEqual([44, 51, 57]);
  expect(at[1] - at[0]).toBe(4 / 2 + 2 + 6 / 2);
});

test("the selection survives the address, ids with colons included; nonsense is no selection", () => {
  const all: Sel[] = [{ type: "pool", pool: "in" }, { type: "gate", pool: "in" }, { type: "routes", pool: "in" }, { type: "caller", pool: "in", id: "urn:x:1" }, { type: "backend", pool: "in", id: "orders" }, { type: "layer", layer: "gate" }];
  for (const s of all) expect(parseSel(selKey(s))).toEqual(s);
  for (const bad of [null, "", "caller:in", "caller:in:", "layer:nope", "pool:", "what:in:x"]) expect(parseSel(bad)).toBeNull();
});

test("what may be dropped where: inside its own pool only, and only where a write exists", () => {
  const caller: Drag = { type: "caller", pool: "in", id: "a", name: "a", egress: false };
  const account: Drag = { type: "caller", pool: "out", id: "acct", name: "acct", egress: true };
  const block = { type: "block", pool: "in", block: {} } as unknown as Drag;
  const op: Drag = { type: "operation", pool: "out", id: "x" };
  const zones = ["block", "limit", "backend", "stop", "unblock"] as const;
  const ok = (d: Drag, p: string) => zones.filter((z) => accepts(d, z, p));
  expect(ok(caller, "in")).toEqual(["block", "limit", "backend"]);
  expect(ok(account, "out")).toEqual(["stop"]);
  expect(ok(op, "out")).toEqual(["stop"]);
  expect(ok(block, "in")).toEqual(["unblock"]);
  for (const d of [caller, block]) expect(ok(d, "out")).toEqual([]);
  expect(accepts(null, "block", "in")).toBe(false);
});

test("routes are grouped by where they go, most first", () => {
  const r = (backend: string) => ({ backend }) as never;
  expect(routeGroups([r("a:443"), r("b:443"), r("b:443"), r("")])).toEqual([{ target: "b:443", count: 2 }, { target: "a:443", count: 1 }, { target: "没有写后端", count: 1 }]);
});

const need = (p: string, severity: "action" | "watch", kind = "certificate_expiring", facts: Record<string, unknown> = {}) => ({ pool: p, severity, kind, facts }) as unknown as AttentionItem;

test("which pools start open: all of a few, none on a phone, only the ones to handle (three at most) when there are many", () => {
  const few = [pool("out", "egress"), pool("in", "ingress")];
  expect(openAtFirst(few, [], false)).toEqual(["in", "out"]);
  expect(openAtFirst(few, [need("in", "action")], true)).toEqual([]);
  expect(openAtFirst([pool("in", "ingress")], [], true)).toEqual(["in"]);
  const many = ["a", "b", "c", "d", "e", "f"].map((n) => pool(n, "egress"));
  expect(openAtFirst(many, [], false)).toEqual(["a"]);
  expect(openAtFirst(many, [need("c", "watch")], false)).toEqual(["a"]);
  expect(openAtFirst(many, [need("c", "action"), need("e", "action")], false)).toEqual(["c", "e"]);
  expect(openAtFirst(many, ["b", "c", "d", "e"].map((n) => need(n, "action")), false)).toEqual(["b", "c", "d"]);
  const down = { ...pool("f", "egress"), keeper: { health: "unreachable" } } as unknown as PoolOverview;
  expect(openAtFirst([...many.slice(0, 5), down], [], false)).toEqual(["f"]);
});

test("a pool with a counted 0 and nothing wrong starts as one line; not known is not 0, and a pool with something wrong is never folded away", () => {
  const few = [pool("out", "egress"), pool("in", "ingress")];
  expect(openAtFirst(few, [], false, ["out"])).toEqual(["in"]);
  expect(openAtFirst(few, [], false, ["in", "out"])).toEqual([]);
  expect(openAtFirst([pool("in", "ingress")], [], false, ["in"])).toEqual(["in"]); // 只有一个池：不收
  const many = ["a", "b", "c", "d", "e"].map((n) => pool(n, "egress"));
  expect(openAtFirst(many, [], false, ["a", "b"])).toEqual(["c"]);
  expect(openAtFirst(many, [], false, ["a", "b", "c", "d", "e"])).toEqual(["a"]);
  const zero = { ...stats, backends: [], callers: { items: [] }, pools: few.map((p) => ({ name: p.name, log_configured: true, no_data: false })) } as unknown as StatsReport;
  expect(quietPools(buildLanes(few, zero, true), [])).toEqual(["in", "out"]);
  expect(quietPools(buildLanes(few, zero, true), [need("in", "watch")])).toEqual(["out"]);
  expect(quietPools(buildLanes(few, null, false), [])).toEqual([]);
  expect(quietPools(buildLanes(few, stats, true), [])).toEqual([]);
});

test("a failing backend is marked from the attention list and comes first, so it is never hidden behind 'the other ones'", () => {
  const item = need("in", "action", "backend_errors", { window_seconds: 900, min_requests: 20, backends: [{ backend: "items", forwarded: 200, errors: 60, ratio: 0.3 }] });
  const [lane] = buildLanes([pool("in", "ingress")], stats, true, [item]);
  expect(lane.backends.map((b) => [b.id, b.erring?.level])).toEqual([["items", "action"], ["orders", undefined]]);
  // 别的池的同名后端不受影响
  expect(buildLanes([pool("out", "egress")], stats, true, [item])[0].backends[0].erring).toBeUndefined();
});
