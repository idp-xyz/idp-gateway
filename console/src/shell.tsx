import { useEffect, useState, type ReactNode } from "react";
import { loginUrl, signOutUrl, type Failure, type Me } from "./api";
import { PageHelpButton } from "./helpui";
import { usePeople } from "./names";
import { hrefOf, type Page } from "./router";
import { CopyButton, ScopeSlot, TechDetails } from "./ui";

export const TITLES: Record<Page, string> = {
  home: "首页",
  trouble: "客户说调不通",
  stop: "停掉一个客户",
  publish: "发布接口",
  overview: "总览",
  requests: "请求",
  callers: "调用方",
  routes: "接口",
  onboard: "接入客户",
  access: "接口权限",
  limits: "限流与封禁",
  rule: "限流与封禁",
  pool: "池",
  changes: "修改记录",
  roles: "谁能用控制台",
  help: "帮助",
};
// 页面的标题（h1 与浏览器标签）：添加与修改规则是同一个页面，按地址里有没有 id 区分。池页旁边就是选哪个池的「池」，标题不能也只写一个「池」。
export const titleOf = (page: Page, params: URLSearchParams) => (page === "rule" ? (params.get("id") ? "修改额度规则" : "添加额度规则") : page === "pool" ? "池的状态" : TITLES[page]);

// 左侧导航：次序固定（ADR-0044）。天天要看的在上面，不常用的收在「高级」里。「谁能用控制台」在用户那一块里，
// 添加与修改规则算在限流与封禁下面，接入客户、接口权限算在调用方下面，首页带着走的几件事算在首页下面。
const UNDER: Partial<Record<Page, Page>> = { rule: "limits", onboard: "callers", access: "callers", trouble: "home", stop: "home", publish: "home" };
const NAV: Page[] = ["home", "overview", "requests", "callers", "routes", "help"];
const MORE: Page[] = ["limits", "pool", "changes"];
// 修改记录也不带：带着就悄悄只剩一个池的，人会以为别的池没有人动过。
const NO_POOL: Page[] = ["home", "overview", "changes", "roles", "help"];

// 导航的图标：16 格的线条，只作辨认，旁边总有字。
const ICON: Partial<Record<Page, string>> = {
  home: "M2 7.5 8 2.5l6 5M3.5 6.5v7h9v-7M6.5 13.5v-4h3v4",
  overview: "M1.5 4h4M1.5 12h4M10.5 4h4M10.5 12h4M5.5 4c3 0 2 8 5 8M5.5 12c3 0 2-8 5-8",
  requests: "M2 3.5h12M2 8h12M2 12.5h7",
  callers: "M8 8a2.75 2.75 0 1 0 0-5.5A2.75 2.75 0 0 0 8 8ZM2.75 14c.5-2.75 2.5-4 5.25-4s4.75 1.25 5.25 4",
  routes: "M2 8h3.5M10.5 4H14M10.5 12H14M5.5 8c2.5 0 2-4 5-4M5.5 8c2.5 0 2 4 5 4",
  limits: "M3 14V5M13 14V5M1.5 5h13M3 9.5h10M8 5V2",
  pool: "M2 3h12v3.5H2zM2 9.5h12V13H2zM4.5 4.75h.01M4.5 11.25h.01",
  changes: "M8 4.5V8l2.5 1.5M2.5 8a5.5 5.5 0 1 0 1.7-4M2.5 2v2.5H5",
  help: "M8 14.5a6.5 6.5 0 1 0 0-13 6.5 6.5 0 0 0 0 13ZM6 6.25a2 2 0 1 1 2.75 1.85c-.5.2-.75.55-.75 1.15v.25M8 11.5h.01",
};

export function SkipLink() {
  return (
    <a className="skip-link" href="#main" onClick={(e) => {
      // 地址里的 hash 是页面的路由；跳到正文只移动焦点，不改地址。
      e.preventDefault();
      document.getElementById("main")?.focus();
    }}>
      跳到正文
    </a>
  );
}

function Brand({ env }: { env?: string }) {
  return (
    <>
      <div className="brand">
        <div className="brand-name">IDP Gateway</div>
        <div className="brand-sub">运维控制台</div>
      </div>
      {env ? <div className="env-label" aria-label={`环境：${env}`}>{env}</div> : null}
    </>
  );
}

const MORE_KEPT = "idp-ops-nav-more";

function NavList({ pages, at, pool }: { pages: Page[]; at: Page; pool: string }) {
  return (
    <ul>
      {pages.map((p) => (
        <li key={p}>
          {/* 池的选择跟着走：换页时地址里带着最近选的池；限流与封禁默认打开封禁标签 */}
          <a href={hrefOf(p, NO_POOL.includes(p) ? {} : { pool, tab: p === "limits" ? "blocks" : undefined })} aria-current={at === p ? "page" : undefined}>
            <svg viewBox="0 0 16 16" aria-hidden="true" focusable="false"><path d={ICON[p]} /></svg>
            {TITLES[p]}
          </a>
        </li>
      ))}
    </ul>
  );
}

