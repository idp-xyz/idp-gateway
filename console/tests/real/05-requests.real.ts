// 请求页（出站审计并在里面）：往真的限流服务与 gateway-authz 灌一批真的判定（它们的日志经 gateway-logd 落盘，审计行是 gateway-authz 自己写的；
// 网关行是架子照网关的写法拼的，真的网关不在），页面打开就查到真的行，原因码都换成了话，没有「未收录」的标记
// （有的话说明对照表缺了真的会出现的码）；翻页、五类、点开真的被限流的与真的出站被拒的、出站行按 trace id 找。
import { expect, test, type APIRequestContext, type Page } from "@playwright/test";
import { apiPost, begin, control, expectClean, traffic, visit, waitContent, type Call } from "./support";

const TRACE = "9c1d0e4a8b2f4c6d9e7a1b3c5d7e9f01";

// 一批覆盖面尽量广的判定：入口——放行、被限流、被封禁、没有调用方；出站——放行、账户被停用、操作被停用、租户没授权、没有这个操作、环境不符、方法不对。
async function generate(request: APIRequestContext) {
  const out: Record<string, { status: number; reason: string; decision_id: string }> = {};
  const one = async (name: string, call: Call) => (out[name] = (await traffic(request, [call]))[0]);
  await one("ingress allow", { subject: "real-req-a", tenant: "t1", backend: "inventory", route: "inv-get" });
  const burst = await traffic(request, [{ subject: "real-req-b", tenant: "t1", backend: "orders", route: "orders-get", count: 8 }]);
  out["ingress limited"] = burst[burst.length - 1];
  expect((await apiPost(request, "/blocks", { pool: "ingress", kind: "subject", value: "real-req-blocked", reason: "real: requests fixture" })).status).toBe(200);
  await one("ingress blocked", { subject: "real-req-blocked", tenant: "t1", backend: "inventory", route: "inv-get" });
  await one("ingress no subject", { subject: "", tenant: "t1", backend: "inventory", route: "inv-get" });
  const blocks = (await request.get(`http://127.0.0.1:${process.env.REAL_PUBLIC_PORT}/ops/v1/blocks?pool=ingress`)).json();
  const id = (await blocks).blocks.find((b: any) => b.value === "real-req-blocked").id;
  expect((await apiPost(request, "/blocks/remove", { pool: "ingress", id, reason: "real: requests fixture done" })).status).toBe(200);

  const eg = { pool: "wanbexpress" };
  await one("egress allow", { ...eg, tenant: "t1", operation: "tracking.get", traceparent: `00-${TRACE}-00f067aa0ba902b7-01` });
  expect((await apiPost(request, "/revocations", { pool: "wanbexpress", account_id: "acct-2", revoked: true, reason: "real: requests fixture" })).status).toBe(200);
  await one("egress account revoked", { ...eg, tenant: "t2", operation: "tracking.get" });
  expect((await apiPost(request, "/revocations", { pool: "wanbexpress", account_id: "acct-2", revoked: false, reason: "real: requests fixture done" })).status).toBe(200);
  expect((await apiPost(request, "/operation-bans", { pool: "wanbexpress", operation_id: "order.cancel", banned: true, reason: "real: requests fixture" })).status).toBe(200);
  await one("egress operation banned", { ...eg, operation: "order.cancel" });
  expect((await apiPost(request, "/operation-bans", { pool: "wanbexpress", operation_id: "order.cancel", banned: false, reason: "real: requests fixture done" })).status).toBe(200);
  await one("egress tenant not granted", { ...eg, tenant: "t3", operation: "tracking.get" });
  await one("egress no operation", { ...eg, operation: "no.such.op", traceparent: `00-${TRACE}-11f067aa0ba902b7-01` }); // 同一个 trace id 的另一个请求
  await one("egress env mismatch", { ...eg, operation: "tracking.get", environment: "PROD" });
  await one("egress method", { ...eg, operation: "tracking.get", method: "DELETE" });
  // 入口里网关写的、限流服务不写的：没有匹配路由的 404（只有网关行）、令牌没过的 401（没有判定）、转给后端而后端出错的 502（放行判定加网关行）、
  // 只有判定行的两条（网关行没写进去；来问限流服务的不是网关）
  const now = new Date().toISOString();
  await control(request, "/logs", [
    { tag: "ingress.agentgateway", text: `${now}\tinfo\trequest listener=https http.method=GET http.status=404 http.path="/no/such/route" duration=1ms` },
    { tag: "ingress.agentgateway", text: `${now}\tinfo\trequest listener=https http.method=GET http.status=401 http.path="/no/token" duration=1ms` },
    { tag: "ingress.gateway-limiter", text: JSON.stringify({ time: now, level: "INFO", msg: "ingress limit", decision_id: "dec-real-502", status: 200, result: "ALLOW", reason: "WITHIN_LIMITS", backend: "inventory", route_id: "r", subject: "real-req-up", tenant: "t1" }) },
    { tag: "ingress.agentgateway", text: `${now}\tinfo\trequest listener=https http.method=PUT http.status=502 http.path="/real/upstream" duration=9ms tenant_ref="t1" subject_ref="real-req-up" limit_decision_id="dec-real-502"` },
    { tag: "ingress.gateway-limiter", text: JSON.stringify({ time: now, level: "INFO", msg: "ingress limit", decision_id: "dec-no-gateway-line", status: 403, result: "DENY", reason: "CALLER_BLOCKED", backend: "orders", route_id: "r", subject: "no-gateway-line", tenant: "t1" }) },
    { tag: "ingress.gateway-limiter", text: JSON.stringify({ time: now, level: "WARN", msg: "ingress limit refused", decision_id: "dec-workload", caller: "spiffe://idp.xyz/other", status: 401, result: "DENY", reason: "GATEWAY_WORKLOAD_UNAUTHENTICATED" }) },
  ]);
  return out;
}


