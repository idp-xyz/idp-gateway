// 「接入客户」写出来的命令和说明（src/pages/onboard/text.ts）。纯函数，不开浏览器。
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import { expect, test } from "@playwright/test";
import type { LimitRule, SnapshotApp, SnapshotRoute } from "../src/api";
import { ERROR_CODES, cleanUrl, createCommand, endpointsOf, exampleRoute, handout, limitForCustomer, limitsFor, shellQuote, slugOf, type Draft } from "../src/pages/onboard/text";

const app = (key: string, json = true): SnapshotApp => ({ app: key, hostname: `${key}.example`, issuer: "https://gk.idp.test", audiences: [`${key}-api`], json_errors: json });
const route = (key: string, method: string, path: string, path_match: SnapshotRoute["path_match"] = "exact"): SnapshotRoute => ({ name: `${key}-${method}-${path}`, method, path, path_match, backend: "b:1", timeout: "9s", app: key });
const draft = (over: Partial<Draft> = {}): Draft => ({ name: "Acme 订单同步", tenant: "49f4-t", apps: [app("orders")], base: "https://api.example.com", token: "https://gk.idp.test/oauth2/token", admin: "https://gk.idp.test", ...over });

test("whatever is typed reaches the script as one argument, and nothing of it runs", () => {
  // 只用 echo：转义要是写错了，这里也只是多打几个字，不会动任何东西
  const nasty = `it's $(echo ran) "q" \`echo ran\` ; echo ran ~ \\`;
  const command = createCommand(draft({ name: nasty, tenant: "a b", apps: [app("orders"), app("shipment")] }));
  const line = command.split("\n").slice(1, -1).join("\n").replace("python3 gk/onboard_client.py", "printf '%s\\n'");
  const args = execFileSync("bash", ["-c", line], { encoding: "utf8" }).trimEnd().split("\n");
  expect(args).toEqual(["create", "--admin-url", "https://gk.idp.test", "--token-url", "https://gk.idp.test/oauth2/token", "--tenant-id", "a b", "--name", nasty, "--audience", "orders-api", "--audience", "shipment-api", "--out", "/root/idp-gateway-client-it-s-echo-ran-q-echo-ran-echo-ran.json"]);
  expect(shellQuote("")).toBe("''");
});

test("the command uses only options the script has, and the key never goes on the command line", () => {
  const script = fs.readFileSync("../deploy/install/gk/onboard_client.py", "utf8");
  const command = createCommand(draft());
  for (const option of command.match(/--[a-z-]+/g) ?? []) expect(script).toContain(`'${option}'`);
  expect(command.startsWith("read -rs ADMIN_API_KEY && export ADMIN_API_KEY\n")).toBe(true);
  expect(command.endsWith("\nunset ADMIN_API_KEY")).toBe(true);
});

test("addresses: whole, https, nothing after the path", () => {
  expect(cleanUrl(" https://api.example.com/ ")).toBe("https://api.example.com");
  expect(cleanUrl("https://gk.example.com/oauth2/token")).toBe("https://gk.example.com/oauth2/token");
  for (const bad of ["", "api.example.com", "http://api.example.com", "https://u:p@api.example.com", "https://api.example.com/?a=1", "https://api.example.com/#x", "javascript:alert(1)"]) expect(cleanUrl(bad), bad).toBeNull();
  expect(slugOf("Acme 订单同步 v2")).toBe("acme-v2");
  expect(slugOf("订单同步")).toBe("client");
});

