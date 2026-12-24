// 发布接口（#/publish?pool=…，docs/adr/ADR-0044.md）：改和发布在 Fabric 里做，这一页接着往下看：生效没有、和上一次差在哪、客户文档换没换。
// 每 15 秒自己再看一次，发布完不用刷新。它不改任何东西。
import { useEffect, useState, type ReactNode } from "react";
import { getDocs, getFabricStatus, getPoolReleases, getReleaseDiff, type Docs, type FabricStatus, type PoolReleases, type ReleaseDiff } from "../api";
import { hrefOf } from "../router";
import { Badge, LoadError, Loading, Notice, PoolScope, Time, ago, usePoolChoice, type Ctx } from "../ui";
import { docsText } from "../wording";
import { n0 } from "./overview/traffic";
import { useRead } from "./pool/read";
import { fabricStateText, fabricTone, releaseStateText, releaseTone } from "./pool/words";

const AGAIN_MS = 15_000;

export function Publish({ ctx, params }: { ctx: Ctx; params: URLSearchParams }) {
  const [pools, pool, setPool] = usePoolChoice(ctx.pools, "any", params, "publish");
  const kind = pools.find((p) => p.name === pool)?.kind;
  const [round, setRound] = useState(0);
  useEffect(() => {
    const id = window.setInterval(() => {
      if (!document.hidden) setRound((n) => n + 1);
    }, AGAIN_MS);
    return () => window.clearInterval(id);
  }, []);
  const [list, retry] = useRead<PoolReleases>(() => getPoolReleases(pool, 20), [pool, round], pool !== "");
  const current = list.kind === "ok" ? (list.data.releases.find((r) => r.current) ?? null) : null;
  // 最近一次没有生效的（失败了，或者还在做）：比在用的新，要说出来
  const newest = list.kind === "ok" ? list.data.releases[0] : undefined;
  const number = list.kind === "ok" ? list.data.current : null;
  const [diff] = useRead<ReleaseDiff>(() => getReleaseDiff(pool, number ?? 0), [pool, number], number !== null);
  const [fabric] = useRead<FabricStatus>(() => getFabricStatus(pool), [pool, round], pool !== "");
  const last = fabric.kind === "ok" ? fabric.data.last_intent : null;
  if (ctx.pools && !pool) return <p className="empty">池清单是空的。</p>;
  return (
    <div className="stack">
      {pools.length > 1 ? <PoolScope pools={pools} value={pool} onChange={setPool} /> : null}
      <nav aria-label="位置" className="crumbs"><a href={hrefOf("home")}>首页</a> / 发布接口</nav>
      <ol className="flow">
        <Step n={1} title="在 Fabric 里改和发布">
          <p>接口的地址、方法、后端都在 Fabric 里定。改好、批准、点发布，网关这边不用做什么。</p>
          {ctx.site.fabric_url ? <p><a className="btn btn-primary" href={ctx.site.fabric_url} target="_blank" rel="noopener">打开 Fabric<span className="sr-only">（新标签页）</span></a></p> : <p className="muted">这台控制台没有配 Fabric 的地址，从你平时的入口打开它。</p>}
          {fabric.kind === "none" ? <Notice tone="unknown">{pool} 没有接上 Fabric 的状态，多半由人用命令发布。发布完照样看第 2 步。</Notice> : null}
        </Step>
        <Step n={2} title="看它生效没有">
          {last ? (
            <p>
              Fabric 最近一次发布在 <Time iso={last.received_at} />（{ago(last.received_at)}）：<Badge tone={fabricTone(last)}>{fabricStateText(last.state)}</Badge>{last.terminal ? "" : "，还没有结束"}
            </p>
          ) : null}
          {list.kind === "loading" ? <Loading label="正在读在用的发布" lines={2} /> : null}
          {list.kind === "error" ? <LoadError what="在用的发布" error={list.failure} onRetry={retry} /> : null}
          {list.kind === "none" ? <p className="muted">控制台没有接上这个池的发布历史。</p> : null}
          {list.kind === "ok" && number === null ? <p>还没有生效过的发布。</p> : null}
          {newest && !newest.current && newest.number > (number ?? 0) ? (
            <p><Badge tone={releaseTone(newest.state)}>{releaseStateText(newest.state)}</Badge> 最近一次是 #{newest.number}{newest.reason ? `：${newest.reason}` : ""}。</p>
          ) : null}
          {number !== null ? (
            <>
              <p>现在在用的是发布 <strong>#{number}</strong>{current?.finished_at ? <>，<Time iso={current.finished_at} /> 生效（{ago(current.finished_at)}）</> : null}。</p>
              {diff.kind === "ok" ? <p>{changed(diff.data)}</p> : null}
              <p className="row">
                <a className="link-inline" href={hrefOf("pool", { pool })}>看改了什么</a>
                <a className="link-inline" href={hrefOf("routes", { pool })}>看现在有哪些接口</a>
              </p>
            </>
          ) : null}
        </Step>
        {kind === "ingress" ? <DocsStep pool={pool} number={number} round={round} url={ctx.site.docs_url} /> : null}
      </ol>
      <p className="muted">这一页每 15 秒自己再看一次。</p>
    </div>
  );
}

function changed(d: ReleaseDiff): string {
  if (!d.diff) return "这是第一次发布，没有上一次可比。";
  const { added, removed, changed: edited } = d.diff;
  const parts = [added.length ? `多了 ${n0(added.length)} 个接口` : "", removed.length ? `少了 ${n0(removed.length)} 个` : "", edited.length ? `改了 ${n0(edited.length)} 个` : ""].filter(Boolean);
  return parts.length ? `比上一次（#${d.against}）${parts.join("，")}。` : `接口和上一次（#${d.against}）一样，变的是别的设置。`;
}

function DocsStep({ pool, number, round, url }: { pool: string; number: number | null; round: number; url?: string }) {
  const [docs, retry] = useRead<Docs>(() => getDocs(pool), [pool, round]);
  const open = url ? <p><a className="link-inline" href={url} target="_blank" rel="noopener">打开客户文档<span className="sr-only">（新标签页）</span></a></p> : null;
  let body: ReactNode;
  if (docs.kind === "loading") body = <Loading label="正在看客户文档" lines={2} />;
  else if (docs.kind === "error") body = <LoadError what="客户文档的状态" error={docs.failure} onRetry={retry} />;
  else if (docs.kind === "none") body = <p>客户文档没有接上自动更新。接口变了，在<a href={hrefOf("onboard", { pool })}>接入客户</a>页下载文档站网页，再换到网站上。</p>;
  else {
    const t = docsText(docs.data.status, number);
    body = <><p><Badge tone={t.tone}>{t.state}</Badge> {t.text}</p>{docs.data.status?.written_at ? <p className="muted">网上那一页写于 <Time iso={docs.data.status.written_at} />。</p> : null}</>;
  }
  return <Step n={3} title="客户文档跟着换">{body}{open}</Step>;
}

function Step({ n, title, children }: { n: number; title: string; children: ReactNode }) {
  return (
    <li className="panel stack">
      <h2><span className="flow-n" aria-hidden="true">{n}</span>{title}</h2>
      {children}
    </li>
  );
}
