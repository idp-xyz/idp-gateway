// 帮助（ADR-0043 决定 6）：文章指得到、写的界面文字真有、每页和每个原因代码有去处；帮助页、面板、名词解释的键盘与可读性。
import fs from "node:fs";
import path from "node:path";
import { expect, test, type Page } from "@playwright/test";
import ts from "typescript";
import { ATTENTION_HELP, REASON_HELP } from "../src/helpmap";
import { article, blocks, GROUPS, inline, plain, search, type Article, type Block, type Inline } from "../src/help/parse";
import { PAGES as ROUTES, parseHash, hrefOf } from "../src/router";
import { PAGES, expectClean, lowContrastText, noHorizontalOverflow, shot, shotViewport, smallTargets, start, tabTo, unnamedControls, visit, waitContent } from "./helpers";

const read = (f: string) => fs.readFileSync(f, "utf8");
const files = fs.readdirSync("src/help").filter((f) => f.endsWith(".md"));
const articles = files.map((f) => article(f.slice(0, -3), read(`src/help/${f}`)));
const bySlug = new Map(articles.map((a) => [a.slug, a]));
const sections = (a: Article) => a.blocks.filter((b): b is Extract<Block, { t: "h" }> => b.t === "h").map((b) => b.id);
const walk = (parts: Inline[]): Inline[] => parts.flatMap((p) => ("parts" in p ? [p, ...walk(p.parts)] : [p]));
const inlines = (a: Article) => a.blocks.flatMap((b) => (b.t === "list" ? b.items.flatMap(walk) : walk(b.parts)));
const missing = (target: string) => {
  const [slug, section] = target.split("#", 2);
  const a = bySlug.get(slug);
  return !a || (!!section && !sections(a).includes(section));
};

test("every article has a title, a summary, keywords, a known group and unique section names", () => {
  for (const a of articles) {
    expect([a.title, a.summary, a.keywords].filter((x) => !x), a.slug).toEqual([]);
    expect(GROUPS, a.slug).toContain(a.group);
    expect(new Set(sections(a)).size, a.slug).toBe(sections(a).length);
  }
  const order = /const ORDER = \[([\s\S]*?)\]/.exec(read("src/help/lib.tsx"))![1].match(/[\w-]+/g)!;
  expect([...order].sort()).toEqual(articles.map((a) => a.slug).sort());
});

test("every page has exactly one article for 「这一页怎么用」", () => {
  for (const page of ROUTES.filter((p) => p !== "help")) expect(articles.filter((a) => a.pages.includes(page)).map((a) => a.slug), page).toHaveLength(1);
  for (const a of articles) for (const p of a.pages) expect(ROUTES as readonly string[], a.slug).toContain(p);
});