test("the limits that will apply to the customer, in the customer's words", () => {
  const rules: LimitRule[] = [
    { id: "shared", key_dimensions: ["subject"], max_requests: 600, window_seconds: 60, burst: 100 },
    { id: "per-app", key_dimensions: ["backend"], max_requests: 100, window_seconds: 1 },
    { id: "someone", key_dimensions: ["subject"], max_requests: 5, window_seconds: 1, match: { subject: "other" } },
    { id: "their-tenant", key_dimensions: ["subject", "backend"], max_requests: 30, window_seconds: 60, burst: 10, match: { tenant: "t1" }, replaces: ["shared"] },
    { id: "billing-only", key_dimensions: ["route"], max_requests: 2, window_seconds: 1, match: { backend: "billing" }, replaces: ["per-app"] },
  ];
  const ids = (tenant: string, apps: string[]) => limitsFor(rules, tenant, apps).map((r) => r.id);
  expect(ids("t2", ["orders"])).toEqual(["shared", "per-app"]);
  expect(ids("t1", ["orders"])).toEqual(["per-app", "their-tenant"]);
  expect(ids("t2", ["billing"])).toEqual(["shared", "billing-only"]);
  // 别的应用上，被取代的那条还在
  expect(ids("t2", ["billing", "orders"])).toEqual(["shared", "per-app", "billing-only"]);
  expect(limitForCustomer(rules[0])).toBe("你们这个客户端：每分钟 600 次，最多连发 100 次");
  expect(limitForCustomer(rules[1])).toBe("所有调用方合计（不只你们），每个应用：每秒 100 次，最多连发 100 次");
  expect(limitForCustomer(rules[3])).toBe("你们这个客户端，每个应用：每分钟 30 次，最多连发 10 次");
  expect(limitForCustomer(rules[4])).toBe("应用 billing：所有调用方合计（不只你们），每个接口：每秒 2 次，最多连发 2 次");
});

test("the endpoints are the chosen applications' own, under the public prefix", () => {
  const routes = [route("orders", "POST", "/v1/orders"), route("orders", "GET", "/v1/orders"), route("orders", "GET", "/v1/orders/{*}", "template"), route("billing", "GET", "/v1/bills"), route("orders", "GET", "/files", "prefix"), { ...route("x", "GET", "/hidden"), app: undefined }];
  expect(endpointsOf(routes, ["orders"])).toEqual([
    { methods: "GET", path: "/orders/files（以它开头的都可以）" },
    { methods: "GET, POST", path: "/orders/v1/orders" },
    { methods: "GET", path: "/orders/v1/orders/{…}" },
  ]);
  expect(exampleRoute(routes, "orders")?.path).toBe("/v1/orders");
  expect(exampleRoute([route("orders", "POST", "/v1/orders")], "orders")?.method).toBe("POST");
});

test("the hand-out says what the pool really does, and holds no secret", () => {
  const routes = [route("orders", "GET", "/v1/orders"), route("orders", "GET", "/v1/orders/{*}", "template")];
  const json = handout(draft(), routes, []);
  expect(json).toContain("-d audience=orders-api");
  expect(json).toContain("'https://api.example.com/orders/v1/orders'");
  expect(json).toContain("X-Request-Id");
  for (const e of ERROR_CODES) expect(json).toContain(e.code);
  // 没开统一报错的池：没有 code，也不许诺请求编号
  const plain = handout(draft({ apps: [app("orders", false)] }), routes, []);
  expect(plain).not.toContain("X-Request-Id");
  expect(plain).not.toContain("token_missing");
  expect(plain).toContain("401");
  // 一个应用也没选（刚打开页面）：写占位，不崩
  expect(handout(draft({ apps: [] }), routes, null)).toContain("〈还没有选应用〉");
  // Gatekeeper 的管理地址和凭证文件的位置不给客户
  for (const text of [json, plain]) expect(text).not.toMatch(/ADMIN_API_KEY|\/root\/|onboard_client/);
});

test("the error codes are the ones the pool sends", () => {
  const src = fs.readFileSync("../deploy/install/install/ingress-errors.js", "utf8");
  const block = /const CODES = \{([\s\S]*?)\n\};/.exec(src)![1];
  const sent = [...block.matchAll(/^ {2}([a-z_]+):/gm)].map((m) => m[1]);
  expect(sent.length).toBeGreaterThan(10);
  expect(ERROR_CODES.map((e) => e.code).sort()).toEqual(sent.sort());
});
