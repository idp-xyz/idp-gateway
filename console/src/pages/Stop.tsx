// 停掉一个客户（#/stop?pool=…&who=…，docs/adr/ADR-0044.md）：选是谁，看清它在不在用，再封禁。确认和理由在 QuickBlock 里，与别处是同一个框。
// 封禁只是不让它进来，账号还在；以后不再合作的，下面给出删掉客户端的命令。
import { useEffect, useRef, useState } from "react";
import { getBlocks, getRequestPage, type Block, type Failure } from "../api";
import { Combo } from "../combo";
import { useCallerNames } from "../names";
import { pick } from "../requestwords";
import { hrefOf, updateParams } from "../router";
import { Badge, CopyButton, Field, LoadError, Loading, Notice, Person, PoolScope, Time, until, usePoolChoice, type Ctx } from "../ui";
import { useActions } from "./limits/actions";
import { useTargets } from "./limits/targets";
import { revokeCommand } from "./onboard/text";
import { n0 } from "./overview/traffic";

export function Stop({ ctx, params }: { ctx: Ctx; params: URLSearchParams }) {
  const [pools, pool, setPool] = usePoolChoice(ctx.pools, "ingress", params, "stop");
  const targets = useTargets(pool, false);
  const [who, setWhoRaw] = useState(params.get("who") ?? "");
  const setWho = (v: string) => {
    setWhoRaw(v);
    updateParams("stop", { who: v.trim() || undefined });
  };
  const [round, setRound] = useState(0);
  const act = useActions(() => setRound((n) => n + 1));
  if (ctx.pools && !pool) return <p className="empty">没有入口池。客户只从入口池进来。</p>;
  // 打到一半的字不算选定：名单里、日志里认得的才往下看；要停一个谁也不认得的编号，在限流与封禁页
  const known = targets.callers.some((c) => c.id === who);
  return (
    <div className="stack">
      {pools.length > 1 ? <PoolScope pools={pools} value={pool} onChange={setPool} /> : null}
      <nav aria-label="位置" className="crumbs"><a href={hrefOf("home")}>首页</a> / 停掉一个客户</nav>
      {act.result}
      <div className="task-cols">
        <section className="panel stack" aria-labelledby="stop-h">
          <h2 id="stop-h">停谁</h2>
          <Field label="哪个客户（打名字就能找）">
            <Combo value={who} onChange={setWho} choices={targets.callers} unknown="名单里没有、最近 24 小时也没来过" />
          </Field>
          {known ? <Target key={`${pool} ${who}`} ctx={ctx} pool={pool} who={who} targets={targets} round={round} act={act} /> : null}
          {who && !known && targets.callers.length ? <p className="muted">要停一个名单里没有的编号，去<a href={hrefOf("limits", { pool, tab: "blocks", kind: "subject", value: who })}>限流与封禁</a>。</p> : null}
        </section>
        <aside className="stack" aria-label="停掉之后">
          <section className="panel stack" aria-labelledby="after-h">
            <h2 id="after-h">停掉之后</h2>
            <ul className="notes-list">
              <li>从下一个请求起，它得到 403；正在进行的请求不会切断。</li>
              <li>别的客户不受影响。</li>
              <li>随时能恢复，恢复之后它不用改任何东西。</li>
              <li>谁停的、为什么，记在<a href={hrefOf("changes", { kind: "block" })}>修改记录</a>里。</li>
            </ul>
          </section>
          <section className="panel stack" aria-labelledby="whole-h">
            <h2 id="whole-h">要停的不止一个客户端</h2>
            <p>停的是一个客户端。一家公司有几个的，可以<a href={hrefOf("limits", { pool, tab: "blocks", kind: "tenant" })}>按租户一次全停</a>；只想让它慢一点，<a href={hrefOf("rule", { pool })}>给它单独定额度</a>。</p>
          </section>
        </aside>
      </div>
      {known && pool ? <Goodbye key={who} ctx={ctx} pool={pool} who={who} /> : null}
      {act.dialogs}
    </div>
  );
}

