// ADR-0032 工作包 4（后端）：限流服务的用量读口经控制台，和调用方名单文件。对着真的 gateway-limiter 与真的 gateway-console。
// 页面这一轮不改，所以这里只测接口。文件名排在 08-shapes 之后：它加的规则与流量不进那一份对照。
import fs from "node:fs";
import path from "node:path";
import { expect, test } from "@playwright/test";
import { apiGet, apiPost, control, jsonLines, REASON, traffic } from "./support";

const here = path.dirname(new URL(import.meta.url).pathname);
const fixtures = JSON.parse(fs.readFileSync(path.join(here, "../stub/fixtures.json"), "utf8"));

// 容差：默认规则（default-per-subject）每秒补 10 个，所以一个调用方在「打完」到「读到」之间会补回 10 × 经过的秒数 个；
// 下限是不补（打了几次就少几个），上限是按测试自己量的这一段时间补满。再留 0.5 个的浮点与计时余量。
const TOLERANCE = 0.5;

type Bucket = { key: Record<string, string>; remaining: number; capacity: number; seconds_to_full: number };
type RuleUse = { rule_id: string; key_dimensions: string[]; max_requests: number; window_seconds: number; burst?: number; buckets: number; nearest: Bucket[] };

const usage = async (request: any, query = "") => {
  const r = await apiGet<{ version: string; read_at: string; rules: RuleUse[] }>(request, `/limits/usage?pool=ingress${query}`);
  expect(r.status, JSON.stringify(r.body)).toBe(200);
  return r.body;
};
const ruleOf = (u: { rules: RuleUse[] }, id: string) => u.rules.find((r) => r.rule_id === id)!;
const bySubject = (rule: RuleUse, subject: string) => rule.nearest.find((b) => b.key.subject === subject);

test("usage: the bucket nearest its limit belongs to the caller that called most, and the remaining agrees with the formula", async ({ request }) => {
  const started = Date.now();
  const calls = [
    { subject: "use-heavy", count: 30 },
    { subject: "use-mid", count: 10 },
    { subject: "use-light", count: 2 },
  ].map((c) => ({ ...c, tenant: "use-tenant", backend: "use-load", route: "use-load-get" }));
  const verdicts = await traffic(request, calls);
  expect(verdicts.every((v) => v.status === 200)).toBe(true);

  const first = await usage(request, "&per_rule=50");
  const waited = (Date.now() - started) / 1000;
  const rule = ruleOf(first, "default-per-subject");
  expect(rule.key_dimensions).toEqual(["subject"]);
  expect(rule.nearest.length).toBeLessThanOrEqual(50);
  expect(rule.buckets).toBeGreaterThanOrEqual(3);
  const ours = rule.nearest.filter((b) => b.key.subject.startsWith("use-"));
  expect(ours.map((b) => b.key.subject)).toEqual(["use-heavy", "use-mid", "use-light"]); // 剩余最少的在前
  expect(rule.nearest.map((b) => b.remaining)).toEqual([...rule.nearest.map((b) => b.remaining)].sort((a, b) => a - b));
  for (const [subject, used] of [["use-heavy", 30], ["use-mid", 10], ["use-light", 2]] as const) {
    const b = bySubject(rule, subject)!;
    expect(Object.keys(b.key)).toEqual(["subject"]);
    expect(b.capacity).toBe(100); // burst 100
    const floor = 100 - used;
    expect(b.remaining, subject).toBeGreaterThanOrEqual(floor - TOLERANCE);
    expect(b.remaining, subject).toBeLessThanOrEqual(Math.min(100, floor + 10 * waited) + TOLERANCE);
    // 补满要多久 = (容量 - 剩余) / 每秒补的个数（600 个每 60 秒 = 每秒 10 个）
    expect(b.seconds_to_full).toBeCloseTo((100 - b.remaining) / 10, 3);
  }
  // 读不改任何东西：再读一次，只会因为又过去了一点时间而多补一点；不会少
  const second = await usage(request, "&per_rule=50");
  for (const subject of ["use-heavy", "use-mid", "use-light"]) {
    const a = bySubject(ruleOf(first, "default-per-subject"), subject)!.remaining;
    const b = bySubject(ruleOf(second, "default-per-subject"), subject)!.remaining;
    expect(b, subject).toBeGreaterThanOrEqual(a - 1e-9);
  }
  // per_rule 截断，缺省 10
  expect(ruleOf(await usage(request, "&per_rule=1"), "default-per-subject").nearest).toHaveLength(1);
  expect(ruleOf(await usage(request), "default-per-subject").nearest.length).toBeLessThanOrEqual(10);
  // 形状与替身的固定数据一样：同样的键、同样的类型
  const fixed = fixtures.limits_usage;
  expect(Object.keys(first).sort()).toEqual(Object.keys(fixed).sort());
  for (const r of first.rules) {
    const f = fixed.rules[0];
    expect(Object.keys(r).filter((k) => k !== "burst").sort()).toEqual(Object.keys(f).filter((k) => k !== "burst").sort());
    for (const b of r.nearest) {
      expect(Object.keys(b).sort()).toEqual(Object.keys(f.nearest[0]).sort());
      expect(typeof b.remaining).toBe("number");
    }
  }
});

