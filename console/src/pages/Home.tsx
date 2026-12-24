// 首页（docs/adr/ADR-0044.md）：先说现在有没有事，再问要办什么，最后是最近谁在调、谁调不通。
// 它只带人去对的页面，自己什么也不改。分层图在「总览」。
import { useCallback, useEffect, useMemo, useState } from "react";
import { getOverview, getStats, type Failure, type Overview, type StatsReport } from "../api";
import { useCallerNames } from "../names";
import { hrefOf, type Page } from "../router";
import { DataTable, columnsOf } from "../table/DataTable";
import { useTableState, type Sorts } from "../table/useTableState";
import { Badge, LoadError, Loading, Time, type Ctx } from "../ui";
import { AttentionRow } from "./overview/Attention";
import { n0, share } from "./overview/traffic";

const REFRESH_MS = 30_000;
const DAY_MS = 24 * 3600_000;
// 首页只写要处理的，最多这么几件；要留意的只报个数，免得把要办的事挤到下面去
const URGENT = 3;

export function Home({ ctx, params }: { ctx: Ctx; params: URLSearchParams }) {
  const [now, setNow] = useState<Overview | null>(null);
  const [nowError, setNowError] = useState<Failure | null>(null);
  const [stats, setStats] = useState<StatsReport | null>(null);
  const [statsError, setStatsError] = useState<Failure | null>(null);
  const load = useCallback(async () => {
    await Promise.all([
      getOverview().then((r) => (r.ok ? (setNow(r.data), setNowError(null)) : setNowError(r))),
      getStats({ since: new Date(Date.now() - DAY_MS).toISOString(), callers: 50 }).then((r) => (r.ok ? (setStats(r.data), setStatsError(null)) : setStatsError(r))),
    ]);
  }, []);
  useEffect(() => {
    void load();
    const id = window.setInterval(() => {
      if (!document.hidden) void load();
    }, REFRESH_MS);
    return () => window.clearInterval(id);
  }, [load]);
  return (
    <div className="stack">
      <Now data={now} error={nowError} retry={() => void load()} />
      <div className="home">
        <Tasks site={ctx.site} creates={!!ctx.site.onboarding && ctx.canWrite} />
        <Who ctx={ctx} params={params} stats={stats} error={statsError} retry={() => void load()} />
      </div>
    </div>
  );
}

function Now({ data, error, retry }: { data: Overview | null; error: Failure | null; retry: () => void }) {
  if (!data) return error ? <LoadError what="网关现在的状态" error={error} onRetry={retry} /> : <Loading label="正在看网关现在的状态" lines={1} />;
  const items = data.attention;
  const urgent = items.filter((i) => i.severity === "action");
  const actions = urgent.length;
  const watches = items.length - actions;
  const shown = urgent.slice(0, URGENT);
  return (
    <section className="panel panel-flush home-now" aria-labelledby="home-now-h" data-state={actions ? "action" : "ok"}>
      <div className="home-now-head">
        <h2 id="home-now-h">{actions ? `有 ${actions} 件事要处理` : "网关正常，没有要处理的事"}</h2>
        <span className="muted">{watches ? `${watches} 件要留意，` : ""}读于 <Time iso={data.generated_at} clock />{error ? "，之后没有读到" : ""}</span>
        <a className="link-inline" href={hrefOf("overview")}>{items.length > shown.length ? `看全部 ${items.length} 件` : "看总览"}</a>
      </div>
      {shown.length ? (
        <ul className="attn-list">
          {shown.map((i) => <AttentionRow key={i.pool + i.kind} item={i} inbound={data.pools.find((p) => p.name === i.pool)?.kind === "ingress"} />)}
        </ul>
      ) : null}
    </section>
  );
}

const ICON = {
  onboard: "M8 9a3 3 0 1 0 0-6 3 3 0 0 0 0 6ZM2.5 17c.5-3.2 2.6-5 5.5-5 1 0 1.9.2 2.7.6M15 11v6M12 14h6",
  trouble: "M8.5 14a5.5 5.5 0 1 0 0-11 5.5 5.5 0 0 0 0 11ZM12.5 12.5 17 17M8.5 6v3M8.5 11.2v.1",
  stop: "M10 17.5a7.5 7.5 0 1 0 0-15 7.5 7.5 0 0 0 0 15ZM4.7 4.7l10.6 10.6",
  publish: "M10 13V3.5M6 7l4-4 4 4M3 12.5V17h14v-4.5",
};
const task = (page: Page, icon: string, title: string, text: string) => ({ page, icon, title, text });