test("every help:, #/ and [[…]] points at something; no other kind of link", () => {
  const terms = sections(bySlug.get("glossary")!).map((id) => plain((bySlug.get("glossary")!.blocks.find((b) => b.t === "h" && b.id === id) as { parts: Inline[] }).parts));
  const bad: string[] = [];
  for (const a of articles) {
    for (const p of inlines(a)) {
      if (p.t === "term" && !terms.includes(p.name)) bad.push(`${a.slug} [[${p.name}]]`);
      if (p.t === "link" && p.href.startsWith("help:") && missing(p.href.slice(5))) bad.push(`${a.slug} ${p.href}`);
      // 页内地址要原样认得出来，认不出的会落到总览
      if (p.t === "link" && p.href.startsWith("#/")) {
        const r = parseHash(p.href);
        if (hrefOf(r.page).split("?")[0] !== p.href.split("?")[0]) bad.push(`${a.slug} ${p.href}`);
      }
      if (p.t === "text" && /\]\(|\[\[|\*\*/.test(p.text)) bad.push(`${a.slug} unread markup: ${p.text}`);
    }
  }
  // 页面上写死的名词也在名词表里
  for (const f of fs.readdirSync("src", { recursive: true }) as string[]) {
    if (!f.endsWith(".tsx")) continue;
    for (const m of read(path.join("src", f)).matchAll(/<Term name=(?:"([^"]+)"|\{[^}]*? \? "([^"]+)" : "([^"]+)"\})/g)) for (const t of m.slice(1)) if (t && !terms.includes(t)) bad.push(`${f} ${t}`);
  }
  expect(bad).toEqual([]);
  for (const t of terms) expect(bySlug.get("glossary")!.blocks.some((b, i, all) => b.t === "h" && plain(b.parts) === t && all[i + 1]?.t === "p"), t).toBe(true);
});

test("words in 「」 are words the console really shows", () => {
  const shown: string[] = [];
  for (const f of fs.readdirSync("src", { recursive: true }) as string[]) {
    if (!/\.(tsx?|json)$/.test(f)) continue;
    const text = read(path.join("src", f));
    if (f.endsWith(".json")) shown.push(...Object.values(JSON.parse(text) as Record<string, unknown>).flatMap((v) => (typeof v === "string" ? [v] : Object.values(v as Record<string, string>))));
    else {
      const look = (n: ts.Node) => {
        if (ts.isStringLiteralLike(n) || ts.isTemplateHead(n) || ts.isTemplateMiddleOrTemplateTail(n) || ts.isJsxText(n)) shown.push(n.text.trim());
        ts.forEachChild(n, look);
      };
      look(ts.createSourceFile(f, text, ts.ScriptTarget.Latest, true, f.endsWith("x") ? ts.ScriptKind.TSX : ts.ScriptKind.TS));
    }
  }
  const bad = articles.flatMap((a) => {
    const source = read(`src/help/${a.slug}.md`);
    return [...source.matchAll(/「([^「」]+)」/g)].map((m) => m[1]).filter((w) => !shown.some((s) => s.includes(w))).map((w) => `${a.slug} 「${w}」`);
  });
  expect(bad).toEqual([]);
});

test("every reason code and every kind of thing to handle has somewhere to go, or is written as needing none", () => {
  const table = JSON.parse(read("src/wording.json")) as Record<string, Record<string, string>>;
  for (const section of ["limiter_reason", "authz_reason"] as const) expect(Object.keys(REASON_HELP[section]).sort(), section).toEqual(Object.keys(table[section]).sort());
  const targets = [...Object.values(REASON_HELP).flatMap((x) => Object.values(x)), ...Object.values(ATTENTION_HELP), ..."s0 s401 s403 s404 s502".split(" ").map((s) => `read-error#${s}`), ..."s401 s404 s5xx".split(" ").map((s) => `failed-request#${s}`)];
  expect(targets.filter((t): t is string => t !== null).filter(missing)).toEqual([]);
});

test("the renderer reads each kind of markup, and leaves what it does not know as text", () => {
  expect(blocks("## 甲 {#a}\n\n第一行\n第二行\n\n- 一\n  接着\n- 二\n\n1. 三\n\n> 注意\n> 这里\n\n### 乙").map((b) => b.t)).toEqual(["h", "p", "list", "list", "note", "h"]);
  expect(blocks("see the\nfile")[0]).toEqual({ t: "p", parts: [{ t: "text", text: "see the file" }] });
  expect(inline("**「封」** `x<y` [[受众]] [看](#/pool) [去](help:a#b)").map((p) => p.t)).toEqual(["bold", "text", "code", "text", "term", "text", "link", "text", "link"]);
  for (const odd of ["[坏](javascript:alert(1))", "[外](https://example.test)", "**没合上", "「没合上", "<img src=x onerror=alert(1)>"]) {
    const parts = inline(odd);
    expect(parts.map((p) => p.t), odd).toEqual(parts.map(() => "text"));
    expect(plain(parts), odd).toBe(odd);
  }
  expect(article("x", "没有文件头").title).toBe("x");
});

test("search: Chinese substrings, title first, every word needed, the matching sentence shown", () => {
  const found = search(articles, "429");
  expect(found.length).toBeGreaterThan(1);
  expect(found[0].snippet).toContain("429");
  expect(search(articles, "封禁")[0].article.title).toContain("封禁");
  expect(search(articles, "ctrl k").map((f) => f.article.slug)).toContain("shortcuts");
  expect(search(articles, "证书 没有这个词")).toEqual([]);
  expect(search(articles, "  ")).toEqual([]);
});

const panel = (page: Page) => page.getByRole("dialog", { name: "帮助" });

test("the help page: in the nav, tasks by group, search, an article, back to all", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/overview");
  await waitContent(page, "overview");
  await page.locator('nav[aria-label="页面"]').getByRole("link", { name: "帮助" }).click();
  await expect(page.getByRole("heading", { level: 1, name: "帮助" })).toBeVisible();
  for (const g of GROUPS) await expect(page.getByRole("region", { name: g })).toBeVisible();
  await page.getByLabel("搜索帮助").fill("封禁");
  await expect(page.locator(".help-results li").first()).toContainText("封禁");
  await expect(page.locator(".help-results mark").first()).toHaveText("封禁");
  await page.getByLabel("搜索帮助").fill("没有这个词");
  await expect(page.getByText("没有找到。换个说法试试")).toBeVisible();
  await page.getByLabel("搜索帮助").fill("");
  await page.getByRole("link", { name: "查一个失败的请求" }).click();
  await expect(page.getByRole("heading", { level: 2, name: "查一个失败的请求" })).toBeFocused();
  await expect(page.getByRole("navigation", { name: "帮助目录" }).locator('[aria-current="page"]')).toHaveText("查一个失败的请求");
  await page.goBack();
  await expect(page.getByLabel("搜索帮助")).toBeVisible();
  await visit(s, "/help?a=failed-request&s=s429");
  await expect(page.getByRole("heading", { name: "429：超过额度" })).toBeFocused();
  await visit(s, "/help?a=nothing");
  await expect(page.getByText("没有找到这篇帮助")).toBeVisible();
  await expectClean(s);
});

test("every article renders on the help page with every heading and no leftover markup", async ({ page, context }) => {
  test.setTimeout(60_000);
  const s = await start(page, context, "normal");
  for (const a of articles) {
    await visit(s, `/help?a=${a.slug}`);
    await expect(page.locator(".help-doc h2")).toHaveText(a.title);
    await expect(page.locator(".help-doc :is(h3, h4)")).toHaveCount(sections(a).length);
    const left = (await page.locator(".help-doc").innerText()).split("\n").filter((l) => /\]\(|\*\*|\[\[|「|」/.test(l));
    expect(left, a.slug).toEqual([]);
  }
  await expectClean(s);
});

test("「这一页怎么用」 on every page, by keyboard: opens beside it, moves between articles, Escape gives the focus back, filters stay", async ({ page, context }) => {
  test.setTimeout(60_000);
  const s = await start(page, context, "normal");
  const button = page.getByRole("button", { name: "这一页怎么用" });
  for (const p of PAGES.filter((p) => p.id !== "help")) {
    await visit(s, p.hash);
    await waitContent(page, p.id);
    await button.click();
    const own = articles.find((a) => a.pages.includes(parseHash(`#${p.hash}`).page))!;
    await expect(panel(page).getByRole("heading", { level: 2 }), p.id).toHaveText(own.title);
    await page.keyboard.press("Escape");
    await expect(panel(page)).toHaveCount(0);
  }
  await visit(s, "/requests?pool=ingress&class=blocked&range=24h");
  await waitContent(page, "requests");
  const before = page.url();
  await button.focus();
  await page.keyboard.press("Enter");
  await expect(panel(page).getByRole("button", { name: "关闭" })).toBeFocused();
  await tabTo(page, panel(page).getByRole("link", { name: "导出数据" }));
  await page.keyboard.press("Enter");
  await expect(panel(page).getByRole("heading", { level: 2, name: "导出数据" })).toBeFocused();
  await panel(page).getByRole("button", { name: "返回" }).click();
  await expect(panel(page).getByRole("heading", { level: 2, name: "请求页" })).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(button).toBeFocused();
  expect(page.url()).toBe(before);
  await button.click();
  await panel(page).getByRole("link", { name: "在帮助页打开" }).click();
  await expect(panel(page)).toHaveCount(0);
  await expect(page.getByRole("heading", { level: 1, name: "帮助" })).toBeVisible();
  await expectClean(s);
});

test("「怎么处理」: from a thing to handle and from a refused request, to the right section", async ({ page, context }) => {
  test.setTimeout(60_000);
  const s = await start(page, context, "allAttention");
  await visit(s, "/overview");
  await waitContent(page, "overview");
  const items = page.locator(".attn");
  const kinds = await items.evaluateAll((els) => els.map((e) => e.getAttribute("data-kind")));
  expect(kinds.length).toBe(Object.keys(ATTENTION_HELP).length);
  for (const [i, kind] of kinds.entries()) {
    const how = items.nth(i).getByRole("button", { name: /^怎么处理/ });
    await how.click();
    const [slug, section] = ATTENTION_HELP[kind as keyof typeof ATTENTION_HELP].split("#");
    await expect(panel(page).getByRole("heading", { level: 2 }), kind!).toHaveText(bySlug.get(slug)!.title);
    if (section) await expect(panel(page).locator(`[data-section="${section}"]`), kind!).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(how).toBeFocused();
  }
  await visit(s, "/requests?pool=ingress&class=blocked&range=24h");
  await waitContent(page, "requests");
  await page.locator("table.requests .req-pick").first().click();
  await page.getByRole("complementary", { name: "请求详情" }).getByRole("button", { name: /^怎么处理/ }).click();
  await expect(panel(page).locator("[data-section]:focus")).toHaveCount(1);
  await expectClean(s);
});

test("「怎么处理」 where something could not be read", async ({ page, context }) => {
  const s = await start(page, context, "requestsDown");
  await visit(s, "/requests?pool=ingress");
  await page.getByRole("button", { name: /^怎么处理/ }).click();
  await expect(panel(page).locator('[data-section="s502"]')).toBeFocused();
  await expectClean(s, { networkNoise: true });
});

test("a term: a button with one sentence, on to the glossary, Escape gives the focus back", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/pool?pool=ingress");
  await waitContent(page, "pool");
  const term = page.locator(".pool-head").getByRole("button", { name: "入口池" });
  await term.focus();
  await page.keyboard.press("Enter");
  const pop = page.getByRole("note").filter({ hasText: "收外面客户请求" });
  await expect(pop).toBeVisible();
  await expect(term).toHaveAttribute("aria-expanded", "true");
  const box = (await pop.boundingBox())!;
  const at = (await term.boundingBox())!;
  expect(Math.abs(box.y - (at.y + at.height + 4))).toBeLessThan(2);
  expect(await lowContrastText(page)).toEqual([]);
  await page.keyboard.press("Escape");
  await expect(pop).toBeHidden();
  await expect(term).toBeFocused();
  await term.click();
  await pop.getByRole("link", { name: "名词表" }).click();
  await expect(panel(page).locator('[data-section="ingress"]')).toBeFocused();
  await expectClean(s);
});

test("the command palette finds articles by title and keyword once something is typed", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  await visit(s, "/overview");
  await waitContent(page, "overview");
  await page.keyboard.press("Control+k");
  const found = page.getByRole("group", { name: "帮助文章" });
  await expect(found).toHaveCount(0);
  await page.getByRole("combobox", { name: "搜索或执行操作" }).fill("certs-renew");
  await found.getByRole("option", { name: /证书快到期/ }).click();
  await expect(page.getByRole("heading", { level: 2, name: "证书快到期" })).toBeVisible();
  await expectClean(s);
});

test("the articles are a chunk of their own: not loaded until help is used, then no request beyond it", async ({ page, context }) => {
  const s = await start(page, context, "normal");
  const fetched: string[] = [];
  page.on("request", (r) => fetched.push(new URL(r.url()).pathname));
  await visit(s, "/changes");
  await waitContent(page, "changes");
  expect(fetched.filter((u) => /\/lib-|\.md/.test(u))).toEqual([]);
  const main = fetched.find((u) => /assets\/index-.*\.js$/.test(u))!;
  expect(await (await page.request.get(main)).text()).not.toContain("每天看哪三处");
  fetched.length = 0;
  await page.getByRole("button", { name: "这一页怎么用" }).click();
  await expect(panel(page).getByRole("heading", { level: 2 })).toBeVisible();
  expect(fetched).toEqual([expect.stringMatching(/\/assets\/lib-.*\.js$/)]);
});

for (const [width, scheme] of [[2560, "dark"], [1440, "light"], [768, "light"], [390, "dark"]] as const) {
  test(`help at ${width} ${scheme}: page, article, search and panel are legible, named and fit`, async ({ page, context }) => {
    const s = await start(page, context, "normal");
    await page.setViewportSize({ width, height: width === 2560 ? 1300 : 900 });
    await page.emulateMedia({ colorScheme: scheme });
    const check = async (name: string) => {
      await noHorizontalOverflow(page);
      expect(await unnamedControls(page), name).toEqual([]);
      expect(await smallTargets(page), name).toEqual([]);
      expect(await lowContrastText(page), name).toEqual([]);
      await shotViewport(page, name, scheme, width, "normal");
    };
    await visit(s, "/help");
    await expect(page.getByLabel("搜索帮助")).toBeVisible();
    await check("help");
    await shot(page, "help", scheme, width, "normal");
    await page.getByLabel("搜索帮助").fill("429");
    await expect(page.locator(".help-results li").first()).toBeVisible();
    await check("help-search");
    await visit(s, "/help?a=failed-request");
    await expect(page.locator(".help-doc h2")).toBeVisible();
    await check("help-article");
    await visit(s, "/requests?pool=ingress&class=blocked&range=24h");
    await waitContent(page, "requests");
    await page.locator("table.requests .req-pick").first().click();
    await shotViewport(page, "help-howto", scheme, width, "normal");
    await page.getByRole("button", { name: "这一页怎么用" }).click();
    await expect(panel(page).getByRole("heading", { level: 2 })).toBeVisible();
    await check("help-panel");
    const box = (await panel(page).boundingBox())!;
    expect(Math.round(box.x + box.width)).toBe(width);
    if (width <= 640) expect(Math.round(box.width)).toBe(width);
    await page.keyboard.press("Escape");
    await visit(s, "/pool?pool=ingress");
    await waitContent(page, "pool");
    await page.getByRole("button", { name: "守护程序" }).click();
    await expect(page.getByRole("note").filter({ hasText: "盯着一个池" })).toBeVisible();
    await check("help-term");
    await expectClean(s);
  });
}
