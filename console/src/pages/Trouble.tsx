// 客户说调不通（#/trouble?pool=…&who=…&id=…，docs/adr/ADR-0044.md）：选是哪个客户，或者贴它报错里的请求编号，
// 说出卡在哪里、这边做什么、怎么回对方。原因从请求日志归出来（tasks/diagnose.ts），封禁和额度拿现在的表对上（requests/Remedy.tsx）。
import { useEffect, useMemo, useState, type FormEvent } from "react";
import { getBlocks, getRequestPage, type Block, type Failure, type RequestRow } from "../api";
import { Combo } from "../combo";
import { findById, requestHref } from "../lookup";
import { useCallerNames } from "../names";
import { idOf, markOf, pick } from "../requestwords";
import { hrefOf, updateParams } from "../router";
import { Badge, CopyButton, Field, LoadError, Loading, Notice, Person, PoolScope, Time, ago, until, usePoolChoice, type Ctx } from "../ui";
import { useActions, type Actions } from "./limits/actions";
import { useTargets } from "./limits/targets";
import { n0 } from "./overview/traffic";
import { Remedy, denyOf, useGate } from "./requests/Remedy";
import { diagnose, type Finding } from "./tasks/diagnose";

const DAY_MS = 24 * 3600_000;
const HOUR_MS = 3600_000;
const ROWS = 200;
const RECENT = 12;
type Ask = { who: string; id: string };

export function Trouble({ ctx, params }: { ctx: Ctx; params: URLSearchParams }) {
  const [pools, pool, setPool] = usePoolChoice(ctx.pools, "ingress", params, "trouble");
  const targets = useTargets(pool, false);
  const [who, setWho] = useState(params.get("who") ?? "");
  const [id, setId] = useState(params.get("id") ?? "");
  const [ask, setAsk] = useState<Ask | null>(who || id ? { who, id } : null);
  const [round, setRound] = useState(0);
  const act = useActions(() => setRound((n) => n + 1));
  const go = (next: Ask) => {
    updateParams("trouble", { who: next.who || undefined, id: next.id || undefined });
    setAsk(next);
    setRound((n) => n + 1);
  };
  if (ctx.pools && !pool) return <p className="empty">没有入口池。客户只从入口池进来。</p>;
  return (
    <div className="stack">
      {pools.length > 1 ? <PoolScope pools={pools} value={pool} onChange={(v) => { setPool(v); setAsk(null); }} /> : null}
      <nav aria-label="位置" className="crumbs"><a href={hrefOf("home")}>首页</a> / 客户说调不通</nav>
      {act.result}
      <form
        className="panel task-form"
        aria-label="查原因"
        onSubmit={(e: FormEvent) => {
          e.preventDefault();
          go({ who: who.trim(), id: id.trim() });
        }}
      >
        <Field label="哪个客户（打名字就能找）">
          <Combo value={who} onChange={setWho} choices={targets.callers} unknown="名单里没有这个编号，照样能查" required={!id.trim()} />
        </Field>
        <Field label="它给的请求编号（有就填）" hint="在应答头 X-Request-Id 里，也在报错的正文里；有它就能直接找到那一次">
          <input value={id} maxLength={128} autoComplete="off" spellCheck={false} className="mono" onChange={(e) => setId(e.target.value)} />
        </Field>
        <button type="submit" className="btn btn-primary">查原因</button>
      </form>
      {ask && pool ? <Answer key={`${pool} ${ask.who} ${ask.id}`} ctx={ctx} pool={pool} pools={(ctx.pools ?? []).map((p) => p.name)} ask={ask} round={round} act={act} onWho={(v) => { setWho(v); go({ who: v, id: "" }); }} /> : null}
      {act.dialogs}
    </div>
  );
}

type One = { pool: string; row: RequestRow };
type State = { one: One | null; missing: string; who: string; rows: RequestRow[]; more: boolean; blocks: Block[]; failure: Failure | null; blocksFailure: Failure | null };

