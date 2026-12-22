// 额度规则标签：规则表（上限写成人话）、添加与修改是单独一页（pages/RuleForm.tsx）、删除是一个确认框。
import { FormEvent, useCallback, useEffect, useState } from "react";
import { Fragment } from "react";
import { getLimitUsage, getLimits, removeRule, type BucketUsage, type Failure, type LimitRule, type LimitTable, type LimitUsage } from "../../api";
import { useCallerNames } from "../../names";
import { Meter } from "../callers/Meter";
import { fillText } from "../callers/words";
import { hrefOf } from "../../router";
import { classifyWrite, type WriteProblem } from "../../writes";
import { ExpiredNotice, WriteResult } from "../../writeui";
import { limitText, whoText } from "../../wording";
import { Badge, Field, LoadError, Loading, Modal, Time, Trunc, type Ctx } from "../../ui";

export const RESET_NOTE = "改任何一条规则之后，所有计数会重新开始：正在被限速的调用方会马上重新有一整份额度。";

export function RulesTab({ ctx, pool }: { ctx: Ctx; pool: string }) {
  const [table, setTable] = useState<LimitTable | null>(null);
  const [error, setError] = useState<Failure | null>(null);
  const [done, setDone] = useState("");
  const [problem, setProblem] = useState<WriteProblem | null>(null);
  const [removing, setRemoving] = useState<LimitRule | null>(null);
  // 每条规则下面「现在最接近上限的」：限流服务的用量读口，每条规则前 5 个桶；读不到只影响这一块
  const [usage, setUsage] = useState<LimitUsage | null>(null);
  const [usageError, setUsageError] = useState<Failure | null>(null);
  const names = useCallerNames();

  const load = useCallback(async () => {
    const r = await getLimits(pool);
    if (r.ok) {
      setError(null);
      setTable(r.data);
    } else {
      setTable(null);
      setError(r);
    }
  }, [pool]);
  useEffect(() => {
    void load();
  }, [load]);
  const loadUsage = useCallback(async () => {
    const r = await getLimitUsage(pool, 5);
    setUsage(r.ok ? r.data : null);
    setUsageError(r.ok ? null : r);
  }, [pool]);
  useEffect(() => {
    void loadUsage();
  }, [loadUsage]);
  // 桶的键是按维度拆开的：调用方用名字（名单里有的话），别的维度带上名称
  const who = (key: BucketUsage["key"]) =>
    Object.entries(key)
      .map(([dim, v]) => (dim === "subject" ? names.find(v)?.name ?? v : dim === "tenant" ? `租户 ${v}` : dim === "backend" ? `后端 ${v}` : `路由 ${v}`))
      .join(" · ");

  return (
    <>
      <WriteResult done={done} problem={problem} />
      <LoadError what="额度表" error={error} onRetry={() => void load()} />
      {!table && !error ? <Loading label="正在读取额度表" lines={4} /> : null}
      {table ? (
        <>
          <div className="toolbar">
            <span>
              现在生效的是版本 <code>{table.version}</code> · 读于 <Time iso={table.read_at} /> · {table.rules.length} 条规则，{table.buckets} 个桶 ·{" "}
              {table.last_load_error ? <Badge tone="alarm">上次读取失败，沿用旧表</Badge> : <Badge tone="ok">读取正常</Badge>}
            </span>
            {ctx.canWrite ? (
              <a className="btn" href={hrefOf("rule", { pool })}>
                添加规则
              </a>
            ) : null}
          </div>
          {table.last_load_error ? (
            <p className="muted">
              上次读额度文件失败，现在用的是旧表：{table.last_load_error.error}（<Time iso={table.last_load_error.at} />）
            </p>
          ) : null}
          <div className="panel panel-flush table-wrap">
            <table>
              <caption className="sr-only">额度规则</caption>
              <thead>
                <tr>
                  <th scope="col">规则</th>
                  <th scope="col">对谁生效</th>
                  <th scope="col">上限</th>
                  {ctx.canWrite ? (
                    <th scope="col" className="actions-cell">
                      <span className="sr-only">操作</span>
                    </th>
                  ) : null}
                </tr>
              </thead>
              <tbody>
                {table.rules.map((r) => {
                  const t = limitText(r);
                  const ru = usage?.rules.find((x) => x.rule_id === r.id);
                  return (
                    <Fragment key={r.id}>
                    <tr>
                      <td>
                        <Trunc value={r.id} size="lg" copy label="规则 id" />
                        <span className="cell-sub"><a className="link-inline" href={hrefOf("requests", { pool, q: r.id, class: "blocked", range: "24h" })}>看被它拦下的请求<span className="sr-only">：{r.id}</span></a></span>
                      </td>
                      <td>
                        <span title={whoText(r)}>{whoText(r)}</span>
                        {r.replaces && r.replaces.length > 0 ? <span className="cell-sub"><Trunc value={`取代“${r.replaces.join("”“")}”`} size="lg" /></span> : null}
                      </td>
                      <td>
                        {t.rate}
                        <span className="cell-sub">{t.burst}</span>
                      </td>
                      {ctx.canWrite ? (
                        <td className="actions-cell">
                          <a className="btn btn-sm" href={hrefOf("rule", { pool, id: r.id })}>
                            修改…
                          </a>
                          <button type="button" className="btn btn-sm" onClick={() => setRemoving(r)}>
                            删除…
                          </button>
                        </td>
                      ) : null}
                    </tr>
                    <tr className="usage-row">
                      <td colSpan={ctx.canWrite ? 4 : 3}>
                        <strong>现在最接近上限的：</strong>
                        {usageError ? (
                          "读不到（限流服务没有答用量）。"
                        ) : !usage ? (
                          "正在读取…"
                        ) : !ru || ru.nearest.length === 0 ? (
                          "现在没有在计数的调用方。"
                        ) : (
                          <ul className="usage-list">
                            {ru.nearest.map((b, i) => (
                              <li key={i}>
                                <span className="who" title={who(b.key)}>{who(b.key)}</span>
                                <Meter c={{ rule: r.id, bucket: b }} />
                                <span className="muted">{fillText(b.seconds_to_full)}</span>
                              </li>
                            ))}
                          </ul>
                        )}
                      </td>
                    </tr>
                    </Fragment>
                  );
                })}
              </tbody>
            </table>
          </div>
          {table.rules.length === 0 ? <p className="empty">{pool} 上没有额度规则。</p> : null}
          <p className="muted">{RESET_NOTE}</p>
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
