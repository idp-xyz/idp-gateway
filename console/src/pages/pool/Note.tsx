// 一次发布的备注，给详情栏和回滚的确认框用。经控制台回滚写的是「谁：理由」，别的原样；Fabric 发布的备注是固定的几个字，不写。
import type { ReleaseView } from "../../api";
import { Person } from "../../ui";
import { parseConsoleNote, publishedByFabric } from "./words";

export function ReleaseNote({ release: r, className }: { release: ReleaseView; className?: string }) {
  if (!r.has_note || publishedByFabric(r)) return null;
  const via = parseConsoleNote(r.note);
  return <span className={className} title={r.note}>{via ? <><Person id={via.by} />：{via.reason}</> : r.note}</span>;
}
