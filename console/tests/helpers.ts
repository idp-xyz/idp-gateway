import fs from "node:fs";
import path from "node:path";
import { randomUUID } from "node:crypto";
import { expect, type BrowserContext, type Locator, type Page } from "@playwright/test";

export type Scenario =
  | "normal" | "viewer" | "empty" | "quiet" | "lull" | "poolDown" | "poolDownFresh" | "limiterDown" | "backendDown" | "expired" | "denied" | "slow" | "noEnv" | "evilEnv" | "allAttention" | "backendErrors" | "keeperStale" | "scanLimit" | "missingDay" | "noLogs" | "requestsDown" | "statsGap" | "statsDown" | "statsNone" | "historyDown" | "fabricIdle" | "fabricDown" | "historyMismatch" | "noHistoryPort" | "keeperOld" | "callersNone" | "callersStale" | "callersUnreadable" | "callersOld" | "usageDown" | "usageIdle" | "rollbackOff" | "losesRecords" | "revealAuditDown" | "poolBodiesOff" | "many" | "routesPartial" | "fabricIngress" | "onboardOn" | "onboardDown" | "docsFailed" | "docsBehind" | "docsNever" | "access" | "grantsOff";

// 每一页、每个标签、规则表单页都是一个「视图」：通用的断言（pages.spec、tables.spec、viewer.spec）对每个视图跑一遍。
// nav 是导航里应该是当前页的那一项；user 为真表示它在用户那一块里（谁能用控制台），不在 nav 里。
export const PAGES = [
  { id: "home", hash: "/home", title: "首页", nav: "首页" },
  { id: "trouble", hash: "/trouble?pool=ingress&who=load-test-client", title: "客户说调不通", nav: "首页" },
  { id: "stop", hash: "/stop?pool=ingress&who=load-test-client", title: "停掉一个客户", nav: "首页" },
  { id: "publish", hash: "/publish?pool=ingress", title: "发布接口", nav: "首页" },
  { id: "overview", hash: "/overview", title: "总览", nav: "总览" },
  { id: "requests", hash: "/requests", title: "请求", nav: "请求" },
  { id: "callers", hash: "/callers?pool=ingress", title: "调用方", nav: "调用方" },
  { id: "routes", hash: "/routes?pool=ingress", title: "接口", nav: "接口" },
  { id: "onboard", hash: "/callers/onboard?pool=ingress", title: "接入客户", nav: "调用方" },
  { id: "access", hash: "/callers/access?pool=ingress&app=orders", title: "接口权限", nav: "调用方" },
  { id: "pool", hash: "/pool?pool=ingress", title: "池的状态", nav: "池" },
  { id: "limits-blocks", hash: "/limits?pool=ingress&tab=blocks", title: "限流与封禁", nav: "限流与封禁" },
  { id: "limits-rules", hash: "/limits?pool=ingress&tab=rules", title: "限流与封禁", nav: "限流与封禁" },
  { id: "limits-egress", hash: "/limits?pool=wanbexpress&tab=egress", title: "限流与封禁", nav: "限流与封禁" },
  { id: "rule-new", hash: "/limits/rule?pool=ingress", title: "添加额度规则", nav: "限流与封禁" },
  { id: "help", hash: "/help", title: "帮助", nav: "帮助" },
  { id: "rule-edit", hash: "/limits/rule?pool=ingress&id=default-per-subject", title: "修改额度规则", nav: "限流与封禁" },
  { id: "changes", hash: "/changes", title: "修改记录", nav: "修改记录" },
  { id: "roles", hash: "/roles", title: "谁能用控制台", nav: "", user: true },
] as const;
export type PageId = (typeof PAGES)[number]["id"];

export const SHOTS = path.resolve("test-results/screenshots");

type Collected = { console: string[]; csp: string[]; errors: string[]; failedAssets: string[] };

