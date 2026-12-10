// 两个方向各 2 MiB 的请求（ADR-0033 工作包 4 的控制台一半）：经 OTLP 送进真的 gateway-logd（架子的 /otlp，网关的 OTLP 导出同一个形状），
// 控制台经真的进程读它：应答多大、多快；页面多久能用、会不会卡住标签；展开整份又是多久。数字写在输出里（console.log），
// 上限的断言在下面（改之前的数写在 ADR-0033 的「做出来了（工作包 4 的控制台）」里）。
import { expect, test, type Page } from "@playwright/test";
import { begin, control, expectClean, jsonLines, visit, waitContent } from "./support";

const LIMIT = 2 << 20;
const POOL = "wanbexpress";
const ID = "7d6e5f40-3c2b-4a19-8f07-aabbccdd0001";
const PATH_ = "/providers/wanbexpress/v1/parcels/real-big";

function bigShipments(limit: number): string {
  const parts: string[] = [];
  let len = 2;
  for (let i = 0; len < limit - 600; i++) {
    const s = `{"shipmentId":"SHP-${String(i).padStart(8, "0")}","status":"in_transit","weightKg":${i % 9}.${i % 10},"receiverInfo":{"contact":"Recipient Number ${i}","phoneNo":"4155${String(i).padStart(7, "0")}","email":"person${i}@mail-example.test","address":"${i} Example Street, Exampleton","postCode":"9${String(i % 10000).padStart(4, "0")}"},"items":[{"sku":"SKU-${i % 1000}","qty":${(i % 5) + 1},"name":"Widget ${i}"}],"events":[{"at":"2026-12-09T07:${String(i % 60).padStart(2, "0")}:00Z","what":"Departed facility"}]}`;
    parts.push(s);
    len += s.length + 1;
  }
  return "[" + parts.join(",") + "]";
}
function bigText(limit: number): string {
  const line = "2026-12-09 07:59:30 INFO order 12345678 handled by worker-7 in 12ms; note: nothing personal here, just a long plain-text log line to fill the body.\n";
  return line.repeat(Math.floor(limit / line.length));
}

const REQ = bigShipments(LIMIT);
const RESP = bigText(LIMIT);
const bytes = (s: string) => new TextEncoder().encode(s).length;

test.describe.configure({ mode: "serial" });

async function longTasks(page: Page) {
  await page.addInitScript(() => {
    const w = window as unknown as { __long: number[] };
    w.__long = [];
    try {
      new PerformanceObserver((l) => l.getEntries().forEach((e) => w.__long.push(e.duration))).observe({ entryTypes: ["longtask"] });
    } catch {
      /* no longtask support */
    }
  });
}
const blocking = (page: Page) => page.evaluate(() => (window as unknown as { __long: number[] }).__long.reduce((a, d) => a + Math.max(0, d - 50), 0));
const longest = (page: Page) => page.evaluate(() => Math.max(0, ...(window as unknown as { __long: number[] }).__long));

test("a request with two 2 MiB bodies goes through the real logd (OTLP) into the files", async ({ request }) => {
  const rec = {
    gateway: "default/default", listener: "egress-test", route: "default/wanbexpress-parcels-create", endpoint: "127.0.0.1:29383",
    "http.request.method": "POST", "url.path": PATH_, "http.response.status_code": 200, duration: "3ms", authz_decision_id: "dec-real-big",
    tenant_ref: "tenant-blue", log_via: "otlp", req_id: ID,
    req_h: "accept: application/json\ncontent-type: application/json\ncontent-length: " + bytes(REQ), req_h_masked: "authorization: Hc-OweDeveloper ****3256 [len 49]",
    req_body: REQ, req_body_size: bytes(REQ),
    resp_h: "content-type: text/plain", resp_h_masked: "", resp_body: RESP, resp_body_size: bytes(RESP),
  };
  const r = await control<{ status: number; body: string; bytes: number }>(request, "/otlp", { pool: POOL, records: [rec] });
  console.log(`OTLP request ${(r.bytes / 1e6).toFixed(2)} MB -> logd answered ${r.status}`);
  expect(r.status).toBe(200);
});

