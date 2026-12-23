// 额度规则标签：规则表（上限写成人话；能搜、排序、分页，缺省是规则文件里的次序）、添加与修改是单独一页（pages/RuleForm.tsx）、删除是一个确认框。
import { FormEvent, useCallback, useEffect, useMemo, useState } from "react";
import { getLimitUsage, getLimits, removeRule, type BucketUsage, type Failure, type LimitRule, type LimitTable, type LimitUsage } from "../../api";
import { useCallerNames } from "../../names";
import { Meter } from "../callers/Meter";
import { fillText } from "../callers/usage";
import { hrefOf, useParam } from "../../router";
import { DataTable, columnsOf } from "../../table/DataTable";
import { useTableState, type Sorts } from "../../table/useTableState";
import { classifyWrite, type WriteProblem } from "../../writes";
import { ExpiredNotice, WriteResult } from "../../writeui";
import { limitText, whoText } from "../../wording";
import { Badge, Field, Filters, LoadError, Loading, Modal, NoMatch, SearchBox, Time, Trunc, type Ctx } from "../../ui";

export const RESET_NOTE = "改任何一条规则之后，所有计数会重新开始：正在被限速的调用方会马上重新有一整份额度。";

const SORTS: Sorts = { id: "up", who: "up", rate: "down" };
const col = columnsOf<LimitRule>();
type NameOf = ReturnType<typeof useCallerNames>["find"];