// 页面自己的静态文件（/ops/ 下、不是接口与登录代理）：每一个的结局（状态码或网络失败）按页面记下来，
// 状态码 >= 400 和网络失败都算「静态文件没加载」。样式表没到的话，后面量出来的尺寸是浏览器默认的，要先说清这一点。
const assetOutcomes = new WeakMap<Page, string[]>();
export function watchAssets(page: Page, collected: { failedAssets: string[] }) {
  const own = (url: string) => {
    const u = new URL(url);
    return u.pathname.startsWith("/ops/") && !u.pathname.startsWith("/ops/v1/") && !u.pathname.startsWith("/ops/oauth2/") ? u.pathname : null;
  };
  const outcomes: string[] = [];
  assetOutcomes.set(page, outcomes);
  page.on("response", (r) => {
    const p = own(r.url());
    if (!p) return;
    outcomes.push(`${r.status()} ${p} ${r.headers()["content-type"] ?? "no content-type"} ${r.headers()["content-length"] ?? "no content-length"} bytes`);
    if (r.status() >= 400) collected.failedAssets.push(`${r.status()} ${p}`);
  });
  page.on("requestfailed", (r) => {
    const p = own(r.url());
    if (!p) return;
    const line = `failed ${p} (${r.failure()?.errorText ?? "unknown"})`;
    outcomes.push(line);
    collected.failedAssets.push(line);
  });
}

// 量尺寸、量对比度之前先确认样式表真的生效了：没生效时每个控件都是浏览器默认大小，报出来的是一百多条「太小」，看不出原因。
export async function requireStylesheet(page: Page) {
  const state = await page.evaluate(() => {
    const links = Array.from(document.querySelectorAll<HTMLLinkElement>('link[rel="stylesheet"]'));
    // 请求失败（连接被拒、被中止）的样式表没有规则；应答是 502 之类的也一样（它的内容不是样式）。
    const rules = (l: HTMLLinkElement) => {
      try {
        return l.sheet?.cssRules.length ?? 0;
      } catch {
        return 0;
      }
    };
    return { links: links.length, applied: links.filter((l) => rules(l) > 0).length };
  });
  if (state.links > 0 && state.applied === state.links) return;
  // 给客户的网页版说明是一个文件，样式写在里面（控制台自己的页面没有 <style>，CSP 也不许）
  if (state.links === 0 && (await page.evaluate(() => Array.from(document.querySelectorAll("style")).some((x) => (x.sheet?.cssRules.length ?? 0) > 0)))) return;
  const seen = (assetOutcomes.get(page) ?? []).filter((o) => o.includes(".css"));
  throw new Error(`the page's stylesheet did not load: ${state.links === 0 ? "no stylesheet link in the document" : `${state.applied} of ${state.links} stylesheets have rules`}; requests seen: ${seen.length ? seen.join(", ") : "none for a .css file"}`);
}

// 一个测试一个会话：cookie 选情形并给出编号，替身后端按编号记这个测试发的 /v1 请求。
export type Session = { page: Page; id: string; scenario: Scenario; collected: Collected };

export async function start(page: Page, context: BrowserContext, scenario: Scenario): Promise<Session> {
  const id = randomUUID();
  await context.addCookies([{ name: "idp_stub", value: `${scenario}.${id}`, url: "http://127.0.0.1:19290" }]);
  const collected: Collected = { console: [], csp: [], errors: [], failedAssets: [] };
  page.on("console", (m) => {
    // 替身后端里 sfintl 的看守读口总是不答（502），总览的图读每个池的发布，浏览器为它记一行；只放过这一个地址
    if (/Failed to load resource/.test(m.text()) && /\/ops\/v1\/pools\/releases\?pool=sfintl$/.test(m.location().url)) return;
    if (m.type() === "error" || m.type() === "warning") collected.console.push(`${m.type()}: ${m.text()}`);
  });
  page.on("pageerror", (e) => collected.errors.push(String(e)));
  watchAssets(page, collected);
  // CSP 违例：浏览器拦下的内联样式、内联脚本、别的来源的字体都会在这里出现。
  await page.addInitScript(() => {
    (window as unknown as { __csp: string[] }).__csp = [];
    document.addEventListener("securitypolicyviolation", (e) => {
      (window as unknown as { __csp: string[] }).__csp.push(`${e.violatedDirective} blocked ${e.blockedURI} ${e.sample ?? ""}`);
    });
  });
  return { page, id, scenario, collected };
}

