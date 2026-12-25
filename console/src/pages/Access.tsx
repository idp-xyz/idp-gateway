// 接口权限（#/callers/access?pool=…&app=…&kind=…&who=…，docs/adr/ADR-0045.md）：一个应用的哪些接口给谁调。
// 左边是谁：没有单独设的客户在最上面，下面是单独设过的；右边勾接口，改的先留在页面上，确认之后才生效。
// add=<接口编号 方法> 是从别的页带来的「给它开通这一个」：先勾好，等人确认。
import { useCallback, useEffect, useMemo, useState } from "react";
import { getGrants, getPoolReleases, getReleaseRoutes, getRequestPage, type Failure, type Grant, type GrantTable, type PoolReleases, type ReleaseRoutes, type RequestRow } from "../api";
import { pick } from "../requestwords";
import { hrefOf, updateParams, useParam } from "../router";
import { Badge, Field, Filters, LoadError, Loading, Notice, Person, PoolScope, SearchBox, TechDetails, TestMark, Time, usePoolChoice, type Ctx } from "../ui";
import { isTestBackend, spaced } from "../wording";
import type { WriteProblem } from "../writes";
import { WriteResult } from "../writeui";
import { ChooseWho, RemoveDialog, SaveDialog, type Removing, type Saving } from "./access/Dialogs";
import { changeOf, entryOf, ifacesOf, isRead, keysOf, nextAfter, openCount, sameTarget, usedBy, usedByAll, withoutIds, type Iface, type Target, type Used } from "./access/model";
import { Picker } from "./access/Picker";
import { asTarget, EVERYONE, ROWS, ruleName, useWho, weekAgo, type Who } from "./access/who";
import { n0 } from "./overview/traffic";
import { useRead } from "./pool/read";

const draftKey = (app: string, t: Target) => `${app}\n${t.kind}\n${t.value}`;
const targetIn = (params: URLSearchParams): Target => {
  const kind = params.get("kind");
  const value = (params.get("who") ?? "").trim();
  return (kind === "subject" || kind === "tenant") && value ? { kind, value } : EVERYONE;
};

export function Access({ ctx, params }: { ctx: Ctx; params: URLSearchParams }) {
  const [pools, pool, setPool] = usePoolChoice(ctx.pools, "ingress", params, "access");
  const [list, retryList] = useRead<PoolReleases>(() => getPoolReleases(pool, 1), [pool], pool !== "");
  const current = list.kind === "ok" ? list.data.current : null;
  const [routes, retryRoutes] = useRead<ReleaseRoutes>(() => getReleaseRoutes(pool, current ?? 0), [pool, current], current !== null);
  const [table, setTable] = useState<{ pool: string; data: GrantTable } | null>(null);
  const [error, setError] = useState<Failure | null>(null);
  const load = useCallback(async () => {
    if (!pool) return;
    const r = await getGrants(pool);
    setError(r.ok ? null : r);
    if (r.ok) setTable({ pool, data: r.data });
  }, [pool]);
  useEffect(() => {
    void load();
  }, [load]);

  if (ctx.pools && !pool) return <p className="empty">没有入口池。客户只从入口池进来。</p>;
  const old = error?.status === 404;
  const failed = list.kind === "error" ? list.failure : routes.kind === "error" ? routes.failure : null;
  const missing = list.kind === "none" || routes.kind === "none" || (list.kind === "ok" && current === null);
  const grants = table?.pool === pool ? table.data : null;
  const info = pools.find((p) => p.name === pool);
  return (
    <div className="stack">
      {pools.length > 1 ? <PoolScope pools={pools} value={pool} onChange={(v) => { setPool(v); updateParams("access", { app: undefined, kind: undefined, who: undefined, add: undefined }); }} /> : null}
      <nav aria-label="位置" className="crumbs"><a href={hrefOf("callers", { pool })}>调用方</a> / 接口权限</nav>
      {old ? (
        <Notice tone="unknown">
          <strong>{pool} 还不能按接口设权限。</strong> 它的限流服务是旧版本，或者没有打开这一项。升级这个池之后这一页就能用；在那之前，客户能调一个应用，就能调它的全部接口。
        </Notice>
      ) : <LoadError what="接口权限" error={error} onRetry={() => void load()} />}
      <LoadError what="这个池开放了哪些接口" error={failed} onRetry={list.kind === "error" ? retryList : retryRoutes} />
      {missing ? <Notice tone="unknown"><strong>读不到 {pool} 开放了哪些接口。</strong> 这个池的守护程序还是旧版本，或者还没有生效的发布。</Notice> : null}
      {routes.kind === "ok" && withoutIds(routes.data.routes) ? <Notice tone="unknown"><strong>{pool} 的守护程序还是旧版本，不给接口编号。</strong> 升级这个池之后才能勾选接口。</Notice> : null}
      {routes.kind === "ok" && !withoutIds(routes.data.routes) && grants && !old ? (
        <Body key={pool} ctx={ctx} pool={pool} testBackends={info?.test_backends ?? []} routes={routes.data} grants={grants} params={params} reload={load} />
      ) : old || failed || missing || error || (routes.kind === "ok" && withoutIds(routes.data.routes)) ? null : <Loading label="正在读取接口权限" lines={6} />}
    </div>
  );
}

