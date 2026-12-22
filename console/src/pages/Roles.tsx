// 谁能用控制台（ADR-0032 决策 1、第 19 条）：名单上的账号和角色，只读。查看者也看得到。
import { useCallback, useEffect, useState } from "react";
import { getRoles, type Failure, type RoleMember } from "../api";
import { setPeople } from "../names";
import { Badge, LoadError, Loading, Trunc, type Ctx } from "../ui";

export function Roles({ ctx }: { ctx: Ctx }) {
  const [rows, setRows] = useState<RoleMember[] | null>(null);
  const [former, setFormer] = useState<{ sub: string; name: string }[]>([]);
  const [error, setError] = useState<Failure | null>(null);
  const load = useCallback(async () => {
    const r = await getRoles();
    if (r.ok) {
      setError(null);
      setRows(r.data.roles);
      setFormer(r.data.former ?? []);
      setPeople(r.data);
    } else {
      setRows(null);
      setError(r);
    }
  }, []);
  useEffect(() => {
    void load();
  }, [load]);

  return (
    <div className="stack">
      <p>名单由仓库所有者改文件来定，这个页面上改不了。要加人、换角色、改名字或去掉谁，找仓库所有者。操作员能改封禁和额度，查看者只能看。</p>
      <LoadError what="名单" error={error} onRetry={() => void load()} />
      {!rows && !error ? <Loading label="正在读取名单" lines={3} /> : null}
      {rows && rows.length === 0 ? <p className="empty">名单是空的。</p> : null}
      {rows && rows.length > 0 ? (
        <div className="panel panel-flush table-wrap">
          <table>
            <caption className="sr-only">名单上的账号和角色</caption>
            <thead>
              <tr>
                <th scope="col">名字</th>
                <th scope="col">账号</th>
                <th scope="col">角色</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((r) => (
                <tr key={r.sub}>
                  <td>
                    {r.name ?? <span className="muted">没有写</span>}
                    {r.sub === ctx.sub ? <span className="cell-sub">这是你自己</span> : null}
                  </td>
                  <td><Trunc value={r.sub} size="lg" copy label="账号" /></td>
                  <td>{r.role === "operator" ? <Badge tone="ok">操作员</Badge> : <Badge tone="unknown">查看者</Badge>}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : null}
      {former.length > 0 ? (
        <section className="panel panel-flush table-wrap" aria-labelledby="former-h">
          <div className="panel-title"><h2 id="former-h">以前的人</h2></div>
          <p className="panel-note muted">他们现在进不来。名字留着，是因为以前的修改记录和发布历史里还有他们的编号。</p>
          <table>
            <caption className="sr-only">写了名字、现在不在名单上的账号</caption>
            <thead><tr><th scope="col">名字</th><th scope="col">账号</th></tr></thead>
            <tbody>{former.map((p) => <tr key={p.sub}><td>{p.name}</td><td><Trunc value={p.sub} size="lg" copy label="账号" /></td></tr>)}</tbody>
          </table>
        </section>
      ) : null}
    </div>
  );
}