export async function visit(s: Session, hash: string) {
  await s.page.goto(`/ops/${hash.startsWith("#") ? hash : "#" + hash}`);
}

// 后端读完了：没有「加载中」的占位，且没有骨架。
export async function settled(page: Page) {
  await expect(page.locator("[aria-busy=true]")).toHaveCount(0);
  await expect(page.locator("main h1")).toBeVisible();
}

export async function log(s: Session): Promise<{ method: string; path: string; query: Record<string, string>; body: unknown }[]> {
  const r = await s.page.request.get(`/__stub/log?id=${s.id}`);
  return r.json();
}
export const posts = async (s: Session) => (await log(s)).filter((r) => r.method === "POST");

// 页面上的「读不到」类提示之外，不应该有任何 CSP 违例和控制台报错。
// 情形里本来就有 4xx、5xx、断连的，浏览器会为每个失败的请求记一行 "Failed to load resource"；这一类放过，别的都不放过。
export async function expectClean(s: Session, opts: { networkNoise?: boolean } = {}) {
  const csp = await s.page.evaluate(() => (window as unknown as { __csp?: string[] }).__csp ?? []);
  expect(csp, "CSP violations").toEqual([]);
  // React 的 style 属性是经 CSSOM 设的，CSP 的 style-src 拦不住它；所以另外查：页面上不许有任何带非空 style 属性的元素，也不许有 <style> 元素。（空的 style="" 放过：Playwright 截图时会在选中的复选框上留一个。）
  const inline = await s.page.evaluate(() => ({ attr: Array.from(document.querySelectorAll("[style]")).filter((e) => (e.getAttribute("style") ?? "").trim() !== "").map((e) => e.outerHTML.slice(0, 100)), tags: document.querySelectorAll("style").length }));
  expect(inline.attr, "elements with a style attribute").toEqual([]);
  expect(inline.tags, "<style> elements").toBe(0);
  expect(s.collected.errors, "uncaught page errors").toEqual([]);
  expect(s.collected.failedAssets, "static files that failed to load").toEqual([]);
  const rest = s.collected.console.filter((m) => !(opts.networkNoise && /Failed to load resource/.test(m)));
  expect(rest, "console errors and warnings").toEqual([]);
}

export async function noHorizontalOverflow(page: Page) {
  const m = await page.evaluate(() => ({ scroll: document.documentElement.scrollWidth, client: document.documentElement.clientWidth }));
  expect(m.scroll, `scrollWidth ${m.scroll} > clientWidth ${m.client}`).toBeLessThanOrEqual(m.client);
}

export async function shot(page: Page, name: string, scheme: string, width: number, scenario: string) {
  fs.mkdirSync(SHOTS, { recursive: true });
  await page.screenshot({ path: path.join(SHOTS, `${name}-${width}-${scheme}-${scenario}.png`), fullPage: true });
}

// 只截视口（不是整页）：整页截图里侧栏只有一屏高，是 sticky 的缘故；这一张看真实视口里的样子。
export async function shotViewport(page: Page, name: string, scheme: string, width: number, scenario: string) {
  fs.mkdirSync(SHOTS, { recursive: true });
  await page.screenshot({ path: path.join(SHOTS, `${name}-${width}-${scheme}-${scenario}-viewport.png`) });
}