const RAW_CODE = /\b[A-Z][A-Z0-9]{2,}(?:_[A-Z0-9]+)+\b|\b(?:ALLOW|DENY|INDETERMINATE)\b/g;
const MS = /\d[\d,]*\s*(毫秒|ms)/;

test.describe.configure({ mode: "serial" });
let judged: Awaited<ReturnType<typeof generate>>;

const rowsOf = (page: Page) => page.locator("table.requests tbody tr[data-row-index]");
const detailOf = (page: Page) => page.getByRole("complementary", { name: "请求详情" });
const stepTitles = (page: Page) => detailOf(page).locator(".step-title").allInnerTexts();
async function search(page: Page, q: string) {
  const box = page.getByLabel("搜索", { exact: true });
  await box.fill(q);
  await box.press("Enter");
  await expect(page).toHaveURL(new RegExp(`q=${encodeURIComponent(q).replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}`));
}

// 按编号搜、只有一条时页面自己就打开了它；再点一下会收起来
async function openFirst(page: Page) {
  const first = rowsOf(page).first().locator(".req-pick");
  await expect(first).toBeVisible();
  if ((await first.getAttribute("aria-pressed")) !== "true") await first.click();
}

test("the real judgements, all of them, are found by opening the page, in words: no 'not catalogued' mark, no raw code, in the rows or in the detail", async ({ page, context, request }) => {
  judged = await generate(request);
  console.log("real decisions: " + JSON.stringify(Object.fromEntries(Object.entries(judged).map(([k, v]) => [k, `${v.status} ${v.reason || "-"}`]))));
  const s = await begin(page, context);
  for (const pool of ["ingress", "wanbexpress"]) {
    await visit(s, `/requests?pool=${pool}&page_size=200`);
    await waitContent(page, "requests"); // 打开就查，没有点任何按钮
    const table = page.locator("table.requests");
    await expect(table).toBeVisible();
    const n = await rowsOf(page).count();
    expect(n, `${pool} rows`).toBeGreaterThanOrEqual(pool === "ingress" ? 14 : 7);
    const text = await table.innerText();
    expect(await table.getByText("未收录").count(), `${pool}: codes the table does not know`).toBe(0);
    expect(text.match(RAW_CODE) ?? [], `${pool}: raw codes shown as text`).toEqual([]);
    // 每一行点开：话里没有原样的码、没有「未收录」，除了「总共」没有别的毫秒数
    for (let i = 0; i < Math.min(n, 40); i++) {
      await page.locator(`[data-row-index="${i}"] .req-pick`).click();
      const d = detailOf(page);
      await expect(d.locator(".verdict")).toBeVisible();
      const detailText = await d.innerText();
      expect(detailText.match(RAW_CODE) ?? [], `${pool} row ${i}: raw codes in the detail`).toEqual([]);
      expect(await d.getByText("未收录").count(), `${pool} row ${i}`).toBe(0);
      const timed = await d.locator(".step").evaluateAll((els) => els.filter((e) => /\d[\d,]*\s*(毫秒|ms)/.test((e as HTMLElement).innerText)).map((e) => e.getAttribute("data-step")));
      expect(timed.every((k) => k === "total"), `${pool} row ${i}: ${timed}`).toBe(true);
      expect(detailText).not.toContain("令牌有效");
    }
    console.log(`${pool}: ${n} rows, marks: ${[...new Set((await table.innerText()).match(/\d{3} [^\n\t\d]+/g) ?? [])].join(" | ")}`);
  }
  await visit(s, "/requests?pool=ingress");
  await waitContent(page, "requests");
  await search(page, "real-req-b");
  // 八次判定，加上前面的用例里同一个名字留下的
  await expect.poll(async () => {
    const t = await rowsOf(page).allInnerTexts();
    return t.length >= 8 && t.every((x) => x.includes("real-req-b"));
  }).toBe(true);
  await expectClean(s);
});

