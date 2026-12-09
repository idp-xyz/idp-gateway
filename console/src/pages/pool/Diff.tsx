// 两份路由之间的差别，写成「增、删、改」三块（发布历史里「改了什么」和回滚的确认框共用）。
// words 只管标题的时态：past 是已经发生的（「增了 2 条」），will 是回滚会做的（「会增加 2 条」）。
import type { RouteDiff } from "../../api";
import { fieldChanges, routeLine } from "./words";

const HEADS = {
  past: { added: "增了", removed: "删了", changed: "改了" },
  will: { added: "会增加", removed: "会删掉", changed: "会改" },
} as const;

export const diffTotal = (d: RouteDiff) => d.added.length + d.removed.length + d.changed.length;

export function DiffLists({ diff, words = "past" }: { diff: RouteDiff; words?: "past" | "will" }) {
  const { added, removed, changed } = diff;
  const head = HEADS[words];
  return (
    <>
      {added.length ? (
        <div>
          <h3 className="diff-h">{head.added} {added.length} 条</h3>
          <ul className="diff-list" data-kind="added">
            {added.map((r) => (
              <li key={r.name}><strong>{r.name}</strong> <span className="mono">{routeLine(r)}</span></li>
            ))}
          </ul>
        </div>
      ) : null}
      {removed.length ? (
        <div>
          <h3 className="diff-h">{head.removed} {removed.length} 条</h3>
          <ul className="diff-list" data-kind="removed">
            {removed.map((r) => (
              <li key={r.name}><strong>{r.name}</strong> <span className="mono">{routeLine(r)}</span></li>
            ))}
          </ul>
        </div>
      ) : null}
      {changed.length ? (
        <div>
          <h3 className="diff-h">{head.changed} {changed.length} 条</h3>
          <ul className="diff-list" data-kind="changed">
            {changed.map((c) => (
              <li key={c.name}>
                <strong>{c.name}</strong>
                <ul>
                  {fieldChanges(c).map((f) => (
                    <li key={f.field} data-field={f.field}>
                      {f.label}：<span className="mono">{f.before}</span> 改成 <span className="mono">{f.after}</span>
                    </li>
                  ))}
                </ul>
              </li>
            ))}
          </ul>
        </div>
      ) : null}
    </>
  );
}
