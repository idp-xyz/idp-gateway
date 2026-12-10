// 请求头与正文（ADR-0033 工作包 1，控制台一半）：对着真的控制台进程。真的 gateway-logd 这一版还不写 <日>.bodies.jsonl，
// 所以架子照 CONTRACT 的格式自己往日志目录里写：一行带 req_id 的元数据行（追加到真的天文件）和一份正文文件。
// 操作员在页面上点开请求，看到头（含缩短的）和两个正文；查看者只拿到事实，应答里没有一个字的头和正文；
// 找不到的几种情形各答各的。
import { expect, test } from "@playwright/test";
import { apiGet, apiPost, begin, control, expectClean, jsonLines, visit, waitContent } from "./support";

const today = new Date().toISOString().slice(0, 10);
const ID_OK = "5e1d0c2b-7a4f-4b19-8d36-0a1b2c3d4e01";
const ID_LOST = "5e1d0c2b-7a4f-4b19-8d36-0a1b2c3d4e02";
const ID_NOFILE_DAY = "5e1d0c2b-7a4f-4b19-8d36-0a1b2c3d4e03";
const BODY = '{"ReferenceId":"IDPGW-REAL-0001","ShippingAddress":{"Contacter":"Real Fake Name","Tel":"0000000000"},"WeightInKg":1.0}';
const RESP = JSON.stringify({ Succeeded: true, Data: { ProcessCode: "WB0000000099" } });
const SHORT = "Bearer eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJyZWFsIn0.****";

const meta = (id: string, path: string, ts: string) => JSON.stringify({ ts, pool: "ingress", source: "agentgateway", event: "request", status: 200, method: "POST", path, duration_ms: 12, req_id: id });
const side = (headers: object, body: string, size: number) => ({ headers_state: "recorded", headers, masked: [{ name: "authorization", value: SHORT }], body_state: "recorded", body, body_size: size, body_truncated: false });

test.describe.configure({ mode: "serial" });
const ts = new Date().toISOString();

test("the harness writes the metadata lines and the bodies file", async ({ request }) => {
  const line = { v: 1, req_id: ID_OK, ts, req: side({ "content-type": "application/json", "x-multi": ["a", "b"] }, BODY, BODY.length), resp: { ...side({ "content-type": "application/json" }, RESP, RESP.length), masked: [] } };
  await control(request, "/logfile/append", { path: `ingress/${today}.bodies.jsonl`, text: JSON.stringify(line) + "\n" });
  for (const [id, p] of [[ID_OK, "/real/bodies/ok"], [ID_LOST, "/real/bodies/lost"]] as const) {
    await control(request, "/logfile/append", { path: `ingress/${today}.jsonl`, text: meta(id, p, ts) + "\n" });
  }
});

test("an operator opens the request and sees the headers and both bodies", async ({ page, context }) => {
  const s = await begin(page, context, "operator");
  await visit(s, "/requests?pool=ingress&q=%2Freal%2Fbodies%2Fok");
  await waitContent(page, "requests");
  await page.locator("[data-row-index] .req-pick").first().click();
  const bodies = page.getByRole("complementary", { name: "请求详情" }).locator("section.bodies");
  await expect(bodies.locator("details")).toHaveCount(2);
  const req = bodies.locator('[data-block="req"]');
  await expect(req.locator('[data-header="content-type"]')).toContainText("application/json");
  await expect(req.locator('[data-header="x-multi"]')).toContainText("出现 2 次");
  const cut = req.locator('[data-header="authorization"][data-masked="true"]');
  await expect(cut).toContainText(SHORT);
  await expect(cut.getByText("已缩短")).toBeVisible();
  await expect(req.locator("pre.bd-view")).toContainText('"ReferenceId": "IDPGW-REAL-0001"');
  await expect(req.locator("pre.bd-view")).toContainText('"WeightInKg": 1.0');
  // 个人信息默认遮住（真的后端的遮罩），整份不在页面里
  await expect(req.locator("pre.bd-view")).not.toContainText("Real Fake Name");
  await expect(req.locator("pre.bd-view")).toContainText("R****");
  await expect(req.locator("mark.bd-mask").first()).toBeVisible();
  expect(await bodies.innerHTML()).not.toContain("Real Fake Name");
  await expect(bodies.locator('[data-block="resp"] pre.bd-view')).toContainText('"ProcessCode": "WB0000000099"');
  await expectClean(s);
});