// 把一页带到「有内容」的状态：每一页打开就读（请求页也是，不用点「查询」）。
export async function prepare(page: Page, id: PageId) {
  switch (id) {
    case "requests":
      await expect(page.locator("table.requests, p.empty, .req-split, .no-logs, [role=alert]").first()).toBeVisible();
      break;
    case "overview":
      await expect(page.getByRole("heading", { name: "需要处理" })).toBeVisible();
      break;
    case "callers":
      await expect(page.locator("table.callers, p.empty, [role=alert]").first()).toBeVisible();
      break;
    case "routes":
      await expect(page.locator("table.by-route, p.empty, [role=alert], .notice").first()).toBeVisible();
      break;
    case "pool":
      await expect(page.getByRole("heading", { name: "逐项检查" })).toBeVisible();
      break;
    case "limits-blocks":
      await expect(page.getByRole("heading", { name: "封禁表" })).toBeVisible();
      await expect(page.locator("table, .empty, [role=alert]").first()).toBeVisible();
      break;
    case "limits-rules":
      await expect(page.getByRole("tab", { name: "额度规则" })).toHaveAttribute("aria-selected", "true");
      await expect(page.locator("table, .empty, [role=alert]").first()).toBeVisible();
      break;
    case "limits-egress":
      await expect(page.getByRole("tab", { name: "出站停用" })).toHaveAttribute("aria-selected", "true");
      await expect(page.locator("table, .empty, [role=alert]").first()).toBeVisible();
      break;
    case "rule-new":
    case "rule-edit":
      // 规则表单（右边写着保存之后会怎样），或者它在这个情形下没有表单可给的话（查看者、没有这条规则）
      await expect(page.locator("#pv, .notice").first()).toBeVisible();
      break;
    case "onboard":
      // 表单，或者说明为什么没有（看守是旧版本、池不可用）
      await expect(page.locator("#ob-1, .notice, [role=alert]").first()).toBeVisible();
      break;
    case "help":
      await expect(page.locator(".help-groups")).toBeVisible();
      break;
    case "changes":
    case "roles":
      await expect(page.locator("table, .events, .empty").first()).toBeVisible();
      break;
  }
}

export async function waitContent(page: Page, id: PageId) {
  await settled(page);
  await prepare(page, id);
  await settled(page);
  // 各块读完之后才有内容；没有任何请求在路上时再量
  await page.waitForLoadState("networkidle");
}

// ---- 可访问名字：用浏览器自己算的无障碍树，不是自己猜 ----
const NAMED_ROLES = new Set(["textbox", "combobox", "checkbox", "radio", "button", "spinbutton", "searchbox", "slider", "switch", "tab", "link", "listbox", "menuitem", "DisclosureTriangle", "Date", "DateTime", "date", "datetime-local", "PopUpButton"]);

export async function unnamedControls(page: Page): Promise<string[]> {
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("Accessibility.enable");
  const { nodes } = (await cdp.send("Accessibility.getFullAXTree")) as { nodes: { ignored?: boolean; role?: { value: string }; name?: { value: string }; backendDOMNodeId?: number; properties?: { name: string; value: { value: unknown } }[] }[] };
  const bad: string[] = [];
  for (const n of nodes) {
    if (n.ignored || !n.role) continue;
    const focusable = n.properties?.some((p) => p.name === "focusable" && p.value.value === true);
    if (!focusable || !NAMED_ROLES.has(n.role.value)) continue;
    if (!n.name?.value?.trim()) {
      let desc = n.role.value;
      if (n.backendDOMNodeId) {
        try {
          const { object } = await cdp.send("DOM.resolveNode", { backendNodeId: n.backendDOMNodeId });
          const r = await cdp.send("Runtime.callFunctionOn", { objectId: object.objectId, functionDeclaration: "function(){return this.outerHTML.slice(0,120)}", returnByValue: true });
          desc += " " + r.result.value;
        } catch {
          /* 描述不出来也算违例 */
        }
      }
      bad.push(desc);
    }
  }
  await cdp.detach();
  return bad;
}

// ---- 可点目标不小于 24×24 ----
// 例外：正文里的行内链接（display: inline，WCAG 2.5.8 的行内例外）；看不见的（零尺寸、display:none）。
export async function smallTargets(page: Page): Promise<string[]> {
  await requireStylesheet(page);
  return page.evaluate(() => {
    const out: string[] = [];
    for (const el of Array.from(document.querySelectorAll<HTMLElement>("a[href], button, input:not([type=hidden]), select, textarea, summary, [role=tab]"))) {
      const cs = getComputedStyle(el);
      if (cs.display === "none" || cs.visibility === "hidden") continue;
      if (el.tagName === "A" && cs.display === "inline") continue;
      // 勾选框、单选钮连着自己的标签都能点：量的是标签
      const box = el instanceof HTMLInputElement && (el.type === "checkbox" || el.type === "radio") ? el.closest("label") ?? el : el;
      const r = box.getBoundingClientRect();
      if (r.width === 0 && r.height === 0) continue;
      if (r.width < 24 - 0.01 || r.height < 24 - 0.01) out.push(`${el.tagName.toLowerCase()} ${Math.round(r.width * 10) / 10}x${Math.round(r.height * 10) / 10} ${el.outerHTML.slice(0, 90)}`);
    }
    return out;
  });
}

