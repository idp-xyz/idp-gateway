import { useEffect, useState } from "react";
import { getMe, getOverview, type Failure, type Me, type PoolOverview } from "./api";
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
    void getMe().then((r) => (r.ok ? setMe(r.data) : setMeError(r)));
  }, []);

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
        <ErrorNotice error={meError} />
        {meError.status === 403 ? <p>你的账号不在控制台的名单上。请联系仓库所有者。</p> : null}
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
