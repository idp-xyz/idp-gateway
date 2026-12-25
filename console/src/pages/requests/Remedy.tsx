// 请求被封禁、额度或停用拦下时：现在是什么在拦着它、谁在什么时候为什么加的，和当场能做的事。
// 日志只说「被拦下了」，说不出是哪一条；这里拿现在的封禁表、额度表、停用表对上。对不上就是后来撤掉了，也要说：不然人会去找一条不存在的封禁。
import { useEffect, useState, type ReactNode } from "react";
import { getBlocks, getLimits, getOperationBans, getRevocations, type Block, type GrantTable, type LimitRule, type RequestRow, type Result } from "../../api";
import { hrefOf } from "../../router";
import { isDeny, pick, type PoolKind } from "../../requestwords";
import { limitLine, whoText } from "../../wording";
import { LoadError, Person, Time, until } from "../../ui";
import { closest, keyOf } from "../access/model";
import { EVERYONE_NAME, ruleName, useGrantTable } from "../access/who";
import type { Ask } from "../limits/actions";
import { KIND_WORD } from "../limits/BlocksTab";
import { WORD, type Row as Stopped } from "../limits/EgressTab";
import type { Load } from "../pool/read";

const LOADING = { kind: "loading" } as const;
const NONE = { kind: "none" } as const;
export type Gate = { blocks: Load<Block[]>; rules: Load<LimitRule[]>; stopped: Load<Stopped[]>; grants: Load<GrantTable> };

export const denyOf = (row: RequestRow) => row.decisions.find(isDeny);

// 选中一条请求时读：入口池的封禁表（不管这条有没有被拦：要知道该给「封禁」还是「解封」）；被限流的再读额度表；没有开通的读接口权限；出站被停用拦下的读停用表。
export function useGate(pool: string, kind: PoolKind, row: RequestRow | null, rev: number): Gate {
  const reason = row ? (denyOf(row)?.reason ?? "") : "";
  const wantBlocks = !!row && kind === "ingress" && !!pick(row, "subject");
  const wantRules = kind === "ingress" && reason === "RATE_LIMITED";
  const wantStopped = kind === "egress" && (reason === "ACCOUNT_REVOKED" || reason === "OPERATION_BANNED") ? reason : "";
  const [gate, setGate] = useState<Omit<Gate, "grants">>({ blocks: NONE, rules: NONE, stopped: NONE });
  const [grants] = useGrantTable(pool, kind === "ingress" && reason === "ROUTE_NOT_ALLOWED", rev);
  useEffect(() => {
    let alive = true;
    const read = async <T, U>(key: keyof Omit<Gate, "grants">, want: boolean, get: () => Promise<Result<T>>, pickOut: (d: T) => U) => {
      setGate((g) => ({ ...g, [key]: want ? LOADING : NONE }));
      if (!want) return;
      const r = await get();
      if (alive) setGate((g) => ({ ...g, [key]: r.ok ? { kind: "ok", data: pickOut(r.data) } : { kind: "error", failure: r } }));
    };
    void read("blocks", wantBlocks, () => getBlocks(pool), (d) => d.blocks.filter((b) => !b.expired));
    void read("rules", wantRules, () => getLimits(pool), (d) => d.rules);
    if (wantStopped === "OPERATION_BANNED") void read("stopped", true, () => getOperationBans(pool), (d) => (d.banned_operations ?? []).map((r) => ({ kind: "operation" as const, name: r.operation_id, reason: r.reason, by: r.banned_by, at: r.banned_at })));
    else void read("stopped", !!wantStopped, () => getRevocations(pool), (d) => (d.revoked_accounts ?? []).map((r) => ({ kind: "account" as const, name: r.account_id, reason: r.reason, by: r.revoked_by, at: r.revoked_at })));
    return () => {
      alive = false;
    };
  }, [pool, wantBlocks, wantRules, wantStopped, rev]);
  return { ...gate, grants };
}

// 现在拦着这条请求的封禁：调用方的或租户的，所有后端的或它要去的那个后端的。所有后端的在先。
export function blockFor(blocks: Block[], row: RequestRow): Block | undefined {
  const subject = pick(row, "subject");
  const tenant = pick(row, "tenant");
  const backend = pick(row, "backend");
  return blocks
    .filter((b) => (b.kind === "subject" ? b.value === subject : b.value === tenant) && (!b.backend || b.backend === backend))
    .sort((a, b) => (a.backend ? 1 : 0) - (b.backend ? 1 : 0))[0];
}

function Card({ title, children, actions }: { title: string; children: ReactNode; actions?: ReactNode }) {
  return (
    <section className="remedy" aria-label={title}>
      <h3>{title}</h3>
      {children}
      {actions ? <div className="row">{actions}</div> : null}
    </section>
  );
}
const By = ({ who, at, reason }: { who: string; at: string; reason: string }) => (
  <p><Person id={who} /> 在 <Time iso={at} /> 加的，理由：{reason || "（没有写）"}</p>
);

