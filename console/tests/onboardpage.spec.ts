// 给客户的说明，网页版（docs/adr/ADR-0042.md）：读应用的接口文档、和网关放行的对上、写成一个不带脚本的网页。
import fs from "node:fs";
import { expect, test, type Page } from "@playwright/test";
import type { SnapshotApp, SnapshotRoute } from "../src/api";
import { matchRoutes, naming, readOpenApi, type ApiDoc } from "../src/pages/onboard/openapi";
import { handoutPage, sitePage } from "../src/pages/onboard/page";
import type { Draft } from "../src/pages/onboard/text";
import { lowContrastText, noHorizontalOverflow, posts, settled, start, unnamedControls, visit } from "./helpers";

const app = (key: string): SnapshotApp => ({ app: key, hostname: `${key}.example`, issuer: "https://gk.idp.test", audiences: [`${key}-api`], json_errors: true });
const route = (key: string, method: string, path: string, path_match: SnapshotRoute["path_match"] = "exact"): SnapshotRoute => ({ name: `${key}-${method}-${path}`, method, path, path_match, backend: "b:1", timeout: "9s", app: key });
const draft = (over: Partial<Draft> = {}): Draft => ({ name: "Acme 订单同步", tenant: "49f4-t", apps: [app("orders")], base: "https://api.example.com", token: "https://gk.idp.test/oauth2/token", admin: "https://gk-admin.idp.test", ...over });

const SPEC = {
  openapi: "3.1.0",
  info: { title: "订单接口", version: "2.3" },
  servers: [{ url: "https://internal.example/orders" }],
  paths: {
    "/v1/orders": {
      get: { summary: "列出订单", parameters: [{ $ref: "#/components/parameters/Page" }, { name: "Authorization", in: "header", schema: { type: "string" } }], responses: { 200: { description: "一页订单", content: { "application/json": { schema: { type: "array", items: { $ref: "#/components/schemas/Order" } } } } } } },
      post: {
        summary: "建一个订单",
        description: "同一个 Idempotency-Key 只建一次。",
        parameters: [{ name: "Idempotency-Key", in: "header", required: true, schema: { type: "string", maxLength: 64 } }],
        requestBody: { content: { "application/json": { example: { sku: "it's" }, schema: { allOf: [{ $ref: "#/components/schemas/Order" }, { type: "object", required: ["sku"], properties: { sku: { type: "string", description: "<img src=x onerror=alert(1)>" } } }] } } } },
        responses: { 201: { description: "建好了" }, default: { description: "出错" } },
      },
    },
    "/v1/orders/{orderId}": { parameters: [{ name: "orderId", in: "path", required: true, schema: { type: "string", format: "uuid" } }], get: { summary: "看一个订单", responses: {} }, delete: { summary: "删掉订单", responses: {} } },
    "/internal/reset": { post: { responses: {} } },
  },
  components: {
    parameters: { Page: { name: "page", in: "query", required: true, description: "第几页", schema: { type: "integer" } } },
    schemas: { Order: { type: "object", required: ["id"], properties: { id: { type: "string", format: "uuid" }, state: { enum: ["new", "paid"], description: "到哪一步" }, lines: { type: "array", items: { type: "object", properties: { qty: { type: "integer" } } } }, parent: { $ref: "#/components/schemas/Order" } } } },
  },
};
const doc = () => readOpenApi(JSON.stringify(SPEC)) as ApiDoc;
const ROUTES = [route("orders", "GET", "/v1/orders"), route("orders", "POST", "/v1/orders"), route("orders", "GET", "/v1/orders/"), route("orders", "GET", "/v1/orders/{*}", "template"), route("orders", "GET", "/v1/labels/{*}", "template"), route("billing", "POST", "/internal/reset")];