export function RulesTab({ ctx, pool, params }: { ctx: Ctx; pool: string; params: URLSearchParams }) {
  const [table, setTable] = useState<LimitTable | null>(null);
  const [error, setError] = useState<Failure | null>(null);
  const [done, setDone] = useState("");
  const [problem, setProblem] = useState<WriteProblem | null>(null);
  const [removing, setRemoving] = useState<LimitRule | null>(null);
  // 「现在最接近上限的」一列：限流服务的用量读口，每条规则前 5 个桶；读不到只影响这一列
  const [usage, setUsage] = useState<LimitUsage | null>(null);
  const [usageError, setUsageError] = useState<Failure | null>(null);
  const names = useCallerNames();

  const loadUsage = useCallback(async () => {
    const r = await getLimitUsage(pool, 5);
    setUsage(r.ok ? r.data : null);
    setUsageError(r.ok ? null : r);
  }, [pool]);
  // 用量和表一起要；用量慢就不等它（最多 0.6 秒）。一起画出来，行高不会在眼前变
  const load = useCallback(async (first = false) => {
    const near = loadUsage();
    const r = await getLimits(pool);
    if (first) await Promise.race([near, new Promise((done) => window.setTimeout(done, 600))]);
    if (r.ok) {
      setError(null);
      setTable(r.data);
    } else {
      setTable(null);
      setError(r);
    }
  }, [pool, loadUsage]);
  useEffect(() => {
    void load(true);
  }, [load]);
  const [q, setQ] = useParam("limits", params, "q");
  const nameOf = names.find;
  const shown = useMemo(() => {
    const needle = q.trim().toLowerCase();
    // 只对一个调用方的规则，用它的名字也搜得到
    return (table?.rules ?? []).filter((r) => !needle || [r.id, whoText(r), nameOf(r.match?.subject)?.name, ...(r.replaces ?? [])].some((t) => t?.toLowerCase().includes(needle)));
  }, [table, q, nameOf]);
  const tableState = useTableState({ page: "limits", params, sorts: SORTS, by: "", size: 10, resetKey: q });
  const canWrite = ctx.canWrite;
  const usageFailed = !!usageError;
  const columns = useMemo(
    () => col.columns([
      col.accessor("id", {
        id: "id",
        header: "规则",
        cell: ({ row: { original: r } }) => (
          <>
            <Trunc value={r.id} size="lg" copy label="规则 id" />
            <span className="cell-sub"><a className="link-inline" href={hrefOf("requests", { pool, q: r.id, class: "blocked", range: "24h" })}>看被它拦下的请求<span className="sr-only">：{r.id}</span></a></span>
          </>
        ),
      }),
      col.accessor((r) => whoText(r), {
        id: "who",
        header: "对谁生效",
        meta: { className: "wrap", fold: true },
        cell: ({ row: { original: r } }) => {
          const n = nameOf(r.match?.subject);
          return (
            <>
              <span>{whoText(r)}</span>
              {n ? <span className="cell-sub">名单里叫 {n.name}</span> : null}
              {r.replaces && r.replaces.length > 0 ? <span className="cell-sub">取代“{r.replaces.join("”“")}”</span> : null}
            </>
          );
        },
      }),
      // 比的是每秒放行几个：60 秒 60 个和 1 秒 1 个一样大
      col.accessor((r) => r.max_requests / r.window_seconds, {
        id: "rate",
        header: "上限",
        meta: { order: ["从紧到松", "从松到紧"] },
        cell: ({ row: { original: r } }) => {
          const t = limitText(r);
          return <><span className="nw">{t.rate}</span><span className="cell-sub nw">{t.burst}</span></>;
        },
      }),
      col.display({
        id: "usage",
        header: "现在最接近上限的",
        meta: { className: "usage-cell", fold: true },
        cell: ({ row: { original: r } }) => <Nearest rule={r} usage={usage} failed={usageFailed} nameOf={nameOf} />,
      }),
      ...(canWrite ? [col.display({
        id: "do",
        header: () => <span className="sr-only">操作</span>,
        meta: { className: "actions-cell", fold: true },
        cell: ({ row: { original: r } }) => (
          <span className="row-actions">
            <a className="btn btn-sm" href={hrefOf("rule", { pool, id: r.id })}>修改…<span className="sr-only"> {r.id}</span></a>
            <button type="button" className="btn btn-sm" onClick={() => setRemoving(r)}>删除…<span className="sr-only"> {r.id}</span></button>
          </span>
        ),
      })] : []),
    ]),
    [pool, canWrite, nameOf, usage, usageFailed],
  );

  return (
    <>
      <WriteResult done={done} problem={problem} />
      <LoadError what="额度表" error={error} onRetry={() => void load()} />
      {!table && !error ? <Loading label="正在读取额度表" lines={4} /> : null}
      {table ? (
        <>
          <p className="table-lead">
            <span>
              现在生效的是版本 <code>{table.version}</code>，读于 <Time iso={table.read_at} />：{table.rules.length} 条规则，正在分别计数的有 {table.buckets.toLocaleString("en-US")} 个。
            </span>
            {table.last_load_error ? <Badge tone="alarm">上次读取失败，沿用旧表</Badge> : <Badge tone="ok">读取正常</Badge>}
          </p>
          {table.last_load_error ? (
            <p className="muted">
              上次读额度文件失败，现在用的是旧表：{table.last_load_error.error}（<Time iso={table.last_load_error.at} />）
            </p>
          ) : null}
          {table.rules.length > 0 || ctx.canWrite ? (
            <Filters label="规则筛选">
              <SearchBox value={q} onChange={setQ} placeholder="规则、调用方、租户、后端" />
              {ctx.canWrite ? <a className="btn btn-primary filters-end" href={hrefOf("rule", { pool })}>添加规则</a> : null}
            </Filters>
          ) : null}
          {table.rules.length === 0 ? <p className="empty">{pool} 上没有额度规则。</p> : shown.length === 0 ? <NoMatch onClear={() => setQ("")}>没有符合搜索的规则。</NoMatch> : (
            <div className="panel panel-flush">
              <DataTable label="额度规则" columns={columns} data={shown} rowId={(r) => r.id} className="rules" state={tableState} />
            </div>
          )}
          <div className="muted notes">
            {usageFailed ? <p>「现在最接近上限的」读不到：限流服务没有答用量，稍后再打开这一页。</p> : usage && table.rules.length > 0 ? <p>「现在最接近上限的」每条规则最多列 5 个，用得最多的在前；写“—”的规则现在没有调用方在计数。</p> : null}
            <p>{RESET_NOTE}</p>
          </div>
        </>
      ) : null}
      <RemoveRuleDialog
        pool={pool}
        table={table}
        rule={removing}
        onClose={() => setRemoving(null)}
        onFinished={(text, p) => {
          setRemoving(null);
          setDone(text);
          setProblem(p);
          if (!p || p.reread) void load();
        }}
      />
    </>
  );
}