test("usage: reading before and between charges changes no verdict; a denied request deducts nothing", async ({ request }) => {
  // 一条慢的规则（3 个、3600 秒窗口：每 20 分钟补一个，测试期间补不回来），只管后端 use-probe。
  const table = await apiGet(request, "/limits?pool=ingress");
  const rule = { id: "use-probe", key_dimensions: ["subject"], max_requests: 3, window_seconds: 3600, match: { backend: "use-probe" } };
  const added = await apiPost(request, "/limits/upsert_rule", { pool: "ingress", rule, expected_version: table.body.version, reason: "usage test: slow rule" });
  expect(added.status).toBe(200);
  try {
    const one = (subject: string) => traffic(request, [{ subject, tenant: "use-tenant", backend: "use-probe", route: "use-probe-get" }]).then((r) => r[0].status);
    const readSubject = async (subject: string) => bySubject(ruleOf(await usage(request, "&per_rule=50"), "use-probe"), subject);

    // 带读的：每一条之前与之后都读
    const withReads: number[] = [];
    const seen: (number | undefined)[] = [];
    for (let i = 0; i < 4; i++) {
      seen.push((await readSubject("use-read"))?.remaining);
      await usage(request, "&per_rule=50");
      withReads.push(await one("use-read"));
    }
    seen.push((await readSubject("use-read"))?.remaining);
    // 不带读的对照：别的调用方，同样四条
    const without: number[] = [];
    for (let i = 0; i < 4; i++) without.push(await one("use-quiet"));

    expect(withReads).toEqual([200, 200, 200, 429]);
    expect(without).toEqual(withReads);
    // 还没有桶时读不到它；之后每一次扣费少一个（补充小到可以忽略：每秒 0.00083 个）；被拒的那一条不扣
    expect(seen[0]).toBeUndefined();
    expect(seen[1]!).toBeCloseTo(2, 1);
    expect(seen[2]!).toBeCloseTo(1, 1);
    expect(seen[3]!).toBeCloseTo(0, 1);
    expect(seen[4]!).toBeCloseTo(0, 1);
    const b = await readSubject("use-read");
    expect(b!.capacity).toBe(3);
    expect(b!.seconds_to_full).toBeCloseTo((3 - b!.remaining) * 1200, 0);
    // 对照组的剩余与带读的一样（都是 0）
    expect((await readSubject("use-quiet"))!.remaining).toBeCloseTo(b!.remaining, 1);
  } finally {
    const now = await apiGet(request, "/limits?pool=ingress");
    await apiPost(request, "/limits/remove_rule", { pool: "ingress", id: "use-probe", expected_version: now.body.version, reason: "usage test: remove slow rule" });
  }
});

