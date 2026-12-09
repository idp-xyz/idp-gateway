// 替身后端发的 CSP 与 gateway-console 的逐字相同；并且这个 CSP 真的拦内联样式和内联脚本（拦不住就等于测试看不见违例）。
import fs from "node:fs";
import { expect, test } from "@playwright/test";
import { start, visit, waitContent } from "./helpers";

const go = (f: string) => fs.readFileSync(`../cmd/gateway-console/${f}`, "utf8");
const stub = fs.readFileSync("tests/stub/server.mjs", "utf8");
const grab = (src: string, re: RegExp) => {
  const m = re.exec(src);
  if (!m) throw new Error(`not found: ${re}`);
  return m[1];
};

test("the stub sends the same page CSP as cmd/gateway-console/static.go", () => {
  expect(grab(stub, /const PAGE_CSP = "([^"]+)"/)).toBe(grab(go("static.go"), /Set\("Content-Security-Policy", "([^"]+)"\)/));
});

test("the stub sends the same API CSP as cmd/gateway-console/server.go", () => {
  expect(grab(stub, /const API_CSP = "([^"]+)"/)).toBe(grab(go("server.go"), /Set\("Content-Security-Policy", "([^"]+)"\)/));
});

test("the page is served with that header, the API too, and only the four static types", async ({ page, context, request }) => {
  const s = await start(page, context, "normal");
  const r = await page.request.get("/ops/");
  expect(r.headers()["content-security-policy"]).toBe(grab(stub, /const PAGE_CSP = "([^"]+)"/));
  const api = await page.request.get("/ops/v1/me");
  expect(api.headers()["content-security-policy"]).toBe("default-src 'none'; frame-ancestors 'none'");
  expect((await request.get("/ops/assets/anything.map")).status()).toBe(404);
  expect((await request.get("/ops/favicon.png")).status()).toBe(404);
  void s;
});

test("canary: an inline style and an inline script are blocked and reported", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/overview");
  await waitContent(page, "overview");
  await page.evaluate(() => {
    document.body.setAttribute("style", "color: red");
    const el = document.createElement("script");
    el.textContent = "window.__ran = true";
    document.body.appendChild(el);
  });
  const csp = await page.evaluate(() => (window as unknown as { __csp: string[] }).__csp);
  expect(csp.some((v) => v.startsWith("style-src"))).toBe(true);
  expect(csp.some((v) => v.startsWith("script-src"))).toBe(true);
  expect(await page.evaluate(() => (window as unknown as { __ran?: boolean }).__ran)).toBeUndefined();
});

test("the built page has no inline style and no inline script", async ({ page }) => {
  const html = await (await page.request.get("/ops/")).text();
  expect(html).not.toMatch(/<style|\sstyle=|<script(?![^>]*\ssrc=)/);
});