export function Remedy({ row, pool, gate, canWrite, nameOf, start, retry }: { row: RequestRow; pool: string; gate: Gate; canWrite: boolean; nameOf: (id: string) => string; start: (a: Ask) => void; retry: () => void }) {
  const deny = denyOf(row);
  const reason = deny?.reason ?? "";
  if (reason === "CALLER_BLOCKED") {
    if (gate.blocks.kind === "loading") return <p className="muted remedy-wait" role="status">正在查是哪一条封禁拦的…</p>;
    if (gate.blocks.kind === "error") return <LoadError what="封禁表" error={gate.blocks.failure} onRetry={retry} />;
    if (gate.blocks.kind !== "ok") return null;
    const b = blockFor(gate.blocks.data, row);
    if (!b) return <Card title="现在没有封禁拦着它"><p>当时拦下它的那条封禁已经解除或者到期了，它现在再来不会因为封禁被拒绝。</p></Card>;
    return (
      <Card
        title="拦着它的封禁"
        actions={canWrite ? <button type="button" className="btn btn-sm" onClick={() => start({ type: "unblock", pool, block: b })}>解封…</button> : undefined}
      >
        <p><strong>{KIND_WORD[b.kind]} {b.kind === "subject" ? nameOf(b.value) : b.value}</strong>，{b.backend ? `只封后端 ${b.backend}` : "所有后端"}，{b.expires_at ? `${until(b.expires_at)}自动解封` : "不自动解封"}</p>
        <By who={b.by} at={b.at} reason={b.reason} />
      </Card>
    );
  }
  if (reason === "ROUTE_NOT_ALLOWED") {
    if (gate.grants.kind === "loading") return <p className="muted remedy-wait" role="status">正在查现在给它开了哪些接口…</p>;
    if (gate.grants.kind === "error") return <LoadError what="接口权限" error={gate.grants.failure} onRetry={retry} />;
    if (gate.grants.kind !== "ok" || !deny) return null;
    const subject = pick(row, "subject");
    const app = deny.backend ?? "";
    const method = pick(row, "method");
    const g = closest(gate.grants.data.entries, app, { subject, tenant: pick(row, "tenant") });
    if (!g || (deny.route && g.routes[deny.route]?.includes(method))) return <Card title="现在已经开通了"><p>当时没有对它开通这个接口，后来开了，它现在再来不会因为这个被拒绝。</p></Card>;
    const open = (kind: string, who: string) => hrefOf("access", { pool, app, kind: kind === "default" ? undefined : kind, who: who || undefined, add: deny.route ? keyOf(deny.route, method) : undefined });
    return (
      <Card
        title="没有对它开通这个接口"
        actions={canWrite ? (
          <>
            {subject ? <a className="btn btn-sm" href={open("subject", subject)}>只给它开通…</a> : null}
            {g.kind === "tenant" ? <a className="btn btn-sm" href={open("tenant", g.value ?? "")}>给整个公司开通…</a> : null}
            {g.kind === "default" ? <a className="btn btn-sm" href={open("default", "")}>给{EVERYONE_NAME}都开通…</a> : null}
          </>
        ) : <a className="link-inline" href={hrefOf("access", { pool, app, kind: g.kind === "default" ? undefined : g.kind, who: g.value || undefined })}>看它能调哪些</a>}
      >
        <p>它在 {app} 能调哪些，按<strong>{ruleName(g, (t) => (t.kind === "subject" ? nameOf(t.value) : t.value), subject)}</strong>，里面没有这一个。</p>
        <p><Person id={g.by} /> 在 <Time iso={g.at} /> 改的，理由：{g.reason || "（没有写）"}</p>
      </Card>
    );
  }
  if (reason === "RATE_LIMITED" && gate.rules.kind !== "none") {
    if (gate.rules.kind === "loading") return <p className="muted remedy-wait" role="status">正在查是哪一条规则限的…</p>;
    if (gate.rules.kind === "error") return <LoadError what="额度表" error={gate.rules.failure} onRetry={retry} />;
    const id = deny?.refused_by ?? "";
    const rule = gate.rules.data.find((r) => r.id === id);
    const subject = pick(row, "subject");
    if (!rule) return <Card title="限流的规则"><p>{id ? `规则「${id}」现在不在额度表里了：改名或者删掉了。` : "日志里没有写是哪一条规则。"}</p><p><a className="link-inline" href={hrefOf("limits", { pool, tab: "rules" })}>看现在的额度规则</a></p></Card>;
    return (
      <Card
        title="限流的规则"
        actions={
          <>
            {canWrite ? <a className="btn btn-sm" href={hrefOf("rule", { pool, id: rule.id, back: window.location.hash })}>改这条规则…</a> : <a className="link-inline" href={hrefOf("limits", { pool, tab: "rules" })}>看额度规则</a>}
            {canWrite && subject && !rule.match?.subject ? <button type="button" className="btn btn-sm" onClick={() => start({ type: "limit", target: { pool, id: subject, name: nameOf(subject) } })}>给它单独限额…</button> : null}
          </>
        }
      >
        <p><strong>{rule.id}</strong>：{whoText(rule)}，{limitLine(rule)}</p>
        <p className="muted">额度会自己补上：多数情况等一会儿就能过，不用改什么。</p>
      </Card>
    );
  }
  if (reason === "ACCOUNT_REVOKED" || reason === "OPERATION_BANNED") {
    if (gate.stopped.kind === "loading") return <p className="muted remedy-wait" role="status">正在查是谁停用的…</p>;
    if (gate.stopped.kind === "error") return <LoadError what="停用表" error={gate.stopped.failure} onRetry={retry} />;
    if (gate.stopped.kind !== "ok") return null;
    const k = reason === "ACCOUNT_REVOKED" ? "account" : "operation";
    const name = pick(row, k === "account" ? "account" : "operation_id");
    const s = gate.stopped.data.find((x) => x.name === name);
    if (!s) return <Card title={`这个${WORD[k]}现在没有停用`}><p>当时的停用已经恢复了，它现在再来不会因为停用被拒绝。</p></Card>;
    return (
      <Card
        title={`停用的${WORD[k]}`}
        actions={canWrite ? <button type="button" className="btn btn-sm" onClick={() => start({ type: "restore", pool, row: s })}>恢复…</button> : undefined}
      >
        <p><strong>{s.name}</strong></p>
        <By who={s.by} at={s.at} reason={s.reason} />
      </Card>
    );
  }
  return null;
}