function Body({ ctx, pool, testBackends, routes, grants, params, reload }: { ctx: Ctx; pool: string; testBackends: string[]; routes: ReleaseRoutes; grants: GrantTable; params: URLSearchParams; reload: () => Promise<void> }) {
  const who = useWho(pool);
  // 有接口的应用；权限表里还留着、现在没有接口了的也列，不然那一项没有地方去掉。真的业务在前，测试用的在后
  const apps = useMemo(() => {
    const all = [...new Set([...routes.routes.flatMap((r) => (r.app ? [r.app] : [])), ...grants.entries.map((g) => g.backend)])].sort();
    return [...all.filter((a) => !testBackends.includes(a)), ...all.filter((a) => testBackends.includes(a))];
  }, [routes, grants, testBackends]);
  const [chosen, setChosen] = useState(params.get("app") ?? "");
  const app = apps.includes(chosen) ? chosen : (apps[0] ?? "");
  const ifaces = useMemo(() => ifacesOf(routes.routes, app), [routes, app]);
  const [target, setTarget] = useState<Target>(() => targetIn(params));
  const [q, setQ] = useParam("access", params, "q");
  const [choosing, setChoosing] = useState(false);
  const [done, setDone] = useState("");
  const [problem, setProblem] = useState<WriteProblem | null>(null);
  const [saving, setSaving] = useState<Saving | null>(null);
  const [removing, setRemoving] = useState<Removing | null>(null);
  // 改了还没保存的，一人一份：换去看别人再回来还在
  const [drafts, setDrafts] = useState<ReadonlyMap<string, ReadonlySet<string>>>(new Map());

  const { used, tenant: seenTenant, settled, partial } = useUsed(pool, app, target, who, ifaces);
  const tenant = target.kind === "subject" ? who.tenantOf(target.value) || seenTenant : "";
  const entry = entryOf(grants.entries, app, target);
  // 现在能调哪些：有自己的看自己的，没有就看轮到的那一项
  const now = entry ?? nextAfter(grants.entries, app, target, tenant);
  const before = useMemo<ReadonlySet<string>>(() => (now ? keysOf(now.routes) : new Set(ifaces.map((i) => i.key))), [now, ifaces]);
  const key = draftKey(app, target);
  const keys = drafts.get(key) ?? before;
  const change = useMemo(() => changeOf(before, keys, ifaces), [before, keys, ifaces]);
  const dirty = change.added.length + change.removed.length > 0;

  const put = (next: ReadonlySet<string> | null) => setDrafts((all) => {
    const map = new Map(all);
    if (next) map.set(key, next);
    else map.delete(key);
    return map;
  });
  const say = (text: string, p: WriteProblem | null) => {
    setDone(text);
    setProblem(p);
  };
  const go = (t: Target) => {
    setTarget(t);
    setChoosing(false);
    say("", null);
    updateParams("access", { kind: t.kind === "default" ? undefined : t.kind, who: t.value || undefined, add: undefined });
    // 窄屏上接口在名单下面：选了就带过去，不然看着像没有反应
    if (window.matchMedia("(max-width: 69.99rem)").matches) requestAnimationFrame(() => document.getElementById("access-h")?.scrollIntoView({ block: "start" }));
  };

  // 从别的页带来的：先勾上，不自动保存
  const [focus] = useState(params.get("add") ?? "");
  const [added, setAdded] = useState(!focus);
  useEffect(() => {
    // 要先知道它是哪家公司的，才知道它现在能调哪些
    if (added || !settled) return;
    setAdded(true);
    updateParams("access", { add: undefined });
    if (ctx.canWrite && ifaces.some((i) => i.key === focus) && !before.has(focus)) put(new Set([...before, focus]));
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [added, settled, before]);

  const finished = (text: string, p: WriteProblem | null) => {
    setSaving(null);
    setRemoving(null);
    void (async () => {
      if (!p || p.reread) await reload();
      if (!p) put(null);
      say(text, p);
    })();
  };
  const set = (items: Iface[], on: boolean) => {
    const next = new Set(keys);
    for (const i of items) if (on) next.add(i.key); else next.delete(i.key);
    put(next);
  };

  if (!app) return <p className="empty">{pool} 现在没有开放任何接口。</p>;
  const name = who.nameOf(target);
  const entries = grants.entries.filter((g) => g.backend === app);
  const mine = entries.filter((g) => g.kind !== "default").sort((a, b) => who.nameOf(asTarget(a)).localeCompare(who.nameOf(asTarget(b)), "zh-Hans"));
  const fresh = target.kind !== "default" && !entry;
  const nextGrant = nextAfter(grants.entries, app, target, tenant);
  const total = ifaces.length;
  return (
    <>
      <WriteResult done={done} problem={problem} />
      {grants.last_load_error ? (
        <>
          <Notice tone="warn"><strong>权限文件最近一次没有读成，</strong>限流服务用的是上一份，下面写的就是上一份。去服务器上看它的日志。</Notice>
          <TechDetails>{grants.last_load_error.error}</TechDetails>
        </>
      ) : null}
      <Filters label="选应用、找接口">
        <Field label="应用">
          <select value={app} onChange={(e) => { setChosen(e.target.value); say("", null); updateParams("access", { app: e.target.value }); }}>
            {apps.map((a) => <option key={a} value={a}>{a}{testBackends.includes(a) ? "（测试用）" : ""}</option>)}
          </select>
        </Field>
        <SearchBox value={q} onChange={setQ} placeholder="路径、方法、名字" />
        {ctx.canWrite ? <button type="button" className="btn btn-primary filters-end" onClick={() => setChoosing(true)}>给客户单独设…</button> : null}
      </Filters>
      <div className="access-cols">
        <Everyone app={app} entries={mine} everyone={entryOf(entries, app, EVERYONE)} target={target} fresh={fresh ? openCount(now, ifaces) : null} who={who} ifaces={ifaces} drafts={drafts} onPick={go} />
        <section className="panel panel-flush access-main" aria-labelledby="access-h">
          <div className="panel-note stack">
            <div className="panel-title">
              <h2 id="access-h">{name}</h2>
              <small>在 {app} 能调的接口</small>
              <TestMark on={isTestBackend({ test_backends: testBackends }, app)} />
            </div>
            <Explain target={target} entry={entry} next={nextGrant} who={who} tenant={tenant} name={name} canWrite={ctx.canWrite} total={total} />
            {ctx.canWrite && total ? (
              <div className="row access-quick" role="group" aria-label="一次勾好">
                <button type="button" className="btn btn-sm" onClick={() => put(new Set(ifaces.map((i) => i.key)))}>全选</button>
                <button type="button" className="btn btn-sm" onClick={() => put(new Set(ifaces.filter(isRead).map((i) => i.key)))}>只选读的</button>
                {used && [...used.values()].some((u) => u.calls) ? <button type="button" className="btn btn-sm" onClick={() => put(new Set(ifaces.filter((i) => used.get(i.key)?.calls).map((i) => i.key)))}>只选最近调过的</button> : null}
                <button type="button" className="btn btn-sm" onClick={() => put(new Set())}>清空</button>
                <Copy entries={entries.filter((g) => !sameTarget(g, target))} who={who} onPick={(g) => put(keysOf(g.routes))} />
              </div>
            ) : null}
          </div>
          {total === 0 ? <p className="empty panel-note">{app} 在现在的发布里没有接口。</p> : null}
          <Picker key={key} ifaces={ifaces} keys={keys} used={used} usedIn={partial ? `最近 ${ROWS} 个请求` : "最近 7 天"} needle={q} focus={focus} canWrite={ctx.canWrite} onChange={set} />
          <div className="access-save">
            <p role="status">
              <strong>开 {n0(openCountOf(keys, ifaces))} / {n0(total)} 个</strong>
              {dirty ? <span>，和现在比{change.added.length ? `多 ${n0(change.added.length)} 个` : ""}{change.added.length && change.removed.length ? "、" : ""}{change.removed.length ? `少 ${n0(change.removed.length)} 个` : ""}，还没保存</span> : fresh ? <span className="muted">，还没有单独设</span> : !entry ? <span className="muted">，没有限制</span> : null}
            </p>
            {ctx.canWrite ? (
              <span className="row">
                {entry ? <button type="button" className="btn" onClick={() => setRemoving({ pool, app, target, name, version: grants.version, next: nextGrant, nextName: ruleName(nextGrant, who.nameOf), total, ifaces, change: changeOf(keysOf(entry.routes), nextGrant ? keysOf(nextGrant.routes) : new Set(ifaces.map((i) => i.key)), ifaces) })}>{target.kind === "default" ? "去掉限制…" : "不再单独设…"}</button> : null}
                {dirty ? <button type="button" className="btn" onClick={() => put(null)}>还原</button> : null}
                <button type="button" className="btn btn-primary" disabled={!dirty && !fresh} onClick={() => setSaving({ pool, app, target, name, keys, change, version: grants.version, entry, restricted: !!now, total })}>保存…</button>
              </span>
            ) : null}
          </div>
        </section>
      </div>
      <ChooseWho open={choosing} who={who} onClose={() => setChoosing(false)} onPick={go} />
      {/* 名字和 used 一样跟着读的：点得比名字读得快时，框里先是编号，读到了就换成名字 */}
      <SaveDialog saving={saving && { ...saving, name: who.nameOf(saving.target) }} used={used} onClose={() => setSaving(null)} onFinished={finished} />
      <RemoveDialog removing={removing && { ...removing, name: who.nameOf(removing.target), nextName: ruleName(removing.next, who.nameOf) }} onClose={() => setRemoving(null)} onFinished={finished} />
    </>
  );
}

const openCountOf = (keys: ReadonlySet<string>, ifaces: Iface[]) => ifaces.filter((i) => keys.has(i.key)).length;

// 选中的这一个最近调过哪些：没有单独设的看统计，一个客户、一家公司翻它最近的请求
function useUsed(pool: string, app: string, target: Target, who: Who, ifaces: Iface[]): { used: Used | null; tenant: string; settled: boolean; partial: boolean } {
  // 读不到是 null：不说「没人调」，那一列空着
  const [read, setRead] = useState<{ of: string; rows: RequestRow[] | null } | null>(null);
  const of = `${pool}\n${target.kind}\n${target.value}`;
  useEffect(() => {
    if (target.kind === "default") return;
    let alive = true;
    const ask = target.kind === "subject" ? { subject: target.value } : { q: target.value };
    void getRequestPage({ pool, ...ask, since: weekAgo(), page_size: ROWS }).then((r) => {
      if (alive) setRead({ of, rows: !r.ok ? null : target.kind === "subject" ? r.data.requests : r.data.requests.filter((x) => pick(x, "tenant") === target.value) });
    });
    return () => {
      alive = false;
    };
  }, [pool, of, target.kind, target.value]);
  const rows = read?.of === of ? read.rows : null;
  return useMemo(() => ({
    used: target.kind === "default" ? (who.routes ? usedByAll(who.routes, ifaces) : null) : rows ? usedBy(rows, app) : null,
    tenant: rows ? (rows.map((r) => pick(r, "tenant")).find(Boolean) ?? "") : "",
    settled: target.kind === "default" || read?.of === of,
    // 只翻最近的这么多个：再早的没有看，次数不是 7 天的
    partial: !!rows && rows.length >= ROWS,
  }), [target.kind, who.routes, ifaces, rows, app, read, of]);
}

// 一句话：这一项现在管不管用、谁设的；没有单独设的，现在跟着谁
function Explain({ target, entry, next, who, tenant, name, canWrite, total }: { target: Target; entry: Grant | undefined; next: Grant | undefined; who: Who; tenant: string; name: string; canWrite: boolean; total: number }) {
  if (entry) {
    return (
      <p className="muted">
        {target.kind === "default" ? "没有单独设过的客户，都只能调勾上的。" : target.kind === "tenant" ? "这家公司的客户端都按这一项，自己单独设过的除外。" : "只按它自己的这一项，不看公司的，也不看没有单独设的那一项。"}
        <Person id={entry.by} /> 在 <Time iso={entry.at} short /> 改的，理由：{entry.reason || "（没有写）"}。
      </p>
    );
  }
  if (target.kind === "default") return <p className="muted">现在没有限制：{n0(total)} 个接口都能调，以后新发布的也能调。{canWrite ? "去掉几个勾、保存之后，就只开勾上的，新发布的也要来勾。" : ""}</p>;
  return (
    <p className="muted">
      {target.kind === "subject" ? "它" : spaced(name)}还没有单独设，现在{next ? `按${ruleName(next, who.nameOf)}` : "没有限制，开放的都能调"}，下面勾着的就是它现在能调的。{target.kind === "subject" && !tenant ? "最近 7 天没有它的请求，看不出是哪家公司的；公司单独设过的话，要以那一项为准。" : ""}{canWrite ? "保存之后就只按它自己的。" : ""}
    </p>
  );
}

function Copy({ entries, who, onPick }: { entries: Grant[]; who: Who; onPick: (g: Grant) => void }) {
  if (entries.length === 0) return null;
  return (
    <select
      aria-label="勾得和谁一样"
      value=""
      onChange={(e) => {
        const g = entries[Number(e.target.value)];
        if (g) onPick(g);
      }}
    >
      <option value="">和谁一样…</option>
      {entries.map((g, n) => <option key={`${g.kind} ${g.value ?? ""}`} value={n}>{who.nameOf(asTarget(g))}（{n0(keysOf(g.routes).size)} 个）</option>)}
    </select>
  );
}

const SEARCH_FROM = 9;
function Everyone({ app, entries, everyone, target, fresh, who, ifaces, drafts, onPick }: {
  app: string;
  entries: Grant[];
  everyone: Grant | undefined;
  target: Target;
  // 选中的还没有单独设过：也列着，写它现在能调几个
  fresh: number | null;
  who: Who;
  ifaces: Iface[];
  drafts: ReadonlyMap<string, ReadonlySet<string>>;
  onPick: (t: Target) => void;
}) {
  const [q, setQ] = useState("");
  const needle = q.trim().toLowerCase();
  const shown = needle ? entries.filter((g) => `${who.nameOf(asTarget(g))} ${g.value ?? ""}`.toLowerCase().includes(needle)) : entries;
  const row = (t: Target, count: number | null, sub: string) => (
    <li key={`${t.kind} ${t.value}`}>
      <button type="button" className="access-pick" aria-current={sameTarget(t, target) ? "true" : undefined} onClick={() => onPick(t)}>
        <span className="access-name" title={t.value || undefined}>{who.nameOf(t)}</span>
        <span className="access-n">{count === null ? "全部" : `${n0(count)} / ${n0(ifaces.length)}`}</span>
        <span className="cell-sub">{sub}</span>
        {drafts.has(draftKey(app, t)) ? <Badge tone="warn">没保存</Badge> : null}
      </button>
    </li>
  );
  return (
    <section className="panel panel-flush access-who" aria-labelledby="access-who-h">
      <div className="panel-title"><h2 id="access-who-h">谁</h2><small>单独设过的 {n0(entries.length)} 个</small></div>
      {entries.length >= SEARCH_FROM ? <div className="panel-note"><SearchBox value={q} onChange={setQ} placeholder="名字、编号" /></div> : null}
      <ul className="access-people">
        {row(EVERYONE, everyone ? openCount(everyone, ifaces) : null, everyone ? "只能调勾上的" : "没有限制")}
        {fresh !== null ? row(target, fresh, "还没有单独设") : null}
        {shown.map((g) => row(asTarget(g), openCount(g, ifaces), g.kind === "tenant" ? "公司" : "客户"))}
      </ul>
      {needle && !shown.length ? <p className="empty panel-note">没有找到。</p> : null}
    </section>
  );
}