test("a file that is not an OpenAPI 3 JSON is refused in words", () => {
  expect(readOpenApi("openapi: 3.0.0")).toContain("不是 JSON");
  expect(readOpenApi("[]")).toContain("不是 OpenAPI 3");
  expect(readOpenApi('{"swagger":"2.0","paths":{}}')).toContain("不是 OpenAPI 3");
  expect(readOpenApi('{"openapi":"3.0.3","paths":{}}')).toContain("一个接口也没有");
  // 坏的引用、指到外面的引用、写错的地址：不崩，当作没写
  const odd = readOpenApi(JSON.stringify({ openapi: "3.0.0", servers: [{ url: "http://[" }], paths: { "/a": { get: { parameters: [{ $ref: "#/nope/x" }, null], requestBody: { $ref: "https://evil.example/x" }, responses: null } } } })) as ApiDoc;
  expect(odd.operations).toHaveLength(1);
  expect(odd.operations[0].params).toEqual([]);
});

test("parameters, fields and answers, through references, allOf and a structure that contains itself", () => {
  const [list, create, one] = doc().operations;
  expect(list.params).toEqual([{ name: "page", where: "查询", required: true, type: "integer", note: "第几页" }]); // 令牌的头不再写一遍
  expect(list.answers[0].fields.slice(0, 4).map((f) => [f.name, f.type, f.required])).toEqual([["[].id", "string (uuid)", true], ["[].state", "string", false], ["[].lines", "object[]", false], ["[].lines[].qty", "integer", false]]);
  expect(list.answers[0].fields[1].note).toBe("到哪一步；可以是 new、paid");
  // 自己套自己的只写一遍，说明里面是一样的
  expect(list.answers[0].fields.slice(4)).toEqual([{ name: "[].parent", where: "", required: false, type: "object", note: "里面的字段与外层相同" }]);
  expect(create.body.map((f) => (f.required ? `${f.name}*` : f.name))).toEqual(["id*", "state", "lines", "lines[].qty", "parent", "sku*"]);
  expect(create.params[0].note).toBe("最长 64");
  expect(create.answers.map((a) => a.status)).toEqual(["201", "其余"]);
  expect(one.params[0]).toMatchObject({ name: "orderId", where: "路径", required: true });
});

test("only what the gateway lets through; what the file does not mention is still listed", () => {
  const m = matchRoutes(doc(), ROUTES, "orders");
  expect(m.shown.map((o) => `${o.method} ${o.path}`)).toEqual(["GET /v1/orders", "POST /v1/orders", "GET /v1/orders/{orderId}"]);
  expect(m.closed).toBe(2); // 删订单和内部的那个
  expect(m.bare.map((r) => r.path)).toEqual(["/v1/labels/{*}"]);
  // 方法不写是都行；以它开头的
  const wide = matchRoutes(doc(), [route("orders", "", "/v1", "prefix")], "orders");
  expect(wide.shown).toHaveLength(4);
  // 前缀按整段算
  expect(matchRoutes(doc(), [route("orders", "", "/v", "prefix")], "orders").shown).toHaveLength(0);
  expect(matchRoutes(null, ROUTES, "orders").bare).toHaveLength(5);
});