test("a viewer gets the facts only, in the page and in the answer", async ({ page, context }) => {
  const s = await begin(page, context, "viewer");
  const raw = await (await page.request.get(`/ops/v1/requests/detail?pool=ingress&ts=${encodeURIComponent(ts)}&req_id=${ID_OK}`)).text();
  for (const x of ["IDPGW-REAL-0001", "Real Fake Name", "ShippingAddress", "eyJhbGci", "content-type", "x-multi", "authorization", "WB0000000099"]) expect(raw, x).not.toContain(x);
  const m = JSON.parse(raw);
  expect(m.view).toBe("facts");
  expect(m.req).toEqual({ headers_state: "recorded", body_state: "recorded", body_size: BODY.length, body_truncated: false, why: null });
  await visit(s, "/requests?pool=ingress&q=%2Freal%2Fbodies%2Fok");
  await waitContent(page, "requests");
  await page.locator("[data-row-index] .req-pick").first().click();
  const bodies = page.getByRole("complementary", { name: "请求详情" }).locator("section.bodies");
  await expect(bodies).toContainText("只给操作员看");
  await expect(bodies).toContainText(`有，${BODY.length} 字节`);
  const html = await bodies.innerHTML();
  for (const x of ["IDPGW-REAL-0001", "Real Fake Name", "content-type"]) expect(html, x).not.toContain(x);
});

test("the other states, answered by the real process", async ({ request }) => {
  const get = (id: string, when = ts) => apiGet(request, `/requests/detail?pool=ingress&ts=${encodeURIComponent(when)}${id ? `&req_id=${id}` : ""}`);
  expect((await get(ID_LOST)).body.state).toBe("not_in_file"); // 元数据行在，正文行没有
  expect((await get("")).body.state).toBe("no_req_id");
  const old = new Date(Date.now() - 5 * 86400e3).toISOString();
  expect((await get(ID_NOFILE_DAY, old)).body.state).toBe("file_missing"); // 那一天没有正文文件
  expect((await get(ID_OK)).body.state).toBe("ok");
  expect((await apiGet(request, `/requests/detail?pool=nope&ts=${encodeURIComponent(ts)}&req_id=${ID_OK}`)).status).toBe(404);
  expect((await get("../x")).status).toBe(400);
  expect((await apiGet(request, `/requests/detail?pool=ingress&req_id=${ID_OK}`)).status).toBe(400);
  // 写坏的行：读不了，应答里没有路径
  await control(request, "/logfile/append", { path: `ingress/${today}.bodies.jsonl`, text: `{"v":1,"req_id":"${ID_NOFILE_DAY}","unexpected":1}\n` });
  const bad = await get(ID_NOFILE_DAY);
  expect(bad.body.state).toBe("unreadable");
  expect(JSON.stringify(bad.body)).not.toContain(today + ".bodies");
});

test("reveal: an operator sees the whole body and the real journal gets one line; a viewer is refused", async ({ page, context, request }) => {
  const before = (await jsonLines(request, "console-audit")).filter((l) => l.operation === "request.body.reveal").length;
  const s = await begin(page, context, "operator");
  await visit(s, "/requests?pool=ingress&q=%2Freal%2Fbodies%2Fok");
  await waitContent(page, "requests");
  await page.locator("[data-row-index] .req-pick").first().click();
  const req = page.getByRole("complementary", { name: "请求详情" }).locator('[data-block="req"]');
  await req.getByRole("button", { name: "显示完整" }).click();
  await expect(req.locator("pre.bd-view")).toContainText("Real Fake Name");
  await expect(req.getByText("已显示完整")).toBeVisible();
  const lines = (await jsonLines(request, "console-audit")).filter((l) => l.operation === "request.body.reveal");
  expect(lines.length).toBe(before + 1);
  const last = lines[lines.length - 1];
  expect(last).toMatchObject({ role: "operator", pool: "ingress", target: `${ID_OK}:req`, result: "ok" });
  expect(JSON.stringify(last)).not.toContain("Real Fake Name");
  // 修改记录页里看得到，是自己的一种
  await visit(s, "/changes?kind=reveal");
  await waitContent(page, "changes");
  await expect(page.locator("li.event").first()).toContainText("的请求正文（显示完整）");
  // 查看者：403，没有审计行，没有正文
  const v = await begin(page, context, "viewer");
  const r = await page.request.post(`/ops/v1/requests/body/reveal`, { data: { pool: "ingress", ts, req_id: ID_OK, side: "req" }, headers: { Origin: new URL(page.url()).origin } });
  expect(r.status()).toBe(403);
  expect(await r.text()).not.toContain("Real Fake Name");
  void v;
  expect((await jsonLines(request, "console-audit")).filter((l) => l.operation === "request.body.reveal").length).toBe(before + 1);
  // 没有的请求、没有正文的一侧：不写审计
  expect((await apiPost(request, "/requests/body/reveal", { pool: "ingress", ts, req_id: ID_LOST, side: "req" })).body.state).toBe("not_in_file");
  expect((await apiPost(request, "/requests/body/reveal", { pool: "ingress", ts, req_id: ID_OK, side: "resp" })).body.state).toBe("ok");
  expect((await jsonLines(request, "console-audit")).filter((l) => l.operation === "request.body.reveal").length).toBe(before + 2);
});