function Target({ ctx, pool, who, targets, round, act }: { ctx: Ctx; pool: string; who: string; targets: ReturnType<typeof useTargets>; round: number; act: ReturnType<typeof useActions> }) {
  const n = useCallerNames().find(who);
  const [blocks, setBlocks] = useState<Block[] | null>(null);
  const [error, setError] = useState<Failure | null>(null);
  const [again, setAgain] = useState(0);
  useEffect(() => {
    let alive = true;
    void getBlocks(pool).then((r) => {
      if (!alive) return;
      setError(r.ok ? null : r);
      if (r.ok) setBlocks(r.data.blocks.filter((b) => !b.expired && b.kind === "subject" && b.value === who).sort((a, b) => Number(!!a.backend) - Number(!!b.backend)));
    });
    return () => {
      alive = false;
    };
  }, [pool, who, round, again]);
  if (error) return <LoadError what="封禁表" error={error} onRetry={() => setAgain((x) => x + 1)} />;
  if (!blocks) return <Loading label="正在看它现在的状态" lines={2} />;
  const name = n?.name ?? who;
  const block = blocks[0];
  const recent = targets.recent(who);
  const stopped = !!block && !block.backend;
  return (
    <>
      <dl className="fields copy-always">
        <div className="kv-row"><dt>现在</dt><dd>{stopped ? <Badge tone="alarm">停着</Badge> : block ? <><Badge tone="warn">停了一部分</Badge> <span>只停了后端 {block.backend}</span></> : <Badge tone="ok">能调</Badge>}</dd></div>
        {n ? <div className="kv-row"><dt>公司</dt><dd>{n.tenant_name || "—"}</dd></div> : null}
        <div className="kv-row"><dt>24 小时</dt><dd>{recent === undefined ? "正在读" : recent ? `${n0(recent.requests)} 个请求` : "没有请求"}</dd></div>
        <div className="kv-row"><dt>编号</dt><dd><span className="mono id-line">{who}</span><CopyButton value={who} label="调用方编号" /></dd></div>
      </dl>
      {n?.kind === "internal" ? <Notice tone="warn"><strong>这是我们自己的系统，不是外部客户。</strong> 停掉它，用到它的功能会一起停。</Notice> : null}
      {block ? <p><Person id={block.by} /> 在 <Time iso={block.at} /> 停的，理由：{block.reason || "（没有写）"}。{block.expires_at ? `${until(block.expires_at)}自动恢复。` : ""}</p> : null}
      {ctx.canWrite ? (
        <div className="row">
          {!stopped ? <button type="button" className="btn btn-danger" onClick={() => act.start({ type: "block", target: { pool, id: who, name, backend: "", backends: targets.backends.map((b) => b.id), recent: recent ? recent.requests : null } })}>停掉 {name}…</button> : null}
          {block ? <button type="button" className={stopped ? "btn btn-primary" : "btn"} onClick={() => act.start({ type: "unblock", pool, block })}>恢复 {name}…</button> : null}
        </div>
      ) : <p className="muted">要停掉它，找操作员。</p>}
    </>
  );
}

const WEEK_MS = 7 * 24 * 3600_000 - 60_000;
// 以后不再合作：客户端还在 Gatekeeper 里，要由有管理密钥的人删。租户编号从它最近的请求里找。
function Goodbye({ ctx, pool, who }: { ctx: Ctx; pool: string; who: string }) {
  const [tenant, setTenant] = useState("");
  const pre = useRef<HTMLPreElement>(null);
  useEffect(() => {
    if (!pool) return;
    let alive = true;
    void getRequestPage({ pool, subject: who, since: new Date(Date.now() - WEEK_MS).toISOString(), page_size: 1 }).then((r) => alive && r.ok && r.data.requests[0] && setTenant(pick(r.data.requests[0], "tenant")));
    return () => {
      alive = false;
    };
  }, [pool, who]);
  const admin = ctx.site.token_url ? new URL(ctx.site.token_url).origin : "";
  const lacks = [admin ? "" : "Gatekeeper 的地址", tenant ? "" : "租户编号"].filter(Boolean);
  const command = revokeCommand({ admin: admin || "〈Gatekeeper 的地址〉", tenant: tenant || "〈租户编号〉", client: who });
  return (
    <details className="panel goodbye">
      <summary>以后不再合作：连客户端一起删掉</summary>
      <div className="stack">
        <p>停掉只是不让它进来，它的客户端和密钥还在。确定不再合作，由有管理密钥的人在服务器上装机包的目录里用 root 跑这一条。删了不能恢复，要再接就重新建一个。</p>
        <pre ref={pre} className="out-text" tabIndex={0} role="region" aria-label="删掉客户端的命令">{command}</pre>
        {lacks.length ? <p className="muted">还差：{lacks.join("、")}，跑之前自己填上。</p> : <div className="row"><CopyButton value={command} label="命令" words="复制命令" from={pre} /></div>}
        <p className="muted">已经签发的令牌到期之前仍然有效，所以先停掉，再删。</p>
      </div>
    </details>
  );
}