test("the page has no script and runs nothing from the file, reaches no address, and holds no secret or admin address", async ({ page }) => {
  const html = handoutPage(draft({ name: `<script>alert(1)</script>` }), ROUTES, [], { orders: doc() });
  expect(html).not.toMatch(/<script|<img|<link|<iframe| on[a-z]+=(?!alert)/i);
  expect(html).toContain("&lt;img src=x onerror=alert(1)&gt;");
  expect(html).not.toContain("gk-admin.idp.test");
  expect(html).not.toMatch(/ADMIN_API_KEY|\/root\//);
  expect(html).not.toContain("删掉订单");
  const asked: string[] = [];
  page.on("request", (r) => asked.push(r.url()));
  page.on("dialog", (d) => asked.push(d.message()));
  await page.setContent(html);
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("<script>alert(1)</script>：接口接入说明");
  expect(asked).toEqual([]);
});

test("the version for the web site names no customer, and gives only the limits that are everybody's", () => {
  const rules = [
    { id: "shared", key_dimensions: ["subject"], max_requests: 600, window_seconds: 60, burst: 100 },
    { id: "acme", key_dimensions: ["subject"], max_requests: 31, window_seconds: 60, burst: 10, match: { tenant: "t-acme" }, replaces: ["shared"] },
    { id: "one", key_dimensions: ["subject"], max_requests: 7, window_seconds: 60, match: { subject: "c-1" } },
  ];
  const { apps, base, token } = draft();
  const html = sitePage({ apps, base, token }, ROUTES, rules, { orders: doc() });
  expect(html).toContain("<title>接口文档</title>");
  expect(html).toContain("每分钟 600 次");
  expect(html).not.toMatch(/t-acme|c-1|每分钟 31 次|每分钟 7 次|〈/);
  expect(html).toContain("另外约定过限额的，以约定的为准。");
  expect(handoutPage(draft(), ROUTES, rules)).not.toContain("另外约定过");
});

test("a request header the gateway drops is not told to the customer", () => {
  const spec = structuredClone(SPEC) as any;
  spec.paths["/v1/orders"].get.parameters.push(...["X-Tenant-ID", "X-Request-ID", "X-Trace"].map((name) => ({ name, in: "header", description: "Ends with a stop.", schema: { type: "string", maxLength: 9 } })));
  const docs = { orders: readOpenApi(JSON.stringify(spec)) as ApiDoc };
  const known = { ...app("orders"), forwarded_headers: ["accept", "content-type", "idempotency-key", "traceparent", "x-request-id", "x-trace"] };
  const html = handoutPage(draft({ apps: [known] }), ROUTES, [], docs);
  expect(html).not.toMatch(/X-Tenant-ID|X-Request-ID/);
  expect(html).toContain("X-Trace");
  expect(html).toContain("Ends with a stop；最长 9");
  expect(html).toContain("只有这些请求头会转给应用：accept、content-type、idempotency-key、traceparent、x-trace。");
  // 名单读不出：照文档写，也不说只有哪些
  const blind = handoutPage(draft(), ROUTES, [], docs);
  expect(blind).toContain("X-Tenant-ID");
  expect(blind).not.toContain("会转给应用");
});

test("many interfaces are put under the groups the file gives them, folded in the contents", async ({ page }) => {
  const paths = Object.fromEntries(Array.from({ length: 14 }, (_, i) => [`/v1/t${i}`, { get: { summary: `第 ${i} 个`, tags: i === 0 ? [] : [i % 2 ? "订单" : "运单"], responses: {} } }]));
  const many = readOpenApi(JSON.stringify({ openapi: "3.0.3", paths })) as ApiDoc;
  await look(page, handoutPage(draft(), [route("orders", "GET", "/v1", "prefix")], [], { orders: many }));
  await expect(page.locator("nav summary")).toHaveText(["订单（7）", "运单（6）", "其他（1）"]);
  await expect(page.getByRole("heading", { level: 4 })).toHaveText(["订单", "运单", "其他"]);
  await expect(page.getByRole("heading", { level: 5 })).toHaveCount(14);
  await expect(page.getByRole("link", { name: "第 1 个", exact: true })).toBeHidden();
  await page.locator("nav summary").first().focus();
  await page.keyboard.press("Enter");
  await page.getByRole("link", { name: "第 1 个", exact: true }).click();
  await expect(page.getByRole("heading", { name: "GET /orders/v1/t1", exact: true })).toBeInViewport();
});

test("an inside address in the file's words is found", () => {
  const with_ = (description: string) => naming((readOpenApi(JSON.stringify({ openapi: "3.1.0", paths: { "/a": { get: { description, responses: {} } } } })) as ApiDoc).operations).length;
  for (const s of ["curl http://localhost:8000/a", "见 10.0.3.4", "192.168.1.9:80", "http://shop.internal/x"]) expect(with_(s), s).toBe(1);
  for (const s of ["版本 10.2", "https://api.example.com/a", "172.40.1.1", "internal use"]) expect(with_(s), s).toBe(0);
});

async function look(page: Page, html: string) {
  await page.setContent(html);
  await noHorizontalOverflow(page);
  expect(await lowContrastText(page)).toEqual([]);
  expect(await unnamedControls(page)).toEqual([]);
  // 目录里每一条都有去处，编号不重
  const broken = await page.evaluate(() => {
    const ids = Array.from(document.querySelectorAll("[id]")).map((x) => x.id);
    const dead = Array.from(document.querySelectorAll("nav a")).filter((a) => !document.getElementById(a.getAttribute("href")!.slice(1)));
    return [...ids.filter((x, i) => ids.indexOf(x) !== i), ...dead.map((a) => a.textContent)];
  });
  expect(broken).toEqual([]);
}
for (const [width, scheme] of [[390, "light"], [1440, "dark"]] as const)
  test(`the page reads well at ${width}, ${scheme}`, async ({ page }) => {
    await page.setViewportSize({ width, height: 1000 });
    await page.emulateMedia({ colorScheme: scheme });
    await look(page, handoutPage(draft({ apps: [app("orders"), app("billing")] }), ROUTES, [], { orders: doc() }));
    await expect(page.locator(".op h4")).toHaveCount(3);
    await expect(page.getByRole("region", { name: "GET /orders/v1/orders 的例子" })).toContainText("'https://api.example.com/orders/v1/orders?page={page}'");
    await expect(page.getByRole("region", { name: "POST /orders/v1/orders 的例子" })).toContainText("-H 'Idempotency-Key: {Idempotency-Key}'");
    await expect(page.getByRole("region", { name: "billing 的接口" })).toContainText("/billing/internal/reset");
    if (process.env.SHOTS) await page.screenshot({ path: `test-results/look/handout-${width}.png`, fullPage: true });
  });

test("on the page: pick the file, see how much of it matches, download; a wrong file is said and not used", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/callers/onboard?pool=ingress");
  await settled(page);
  await page.getByLabel("客户系统的名字").fill("Acme 订单同步");
  await page.getByLabel("租户编号").fill("myshop-0193");
  await page.getByRole("checkbox", { name: /^orders/ }).check();
  await page.getByLabel("对外的地址").fill("https://api.example.com/");
  const picker = page.getByLabel("orders", { exact: true });
  await expect(picker).toHaveAccessibleDescription("");
  await picker.setInputFiles({ name: "a.json", mimeType: "application/json", buffer: Buffer.from("not json") });
  await expect(picker).toHaveAttribute("aria-invalid", "true");
  await expect(picker).toHaveAccessibleDescription(/没有用上：不是 JSON/);
  await picker.setInputFiles({ name: "b.json", mimeType: "application/json", buffer: Buffer.from(JSON.stringify(SPEC)) });
  await expect(picker).toHaveAccessibleDescription(/写上 3 个接口。文件里另有 2 个网关没有放行，不写。/);
  const [file] = await Promise.all([page.waitForEvent("download"), page.getByRole("button", { name: "下载网页版" }).click()]);
  expect(file.suggestedFilename()).toBe("acme-接入说明.html");
  const html = fs.readFileSync((await file.path())!, "utf8");
  expect(html).toContain("列出订单");
  expect(html).toContain("每分钟 30 次");
  expect(await posts(s)).toEqual([]);
  const [site] = await Promise.all([page.waitForEvent("download"), page.getByRole("button", { name: "下载文档站网页" }).click()]);
  expect(site.suggestedFilename()).toBe("index.html");
  expect(fs.readFileSync((await site.path())!, "utf8")).not.toMatch(/Acme|myshop-0193|每分钟 30 次/);
  // 没有接口文档的：照样有，只是没有参数
  await page.getByRole("checkbox", { name: /^orders/ }).uncheck();
  await page.getByRole("checkbox", { name: /^shipment/ }).check();
  await expect(page.getByLabel("orders", { exact: true })).toHaveCount(0);
  const [bare] = await Promise.all([page.waitForEvent("download"), page.getByRole("button", { name: "下载网页版" }).click()]);
  expect(fs.readFileSync((await bare.path())!, "utf8")).toContain("/shipment/");
});