// 桶的键是按维度拆开的：调用方用名字（名单里有的话），别的维度带上名称
function keyText(key: BucketUsage["key"], nameOf: NameOf): string {
  return Object.entries(key)
    .map(([dim, v]) => (dim === "subject" ? nameOf(v)?.name ?? v : dim === "tenant" ? `租户 ${v}` : dim === "backend" ? `后端 ${v}` : `路由 ${v}`))
    .join(" · ");
}

// 一条规则现在最接近上限的几个桶
function Nearest({ rule, usage, failed, nameOf }: { rule: LimitRule; usage: LimitUsage | null; failed: boolean; nameOf: NameOf }) {
  if (failed) return <span className="muted">读不到</span>;
  if (!usage) return <span className="muted">正在读取…</span>;
  const nearest = usage.rules.find((x) => x.rule_id === rule.id)?.nearest ?? [];
  if (nearest.length === 0) return <span className="muted" title="现在没有调用方在这条规则上计数">—</span>;
  return (
    <ul className="usage-list">
      {nearest.map((b, i) => (
        <li key={i}>
          <span className="who" title={keyText(b.key, nameOf)}>{keyText(b.key, nameOf)}</span>
          <Meter c={{ rule: rule.id, bucket: b }} />
          <span className="muted" title="从现在起不再有请求的话，用掉的多久全部恢复">{fillText(b.seconds_to_full)}</span>
        </li>
      ))}
    </ul>
  );
}

function RemoveRuleDialog({ pool, table, rule, onClose, onFinished }: { pool: string; table: LimitTable | null; rule: LimitRule | null; onClose: () => void; onFinished: (text: string, p: WriteProblem | null) => void }) {
  const [reason, setReason] = useState("");
  const [busy, setBusy] = useState(false);
  const [expired, setExpired] = useState(false);
  useEffect(() => {
    setReason("");
    setExpired(false);
  }, [rule?.id]);

  async function send(e: FormEvent) {
    e.preventDefault();
    if (!rule || !table) return;
    setBusy(true);
    const r = await removeRule({ pool, id: rule.id, expected_version: table.version, reason: reason.trim() });
    setBusy(false);
    setExpired(!r.ok && r.status === 401);
    if (!r.ok && r.status === 401) return;
    if (!r.ok) return onFinished("", classifyWrite(r, "删除规则"));
    onFinished(`规则 ${rule.id} 已删除，新版本 ${String(r.data.version ?? "")}。`, null);
  }

  return (
    <Modal open={!!rule} onClose={onClose} title={rule ? `删除规则 ${rule.id}` : "删除规则"} busy={busy}>
      {rule ? (
        <form onSubmit={(e) => void send(e)} className="stack" aria-label={`删除规则 ${rule.id}`}>
          <p>
            点「确认删除」之后：规则 <strong>{rule.id}</strong>（{whoText(rule)}，{limitText(rule).rate}，{limitText(rule).burst}）立即不再生效，被它限制的请求不再受它限制。
            {rule.replaces?.length ? `它取代过的规则（${rule.replaces.join("、")}）重新对这些请求生效。` : ""}
            所有计数会重新开始：正在被限速的调用方会马上重新有一整份额度。
          </p>
          <Field label="理由（必填，会记进修改记录）">
            <input value={reason} maxLength={512} required data-autofocus="true" onChange={(e) => setReason(e.target.value)} />
          </Field>
          <ExpiredNotice show={expired} again="确认删除" />
          <div className="form-actions">
            <button type="button" className="btn" disabled={busy} onClick={onClose}>
              取消
            </button>
            <button type="submit" className="btn btn-danger" disabled={busy}>
              确认删除
            </button>
          </div>
        </form>
      ) : null}
    </Modal>
  );
}
