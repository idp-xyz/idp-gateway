import { useEffect, useState } from "react";
import { getMe, getOverview, loginUrl, type Failure, type Me, type PoolOverview } from "./api";
import { PAGES, hrefOf, useRoute, type Page } from "./router";
import { ErrorNotice, Notice, type Ctx } from "./ui";
import { Overview } from "./pages/Overview";
import { Requests } from "./pages/Requests";
import { Blocks } from "./pages/Blocks";
import { Limits } from "./pages/Limits";
import { Changes } from "./pages/Changes";
import { Egress } from "./pages/Egress";

const TITLES: Record<Page, string> = {
  overview: "总览",
  requests: "请求",
  blocks: "封禁",
  limits: "额度",
  changes: "修改记录",
  egress: "出站",
};

export function App() {
  const route = useRoute();
  const [me, setMe] = useState<Me | null>(null);
  const [meError, setMeError] = useState<Failure | null>(null);
  const [pools, setPools] = useState<PoolOverview[] | null>(null);
  const [poolsError, setPoolsError] = useState("");

  // 先读 /v1/me：不在名单上（403）或登录过期（401）时，后面的页面一个也不发请求。
  useEffect(() => {
    void getMe().then((r) => {
      if (r.ok) {
        // 登录成功了：下一次过期要重新计「30 秒内送去过几次」。
        sessionStorage.removeItem("idp-ops-login-at");
        setMe(r.data);
      } else {
        setMeError(r);
      }
    });
  }, []);

  // 没有会话（401）就把浏览器送去登录。页面本身是不要登录的静态壳：会话 cookie 是 SameSite=Strict，带不进「从 Gatekeeper 跳回来」的那一连串
  // 导航（deploy/install/README.md「运维控制台」，2026-12-03 量到：由代理在 /ops/ 上拦着，登录后回到 /ops/ 又被拦，转圈），
  // 所以由页面自己在同源的请求得到 401 之后去登录。上一次送去之后一直没有登录成功（/v1/me 没有成功过），又在 30 秒内得到 401，就不再送：
  // 控制台拒绝一个有效会话的令牌时（受众不对之类），不然会在登录与页面之间无限转圈，这时把话说出来。登录成功一次就清掉这个记号。
  const [loginLooped, setLoginLooped] = useState(false);
  useEffect(() => {
    if (meError?.status !== 401) return;
    const last = Number(sessionStorage.getItem("idp-ops-login-at") ?? "0");
    if (Date.now() - last < 30_000) {
      setLoginLooped(true);
      return;
    }
    sessionStorage.setItem("idp-ops-login-at", String(Date.now()));
    window.location.assign(loginUrl());
  }, [meError]);

  // 各页的池下拉都从总览取名字与种类；每页自己另读它要的数据。
  useEffect(() => {
    if (!me) return;
    void getOverview().then((r) => (r.ok ? setPools(r.data.pools) : setPoolsError(r.message)));
  }, [me]);

  useEffect(() => {
    document.title = `${TITLES[route.page]} · idp-gateway 控制台`;
  }, [route.page]);

  if (meError) {
    return (
      <main>
        <h1>idp-gateway 控制台</h1>
        {meError.status === 401 && !loginLooped ? null : <ErrorNotice error={meError} />}
        {meError.status === 403 ? <p>你的账号不在控制台的名单上。请联系仓库所有者。</p> : null}
        {meError.status === 401 && !loginLooped ? <p role="status">正在转到登录…</p> : null}
        {meError.status === 401 && loginLooped ? (
          <p>
            刚登录过，控制台仍然不接受这个会话的令牌（受众或签发者不对？）。<a href={loginUrl()}>再登录一次</a>，仍然不行请联系仓库所有者。
          </p>
        ) : null}
      </main>
    );
  }
  if (!me) {
    return (
      <main>
        <h1>idp-gateway 控制台</h1>
        <p role="status">加载中…</p>
      </main>
    );
  }

  const ctx: Ctx = { canWrite: me.role === "operator", pools, poolsError };
  return (
    <>
      <header className="top">
        <h1>idp-gateway 控制台</h1>
        <p className="who">
          {me.sub}（{me.role === "operator" ? "操作员" : "查看者"}）
        </p>
      </header>
      <nav aria-label="页面">
        <ul>
          {PAGES.map((p) => (
            <li key={p}>
              <a href={hrefOf(p)} aria-current={route.page === p ? "page" : undefined}>
                {TITLES[p]}
              </a>
            </li>
          ))}
        </ul>
      </nav>
      <main>
        {!ctx.canWrite ? <Notice tone="unknown">只读：你是查看者，可以看到所有内容，没有修改的按钮。</Notice> : null}
        {poolsError ? <ErrorNotice error={`读不到池清单：${poolsError}`} /> : null}
        <h2>{TITLES[route.page]}</h2>
        {/* key 让换页时状态重置；页面内部改筛选条件不换 key */}
        {route.page === "overview" ? <Overview key="overview" ctx={ctx} /> : null}
        {route.page === "requests" ? <Requests key="requests" ctx={ctx} params={route.params} /> : null}
        {route.page === "blocks" ? <Blocks key={"blocks" + route.params.toString()} ctx={ctx} params={route.params} /> : null}
        {route.page === "limits" ? <Limits key="limits" ctx={ctx} params={route.params} /> : null}
        {route.page === "changes" ? <Changes key="changes" ctx={ctx} params={route.params} /> : null}
        {route.page === "egress" ? <Egress key="egress" ctx={ctx} /> : null}
      </main>
    </>
  );
}
