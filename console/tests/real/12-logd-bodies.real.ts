// 请求头与正文，对着真的 gateway-logd 写出来的文件（ADR-0033）：架子里的 gateway-logd 就是这棵树构建的那一个，
// 这里把网关格式的访问日志行（字段与转义照 internal/gatewaylogs/domain/bodies_test.go：真的 agentgateway 1.7.0 写的样子，值是假的）
// 经 syslog 口送进去，它自己拆出元数据行和 <池>/<日>.bodies.jsonl；控制台读这两个文件，不经任何手写的文件。
// 四种：一个收下的万邦建单（JWT 缩短、承运商凭证缩短）、被网关在读正文之前就拒绝的 401（not_read）、被截断的应答、中文文本的正文。
import { expect, test, type APIRequestContext, type Page } from "@playwright/test";
import { apiGet, apiPost, begin, control, expectClean, jsonLines, logFile, logFiles, visit, waitContent } from "./support";

const POOL = "wanbexpress";
const ID = { ok: "3f2a9c1e-5b7d-4e86-9a10-c4d5e6f70001", denied: "3f2a9c1e-5b7d-4e86-9a10-c4d5e6f70002", cut: "3f2a9c1e-5b7d-4e86-9a10-c4d5e6f70003", cn: "3f2a9c1e-5b7d-4e86-9a10-c4d5e6f70004" };
const PATHS = { ok: "/providers/wanbexpress/v1/parcels/real-ok", denied: "/providers/wanbexpress/v1/parcels/real-denied", cut: "/providers/wanbexpress/v1/parcels/real-cut", cn: "/providers/wanbexpress/v1/parcels/real-cn" };