function Answer({ ctx, pool, pools, ask, round, act, onWho }: { ctx: Ctx; pool: string; pools: string[]; ask: Ask; round: number; act: Actions; onWho: (id: string) => void }) {
  const [state, setState] = useState<State | null>(null);
  const [again, setAgain] = useState(0);
  const names = useCallerNames();
  const nameOf = (v: string) => names.find(v)?.name ?? v;
  useEffect(() => {
    let alive = true;
    void (async () => {
      let one: One | null = null;
      let missing = "";
      if (ask.id) {
        const f = await findById(idOf(ask.id) ?? ask.id, [pool, ...pools.filter((p) => p !== pool)], () => alive);
        if (!alive) return;
        if (f.hits[0]) one = f.hits[0];
        else missing = f.failed.length ? `没有找到这个编号；${f.failed.join("、")} 的日志没有读到。` : f.partial.length ? "没有找到这个编号；日志太多，只查了一部分。" : "最近 7 天的日志里没有这个编号。让客户核对一下，或者按客户查。";
      }
      // 只给了编号：那一次是谁发的，就接着看谁
      const who = ask.who || (one ? pick(one.row, "subject") : "");
      const [rows, blocks] = await Promise.all([
        who ? getRequestPage({ pool: one?.pool ?? pool, subject: who, since: new Date(Date.now() - DAY_MS).toISOString(), page_size: ROWS }) : null,
        who ? getBlocks(pool) : null,
      ]);
      if (!alive) return;
      setState({
        one,
        missing,
        who,
        rows: rows?.ok ? rows.data.requests : [],
        more: rows?.ok ? !!rows.data.next_cursor : false,
        blocks: blocks?.ok ? blocks.data.blocks.filter((b) => !b.expired) : [],
        failure: rows && !rows.ok ? rows : null,
        blocksFailure: blocks && !blocks.ok ? blocks : null,
      });
    })();
    return () => {
      alive = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [pool, ask.who, ask.id, round, again]);

  const d = useMemo(() => diagnose(state?.rows ?? []), [state]);
  const single = useMemo(() => (state?.one ? diagnose([state.one.row]).findings[0] : undefined), [state]);
  if (!state) return <Loading label="正在翻最近的请求" lines={5} />;
  const retry = () => setAgain((n) => n + 1);
  const { who, one } = state;
  // 现在就封着它的：封它自己的，或者封它那个租户的。所有后端的在先
  const tenants = new Set(state.rows.map((r) => pick(r, "tenant")).filter(Boolean));
  const block = state.blocks
    .filter((b) => (b.kind === "subject" ? b.value === who : tenants.has(b.value)))
    .sort((a, b) => Number(!!a.backend) - Number(!!b.backend))[0];
  const findings = d.findings.filter((f) => f.cause !== "blocked" || !block);
  return (
    <>
      {state.missing ? <Notice tone="warn">{state.missing}</Notice> : null}
      {one ? (
        <section className="panel stack" aria-labelledby="one-h">
          <h2 id="one-h">这个编号的那一次</h2>
          <p>
            <Badge tone={markOf(one.row, "ingress").tone}>{markOf(one.row, "ingress").text}</Badge>{" "}
            <a className="mono" href={requestHref(one.pool, one.row)}>{pick(one.row, "method")} {pick(one.row, "path")}</a>，<Time iso={one.row.at} />{who ? <>，{nameOf(who)} 发的</> : "，看不出是谁发的"}
          </p>
          {single ? <Cause f={single} pool={one.pool} ctx={ctx} act={act} nameOf={nameOf} round={round} example={false} /> : <p>这一次是成功的。</p>}
        </section>
      ) : null}
      {who ? (
        <div className="task-cols">
          <div className="stack">
            <LoadError what="它最近的请求" error={state.failure} onRetry={retry} />
            <LoadError what="封禁表" error={state.blocksFailure} onRetry={retry} />
            {state.failure ? null : <Verdict name={nameOf(who)} d={d} more={state.more} blocked={!!block && !block.backend} />}
            {block ? <BlockedNow b={block} pool={pool} name={nameOf(who)} ctx={ctx} act={act} /> : null}
            {findings.map((f) => (
              <section key={f.key} className="panel stack" aria-label={f.title}>
                <div className="panel-title"><h3>{f.title}</h3><small>{n0(f.rows.length)} 个，最近一个在 {ago(f.rows[0].at)}</small></div>
                <Cause f={f} pool={pool} ctx={ctx} act={act} nameOf={nameOf} round={round} example />
              </section>
            ))}
            {!state.failure && d.total === 0 && !block ? <Silent pool={pool} site={ctx.site} /> : null}
          </div>
          <aside className="stack" aria-label="旁证">
            {state.rows.length ? <Latest rows={state.rows} pool={pool} who={who} /> : null}
            <Anonymous pool={pool} round={round} />
          </aside>
        </div>
      ) : one || state.missing ? (
        <Anonymous pool={pool} round={round} />
      ) : null}
      {one && who && !ask.who ? <p><button type="button" className="btn btn-sm" onClick={() => onWho(who)}>只看 {nameOf(who)}</button></p> : null}
    </>
  );
}

// 一句结论：断了、部分不成、都好、没来过
function Verdict({ name, d, more, blocked }: { name: string; d: ReturnType<typeof diagnose>; more: boolean; blocked: boolean }) {
  const span = more ? `最近 ${n0(d.total)} 个请求` : `最近 24 小时的 ${n0(d.total)} 个请求`;
  const say = (tone: "ok" | "warn" | "alarm" | "unknown", title: string, text: string) => (
    <div role="status" className="verdict-line">
      <h2><Badge tone={tone}>{tone === "ok" ? "正常" : tone === "unknown" ? "没来过" : tone === "alarm" ? "不通" : "部分不通"}</Badge> {title}</h2>
      {text ? <p className="muted">{text}</p> : null}
    </div>
  );
  if (blocked) return say("alarm", `${name} 现在封着，请求全部被拒绝`, d.total ? `${span}里 ${n0(d.failed)} 个没成功。` : "最近 24 小时没有它的请求。");
  if (d.total === 0) return say("unknown", `最近 24 小时没有 ${name} 的请求`, "它没有调，或者请求在认出是谁之前就被拒绝了。");
  if (d.failed === 0) return say("ok", `${name} 的${span}都成功了`, `最近一个在 ${ago(d.last!.at)}。对方现在还说不通的话，多半是没有走到网关，或者令牌没过，看「看不出是谁发的失败」。`);
  if (d.failed === d.total) return say("alarm", `${name} 的${span}一个也没成功`, "");
  return say("warn", `${name} 的${span}里有 ${n0(d.failed)} 个没成功`, d.lastFailed ? "最近一个也没成功，问题还在。" : `最近一个是成功的（${ago(d.last!.at)}）。`);
}

function BlockedNow({ b, pool, name, ctx, act }: { b: Block; pool: string; name: string; ctx: Ctx; act: Actions }) {
  return (
    <section className="panel stack" aria-label="封着它的封禁">
      <h3>{b.kind === "subject" ? "它被封禁着" : `它所在的租户 ${b.value} 被封禁着`}{b.backend ? `，只封后端 ${b.backend}` : ""}</h3>
      <p><Person id={b.by} /> 在 <Time iso={b.at} /> 加的，理由：{b.reason || "（没有写）"}。{b.expires_at ? `${until(b.expires_at)}自动解封。` : "不自动解封。"}</p>
      {ctx.canWrite ? <div className="row"><button type="button" className="btn btn-primary" onClick={() => act.start({ type: "unblock", pool, block: b })}>解封 {b.kind === "subject" ? name : b.value}…</button></div> : null}
      <Reply text="你们的客户端现在是停用的，请求会得到 403。我们核对之后告诉你们什么时候恢复。" />
    </section>
  );
}

function Cause({ f, pool, ctx, act, nameOf, round, example }: { f: Finding; pool: string; ctx: Ctx; act: Actions; nameOf: (id: string) => string; round: number; example: boolean }) {
  // 封禁、额度和没有开通的，拿现在的表对上是哪一条；别的不用读
  const looked = f.cause === "blocked" || f.cause === "limited" || f.cause === "not_allowed" ? f.rows[0] : null;
  const [again, setAgain] = useState(0);
  const gate = useGate(pool, "ingress", looked, round + again);
  const row = f.rows[0];
  return (
    <>
      {f.ours ? <p>{f.ours}</p> : null}
      {looked && denyOf(looked) ? <Remedy row={looked} pool={pool} gate={gate} canWrite={ctx.canWrite} nameOf={nameOf} start={act.start} retry={() => setAgain((n) => n + 1)} /> : null}
      {f.cause === "gateway" ? <p><a className="link-inline" href={hrefOf("overview")}>看总览</a></p> : null}
      {f.cause === "not_found" ? <p><a className="link-inline" href={hrefOf("routes", { pool })}>看开放了哪些接口</a></p> : null}
      {example ? <p className="muted">例子：<a className="mono" href={requestHref(pool, row)}>{pick(row, "method")} {pick(row, "path")}</a></p> : null}
      <Reply text={f.reply} />
    </>
  );
}

function Reply({ text }: { text: string }) {
  return (
    <div className="reply">
      <h4>可以这样回对方</h4>
      <p>{text}</p>
      <CopyButton value={text} label="这段话" words="复制这段话" />
    </div>
  );
}

// 一个请求也没有：挨个排除
function Silent({ pool, site }: { pool: string; site: Ctx["site"] }) {
  return (
    <section className="panel stack" aria-label="挨个排除">
      <h3>挨个排除</h3>
      <ol className="notes-list">
        <li>地址对不对：{site.api_base ? <>要以 <span className="mono">{site.api_base}</span> 开头</> : "要和给它的说明里写的一样"}。连不上、证书报错，都是没有走到网关。</li>
        <li>令牌过没过：没带、过期、受众不对的，在认出是谁之前就被拒绝，看「看不出是谁发的失败」。</li>
        <li>选对客户没有：同一家公司可能有几个客户端。</li>
      </ol>
      <Reply text={`我们这边最近 24 小时没有收到你们的请求。请发给我们：调的完整地址、时间（精确到秒）、得到的状态码，和应答头里的 X-Request-Id。${site.api_base ? `地址要以 ${site.api_base} 开头。` : ""}`} />
      <p className="muted">拿到请求编号之后，填到上面再查一次。<a className="link-inline" href={hrefOf("requests", { pool, range: "1h" })}>看最近 1 小时的所有请求</a></p>
    </section>
  );
}

function Latest({ rows, pool, who }: { rows: RequestRow[]; pool: string; who: string }) {
  return (
    <section className="panel stack" aria-labelledby="latest-h">
      <div className="panel-title"><h3 id="latest-h">它最近的请求</h3><a className="link-inline home-all" href={hrefOf("requests", { pool, q: who, range: "24h" })}>看全部</a></div>
      <ul className="seen">
        {rows.slice(0, RECENT).map((r) => {
          const mark = markOf(r, "ingress");
          return (
            <li key={`${r.at}${pick(r, "decision_id")}${pick(r, "path")}`}>
              <Badge tone={mark.tone}>{mark.text}</Badge>
              <a href={requestHref(pool, r)} className="mono">{pick(r, "method")} {pick(r, "path")}</a>
              <Time iso={r.at} short />
            </li>
          );
        })}
      </ul>
    </section>
  );
}

type Nameless = { token: number; path: number; capped: boolean } | null;
// 在认出是谁之前就被拒绝的：看不出是哪个客户的，所以单独说。最多各数 200 个。
function Anonymous({ pool, round }: { pool: string; round: number }) {
  const [n, setN] = useState<Nameless>(null);
  const [error, setError] = useState<Failure | null>(null);
  useEffect(() => {
    let alive = true;
    const since = new Date(Date.now() - HOUR_MS).toISOString();
    void Promise.all([getRequestPage({ pool, class: "unauthenticated", since, page_size: ROWS }), getRequestPage({ pool, no_route: "true", since, page_size: ROWS })]).then(([t, p]) => {
      if (!alive) return;
      const bad = !t.ok ? t : !p.ok ? p : null;
      setError(bad);
      // 令牌没过的里面也有没匹配到接口的，只在「令牌」那边数
      if (t.ok && p.ok) setN({ token: t.data.requests.length, path: p.data.requests.filter((r) => r.class !== "unauthenticated").length, capped: !!t.data.next_cursor || !!p.data.next_cursor });
    });
    return () => {
      alive = false;
    };
  }, [pool, round]);
  const many = (v: number) => `${n0(v)}${n?.capped && v >= ROWS ? " 个以上" : " 个"}`;
  return (
    <section className="panel stack" aria-labelledby="nameless-h">
      <h3 id="nameless-h">看不出是谁发的失败（最近 1 小时）</h3>
      <LoadError what="这些请求" error={error} />
      {!n && !error ? <Loading label="正在数" lines={1} /> : null}
      {n ? (
        <ul className="notes-list">
          <li>令牌没过：{n.token ? <a href={hrefOf("requests", { pool, class: "unauthenticated", range: "1h" })}>{many(n.token)}</a> : "没有"}</li>
          <li>地址或方法不对：{n.path ? <a href={hrefOf("requests", { pool, no_route: "true", range: "1h" })}>{many(n.path)}</a> : "没有"}</li>
        </ul>
      ) : null}
      <p className="muted">这些请求在认出是谁之前就被拒绝了。时间对得上，多半就是它。</p>
    </section>
  );
}
