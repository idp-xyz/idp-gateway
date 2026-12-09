// 「对着真的进程」那一组测试的共用件：控制口（架子的 tests/real/harness）、身份（代理按 cookie 选令牌）、
// 一个测试一个会话（收集控制台报错与 CSP 违例，同 tests/helpers.ts 的 start，只是不连替身）。
import { expect, type APIRequestContext, type BrowserContext, type Page } from "@playwright/test";
import type { Session } from "../helpers";

export { expectClean, settled, waitContent } from "../helpers";

export const PUBLIC = `http://127.0.0.1:${process.env.REAL_PUBLIC_PORT}`;
const CONTROL = `http://127.0.0.1:${process.env.REAL_CONTROL_PORT}`;

export const REASON = "理由（必填，会记进修改记录）";

export async function control<T = unknown>(request: APIRequestContext, path: string, body?: unknown): Promise<T> {
  const r = body === undefined ? await request.get(CONTROL + path) : await request.post(CONTROL + path, { data: body });
  const text = await r.text();
  if (!r.ok()) throw new Error(`control ${path}: ${r.status()} ${text}`);
  try {
    return JSON.parse(text) as T;
  } catch {
    return text as unknown as T;
  }
}

export type Info = { public: string; environment_label: string; operator_sub: string; viewer_sub: string; tokens: Record<string, string>; keeper_states: Record<string, string>; root: string };
export const info = (request: APIRequestContext) => control<Info>(request, "/info");
export const fileText = async (request: APIRequestContext, name: string) => {
  const r = await request.get(`${CONTROL}/file?name=${name}`);
  if (!r.ok()) throw new Error(`control /file?name=${name}: ${r.status()}`);
  return r.text();
};
export const jsonLines = async (request: APIRequestContext, name: string) =>
  (await fileText(request, name)).split("\n").filter((l) => l.trim()).map((l) => JSON.parse(l) as Record<string, unknown>);

// gateway-logd 的日志目录（架子的控制口）：列出文件、读一个文件、停、起、弄坏一个计数文件。
export const logFiles = async (request: APIRequestContext) => (await control<{ files: { path: string; size: number }[] }>(request, "/logfiles")).files;
export const logFile = async (request: APIRequestContext, rel: string) => {
  const r = await request.get(`${CONTROL}/logfile?path=${encodeURIComponent(rel)}`);
  if (!r.ok()) throw new Error(`control /logfile?path=${rel}: ${r.status()}`);
  return r.text();
};
export const stopLogd = (request: APIRequestContext, mode: "term" | "kill") => control(request, "/logd/stop", { mode });
export const startLogd = (request: APIRequestContext) => control(request, "/logd/start", {});
export const damageStats = (request: APIRequestContext, path: string, mode: "delete" | "garble") => control(request, "/logfile/damage", { path, mode });

export const setKeeper = (request: APIRequestContext, pool: string, state: string) => control(request, "/keeper", { pool, state });
export const resetKeepers = async (request: APIRequestContext) => {
  await setKeeper(request, "ingress", "healthy");
  await setKeeper(request, "wanbexpress", "healthy");
  await control(request, "/cert", { days: 0 });
};

export type Call = { pool?: string; subject?: string; tenant?: string; backend?: string; route?: string; operation?: string; method?: string; environment?: string; traceparent?: string; path?: string; count?: number };
export type Judged = { status: number; decision_id: string; reason: string };
export const traffic = (request: APIRequestContext, calls: Call[]) => control<Judged[]>(request, "/traffic", calls);

export type Who = "operator" | "viewer" | "none";

// 一个测试一个会话。who 决定代理给请求加哪个令牌（cookie real_user）。
export async function begin(page: Page, context: BrowserContext, who: Who = "operator"): Promise<Session> {
  await context.addCookies([{ name: "real_user", value: who, url: PUBLIC }]);
  const collected: Session["collected"] = { console: [], csp: [], errors: [], failedAssets: [] };
  page.on("console", (m) => {
    if (m.type() === "error" || m.type() === "warning") collected.console.push(`${m.type()}: ${m.text()}`);
  });
  page.on("pageerror", (e) => collected.errors.push(String(e)));
  page.on("response", (r) => {
    const u = new URL(r.url());
    if (u.pathname.startsWith("/ops/") && !u.pathname.startsWith("/ops/v1/") && !u.pathname.startsWith("/ops/oauth2/") && r.status() >= 400) collected.failedAssets.push(`${r.status()} ${u.pathname}`);
  });
  await page.addInitScript(() => {
    (window as unknown as { __csp: string[] }).__csp = [];
    document.addEventListener("securitypolicyviolation", (e) => {
      (window as unknown as { __csp: string[] }).__csp.push(`${e.violatedDirective} blocked ${e.blockedURI} ${e.sample ?? ""}`);
    });
  });
  await page.setViewportSize({ width: 1440, height: 900 });
  // 没有替身的编号与情形：这两项只为凑 Session 的形状，真进程的测试不用它们。
  return { page, id: "real", scenario: "normal", collected };
}

export async function visit(s: Session, hash: string) {
  await s.page.goto(`/ops/#${hash.startsWith("#") ? hash.slice(1) : hash}`);
}

// 直接对控制台说话（经代理，带身份）。写请求带正确的 Origin。
export async function apiGet<T = any>(request: APIRequestContext, path: string): Promise<{ status: number; body: T }> {
  const r = await request.get(`${PUBLIC}/ops/v1${path}`);
  const text = await r.text();
  let body: unknown = text;
  try {
    body = JSON.parse(text);
  } catch {
    /* 不是 JSON */
  }
  return { status: r.status(), body: body as T };
}
export async function apiPost<T = any>(request: APIRequestContext, path: string, data: unknown, origin: string | null = PUBLIC): Promise<{ status: number; body: T }> {
  const r = await request.post(`${PUBLIC}/ops/v1${path}`, { data, headers: origin ? { Origin: origin } : {} });
  const text = await r.text();
  let body: unknown = text;
  try {
    body = JSON.parse(text);
  } catch {
    /* 不是 JSON */
  }
  return { status: r.status(), body: body as T };
}

export type ChangeEvent = Record<string, any>;
// 修改记录里理由带某个词的事件。
export async function eventsWith(request: APIRequestContext, needle: string): Promise<ChangeEvent[]> {
  const r = await apiGet<{ events: ChangeEvent[] }>(request, "/changes?limit=200");
  expect(r.status).toBe(200);
  return r.body.events.filter((e) => JSON.stringify(e).includes(needle));
}