test("the five classes, one click each, against the real rows: each row's mark agrees with its class and the classes add up to all", async ({ page, context }) => {
  const s = await begin(page, context);
  await visit(s, "/requests?pool=ingress&page_size=200");
  await waitContent(page, "requests");
  const all = await rowsOf(page).count();
  const label: Record<string, string> = { ok: "成功", blocked: "被拦下", upstream_error: "后端出错", unauthenticated: "令牌没过", other: "其它" };
  let total = 0;
  for (const [cls, name] of Object.entries(label)) {
    await page.getByRole("button", { name, exact: true }).click();
    await expect(page).toHaveURL(new RegExp(`class=${cls}`));
    await expect(page.getByRole("button", { name, exact: true })).toHaveAttribute("aria-pressed", "true");
    const rule: Record<string, RegExp> = {
      ok: /^[23]\d\d$/,
      upstream_error: /^5\d\d 后端出错$/,
      unauthenticated: /^40[13] 令牌没过$/,
      other: /^\d{3} (其它|没有网关的记录)$/,
      blocked: /^\d{3} (?!令牌没过|后端出错|其它|没有网关的记录)\S+$/,
    };
    const readMarks = () => rowsOf(page).evaluateAll((els) => els.map((e) => (e.querySelector(".badge") as HTMLElement).innerText.replace(/^\S\s*/, "").trim()));
    // 点下去之后列表换成这一类的行：等到每一行的标记都合这一类（换之前是上一类的行）
    await expect.poll(async () => {
      const m = await readMarks();
      return m.length > 0 && m.every((x) => rule[cls].test(x));
    }, { message: `every mark of class ${cls} agrees` }).toBe(true);
    const marks = await readMarks();
    expect(marks.length, `${cls} has rows in the real batch`).toBeGreaterThan(0);
    console.log(`class ${cls}: ${marks.length} rows, marks ${[...new Set(marks)].join(" | ")}`);
    total += marks.length;
  }
  expect(total).toBe(all);
  await expectClean(s);
});

test("paging against the real rows: older rows are added below, the same rows in the same order as one big page, and the end is said", async ({ page, context }) => {
  const s = await begin(page, context);
  const cells = (p: Page) => rowsOf(p).evaluateAll((els) => els.map((e) => (e as HTMLElement).innerText));
  await visit(s, "/requests?pool=ingress&page_size=200");
  await waitContent(page, "requests");
  const once = await cells(page);
  expect(once.length).toBeGreaterThan(8);
  await visit(s, "/requests?pool=ingress&page_size=4");
  await waitContent(page, "requests");
  await expect(rowsOf(page)).toHaveCount(4);
  // 一页一页往前翻，每一页接在一起就是一次查完的那一份
  const paged = await cells(page);
  const next = page.getByRole("button", { name: "下一页" });
  let clicks = 0;
  for (; clicks < 40; clicks++) {
    if ((await next.getAttribute("aria-disabled")) === "true") break;
    await next.click();
    const from = (clicks + 1) * 4 + 1;
    await expect(page.locator(".pager-text")).toContainText(`第 ${from}–${Math.min(from + 3, once.length)} 条`);
    paged.push(...(await cells(page)));
  }
  await expect(page.getByText("已经到这段时间的开头。")).toBeVisible();
  expect(clicks).toBe(Math.ceil(once.length / 4) - 1);
  expect(paged).toEqual(once);
  await expectClean(s);
});

test("a real rate-limited request: the words, the steps and the fields are the ones the real rows give", async ({ page, context }) => {
  const s = await begin(page, context);
  await visit(s, "/requests?pool=ingress");
  await waitContent(page, "requests");
  await search(page, judged["ingress limited"].decision_id);
  await expect(rowsOf(page)).toHaveCount(1);
  await expect(rowsOf(page).first()).toContainText("429 被限流");
  await openFirst(page);
  const d = detailOf(page);
  await expect(d.locator(".verdict")).toContainText(/^被限流：超过了额度规则「.+」的上限，限流服务拒绝了请求（429）。请求没有转给后端。$/);
  expect(await stepTitles(page)).toEqual(["网关收到请求", "限流检查：拒绝", "没有转给后端", "总共 3 毫秒"]);
  await expect(d.locator('[data-step="decision-0"]')).toContainText("超过额度，被限流（429）");
  await expect(d.locator(".fields")).toContainText("real-req-b");
  await expect(d.locator(".fields")).toContainText(judged["ingress limited"].decision_id);
  await d.getByText("原始记录（JSON）").click();
  await expect(d.locator("pre")).toContainText('"result": "DENY"');
  await expect(d.getByRole("button", { name: "封禁此调用方…" })).toBeVisible(); // 操作员
  await expect(d.getByRole("region", { name: "限流的规则" })).toContainText(/每(秒|分钟|小时| \d+ 秒)/); // 真的规则，写成话
  await expectClean(s);
});

