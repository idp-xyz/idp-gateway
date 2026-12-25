import { useCallback, useEffect, useState } from "react";
import { HelpMissing, HelpPanel, HowTo } from "./helpui";
import { useHelpLib } from "./helpstore";
import { readErrorHelp } from "./helpmap";
import { getMe, getOverview, loginUrl, useReachability, type Failure, type Me, type PoolOverview } from "./api";
import { setSharedPool, useRoute, useSharedPool } from "./router";
import { Palette } from "./palette";
import { BackendDownCard, CenterPage, DeniedCard, ExpiredCard, PageFrame, Shell, ShellSkeleton, SkipLink, titleOf } from "./shell";
import { LoadError, Loading, Notice, TechDetails, type Ctx } from "./ui";
import { Home } from "./pages/Home";
import { Trouble } from "./pages/Trouble";
import { Stop } from "./pages/Stop";
import { Publish } from "./pages/Publish";
import { Overview } from "./pages/Overview";
import { Requests } from "./pages/Requests";
import { Callers } from "./pages/Callers";
import { Routes } from "./pages/Routes";
import { Onboard } from "./pages/Onboard";
import { Access } from "./pages/Access";
import { Limits } from "./pages/Limits";
import { RuleForm } from "./pages/RuleForm";
import { Pool } from "./pages/Pool";
import { Changes } from "./pages/Changes";
import { Roles } from "./pages/Roles";

