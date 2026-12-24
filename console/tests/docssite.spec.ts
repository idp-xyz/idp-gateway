// 文档站网页有两个写法：控制台「下载文档站网页」（page.ts）和装机包里自动更新的程序（deploy/install/install/docs_site.py，ADR-0044）。
// 同一份样例，两边都要写出同一个文件，一个字节也不差；另一半在 tests/contracts/test_docs_site.py。
// 改了网页的样子：把这里写出的内容存成 tests/contracts/docs_site/page.html，再让 docs_site.py 跟上。
import fs from "node:fs";
import path from "node:path";
import { expect, test } from "@playwright/test";
import { readOpenApi, type ApiDoc } from "../src/pages/onboard/openapi";
import { sitePage } from "../src/pages/onboard/page";

const at = (name: string) => path.join(import.meta.dirname, "../../tests/contracts/docs_site", name);
const BASE = "https://api.idp.test";

test("the page the console writes is byte for byte the one docs_site.py writes", () => {
  const source = JSON.parse(fs.readFileSync(at("source.json"), "utf8"));
  // 自动更新会把本机地址换成对外的地址，控制台里是人自己看；这里先换好再比
  const text = fs.readFileSync(at("openapi.json"), "utf8").replace(/http:\/\/localhost:8000/g, `${BASE}/orders`);
  const page = sitePage({ apps: source.apps, base: BASE, token: "https://gk.idp.test/oauth2/token" }, source.routes, source.rules, { orders: readOpenApi(text) as ApiDoc }, new Date(2026, 11, 24));
  expect(page).toBe(fs.readFileSync(at("page.html"), "utf8"));
});