// 左侧固定导航（窄屏时叠到上面）：品牌、环境标识（启动参数给了才有）、页面、当前用户与退出登录。
export function Shell({ me, page, pool, children }: { me: Me; page: Page; pool: string; children: ReactNode }) {
  const { whoIs, settled } = usePeople();
  const at = UNDER[page] ?? page;
  // 「高级」：开着还是收着记在这个浏览器里；换到里面某一页时总是打开，不然看不到自己在哪
  const inside = MORE.includes(at);
  const [open, setOpen] = useState(() => inside || localStorage.getItem(MORE_KEPT) === "1");
  useEffect(() => setOpen(inside || localStorage.getItem(MORE_KEPT) === "1"), [inside]);
  const flip = (next: boolean) => {
    setOpen(next);
    localStorage.setItem(MORE_KEPT, next ? "1" : "");
  };
  return (
    <div className="app">
      <aside className="side">
        <Brand env={me.environment} />
        <nav className="side-nav" aria-label="页面">
          <NavList pages={NAV} at={at} pool={pool} />
          <details className="side-more" open={open}>
            <summary onClick={(e) => { e.preventDefault(); flip(!open); }}>高级</summary>
            <NavList pages={MORE} at={at} pool={pool} />
          </details>
        </nav>
        <div className="side-user">
          {/* 名单读到之前不先写编号再换成名字；空格占住这一行 */}
          <div className="who" title={me.sub}>{settled ? whoIs(me.sub) : "\u00a0"}</div>
          <div className="role-line">
            <span>{me.role === "operator" ? "操作员" : "查看者"}</span>
            <a href={signOutUrl()}>退出登录</a>
          </div>
          <a href={hrefOf("roles")} aria-current={page === "roles" ? "page" : undefined}>谁能用控制台</a>
        </div>
      </aside>
      <main id="main" className="main" tabIndex={-1}>
        {children}
      </main>
    </div>
  );
}

// 顶栏加正文：标题、这一页在看哪个池（页面用 PoolScope 放进来）、搜索或执行操作。
export function PageFrame({ title, page, onPalette, children }: { title: string; page: Page; onPalette: () => void; children: ReactNode }) {
  const [slot, setSlot] = useState<HTMLElement | null>(null);
  return (
    <ScopeSlot.Provider value={slot}>
      <header className="topbar">
        <h1>{title}</h1>
        {page === "help" ? null : <PageHelpButton page={page} />}
        <div className="scope" ref={setSlot} />
        <button type="button" className="btn palette-open" aria-keyshortcuts="Control+K Meta+K" onClick={onPalette}>
          <svg viewBox="0 0 16 16" aria-hidden="true" focusable="false"><path d="M7 11.5a4.5 4.5 0 1 0 0-9 4.5 4.5 0 0 0 0 9ZM10.5 10.5 14 14" /></svg>
          <span className="palette-open-text">搜索或执行操作</span>
          <kbd aria-hidden="true">Ctrl K</kbd>
        </button>
      </header>
      {children}
    </ScopeSlot.Provider>
  );
}

// 还没有 /v1/me 的时候：框架先出来（只有品牌），正文是骨架。
export function ShellSkeleton({ children }: { children: ReactNode }) {
  return (
    <div className="app">
      <aside className="side">
        <Brand />
      </aside>
      <main id="main" className="main" tabIndex={-1}>
        {children}
      </main>
    </div>
  );
}

// 整页居中的卡：登录过期、不在名单上、后端不应答。这时还没有 /v1/me，所以没有环境标识。
export function CenterPage({ children }: { children: ReactNode }) {
  return <main id="main" className="center-page" tabIndex={-1}>{children}</main>;
}

export function ExpiredCard({ looped }: { looped: boolean }) {
  return (
    <section className="center-card" aria-labelledby="exp-h">
      <div className="muted">IDP Gateway 运维控制台</div>
      <h1 id="exp-h">登录已过期</h1>
      <p>你有一阵没有操作了。重新登录之后会回到刚才这一页。</p>
      {looped ? (
        <p>刚登录过，控制台仍然不接受这个会话的令牌（受众或签发者不对？）。再登录一次，仍然不行请联系仓库所有者。</p>
      ) : (
        <p role="status">正在转到登录…</p>
      )}
      <div className="row">
        <a className="btn btn-primary" href={loginUrl()}>
          重新登录
        </a>
      </div>
    </section>
  );
}

// 不在名单上：403 的正文是 {"error":"forbidden","sub":…}（令牌验过，sub 是这个人自己的），显示它并能复制，好发给所有者。
// 没有 sub 时（旧后端）退回只写文字。
export function DeniedCard({ sub }: { sub?: string }) {
  return (
    <section className="center-card" aria-labelledby="deny-h">
      <div className="muted">IDP Gateway 运维控制台</div>
      <h1 id="deny-h">这个账号不在名单上</h1>
      <p>你已经登录了，但控制台的名单里没有这个账号，所以什么都看不到。</p>
      {sub ? (
        <div className="panel">
          <div className="muted">你的账号</div>
          <div className="row">
            <span className="mono">{sub}</span>
            <CopyButton value={sub} label="账号" />
          </div>
        </div>
      ) : null}
      <p>要用控制台，把你登录用的账号（登录页上的用户名或账号 id）发给仓库所有者，由他加进名单。</p>
      <div className="row">
        <a className="btn" href={signOutUrl()}>
          换一个账号登录
        </a>
      </div>
    </section>
  );
}

export function BackendDownCard({ error, onRetry }: { error: Failure; onRetry: () => void }) {
  const noAnswer = error.status === 0;
  return (
    <section className="center-card" aria-labelledby="down-h">
      <div className="muted">IDP Gateway 运维控制台</div>
      <h1 id="down-h">{noAnswer ? "控制台后端没有应答" : "控制台后端出错了"}</h1>
      <p>
        {noAnswer
          ? "页面打开了，但连不上它背后的控制台服务。服务没起来，或者前面的代理断了。"
          : "控制台服务答了，但答的是一个错误。"}
      </p>
      <div className="row">
        <button type="button" className="btn btn-primary" onClick={onRetry}>
          重试
        </button>
      </div>
      <TechDetails>{error.message}</TechDetails>
    </section>
  );
}
