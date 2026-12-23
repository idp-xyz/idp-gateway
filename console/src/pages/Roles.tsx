// 谁能用控制台（ADR-0032 决策 1、第 19 条）：名单上的账号和角色，只读。查看者也看得到。
import { useCallback, useEffect, useMemo, useState } from "react";
import { getRoles, type Failure, type RoleMember } from "../api";
import { setPeople } from "../names";
import { useParam } from "../router";
import { DataTable, columnsOf } from "../table/DataTable";
import { PAGE_SIZES, PLAIN, useTableState, type Sorts } from "../table/useTableState";
import { Badge, Filters, LoadError, Loading, NoMatch, SearchBox, Trunc, type Ctx } from "../ui";

const SORTS: Sorts = { name: "up", role: "up" };
type Former = { sub: string; name: string };
const col = columnsOf<RoleMember>();
const formerCol = columnsOf<Former>();
const FORMER = formerCol.columns([
  formerCol.display({ id: "name", header: "名字", cell: ({ row }) => row.original.name }),
  formerCol.display({ id: "sub", header: "账号", meta: { fold: true }, cell: ({ row }) => <Trunc value={row.original.sub} size="id" copy label="账号" /> }),
]);
const roleText = (r: RoleMember) => (r.role === "operator" ? "操作员" : "查看者");

export function Roles({ ctx, params }: { ctx: Ctx; params: URLSearchParams }) {
  const [rows, setRows] = useState<RoleMember[] | null>(null);
  const [former, setFormer] = useState<Former[]>([]);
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

  const [q, setQ] = useParam("roles", params, "q");
  const needle = q.trim().toLowerCase();
  const shown = useMemo(() => (rows ?? []).filter((r) => !needle || [r.name, r.sub, roleText(r)].some((t) => t?.toLowerCase().includes(needle))), [rows, needle]);
  // 缺省照名单文件里的次序
  const state = useTableState({ page: "roles", params, sorts: SORTS, by: "", resetKey: needle });
  const columns = useMemo(() => col.columns([
    col.accessor((r) => r.name || undefined, {
      id: "name",
      header: "名字",
      cell: ({ row: { original: r } }) => <>{r.name ?? <span className="muted">没有写</span>}{r.sub === ctx.sub ? <span className="cell-sub">这是你自己</span> : null}</>,
    }),
    col.display({ id: "sub", header: "账号", meta: { fold: true }, cell: ({ row }) => <Trunc value={row.original.sub} size="id" copy label="账号" /> }),
    col.accessor(roleText, { id: "role", header: "角色", cell: ({ row: { original: r } }) => <Badge tone={r.role === "operator" ? "ok" : "unknown"} icon={r.role === "operator" ? undefined : "–"}>{roleText(r)}</Badge> }),
  ]), [ctx.sub]);

  return (
    <div className="split">
      <div className="stack">
        <LoadError what="名单" error={error} onRetry={() => void load()} />
        {!rows && !error ? <Loading label="正在读取名单" lines={3} /> : null}
        {rows && rows.length === 0 ? <p className="empty">名单是空的。</p> : null}
        {rows && (rows.length > PAGE_SIZES[0] || q) ? <Filters label="名单筛选"><SearchBox value={q} onChange={setQ} placeholder="名字、账号或角色" /></Filters> : null}
        {rows && rows.length > 0 && shown.length === 0 ? <NoMatch onClear={() => setQ("")}>没有符合搜索的人。</NoMatch> : null}
        {shown.length > 0 ? (
          <div className="panel panel-flush">
            <DataTable label="名单" caption="名单上的账号和角色" className="roles" unit="人" columns={columns} data={shown} rowId={(r) => r.sub} state={state} />
          </div>
        ) : null}
        {former.length > 0 ? (
          <section className="panel panel-flush" aria-labelledby="former-h">
            <div className="panel-title"><h2 id="former-h">以前的人</h2></div>
            <p className="panel-note muted">他们现在进不来。名字留着，是因为以前的修改记录和发布历史里还有他们的编号。</p>
            <DataTable label="以前的人" caption="写了名字、现在不在名单上的账号" className="roles" columns={FORMER} data={former} rowId={(p) => p.sub} state={PLAIN} pager={null} />
          </section>
        ) : null}
      </div>
      <aside className="panel stack" aria-labelledby="who-h">
        <h2 id="who-h">两种角色</h2>
        <dl className="role-words">
          <dt><Badge tone="ok">操作员</Badge></dt>
          <dd>都能看，也能封禁和解封、改额度规则、停用和恢复出站的账户与操作、回滚池的发布、看完整的请求正文。每一次都记进修改记录。</dd>
          <dt><Badge tone="unknown" icon="–">查看者</Badge></dt>
          <dd>只能看，页面上没有改东西的按钮。</dd>
        </dl>
        <h3>要改名单</h3>
        <p>名单是仓库所有者改文件来定的，这个页面上改不了。要加人、换角色、改名字或去掉谁，找仓库所有者。</p>
      </aside>
    </div>
  );
}
