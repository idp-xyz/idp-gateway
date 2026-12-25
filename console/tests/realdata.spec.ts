// 宿主机上看真页面才看到的几处（ADR-0032 末尾「在宿主机上看了真页面之后改的」）：
// 池页对着宿主机的真值（看守报 12 位、历史给 64 位）要写「一致」；证书表的说明不被无故截断；没有正文的请求不说「被拒绝」；请求头说明它是转发出去的那一份。
// 替身的两种快照写法要和真的一样，由 stubshapes.spec.ts 看着；这里用宿主机上读到的原值（2026-12-16 从控制台接口读的）。
import { expect, test, type Page } from "@playwright/test";
import { expectClean, shot, start, visit, waitContent } from "./helpers";

const HOST = {
  keeper: { id: "13", snapshot: "6f5f337bb574", activated_at: "2026-12-16T08:31:20Z" },
  lastLook: "2026-12-16T08:35:15Z",
  snapshot: "6f5f337bb574",
  snapshotId: "6f5f337bb5741e78f5f919c37741f6d94c62d934a8cbf9ace0e92491a99390a7",
};

// 把替身的总览和发布列表换成宿主机上读到的值：入口池在用的是 #13，看守报的是 12 位。
async function hostValues(page: Page, over: { reported?: string; lastLook?: string } = {}) {
  await page.route("**/ops/v1/overview**", async (route) => {
    const res = await route.fetch();
    const data = await res.json();
    const p = data.pools.find((x: { name: string }) => x.name === "ingress");
    p.keeper.release = { ...HOST.keeper, snapshot: over.reported ?? HOST.keeper.snapshot };
    p.keeper.last_look_at = over.lastLook ?? HOST.lastLook;
    await route.fulfill({ response: res, json: data });
  });
  await page.route("**/ops/v1/pools/releases?pool=ingress**", async (route) => {
    const res = await route.fetch();
    const data = await res.json();
    const cur = data.releases.find((r: { current: boolean }) => r.current);
    Object.assign(cur, { number: 13, snapshot: HOST.snapshot, snapshot_id: HOST.snapshotId, finished_at: "2026-12-16T08:31:20Z" });
    data.current = 13;
    await route.fulfill({ response: res, json: data });
  });
  // 替身里没有 #13：它的路由和差别用 #21 的
  await page.route(/\/ops\/v1\/pools\/release-(routes|diff)\?.*pool=ingress/, (route) => route.continue({ url: route.request().url().replace("release=13", "release=21") }));
}

test("the host's real values (keeper: 12 characters, history: 64) are 一致, not a red alarm", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await page.setViewportSize({ width: 1440, height: 900 });
  await hostValues(page);
  await visit(s, "/pool?pool=ingress");
  await waitContent(page, "pool");
  const routes = page.locator("[data-block=routes]");
  await expect(routes.locator("[data-snapshot=match]")).toContainText("一致");
  await expect(routes.locator("[data-snapshot=match]")).toContainText("#13");
  await expect(page.locator("[data-snapshot=mismatch]")).toHaveCount(0);
  await expect(page.locator("main")).not.toContainText("不一致");
  await shot(page, "pool-host-values-match", "light", 1440, "normal");
  await expectClean(s);
});

test("the host's values with another snapshot reported after the release: a real mismatch, with the keeper's 12 characters", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await hostValues(page, { reported: "6f5f337bb575" });
  await visit(s, "/pool?pool=ingress");
  await waitContent(page, "pool");
  const notice = page.locator("[data-snapshot=mismatch]");
  await expect(notice).toContainText("发布历史记的和池里正在跑的不一致");
  await expect(notice).toContainText("6f5f337bb575");
  await expectClean(s);
});

test("the same report from a look made before the release finished is pending, not a mismatch", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await hostValues(page, { reported: "6f5f337bb575", lastLook: "2026-12-16T08:30:00Z" });
  await visit(s, "/pool?pool=ingress");
  await waitContent(page, "pool");
  await expect(page.locator("[data-snapshot=pending]")).toContainText("等下一次检查");
  await expect(page.locator("[data-snapshot=mismatch]")).toHaveCount(0);
  await expectClean(s);
});

test("a keeper value that is not a snapshot digest is unknown, never 一致", async ({ page, context }) => {
  await start(page, context, "normal");
  await hostValues(page, { reported: "6f5f337" });
  await visit({ page } as never, "/pool?pool=ingress");
  await waitContent(page, "pool");
  await expect(page.locator("[data-snapshot=unknown]")).toContainText("写法认不得");
  await expect(page.locator("[data-snapshot=match]")).toHaveCount(0);
  await expect(page.locator("[data-snapshot=mismatch]")).toHaveCount(0);
});

// 证书：说明是固定的短句，宽表里不被「…」截断；认不得的文件名只写文件名
const NEW_CERTS = ["backend-bridge.crt", "keeper-ops.crt", "ops-ca.crt", "gateway-fabric.crt", "pdp.crt", "provider-signer.crt"];