function Tasks({ site, creates }: { site: Ctx["site"]; creates: boolean }) {
  const tasks = [
    task("onboard", ICON.onboard, "接一个客户", `填名字、选能调的应用，${creates ? "当场建好账号，拿到" : "拿到建账号的命令和"}一份能直接发给对方的说明。`),
    task("trouble", ICON.trouble, "客户说调不通", "选是哪个客户，告诉你卡在哪一步、这边做什么、怎么回对方。"),
    task("stop", ICON.stop, "停掉一个客户", "从下一个请求起不让它进来，随时能恢复。"),
    task("publish", ICON.publish, "发布接口", `在 Fabric 里改和发布，回来看生效没有${site.docs_url ? "、客户文档更新没有" : ""}。`),
  ];
  return (
    <section className="panel panel-flush" aria-labelledby="home-tasks-h">
      <div className="panel-title"><h2 id="home-tasks-h">要办什么</h2></div>
      <ul className="tasks">
        {tasks.map((t) => (
          <li key={t.page}>
            <svg viewBox="0 0 20 20" aria-hidden="true" focusable="false"><path d={t.icon} /></svg>
            <div>
              <a href={hrefOf(t.page)}>{t.title}</a>
              <p>{t.text}</p>
            </div>
          </li>
        ))}
      </ul>
    </section>
  );
}

type Caller = { pool: string; id: string; name?: string; tenant?: string; requests: number; failed: number };
const SORTS: Sorts = { name: "up", requests: "down", failed: "down" };
const col = columnsOf<Caller>();
const COLUMNS = col.columns([
  col.accessor((c) => c.name ?? c.id, {
    id: "name",
    header: "谁",
    meta: { className: "wrap" },
    cell: ({ row: { original: c } }) => <>{c.name ?? <span className="mono">{c.id}</span>}<span className="cell-sub">{c.tenant ?? "没有登记名字"}</span></>,
  }),
  col.accessor("requests", { id: "requests", header: "请求", meta: { num: true }, cell: ({ row: { original: c } }) => n0(c.requests) }),
  col.accessor("failed", {
    id: "failed",
    header: "没成功",
    meta: { num: true },
    cell: ({ row: { original: c } }) => (c.failed ? <>{n0(c.failed)}<span className="cell-sub">占 {share(c.failed, c.requests)}</span></> : <span className="muted">0</span>),
  }),
  col.display({
    id: "do",
    header: () => <span className="sr-only">能做的事</span>,
    meta: { className: "to", label: "能做的事" },
    cell: ({ row: { original: c } }) => <a className="link-inline" href={hrefOf("trouble", { pool: c.pool, who: c.id })} aria-label={`查 ${c.name ?? c.id} 为什么调不通`}>查原因</a>,
  }),
]);

// 最近 24 小时从入口池进来的。没成功的多的在前：来电话的多半是它们。
function Who({ ctx, params, stats, error, retry }: { ctx: Ctx; params: URLSearchParams; stats: StatsReport | null; error: Failure | null; retry: () => void }) {
  const names = useCallerNames();
  const state = useTableState({ page: "home", params, sorts: SORTS, by: "failed", size: 10 });
  const inbound = useMemo(() => new Set((ctx.pools ?? []).filter((p) => p.kind === "ingress").map((p) => p.name)), [ctx.pools]);
  const rows = useMemo(
    () =>
      (stats?.callers.items ?? [])
        .flatMap((c): Caller[] => (c.id && inbound.has(c.pool) ? [{ pool: c.pool, id: c.id, name: names.find(c.id)?.name, tenant: names.find(c.id)?.tenant_name, requests: c.requests, failed: c.denied + c.gateway_5xx }] : []))
        .sort((a, b) => b.requests - a.requests),
    [stats, inbound, names],
  );
  const failing = rows.filter((r) => r.failed > 0).length;
  return (
    <section className="panel panel-flush" aria-labelledby="home-who-h">
      <div className="panel-title">
        <h2 id="home-who-h">最近 24 小时谁在调</h2>
        {rows.length ? <small>{rows.length} 个{failing ? `，${failing} 个有没成功的` : "，都成功了"}</small> : null}
        <a className="link-inline home-all" href={hrefOf("callers")}>看全部调用方</a>
      </div>
      {error && !stats ? <div className="panel-note"><LoadError what="最近的请求数" error={error} onRetry={retry} /></div> : null}
      {!stats && !error ? <div className="panel-note"><Loading label="正在读取最近的请求数" lines={3} /></div> : null}
      {stats && rows.length === 0 ? <p className="panel-note"><Badge tone="unknown">没有</Badge> 最近 24 小时没有客户的请求。</p> : null}
      {rows.length ? <DataTable label="最近 24 小时谁在调" className="home-who" columns={COLUMNS} data={rows} rowId={(r) => `${r.pool} ${r.id}`} state={state} unit="个" sticky={false} /> : null}
    </section>
  );
}