// ---- 渲染出来的文字对比度：每个有文字的元素，取它自己的字色与往上第一个不透明的底色 ----
export async function lowContrastText(page: Page): Promise<string[]> {
  await requireStylesheet(page);
  return page.evaluate(() => {
    const parse = (c: string): [number, number, number, number] => {
      const m = c.match(/rgba?\(([^)]+)\)/) ?? c.match(/color\(srgb ([^)]+)\)/);
      if (!m) return [0, 0, 0, 0];
      const parts = m[1].split(/[ ,/]+/).filter(Boolean).map(Number);
      if (c.startsWith("color(")) return [parts[0] * 255, parts[1] * 255, parts[2] * 255, parts[3] ?? 1];
      return [parts[0], parts[1], parts[2], parts[3] ?? 1];
    };
    const lum = ([r, g, b]: number[]) => {
      const f = (v: number) => {
        const s = v / 255;
        return s <= 0.03928 ? s / 12.92 : ((s + 0.055) / 1.055) ** 2.4;
      };
      return 0.2126 * f(r) + 0.7152 * f(g) + 0.0722 * f(b);
    };
    const bgOf = (el: Element): number[] => {
      for (let e: Element | null = el; e; e = e.parentElement) {
        const c = parse(getComputedStyle(e).backgroundColor);
        if (c[3] === 1) return c;
      }
      return parse(getComputedStyle(document.documentElement).backgroundColor);
    };
    const out: string[] = [];
    const seen = new Set<Element>();
    const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
    for (let n = walker.nextNode(); n; n = walker.nextNode()) {
      const el = n.parentElement;
      if (!el || seen.has(el) || !(n.textContent ?? "").trim()) continue;
      seen.add(el);
      const cs = getComputedStyle(el);
      if (cs.visibility === "hidden" || cs.display === "none") continue;
      if (el.closest("option, [disabled], [aria-disabled=true], script, style, noscript")) continue;
      const r = el.getBoundingClientRect();
      if (r.width <= 1 || r.height <= 1) continue; // sr-only
      let opacity = 1;
      for (let e: Element | null = el; e; e = e.parentElement) opacity *= Number(getComputedStyle(e).opacity);
      if (opacity < 1) continue; // 骨架、禁用的：没有文字，或不要求
      const fg = parse(cs.color);
      const bg = bgOf(el);
      const [l1, l2] = [lum(fg), lum(bg)];
      const ratio = (Math.max(l1, l2) + 0.05) / (Math.min(l1, l2) + 0.05);
      if (ratio < 4.5) out.push(`${ratio.toFixed(2)} ${cs.color} on rgb(${bg.slice(0, 3).join(",")}) :: ${el.tagName.toLowerCase()}.${el.className} "${(n.textContent ?? "").trim().slice(0, 30)}"`);
    }
    return out;
  });
}

// ---- 键盘 ----
// 从当前焦点往后按 Tab，直到焦点落在 locator 上；返回按了几次。走不到就是失败：页面上有一个键盘够不着的主要操作。
export async function tabTo(page: Page, locator: Locator, max = 200): Promise<number> {
  const handle = await locator.elementHandle();
  if (!handle) throw new Error("tabTo: element not found");
  for (let i = 1; i <= max; i++) {
    await page.keyboard.press("Tab");
    if (await page.evaluate((el) => el === document.activeElement, handle)) return i;
  }
  throw new Error(`tabTo: not reached in ${max} Tab presses`);
}

// 焦点看得见：当前焦点元素有可见的轮廓（本身，或者是铺满的单选框所在的标签）。
export async function focusIsVisible(page: Page): Promise<boolean> {
  return page.evaluate(() => {
    const visible = (el: Element | null) => {
      if (!el) return false;
      const cs = getComputedStyle(el);
      return cs.outlineStyle !== "none" && parseFloat(cs.outlineWidth) > 0;
    };
    const el = document.activeElement;
    return visible(el) || visible(el?.closest(".seg") ?? null);
  });
}