test("usage: an egress pool has no limiter, an unknown pool is 404, a bad per_rule is 400, and reading leaves no trace in the change logs", async ({ request }) => {
  const before = { console: (await jsonLines(request, "console-audit")).length, limiter: (await jsonLines(request, "changes")).length };
  const egress = await apiGet(request, "/limits/usage?pool=wanbexpress");
  expect(egress.status).toBe(404);
  expect(egress.body.error).toBe("no_limiter");
  expect((await apiGet(request, "/limits/usage?pool=nope")).status).toBe(404);
  for (const bad of ["0", "51", "x", "-1"]) expect((await apiGet(request, `/limits/usage?pool=ingress&per_rule=${bad}`)).status, bad).toBe(400);
  expect((await apiPost(request, "/limits/usage", { pool: "ingress", reason: REASON })).status).toBe(405);
  await usage(request);
  expect({ console: (await jsonLines(request, "console-audit")).length, limiter: (await jsonLines(request, "changes")).length }).toEqual(before);
});

const doc = (generated: string, ...entries: object[]) => JSON.stringify({ version: 1, generated_at: generated, callers: entries });
const entry = (subject: string, name: string, kind = "external") => ({ subject, name, tenant_name: "Tenant " + name, kind });
const names = async (request: any) => {
  const r = await apiGet(request, "/callers/names");
  expect(r.status).toBe(200);
  return r.body;
};
const putFile = (request: any, text: string) => control(request, "/callers", { text });

test("callers: no file, a good file, an edit, a broken file keeps the last good one, a repair, a strict refusal", async ({ request }) => {
  await control(request, "/callers", { remove: true });
  let n = await names(request);
  expect(n).toMatchObject({ status: "unreadable", count: 0, callers: [], generated_at: null, loaded_at: null });
  expect(n.error).toContain("does not exist");
  expect(JSON.stringify(n)).not.toContain("callers.json"); // 读不成的原因里没有路径

  await putFile(request, doc("2026-12-10T08:00:00Z", entry("c-one", "One"), entry("c-two", "Two", "internal")));
  n = await names(request);
  expect(n).toMatchObject({ status: "ok", count: 2, generated_at: "2026-12-10T08:00:00Z" });
  expect(n.error).toBeUndefined();
  expect(n.callers.map((c: any) => c.subject)).toEqual(["c-one", "c-two"]);
  expect(n.callers[1]).toEqual({ subject: "c-two", name: "Two", tenant_name: "Tenant Two", kind: "internal" });
  // 形状与替身一样
  expect(Object.keys(n).sort()).toEqual(Object.keys(fixtures.callers_names.ok).sort());
  expect(Object.keys(n.callers[0]).sort()).toEqual(Object.keys(fixtures.callers_names.ok.callers[0]).sort());

  // 改它
  await putFile(request, doc("2026-12-10T09:00:00Z", entry("c-three", "Three")));
  n = await names(request);
  expect(n).toMatchObject({ status: "ok", count: 1, generated_at: "2026-12-10T09:00:00Z" });
  const loadedAt = n.loaded_at;

  // 写坏它：沿用上一份，说读不成、用的是那一份
  await putFile(request, '{"version":1,"generated_at":"2026-12-10T10:00:00Z","callers":[{"subject":"c-bad"');
  n = await names(request);
  expect(n).toMatchObject({ status: "stale", count: 1, generated_at: "2026-12-10T09:00:00Z", loaded_at: loadedAt });
  expect(n.callers[0].subject).toBe("c-three");
  expect(n.error).toBeTruthy();
  expect(n.error_at).toBeTruthy();
  expect(Object.keys(n).sort()).toEqual(Object.keys(fixtures.callers_names.stale).sort());

  // 合法的 JSON 但过不了严格校验（重复主体、不认识的字段、种类不对）：同样沿用
  for (const text of [
    doc("2026-12-10T11:00:00Z", entry("dup", "A"), entry("dup", "B")),
    JSON.stringify({ version: 1, generated_at: "2026-12-10T11:00:00Z", callers: [], extra: 1 }),
    doc("2026-12-10T11:00:00Z", entry("c-x", "X", "partner")),
  ]) {
    await putFile(request, text);
    n = await names(request);
    expect(n).toMatchObject({ status: "stale", count: 1, generated_at: "2026-12-10T09:00:00Z" });
  }

  // 修好
  await putFile(request, doc("2026-12-10T12:00:00Z", entry("c-four", "Four")));
  n = await names(request);
  expect(n).toMatchObject({ status: "ok", count: 1, generated_at: "2026-12-10T12:00:00Z" });
  expect(n.error).toBeUndefined();
  await control(request, "/callers", { remove: true });
});