test("the API answer for the detail and for the reveal: size and time through the real console", async ({ page, context, request }) => {
  await begin(page, context, "operator");
  await visit({ page } as never, `/requests?pool=${POOL}&q=${encodeURIComponent(PATH_)}`);
  await waitContent(page, "requests");
  const row = await page.evaluate(async (p) => {
    const r = await fetch(`/ops/v1/requests?pool=wanbexpress&q=${encodeURIComponent(p)}&since=${encodeURIComponent(new Date(Date.now() - 3600e3).toISOString())}`);
    return (await r.json()).requests[0].gateway as { ts: string; req_id: string };
  }, PATH_);
  expect(row.req_id).toBe(ID);
  const timed = (url: string, init?: RequestInit) =>
    page.evaluate(async ([u, i]) => {
      const t0 = performance.now();
      const r = await fetch(u as string, i as RequestInit);
      const text = await r.text();
      return { status: r.status, ms: Math.round(performance.now() - t0), bytes: text.length };
    }, [url, init] as const);
  const detail = await timed(`/ops/v1/requests/detail?pool=${POOL}&ts=${encodeURIComponent(row.ts)}&req_id=${ID}`);
  const detail2 = await timed(`/ops/v1/requests/detail?pool=${POOL}&ts=${encodeURIComponent(row.ts)}&req_id=${ID}`);
  console.log(`DETAIL answer: ${(detail.bytes / 1e6).toFixed(2)} MB, ${detail.ms} ms (second: ${detail2.ms} ms)`);
  expect(detail.bytes).toBeLessThan(2 * 102400 * 1.2 + 20_000); // 每个方向只给头一段（至多 100 KiB，转义后略大）
  const origin = new URL(page.url()).origin;
  const reveal = await timed(`/ops/v1/requests/body/reveal`, { method: "POST", headers: { "Content-Type": "application/json", Origin: origin }, body: JSON.stringify({ pool: POOL, ts: row.ts, req_id: ID, side: "req" }) });
  console.log(`REVEAL answer: ${(reveal.bytes / 1e6).toFixed(2)} MB, ${reveal.ms} ms`);
  expect(detail.status).toBe(200);
  expect(reveal.status).toBe(200);
  // 头一段之后的各段：仍然遮过，加起来是整份；读它们不写审计
  const auditBefore = (await jsonLines(request, "console-audit")).filter((l) => l.operation === "request.body.reveal").length;
  const part = await page.evaluate(async ([ts]) => {
    const q = (o: number) => `/ops/v1/requests/body?pool=wanbexpress&ts=${encodeURIComponent(ts)}&req_id=7d6e5f40-3c2b-4a19-8f07-aabbccdd0001&side=req&limit=${8 << 20}&offset=${o}`;
    const d = await (await fetch(`/ops/v1/requests/detail?pool=wanbexpress&ts=${encodeURIComponent(ts)}&req_id=7d6e5f40-3c2b-4a19-8f07-aabbccdd0001`)).json();
    const t0 = performance.now();
    const rest = await (await fetch(q(d.req.body_shown))).json();
    return { ms: Math.round(performance.now() - t0), shown: d.req.body_shown, total: d.req.body_total, more: d.req.body_more, restLen: new TextEncoder().encode(rest.text).length, next: rest.next, restHas: /Recipient Number 5000|person5000@mail/.test(rest.text) };
  }, [row.ts]);
  console.log(`PART (the rest of the 2 MiB masked JSON in one call): ${part.ms} ms, ${(part.restLen / 1e6).toFixed(2)} MB; first part ${part.shown} bytes of ${part.total}`);
  expect(part.more).toBe(true);
  expect(part.shown + part.restLen).toBe(part.total);
  expect(part.next).toBeNull();
  expect(part.restHas, "an unmasked personal value in a part").toBe(false);
  expect((await jsonLines(request, "console-audit")).filter((l) => l.operation === "request.body.reveal").length).toBe(auditBefore);
  void request;
});

test("the page: time until the detail is usable, tab blocking while it renders, the same for the reveal", async ({ page, context, request }) => {
  await longTasks(page);
  await begin(page, context, "operator");
  await visit({ page } as never, `/requests?pool=${POOL}&q=${encodeURIComponent(PATH_)}`);
  await waitContent(page, "requests");
  const t0 = Date.now();
  await page.locator("[data-row-index] .req-pick").first().click();
  const detail = page.getByRole("complementary", { name: "请求详情" });
  const req = detail.locator('[data-block="req"]');
  await expect(req.locator("pre.bd-view")).toBeVisible({ timeout: 60000 });
  // 第一行进了 DOM、能滚动、能聚焦才算能用
  await req.locator("pre.bd-view").focus();
  const usable = Date.now() - t0;
  const domSize = await page.evaluate(() => document.querySelectorAll("*").length);
  console.log(`PAGE: detail usable after ${usable} ms; DOM elements ${domSize}; blocking time ${Math.round(await blocking(page))} ms, longest task ${Math.round(await longest(page))} ms`);
  // 加载全部正文：加载剩下的 2 MiB（遮过的），渐进地排
  const b0 = await blocking(page);
  const tAll = Date.now();
  await req.getByRole("button", { name: "加载全部正文" }).click();
  await expect(req.locator(".bd-partline")).toContainText("已全部加载", { timeout: 60000 });
  const showAll = Date.now() - tAll;
  console.log(`PAGE: show all after ${showAll} ms; DOM elements ${await page.evaluate(() => document.querySelectorAll("*").length)}; extra blocking ${Math.round((await blocking(page)) - b0)} ms`);
  expect(showAll).toBeLessThan(5000);
  const before = await blocking(page);
  const t1 = Date.now();
  await req.getByRole("button", { name: "显示完整" }).click();
  await expect(req.getByText("已显示完整")).toBeVisible({ timeout: 60000 });
  await req.locator("pre.bd-view").focus();
  const reveal = Date.now() - t1;
  console.log(`PAGE: reveal usable after ${reveal} ms; DOM elements ${await page.evaluate(() => document.querySelectorAll("*").length)}; extra blocking ${Math.round((await blocking(page)) - before)} ms, longest task ${Math.round(await longest(page))} ms`);
  expect(usable, "the detail is usable within 3 s").toBeLessThan(3000);
  expect(await blocking(page), "the tab is not blocked").toBeLessThan(250);
  const audits = (await jsonLines(request, "console-audit")).filter((l) => l.operation === "request.body.reveal");
  expect(audits.length).toBeGreaterThanOrEqual(1);
  await expectClean({ page, id: "real", scenario: "normal", collected: { console: [], csp: [], errors: [], failedAssets: [] } });
});
