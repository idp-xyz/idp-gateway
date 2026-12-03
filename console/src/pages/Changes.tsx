import { FormEvent, useCallback, useEffect, useState } from "react";
import { getChanges, type ChangeRecord, type Failure } from "../api";
import { replaceParams } from "../router";
import { Badge, ErrorNotice, ExpandableRow, Field, Notice, PoolSelect, Time, type Ctx, type Tone } from "../ui";

const OPS: Record<string, string> = {
  "block.add": "新增封禁", add_block: "新增封禁",
  "block.remove": "解封", remove_block: "解封",
  "limits.upsert_rule": "改额度规则", upsert_rule: "改额度规则",
  "limits.remove_rule": "删额度规则", remove_rule: "删额度规则",
  "account.revoke": "撤销账户", "account.restore": "恢复账户",
  "operation.ban": "封禁操作", "operation.unban": "解封操作",
};

// 控制台自己的审计写的是 ok/refused/failed；限流服务的 changes.jsonl 只记生效了的，没有 result。
function resultOf(r: ChangeRecord): { tone: Tone; text: string } {
  if (r.source === "limiter") return { tone: "ok", text: "已生效（限流服务的记录）" };
  switch (r.result) {
    case "ok": return { tone: "ok", text: "成功" };
    case "refused": return { tone: "warn", text: `被拒绝${r.ref ? `（${r.ref}）` : ""}` };
    case "failed": return { tone: "alarm", text: `失败${r.downstream_status ? `（下游 ${r.downstream_status}）` : ""}` };
    default: return { tone: "unknown", text: r.result ?? "—" };
  }
}

function targetOf(r: ChangeRecord): string {
  if (r.target) return r.target;
  const side = (r.after ?? r.before) as Record<string, unknown> | null | undefined;
  if (side && typeof side === "object") {
    if (typeof side.id === "string" && typeof side.value !== "string") return side.id;
    if (typeof side.value === "string") return `${String(side.kind ?? "")} ${side.value}`.trim();
  }
  return "—";
}

export function Changes({ ctx, params }: { ctx: Ctx; params: URLSearchParams }) {
  const [pool, setPool] = useState(params.get("pool") ?? "");
  const [source, setSource] = useState(params.get("source") ?? "");
  const [limit, setLimit] = useState(params.get("limit") ?? "50");
  const [records, setRecords] = useState<ChangeRecord[] | null>(null);
  const [error, setError] = useState<Failure | null>(null);
  const [unavailable, setUnavailable] = useState<string[]>([]);

  const load = useCallback(
    async (e?: FormEvent) => {
      e?.preventDefault();
      replaceParams("changes", { pool, source, limit });
      const r = await getChanges({ pool, source, limit });
      if (r.ok) {
        setError(null);
        setRecords(r.data.records);
        setUnavailable(r.data.unavailable ?? []);
      } else {
        setRecords(null);
        setError(r);
      }
    },
    [pool, source, limit],
  );

  useEffect(() => {
    void load();
    // 只在进页面时自动读一次；之后改筛选要点「查询」。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  return (
    <div>
      <form className="filters" onSubmit={(e) => void load(e)} aria-label="修改记录筛选">
        <PoolSelect pools={ctx.pools ?? []} value={pool} onChange={setPool} allLabel="全部池" />
        <Field label="来源">
          <select value={source} onChange={(e) => setSource(e.target.value)}>
            <option value="">全部</option>
            <option value="console">控制台（谁、为什么）</option>
            <option value="limiter">限流服务（改了什么）</option>
          </select>
        </Field>
        <Field label="最多几条">
          <select value={limit} onChange={(e) => setLimit(e.target.value)}>
            {["20", "50", "100", "200"].map((n) => (
              <option key={n}>{n}</option>
            ))}
          </select>
        </Field>
        <div className="actions">
          <button type="submit" className="primary">查询</button>
        </div>
      </form>
      <ErrorNotice error={error} />
      {unavailable.length > 0 ? <Notice>池 {unavailable.join("、")} 的限流服务没有应答：它们的记录这一页里没有，其余是完整的。</Notice> : null}
      {records && records.length === 0 ? <p>没有记录。</p> : null}
      {records && records.length > 0 ? (
        <div className="table-wrap">
          <table>
            <caption className="sr-only">修改记录，新的在前</caption>
            <thead>
              <tr>
                <th scope="col">时间</th>
                <th scope="col">谁</th>
                <th scope="col">操作</th>
                <th scope="col">池</th>
                <th scope="col">对象</th>
                <th scope="col">理由</th>
                <th scope="col">结果</th>
                <th scope="col"><span className="sr-only">详情</span></th>
              </tr>
            </thead>
            <tbody>
              {records.map((r, i) => {
                const res = resultOf(r);
                return (
                  <ExpandableRow
                    key={i}
                    colSpan={8}
                    detail={r}
                    cells={
                      <>
                        <td><Time iso={r.time} /></td>
                        <td>{r.sub ?? r.by ?? "—"}{r.role ? <span className="muted">（{r.role}）</span> : null}</td>
                        <td>{OPS[r.operation ?? ""] ?? r.operation ?? "—"}<div className="muted">{r.source === "limiter" ? "限流服务" : "控制台"}</div></td>
                        <td>{r.pool ?? "—"}</td>
                        <td>{targetOf(r)}</td>
                        <td>{r.reason ?? "—"}</td>
                        <td><Badge tone={res.tone}>{res.text}</Badge></td>
                      </>
                    }
                  />
                );
              })}
            </tbody>
          </table>
        </div>
      ) : null}
    </div>
  );
}