// Rust 的 Debug 转义：反斜杠、引号、换行
const rust = (s: string) => s.replace(/\\/g, "\\\\").replace(/"/g, '\\"').replace(/\n/g, "\\n").replace(/\r/g, "\\r").replace(/\t/g, "\\t");
const bytes = (s: string) => new TextEncoder().encode(s).length;
const head = (ts: string, p: string, status: number) =>
  `${ts}\tinfo\trequest gateway=default/default listener=egress-test route=default/wanbexpress-parcels-create endpoint=127.0.0.1:29383 http.method=POST http.path=${p} http.status=${status} duration=3ms authz_decision_id="dec-real-${p.slice(-4)}" tenant_ref="tenant-blue" `;
const hdr = (lines: string[]) => rust(lines.join("\n"));

const PARCEL = '{"ReferenceId":"IDPGW-20261210-aa11bb22cc33","ShippingAddress":{"Company":"Quibble Haulage Limited","Street1":"17 Wattle Crescent","City":"Marlborough","Postcode":"SN8 4QP","Contacter":"Imogen Featherstone","Tel":"07700900123","Email":"imogen.f@mail-example.test","CountryCode":"GB"},"WeightInKg":1.2,"Notes":"leave with neighbour"}';
const PARCEL_RESP = '{"Succeeded":true,"Data":{"ProcessCode":"WB0000000042","Status":"Created"},"Errors":[]}';
const BIG_RESP = JSON.stringify({ parcels: Array.from({ length: 60 }, (_, i) => ({ id: `P-${i}`, status: "in_transit", where: "Exampleton" })) });
const CN = "收件人：张三，电话 13800138000，地址：广东省深圳市宝安区测试路88号，请放门口";

test.describe.configure({ mode: "serial" });

const detail = (page: Page) => page.getByRole("complementary", { name: "请求详情" });
async function openRow(page: Page, path: string) {
  await visit({ page } as never, `/requests?pool=${POOL}&q=${encodeURIComponent(path)}`);
  await waitContent(page, "requests");
  await page.locator("[data-row-index] .req-pick").first().click();
  await expect(detail(page).locator("section.bodies")).not.toHaveAttribute("data-state", "loading");
  return detail(page).locator("section.bodies");
}
const apiRow = async (request: APIRequestContext, p: string) => {
  const r = await apiGet(request, `/requests?pool=${POOL}&q=${encodeURIComponent(p)}&since=${encodeURIComponent(new Date(Date.now() - 3600e3).toISOString())}`);
  return r.body.requests[0]?.gateway as { ts: string; req_id?: string } | undefined;
};

test("real gateway lines go through the real gateway-logd into the day file and the bodies file", async ({ request }) => {
  const ts = new Date().toISOString().replace("Z", "000Z");
  const lines = [
    // 收下的建单：调用方的 JWT 和注入的承运商凭证在网关里已经缩短；请求与应答是 JSON
    head(ts, PATHS.ok, 200) + `req_body="${rust(PARCEL)}" req_body_size=${bytes(PARCEL)} ` +
      `req_h="${hdr(["accept: application/json", "content-type: application/json", `content-length: ${bytes(PARCEL)}`, "idempotency-key: idem-real-1"])}" ` +
      `req_h_masked="${hdr(["authorization: Hc-OweDeveloper ****3256 [len 49]"])}" req_id="${ID.ok}" ` +
      `resp_body="${rust(PARCEL_RESP)}" resp_body_size=${bytes(PARCEL_RESP)} resp_h="${hdr(["content-type: application/json; charset=utf-8"])}" resp_h_masked=""`,
    // 401：网关在读正文之前就答了，请求正文是空的，头说发来 312 字节
    head(ts, PATHS.denied, 401) + `req_body="" req_body_size=0 req_h="${hdr(["content-type: application/json", "content-length: 312"])}" ` +
      `req_h_masked="${hdr(["authorization: Bearer ****st [len 20]"])}" req_id="${ID.denied}" ` +
      `resp_body="authorization failed" resp_body_size=20 resp_h="${hdr(["content-type: text/plain"])}" resp_h_masked=""`,
    // 被截断的应答：网关只留前 2000 个字符，大小是整个的
    head(ts, PATHS.cut, 200) + `req_body="" req_body_size=0 req_h="${hdr(["accept: application/json"])}" req_h_masked="" req_id="${ID.cut}" ` +
      `resp_body="${rust(BIG_RESP.slice(0, 700))}" resp_body_size=${bytes(BIG_RESP)} resp_h="${hdr(["content-type: application/json"])}" resp_h_masked=""`,
    // 中文文本的正文（不是 JSON、不是表单），大小是字节数
    head(ts, PATHS.cn, 200) + `req_body="${rust(CN)}" req_body_size=${bytes(CN)} req_h="${hdr(["content-type: text/plain; charset=utf-8"])}" req_h_masked="" req_id="${ID.cn}" ` +
      `resp_body="" resp_body_size=0 resp_h="${hdr(["content-type: application/json"])}" resp_h_masked=""`,
  ];
  await control(request, "/logs", lines.map((text) => ({ tag: `${POOL}.agentgateway`, text })));
  await expect.poll(async () => (await apiRow(request, PATHS.cn))?.req_id, { timeout: 15000 }).toBe(ID.cn);
  for (const p of Object.values(PATHS)) expect((await apiRow(request, p))?.req_id, p).toBeTruthy();
  // 真的 logd 写出的两个文件：元数据行有 req_id，正文文件一行一个请求
  const files = (await logFiles(request)).map((f) => f.path);
  const day = new Date().toISOString().slice(0, 10);
  expect(files).toContain(`${POOL}/${day}.bodies.jsonl`);
  const bodiesLines = (await logFile(request, `${POOL}/${day}.bodies.jsonl`)).split("\n").filter(Boolean).map((l) => JSON.parse(l));
  expect(bodiesLines.map((l) => l.req_id).sort()).toEqual(Object.values(ID).sort());
  expect(bodiesLines.find((l) => l.req_id === ID.denied).req).toMatchObject({ body_state: "not_recorded", why: "not_read", body_size: 312 });
});

// 索引（工作包 3）：真的 logd 写 <日>.bodies.idx，每个正文行一条 63 字节的记录，偏移指到正文文件里那一行的头；控制台按它找。
test("the real logd writes the req_id index: one fixed-width record per bodies line, each pointing at its line", async ({ request }) => {
  const day = new Date().toISOString().slice(0, 10);
  const files = await logFiles(request);
  const idxFile = files.find((f) => f.path === `${POOL}/${day}.bodies.idx`);
  expect(idxFile, "the index file").toBeTruthy();
  const bodies = Buffer.from(await logFile(request, `${POOL}/${day}.bodies.jsonl`), "utf8");
  const idx = Buffer.from(await logFile(request, `${POOL}/${day}.bodies.idx`), "utf8");
  const REC = 63;
  expect(idx.length % REC).toBe(0);
  expect(idx.length / REC).toBe(4);
  expect(idxFile!.size).toBe(idx.length);
  let expectedOffset = 0;
  const seen: string[] = [];
  for (let i = 0; i < idx.length; i += REC) {
    const rec = idx.subarray(i, i + REC).toString("utf8");
    expect(rec).toMatch(/^[0-9a-f-]{36} [0-9a-f]{16} [0-9a-f]{8}\n$/);
    const id = rec.slice(0, 36);
    const off = parseInt(rec.slice(37, 53), 16);
    const len = parseInt(rec.slice(54, 62), 16);
    expect(off, "records are contiguous").toBe(expectedOffset);
    const line = bodies.subarray(off, off + len).toString("utf8");
    expect(line.endsWith("\n")).toBe(true);
    expect(JSON.parse(line).req_id).toBe(id);
    expectedOffset = off + len;
    seen.push(id);
  }
  expect(expectedOffset).toBe(bodies.length);
  expect(seen.sort()).toEqual(Object.values(ID).sort());
  // the index counts into the cap: logd's directory total is the sum of every file (the harness lists them)
  const all = await logFiles(request);
  expect(all.map((f) => f.path)).toContain(`${POOL}/${day}.bodies.idx`);
});

test("an operator: the shortened credential, the masked body, the whole body on reveal (audited)", async ({ page, context, request }) => {
  const s = await begin(page, context, "operator");
  const bodies = await openRow(page, PATHS.ok);
  const req = bodies.locator('[data-block="req"]');
  const cut = req.locator('[data-header="authorization"][data-masked="true"]');
  await expect(cut).toContainText("Hc-OweDeveloper ****3256 [len 49]");
  await expect(cut.getByText("已缩短")).toBeVisible();
  await expect(req.locator('[data-header="idempotency-key"]')).toContainText("idem-real-1");
  const body = req.locator("pre.bd-view");
  await expect(body).toHaveAttribute("data-kind", "json");
  for (const x of ["Imogen Featherstone", "07700900123", "imogen.f", "Quibble Haulage Limited"]) await expect(body).not.toContainText(x);
  await expect(body).toContainText("077****0123");
  await expect(body).toContainText('"CountryCode": "GB"');
  await expect(req.locator("mark.bd-mask").first()).toBeVisible();
  await expect(req.locator(".bd-digit")).toHaveCount(0);
  await expect(bodies.locator('[data-block="resp"] pre.bd-view')).toContainText('"ProcessCode": "WB0000000042"');
  const before = (await jsonLines(request, "console-audit")).filter((l) => l.operation === "request.body.reveal").length;
  await req.getByRole("button", { name: "显示完整" }).click();
  await expect(body).toContainText("Imogen Featherstone");
  const lines = (await jsonLines(request, "console-audit")).filter((l) => l.operation === "request.body.reveal");
  expect(lines.length).toBe(before + 1);
  expect(lines[lines.length - 1]).toMatchObject({ pool: POOL, target: `${ID.ok}:req`, role: "operator", result: "ok" });
  await expectClean(s);
});

test("a viewer: the facts, nothing of the headers or the bodies", async ({ page, context }) => {
  await begin(page, context, "viewer");
  const row = await apiRowFromPage(page, PATHS.ok);
  const raw = await (await page.request.get(`/ops/v1/requests/detail?pool=${POOL}&ts=${encodeURIComponent(row.ts)}&req_id=${row.req_id}`)).text();
  for (const x of ["Imogen", "07700900123", "Hc-OweDeveloper", "idem-real-1", "content-type", "ProcessCode", "ShippingAddress"]) expect(raw, x).not.toContain(x);
  const m = JSON.parse(raw);
  expect(m.view).toBe("facts");
  expect(m.req).toMatchObject({ headers_state: "recorded", body_state: "recorded", body_truncated: false, why: null });
  const bodies = await openRow(page, PATHS.ok);
  await expect(bodies).toContainText("只给操作员看");
  await expect(bodies.getByRole("button", { name: /显示完整|放大看/ })).toHaveCount(0);
  const refused = await page.request.post(`/ops/v1/requests/body/reveal`, { data: { pool: POOL, ts: row.ts, req_id: row.req_id, side: "req" }, headers: { Origin: new URL(page.url()).origin } });
  expect(refused.status()).toBe(403);
});
async function apiRowFromPage(page: Page, p: string) {
  const r = await page.request.get(`/ops/v1/requests?pool=${POOL}&q=${encodeURIComponent(p)}&since=${encodeURIComponent(new Date(Date.now() - 3600e3).toISOString())}`);
  return (await r.json()).requests[0].gateway as { ts: string; req_id: string };
}

test("a 401 the gateway answered before reading the body: not_read, with what the caller sent", async ({ page, context }) => {
  await begin(page, context, "operator");
  const bodies = await openRow(page, PATHS.denied);
  const req = bodies.locator('[data-block="req"]');
  await expect(req).toContainText("网关在读请求正文之前就拒绝或答复了这个请求，所以请求正文没有保留");
  await expect(req).toContainText("调用方发来 312 字节");
  await expect(req.locator('[data-header="authorization"][data-masked="true"]')).toContainText("Bearer ****st [len 20]");
  await expect(bodies.locator('[data-block="resp"] pre.bd-view')).toContainText("authorization failed");
});

test("a truncated response says so with the size the gateway gave, and the cut JSON is still indented", async ({ page, context }) => {
  await begin(page, context, "operator");
  const bodies = await openRow(page, PATHS.cut);
  const resp = bodies.locator('[data-block="resp"]');
  await expect(resp.getByText(`已截断，原始 ${bytes(BIG_RESP)} 字节`)).toBeVisible();
  await expect(resp.locator("pre.bd-view")).toHaveAttribute("data-kind", "json");
  await expect(resp).toContainText("JSON 在这里断了");
  expect((await resp.locator("pre.bd-view").innerText()).split("\n").length).toBeGreaterThan(20);
});

test("a Chinese text body that no rule matches is shown as it is, with the hint for the long digit run", async ({ page, context, request }) => {
  await begin(page, context, "operator");
  const bodies = await openRow(page, PATHS.cn);
  const req = bodies.locator('[data-block="req"]');
  await expect(req.locator("pre.bd-view")).toHaveAttribute("data-kind", "text");
  await expect(req.locator("pre.bd-view")).toContainText(CN);
  await expect(req).toContainText(`${bytes(CN)} 字节`); // 字节数，不是字符数
  await expect(req.locator(".bd-digit")).toContainText("这里可能有没遮住的个人信息");
  await expect(req.locator("mark.bd-mask")).toHaveCount(0);
  await expect(req.getByRole("button", { name: "显示完整" })).toHaveCount(0);
  // 没有可展开的：直接问也是 200 加状态，不写审计
  const row = (await apiRow(request, PATHS.cn))!;
  const before = (await jsonLines(request, "console-audit")).filter((l) => l.operation === "request.body.reveal").length;
  expect((await apiPost(request, "/requests/body/reveal", { pool: POOL, ts: row.ts, req_id: row.req_id, side: "resp" })).body.state).toBe("no_body");
  expect((await jsonLines(request, "console-audit")).filter((l) => l.operation === "request.body.reveal").length).toBe(before);
});