test("certificates: the six files that had no description have one; nothing is cut with an ellipsis on a wide table", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.route("**/ops/v1/overview**", async (route) => {
    const res = await route.fetch();
    const data = await res.json();
    const p = data.pools.find((x: { name: string }) => x.name === "wanbexpress");
    for (const file of NEW_CERTS) p.certificates.push({ file, subject: `test ${file}`, not_after: "2027-11-29T08:00:00Z", days_left: 300 });
    await route.fulfill({ response: res, json: data });
  });
  await visit(s, "/pool?pool=wanbexpress");
  await waitContent(page, "pool");
  const table = page.locator("section", { has: page.getByRole("heading", { name: "证书" }) });
  for (const file of NEW_CERTS) {
    const row = table.getByRole("row", { name: new RegExp(file.replace(".", "\\.")) });
    await expect(row.locator(".cert-use"), file).toHaveText(/\S{6,}/);
    await expect(row.locator(".cell-sub"), file).toHaveText(file);
  }
  const clipped = await table.locator(".cert-use").evaluateAll((els) => els.filter((e) => e.scrollWidth > e.clientWidth || getComputedStyle(e).textOverflow === "ellipsis").map((e) => e.textContent));
  expect(clipped).toEqual([]);
  await expect(table.getByRole("row", { name: /gateway-authz\.crt/ })).toContainText("gateway-authz 对 Gatekeeper 授权服务出示的证书");
  await shot(page, "pool-certificates", "light", 1440, "normal");
  await expectClean(s);
});

// 请求详情：没有正文与「读正文之前被拒绝」是两回事
const detail = (page: Page) => page.getByRole("complementary", { name: "请求详情" });
const bodies = (page: Page) => detail(page).locator("section.bodies");
const side = (over: object) => ({ headers_state: "recorded", headers: { accept: "*/*" }, masked: [], body_state: "empty", body_size: 0, body_truncated: false, why: null, ...over });

async function openWith(page: Page, req: object, resp: object, rowIndex = 8) {
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.route("**/ops/v1/requests/detail**", (route) =>
    route.fulfill({ json: { pool: "ingress", state: "ok", view: "full", req_id: "a0b1c2d3-1111-4aaa-8bbb-0000000000ff", req, resp } }),
  );
  await visit({ page } as never, "/requests?pool=ingress");
  await waitContent(page, "requests");
  await page.locator(`[data-row-index="${rowIndex}"] .req-pick`).click();
  await expect(bodies(page)).not.toHaveAttribute("data-state", "loading");
}
const respSide = side({ headers: { "content-type": "text/plain" }, body_state: "recorded", body: "authentication failed", body_size: 21 });

test("an unauthenticated GET (401) with no body at all: the request had no body, nothing about the gateway refusing before reading", async ({ page, context }) => {
  await start(page, context, "normal");
  await openWith(page, side({}), respSide);
  const req = bodies(page).locator('[data-block="req"]');
  await expect(req.locator(".bd-note").first()).toHaveText("请求没有正文。");
  await expect(req).not.toContainText("读正文之前");
  await expect(req).not.toContainText("读请求正文之前");
  await expect(bodies(page).locator('[data-block="resp"]')).toContainText("authentication failed");
  await bodies(page).evaluate((e) => e.scrollIntoView({ block: "start" }));
  await shot(page, "request-detail-no-body-401", "light", 1440, "normal");
});

test("not read: the caller sent a body the gateway never read, with its size", async ({ page, context }) => {
  await start(page, context, "normal");
  await openWith(page, side({ body_state: "not_recorded", why: "not_read", body_size: 312 }), respSide);
  const req = bodies(page).locator('[data-block="req"]');
  await expect(req).toContainText("网关在读请求正文之前就拒绝或答复了这个请求");
  await expect(req).toContainText("调用方发来 312 字节");
  await expect(req).not.toContainText("请求没有正文");
});

test("by rule: a path whose bodies are not kept says why, with the size, and offers nothing to reveal", async ({ page, context }) => {
  await start(page, context, "normal");
  await openWith(page, side({ body_state: "not_recorded", why: "by_rule", body_size: 640 }), side({ body_state: "not_recorded", why: "by_rule", body_size: 512 }));
  for (const [block, size] of [["req", 640], ["resp", 512]] as const) {
    const part = bodies(page).locator(`[data-block="${block}"]`);
    await expect(part).toContainText("这个接口设成了不保存正文");
    await expect(part).toContainText(`原始 ${size} 字节`);
    await expect(part.getByRole("button", { name: "显示完整" })).toHaveCount(0);
  }
});

test("each other state says its own thing: recorded shows the text; a response with no body does not blame the gateway", async ({ page, context }) => {
  await start(page, context, "normal");
  await openWith(page, side({ body_state: "recorded", body: '{"a":1}', body_size: 7 }), side({ body_state: "empty" }));
  await expect(bodies(page).locator('[data-block="req"] pre.bd-view')).toContainText('"a"');
  const resp = bodies(page).locator('[data-block="resp"]');
  await expect(resp.locator(".bd-note").first()).toHaveText("应答没有正文。");
  await expect(resp).not.toContainText("拒绝");
});

test("the request headers say they are the ones the gateway forwarded, not the caller's; the response block does not carry that line", async ({ page, context }) => {
  await start(page, context, "normal");
  await openWith(page, side({ headers: { "x-idp-verified-subject": "user-1", "x-idp-verified-tenant": "t-9" } }), respSide);
  const note = bodies(page).locator('[data-block="req"] .bd-headers-forwarded');
  await expect(note).toContainText("网关转发给后端时的请求头");
  await expect(note).toContainText("调用方的令牌转发前已去掉");
  await expect(note).toContainText("被网关拒绝的请求没有转发");
  await expect(bodies(page).locator('[data-block="resp"] .bd-headers-forwarded')).toHaveCount(0);
});

test("headers not recorded say why in their own words, not an unknown code", async ({ page, context }) => {
  await start(page, context, "normal");
  await openWith(page, side({ headers_state: "not_recorded", headers: {}, body_state: "recorded", body: "x", body_size: 1 }), respSide);
  const req = bodies(page).locator('[data-block="req"]');
  await expect(req).toContainText("请求头没有记");
  await expect(req).not.toContainText("不认识的一个码");
});
