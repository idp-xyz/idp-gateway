// 页面上不出现内部的叫法：代码、契约和运维文档里的词（看守、对账、桶、判定编号、各种「口」……）读页面的人不认识，页面各有一个平常的说法。
// 两道：源码里会显示出来的字（字符串、模板、JSX 文字、对照表），和真的渲染出来的页面（文字、title、aria-label、占位）。注释里可以用原来的叫法。
import fs from "node:fs";
import path from "node:path";
import { expect, test, type Page } from "@playwright/test";
import ts from "typescript";
import { PAGES, settled, start, visit, waitContent, type Scenario } from "./helpers";

// 内部的叫法 → 页面上的说法
const INSTEAD: Record<string, string> = {
  看守: "守护程序", 照看: "配套服务", 看一眼: "检查一次", 没看成: "检查没成功",
  对账: "核对", 桶: "正在分别计数的有 N 个", 判定: "准入检查（限流检查、授权检查）", 网关行: "网关的记录",
  存活标记: "运行记录", 落盘: "写进日志文件", 意图: "发布请求", 上游: "后端", 下游: "对方的服务",
  读口: "控制台没有接上…", 操作员口: "控制台没有接上…", 管理口: "控制台没有接上…", 停用口: "停用功能", 状态口: "控制台没有接上…", 对应的口: "对应的服务", 授权口: "授权服务", 回读: "读网关实际在跑的配置",
  停下: "被拦下", 离限额: "额度用量",
};
const BANNED = new RegExp(Object.keys(INSTEAD).join("|"), "g");
// 替身数据里由人填的字（调用方的名字、封禁的理由），不是页面写的
const TYPED = [/Acme 物流对账/g, /下游超时那次/g];
const found = (text: string) => [...new Set(TYPED.reduce((t, re) => t.replace(re, ""), text).match(BANNED) ?? [])].map((w) => `「${w}」应写成：${INSTEAD[w]}`);

test("canary: the check sees a banned word, and leaves what people typed alone", () => {
  expect(found("ingress 的看守读不到")).toEqual(["「看守」应写成：守护程序"]);
  expect(found("Acme 物流对账")).toEqual([]);
});

test("no string the console can show uses an internal word", () => {
  const walk = (d: string): string[] => fs.readdirSync(d, { withFileTypes: true }).flatMap((e) => (e.isDirectory() ? walk(path.join(d, e.name)) : [path.join(d, e.name)]));
  const bad: string[] = [];
  let seen = 0;
  for (const f of walk("src").filter((x) => /\.(tsx?|json|md)$/.test(x))) {
    const text = fs.readFileSync(f, "utf8");
    if (f.endsWith(".json") || f.endsWith(".md")) {
      text.split("\n").forEach((l, i) => found(l).forEach((w) => bad.push(`${f}:${i + 1} ${w}`)));
      continue;
    }
    const src = ts.createSourceFile(f, text, ts.ScriptTarget.Latest, true, f.endsWith("x") ? ts.ScriptKind.TSX : ts.ScriptKind.TS);
    const look = (n: ts.Node) => {
      if (ts.isStringLiteralLike(n) || ts.isTemplateHead(n) || ts.isTemplateMiddleOrTemplateTail(n) || ts.isJsxText(n)) {
        seen++;
        found(n.text).forEach((w) => bad.push(`${f}:${src.getLineAndCharacterOfPosition(n.getStart()).line + 1} ${w}`));
      }
      ts.forEachChild(n, look);
    };
    look(src);
  }
  expect(seen).toBeGreaterThan(1000);
  expect(bad).toEqual([]);
});

// 看得见的、鼠标停上去的、读屏念的，连同折起来的
const shown = (page: Page) =>
  page.evaluate(() => {
    document.querySelectorAll("details").forEach((d) => (d.open = true));
    const attrs = Array.from(document.querySelectorAll("[title], [aria-label], [placeholder]")).flatMap((e) => ["title", "aria-label", "placeholder"].map((a) => e.getAttribute(a) ?? ""));
    const svg = Array.from(document.querySelectorAll("svg title")).map((e) => e.textContent ?? "");
    return [document.title, document.body.innerText, ...attrs, ...svg].join("\n");
  });

// 平常的页之外，再看几处要选中东西才有的
const MORE = [
  { id: "overview", hash: "/overview?view=table" },
  { id: "overview", hash: "/overview?sel=gate:ingress" },
  { id: "overview", hash: "/overview?sel=layer:gate" },
  { id: "overview", hash: "/overview?sel=pool:wanbexpress" },
  { id: "callers", hash: "/callers?pool=ingress&caller=load-test-client" },
  { id: "callers", hash: "/callers?pool=wanbexpress" },
  { id: "pool", hash: "/pool?pool=wanbexpress" },
  { id: "pool", hash: "/pool?pool=sfintl" },
] as const;
const SCENARIOS: Scenario[] = ["normal", "viewer", "empty", "allAttention", "backendErrors", "keeperStale", "poolDown", "limiterDown", "usageDown", "statsDown", "statsNone", "historyDown", "noHistoryPort", "historyMismatch", "rollbackOff", "fabricDown", "callersUnreadable"];
for (const scenario of SCENARIOS) {
  test(`no page shows an internal word: ${scenario}`, async ({ page, context }) => {
    test.setTimeout(90_000);
    const s = await start(page, context, scenario);
    await page.setViewportSize({ width: 1440, height: 900 });
    const bad: string[] = [];
    for (const p of [...PAGES, ...MORE]) {
      await visit(s, p.hash);
      // 图上选中了东西时右边是它的详情，不是「需要处理」
      if (p.hash.includes("sel=")) {
        await expect(page.getByRole("complementary", { name: "详情" })).toBeVisible();
        await settled(page);
        await page.waitForLoadState("networkidle");
      } else if (p.id === "callers" && /^stats(Down|None)$/.test(scenario)) await expect(page.getByText("没有数据：")).toBeVisible();
      else await waitContent(page, p.id);
      bad.push(...found(await shown(page)).map((w) => `${p.hash} ${w}`));
    }
    expect(bad).toEqual([]);
  });
}

test("no request detail shows an internal word: every row of both kinds of pool", async ({ page, context }) => {
  test.setTimeout(90_000);
  const s = await start(page, context, "normal");
  await page.setViewportSize({ width: 1440, height: 900 });
  const bad: string[] = [];
  for (const pool of ["ingress", "wanbexpress"]) {
    await visit(s, `/requests?pool=${pool}&range=24h`);
    await waitContent(page, "requests");
    const rows = page.locator("table.requests .req-pick");
    expect(await rows.count()).toBeGreaterThan(3);
    for (let i = 0; i < (await rows.count()); i++) {
      await rows.nth(i).click();
      await expect(rows.nth(i)).toHaveAttribute("aria-pressed", "true");
      bad.push(...found(await shown(page)).map((w) => `${pool} row ${i} ${w}`));
    }
  }
  expect(bad).toEqual([]);
});