export function App() {
  const route = useRoute();
  const sharedPool = useSharedPool();
  const reach = useReachability();
  const [me, setMe] = useState<Me | null>(null);
  const [meError, setMeError] = useState<Failure | null>(null);
  const [pools, setPools] = useState<PoolOverview[] | null>(null);
  const [poolsError, setPoolsError] = useState<Failure | null>(null);
  // 「重试」把这个数加一：重读 /v1/me 与池清单，页面换 key 重新读。
  const [attempt, setAttempt] = useState(0);
  const retry = useCallback(() => {
    setMeError(null);
    setPoolsError(null);
    setAttempt((n) => n + 1);
  }, []);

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
  }, [attempt]);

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
    void getOverview().then((r) => (r.ok ? (setPools(r.data.pools), setPoolsError(null)) : setPoolsError(r)));
  }, [me, attempt]);

  // 地址里带着池就记下它：换页时导航链接带着它走。
  const urlPool = route.params.get("pool");
  useEffect(() => {
    if (urlPool) setSharedPool(urlPool);
  }, [urlPool]);

  useEffect(() => {
    document.title = `${titleOf(route.page, route.params)} · idp-gateway 控制台`;
  }, [route.page, route.params]);

  const [palette, setPalette] = useState(false);
  useEffect(() => {
    if (!me) return;
    const on = (e: KeyboardEvent) => {
      if (e.key.toLowerCase() !== "k" || !(e.ctrlKey || e.metaKey) || e.altKey || e.shiftKey) return;
      // 有确认框开着时不叠一层
      if (document.querySelector("dialog[open]:not(.palette)")) return;
      e.preventDefault();
      setPalette((v) => !v);
    };
    window.addEventListener("keydown", on);
    return () => window.removeEventListener("keydown", on);
  }, [me]);

  if (meError) {
    return (
      <>
        <SkipLink />
        <CenterPage>
          {meError.status === 401 ? <ExpiredCard looped={loginLooped} /> : null}
          {meError.status === 403 ? <DeniedCard sub={typeof meError.body.sub === "string" ? meError.body.sub : undefined} /> : null}
          {meError.status !== 401 && meError.status !== 403 ? <BackendDownCard error={meError} onRetry={retry} /> : null}
        </CenterPage>
      </>
    );
  }
  if (!me) {
    return (
      <>
        <SkipLink />
        <ShellSkeleton>
          <h1>加载中…</h1>
          <Loading label="正在读取登录信息" lines={4} />
        </ShellSkeleton>
      </>
    );
  }

  // 池清单读不到：只在这里说一遍（总览自己读总览，它说它的）。后端整个不应答时由下面那条总的提示说。
  const poolsProblem = poolsError && route.page !== "overview" && route.page !== "home" && poolsError.status !== 0 ? poolsError : null;
  const ctx: Ctx = { canWrite: me.role === "operator", sub: me.sub, site: me.site ?? {}, pools, poolsError: poolsError?.message ?? "" };
  return (
    <>
      <SkipLink />
      <Shell me={me} page={route.page} pool={sharedPool}>
        <PageFrame title={titleOf(route.page, route.params)} page={route.page} onPalette={() => setPalette(true)}>
        {!ctx.canWrite ? (
          <Notice tone="unknown">
            <strong>你是查看者：</strong> 所有内容都能看，不能修改。要修改请找操作员。
          </Notice>
        ) : null}
        {reach.down ? (
          <Notice
            tone="alarm"
            action={
              <button type="button" className="btn btn-sm" onClick={retry}>
                重试
              </button>
            }
          >
            <strong>控制台后端没有应答。</strong> 下面的内容可能已经过时；连上之后再点各页的「重试」或刷新。 <HowTo to={readErrorHelp(0)} />
          </Notice>
        ) : null}
        {reach.down ? <TechDetails>{reach.message}</TechDetails> : null}
        {poolsProblem ? <LoadError what="池清单" error={poolsProblem} onRetry={retry} /> : null}
        {/* key 让换页时状态重置；页面自己改筛选条件不换 key（route.rev 只在地址被别人改了时变） */}
        {route.page === "home" ? <Home key={"home" + attempt + route.rev} ctx={ctx} params={route.params} /> : null}
        {route.page === "trouble" ? <Trouble key={"trouble" + attempt + route.rev} ctx={ctx} params={route.params} /> : null}
        {route.page === "stop" ? <Stop key={"stop" + attempt + route.rev} ctx={ctx} params={route.params} /> : null}
        {route.page === "publish" ? <Publish key={"publish" + attempt + route.rev} ctx={ctx} params={route.params} /> : null}
        {route.page === "overview" ? <Overview key={"overview" + attempt + route.rev} ctx={ctx} params={route.params} /> : null}
        {route.page === "requests" ? <Requests key={"requests" + attempt + route.rev} ctx={ctx} params={route.params} /> : null}
        {route.page === "callers" ? <Callers key={"callers" + attempt + route.rev} ctx={ctx} params={route.params} /> : null}
        {route.page === "routes" ? <Routes key={"routes" + attempt + route.rev} ctx={ctx} params={route.params} /> : null}
        {route.page === "onboard" ? <Onboard key={"onboard" + attempt + route.rev} ctx={ctx} params={route.params} /> : null}
        {route.page === "access" ? <Access key={"access" + attempt + route.rev} ctx={ctx} params={route.params} /> : null}
        {route.page === "limits" ? <Limits key={"limits" + attempt + route.rev} ctx={ctx} params={route.params} /> : null}
        {route.page === "rule" ? <RuleForm key={"rule" + attempt + route.rev} ctx={ctx} params={route.params} /> : null}
        {route.page === "pool" ? <Pool key={"pool" + attempt + route.rev} ctx={ctx} params={route.params} /> : null}
        {route.page === "changes" ? <Changes key={"changes" + attempt + route.rev} ctx={ctx} params={route.params} /> : null}
        {route.page === "roles" ? <Roles key={"roles" + attempt + route.rev} ctx={ctx} params={route.params} /> : null}
        {route.page === "help" ? <Help key={"help" + route.rev} params={route.params} /> : null}
        </PageFrame>
      </Shell>
      <HelpPanel />
      <Palette open={palette} onClose={() => setPalette(false)} ctx={ctx} pool={sharedPool} />
    </>
  );
}

function Help({ params }: { params: URLSearchParams }) {
  const { lib, failed } = useHelpLib(true);
  return lib ? <lib.HelpPage params={params} /> : <HelpMissing failed={failed} />;
}
