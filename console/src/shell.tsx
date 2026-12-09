import type { ReactNode } from "react";
import { loginUrl, signOutUrl, type Failure, type Me } from "./api";
import { hrefOf, type Page } from "./router";
import { CopyButton, TechDetails } from "./ui";

export const TITLES: Record<Page, string> = {
  overview: "总览",
  requests: "请求",
  limits: "限流与封禁",
  rule: "限流与封禁",
  pool: "池",
  changes: "修改记录",
  audit: "出站审计",
  roles: "谁能用控制台",
};
// 页面的标题（h1 与浏览器标签）：添加与修改规则是同一个页面，按地址里有没有 id 区分。
export const titleOf = (page: Page, params: URLSearchParams) => (page === "rule" ? (params.get("id") ? "修改额度规则" : "添加额度规则") : TITLES[page]);

// 左侧导航：次序固定。「谁能用控制台」在用户那一块里，添加与修改规则算在限流与封禁下面。
const NAV: Page[] = ["overview", "requests", "limits", "pool", "changes", "audit"];
const NO_POOL: Page[] = ["overview", "audit", "roles"];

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

// 左侧固定导航（窄屏时叠到上面）：品牌、环境标识（启动参数给了才有）、页面、当前用户与退出登录。
export function Shell({ me, page, pool, children }: { me: Me; page: Page; pool: string; children: ReactNode }) {
  return (
    <div className="app">
      <aside className="side">
        <Brand env={me.environment} />
        <nav className="side-nav" aria-label="页面">
          <ul>
            {NAV.map((p) => (
              <li key={p}>
                {/* 池的选择跟着走：换页时地址里带着最近选的池；限流与封禁默认打开封禁标签 */}
                <a
                  href={hrefOf(p, NO_POOL.includes(p) ? {} : { pool, tab: p === "limits" ? "blocks" : undefined })}
                  aria-current={page === p || (page === "rule" && p === "limits") ? "page" : undefined}
                >
                  {TITLES[p]}
                </a>
              </li>
            ))}
          </ul>
        </nav>
        <div className="side-user">
          <div className="who" title={me.sub}>{me.sub}</div>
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