test("a real request refused by gateway-authz: the words, the steps, account and operation; its trace id finds the same request and the other one that carried it", async ({ page, context }) => {
  const s = await begin(page, context);
  await visit(s, "/requests?pool=wanbexpress");
  await waitContent(page, "requests");
  await search(page, judged["egress account revoked"].decision_id);
  await expect(rowsOf(page)).toHaveCount(1);
  await openFirst(page);
  let d = detailOf(page);
  await expect(d.locator(".verdict")).toHaveText("出站被拒绝：账户已被停用。请求没有转给承运商。");
  expect(await stepTitles(page)).toEqual(["网关收到请求", "授权检查：拒绝", "没有转给承运商", "总共 7 毫秒"]);
  await expect(d.locator('[data-step="decision-0"]')).toContainText("账户已被停用");
  await expect(d.locator(".fields")).toContainText("acct-2");
  await expect(d.locator(".fields")).toContainText("tracking.get");
  await expect(d.getByRole("button", { name: /封禁此调用方/ })).toHaveCount(0);
  // 带 trace id 的：按 trace id 找，找得到它自己和另一个带着同一个 trace id 的请求
  await page.getByLabel("搜索", { exact: true }).fill("");
  await page.getByLabel("搜索", { exact: true }).press("Enter");
  await search(page, judged["egress allow"].decision_id);
  await expect(rowsOf(page)).toHaveCount(1);
  await openFirst(page);
  d = detailOf(page);
  await expect(d.locator(".fields")).toContainText(TRACE);
  await d.getByRole("button", { name: "按 trace id 找" }).click();
  await expect(page).toHaveURL(new RegExp(`q=${TRACE}`));
  await expect(rowsOf(page)).toHaveCount(2);
  const text = await page.locator("table.requests").innerText();
  expect(text).toContain("tracking.get");
  expect(text).toContain("no.such.op");
  await expectClean(s);
});

test("a request that matched no route has a gateway line and no decision; a decision whose gateway line is missing says so", async ({ page, context }) => {
  const s = await begin(page, context);
  await visit(s, "/requests?pool=ingress&page_size=200");
  await waitContent(page, "requests");
  const row404 = page.getByRole("row", { name: /\/no\/such\/route/ }).first();
  await expect(row404).toContainText("404 其它");
  await row404.locator(".req-pick").click();
  expect(await stepTitles(page)).toEqual(["网关收到请求", "有没有转给后端：不知道", "总共 1 毫秒"]);
  await search(page, "dec-no-gateway-line");
  await expect(rowsOf(page)).toHaveCount(1);
  await openFirst(page);
  expect(await stepTitles(page)).toEqual(["没有网关的记录", "限流检查：拒绝", "没有转给后端"]);
  await expect(detailOf(page).locator(".verdict")).toContainText("被封禁：");
  await search(page, "dec-workload");
  await expect(rowsOf(page)).toHaveCount(1);
  await expect(rowsOf(page).first()).toContainText("网关身份没过");
  await openFirst(page);
  await expect(detailOf(page).locator(".verdict")).toContainText("来问限流服务的不是网关");
  await search(page, "dec-real-502");
  await expect(rowsOf(page)).toHaveCount(1);
  await openFirst(page);
  await expect(detailOf(page).locator(".verdict")).toContainText("这是写操作（PUT），结果未知");
  expect(await detailOf(page).locator(".step-title").allInnerTexts()).toEqual(["网关收到请求", "限流检查：放行", "已转给后端", "总共 9 毫秒"]);
  await expect(page.locator("table.requests").getByText("未收录")).toHaveCount(0);
  await expectClean(s);
});

test("the old audit bookmark finds a real gateway-authz decision by its id on the egress pool", async ({ page, context }) => {
  const s = await begin(page, context);
  const denied = judged["egress tenant not granted"];
  await page.goto("about:blank");
  await page.goto(`/ops/#/audit?decision_id=${denied.decision_id}&outcome=DENY`);
  await expect(page).toHaveURL(/#\/requests\?.*pool=wanbexpress/);
  await expect(page).toHaveURL(/class=blocked/);
  await expect(rowsOf(page)).toHaveCount(1);
  await openFirst(page);
  await expect(detailOf(page).locator(".verdict")).toHaveText("出站被拒绝：这个租户没有被授权。请求没有转给承运商。");
  await expectClean(s);
});
