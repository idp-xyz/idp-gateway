// 搜的是一个编号、这里却没有：多半是池选错了，或者它比选的时间早。替人把所有池最近 7 天找一遍，找到了给直达的链接。
import { useEffect, useState } from "react";
import { findById, requestHref, type Found } from "../../lookup";
import { markOf } from "../../requestwords";
import type { PoolOverview } from "../../api";
import { Badge, Time } from "../../ui";

export function Elsewhere({ id, pools }: { id: string; pools: PoolOverview[] }) {
  const [found, setFound] = useState<Found | null>(null);
  const names = pools.map((p) => p.name).join(" ");
  useEffect(() => {
    let alive = true;
    setFound(null);
    void findById(id, names.split(" "), () => alive).then((f) => { if (alive) setFound(f); });
    return () => { alive = false; };
  }, [id, names]);
  return (
    <section className="panel stack" aria-label="在所有池里找这个编号" aria-busy={!found || undefined}>
      {!found ? <p role="status">正在所有池最近 7 天的日志里找 <span className="mono">{id}</span>…</p> : found.hits.length > 0 ? (
        <>
          <p role="status">在别处找到了，点开直接看：</p>
          <ul className="found-list">
            {found.hits.map((h, i) => {
              const m = markOf(h.row, pools.find((p) => p.name === h.pool)?.kind);
              return (
                <li key={i}>
                  <a className="link-inline" href={requestHref(h.pool, h.row)}>{h.pool}：{h.row.gateway?.method ?? ""} {h.row.gateway?.path ?? "只有准入检查的记录"}</a>
                  <Badge tone={m.tone}>{m.text}</Badge>
                  <span className="muted"><Time iso={h.row.at} /></span>
                </li>
              );
            })}
          </ul>
        </>
      ) : <p role="status">{noneText(found, names.split(" ").length)}</p>}
    </section>
  );
}

export function noneText(f: Found, pools: number): string {
  const all = `${pools} 个池最近 7 天的日志里都没有这个编号。`;
  const gaps = [f.partial.length ? `${f.partial.join("、")} 的日志太多，只查了一部分` : "", f.failed.length ? `${f.failed.join("、")} 没有读成` : ""].filter(Boolean).join("；");
  return gaps ? `没有找到，但不能说没有：${gaps}。` : `${all}核对一下编号；7 天以前的要用「自定义」时间查。`;
}
