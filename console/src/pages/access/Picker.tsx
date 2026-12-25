// 勾选接口：一组一行（按路径分），读和写各一个框，一下就能「只给读、不给写」；展开了逐个勾。最近调过没有写在旁边。
import { useEffect, useMemo, useRef, useState } from "react";
import { Badge } from "../../ui";
import { n0 } from "../overview/traffic";
import { goneFrom, groupsOf, isRead, peek, type Group, type Iface, type Used } from "./model";

// 接口不多就全展开，不用先点一下
const OPEN_ALL = 24;

function Tick({ items, keys, label, disabled, onChange }: { items: Iface[]; keys: ReadonlySet<string>; label: string; disabled: boolean; onChange: (items: Iface[], on: boolean) => void }) {
  const ref = useRef<HTMLInputElement>(null);
  const on = items.filter((i) => keys.has(i.key)).length;
  const some = on > 0 && on < items.length;
  useEffect(() => {
    if (ref.current) ref.current.indeterminate = some;
  }, [some]);
  if (items.length === 0) return <span className="muted">—</span>;
  return (
    <label className="check">
      <input ref={ref} type="checkbox" checked={on === items.length} disabled={disabled} aria-label={`${label}，开了 ${on} 个，一共 ${items.length} 个`} onChange={() => onChange(items, on < items.length)} />
      <span aria-hidden="true">{on} / {items.length}</span>
    </label>
  );
}

function usage(items: Iface[], used: Used) {
  let calls = 0;
  let tried = 0;
  let live = 0;
  for (const i of items) {
    const u = used.get(i.key);
    calls += u?.calls ?? 0;
    tried += u?.tried ?? 0;
    if (u?.calls) live++;
  }
  return { calls, tried, live };
}

export function Picker({ ifaces, keys, used, usedIn, needle, focus, canWrite, onChange }: {
  ifaces: Iface[];
  keys: ReadonlySet<string>;
  used: Used | null;
  // 「调过几次」算的是哪一段
  usedIn: string;
  needle: string;
  // 从别的页带过来的那一个：它那一组先展开
  focus: string;
  canWrite: boolean;
  onChange: (items: Iface[], on: boolean) => void;
}) {
  const gone = useMemo(() => goneFrom(keys, ifaces), [keys, ifaces]);
  const groups = useMemo(() => groupsOf(ifaces), [ifaces]);
  const [open, setOpen] = useState<ReadonlySet<string>>(() => new Set(groups.filter((g) => ifaces.length <= OPEN_ALL || g.items.some((i) => i.key === focus)).map((g) => g.id)));
  const words = needle.trim().toLowerCase().split(/\s+/).filter(Boolean);
  const hit = (i: Iface) => words.every((w) => `${i.method} ${i.path} ${i.name}`.toLowerCase().includes(w));
  const shown: Group[] = words.length ? groups.map((g) => ({ ...g, items: g.items.filter(hit) })).filter((g) => g.items.length) : groups;
  const flip = (id: string) => setOpen((now) => {
    const next = new Set(now);
    if (!next.delete(id)) next.add(id);
    return next;
  });
  // 只有一个接口的组不用展开：那一行上已经写着是哪一个
  const folds = groups.filter((g) => g.items.length > 1);
  const every = folds.every((g) => open.has(g.id));

  return (
    <>
      <div className="table-wrap">
        <table className="access">
          <caption className="sr-only">能调的接口，一组一行；读和写各一个框，组名是按钮，点开逐个勾</caption>
          <thead>
            <tr>
              <th scope="col">
                接口{" "}
                {words.length || !folds.length ? null : <button type="button" className="btn btn-link" onClick={() => setOpen(every ? new Set() : new Set(folds.map((g) => g.id)))}>{every ? "全部收起" : "全部展开"}</button>}
              </th>
              <th scope="col">读</th>
              <th scope="col">写</th>
              <th scope="col" className="access-used">{usedIn}</th>
              <th scope="col" className="access-peek">里面有</th>
            </tr>
          </thead>
          {shown.map((g) => {
            const single = g.items.length === 1;
            const isOpen = !single && (words.length > 0 || open.has(g.id));
            const u = used ? usage(g.items, used) : null;
            return (
              <tbody key={g.id}>
                <tr className={single && g.items[0].key === focus ? "is-focus" : undefined}>
                  <td>
                    {single || words.length ? <span className="access-group mono">{g.id}</span> : (
                      <button type="button" className="access-group" aria-expanded={isOpen} onClick={() => flip(g.id)}>
                        <span className="mono">{g.id}</span>
                      </button>
                    )}
                    {single ? null : <span className="muted"> {n0(g.items.length)} 个</span>}
                    <span className="access-peek-sub mono">{single ? peek(g) : ""}</span>
                  </td>
                  <td><Tick items={g.items.filter(isRead)} keys={keys} label={`${g.id} 的读接口`} disabled={!canWrite} onChange={onChange} /></td>
                  <td><Tick items={g.items.filter((i) => !isRead(i))} keys={keys} label={`${g.id} 的写接口`} disabled={!canWrite} onChange={onChange} /></td>
                  <td className="access-used">
                    {!u ? <span className="muted">—</span> : u.calls ? <>{n0(u.calls)} 次{single ? null : <span className="cell-sub">{n0(u.live)} 个接口在用</span>}</> : u.tried ? null : <span className="muted">没有调过</span>}
                    {u?.tried ? <Badge tone="warn">被拒 {n0(u.tried)} 次</Badge> : null}
                  </td>
                  <td className="access-peek mono" title={isOpen ? undefined : peek(g)}>{isOpen ? "" : peek(g)}</td>
                </tr>
                {isOpen ? (
                  <tr className="access-open">
                    <td colSpan={5}>
                      <ul className="access-list">
                        {g.items.map((i) => <One key={i.key} i={i} on={keys.has(i.key)} used={used} focused={i.key === focus} canWrite={canWrite} onChange={onChange} />)}
                      </ul>
                    </td>
                  </tr>
                ) : null}
              </tbody>
            );
          })}
        </table>
      </div>
      {words.length && !shown.length ? <p className="empty panel-note">没有找到，换个词试试。</p> : null}
      {gone.length ? (
        <div className="panel-note stack">
          <p className="muted">还有 {n0(gone.length)} 个开着的，现在的发布里已经没有了（应用撤下了，或者换了路径）。留着不碍事：它们回来时照旧能调。</p>
          <ul className="access-list">
            {gone.map((i) => <One key={i.key} i={i} on used={null} focused={false} canWrite={canWrite} onChange={onChange} />)}
          </ul>
        </div>
      ) : null}
    </>
  );
}

function One({ i, on, used, focused, canWrite, onChange }: { i: Iface; on: boolean; used: Used | null; focused: boolean; canWrite: boolean; onChange: (items: Iface[], on: boolean) => void }) {
  const u = used?.get(i.key);
  const ref = useRef<HTMLLIElement>(null);
  useEffect(() => {
    if (focused) ref.current?.scrollIntoView({ block: "center" });
  }, [focused]);
  return (
    <li ref={ref} className={focused ? "is-focus" : undefined}>
      <label className="check">
        <input type="checkbox" checked={on} disabled={!canWrite} onChange={() => onChange([i], !on)} />
        <span className="mono access-method">{i.method}</span>
        <span className="mono access-path">{i.path}</span>
      </label>
      {u?.calls ? <span className="muted">{n0(u.calls)} 次</span> : null}
      {u?.tried ? <Badge tone="warn">被拒 {n0(u.tried)} 次</Badge> : null}
    </li>
  );
}
