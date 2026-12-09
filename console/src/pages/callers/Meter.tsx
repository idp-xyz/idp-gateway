// 「剩余 / 容量」：一个 <meter> 加文字。剩余低于容量的一成时浏览器自己标成「偏低」。
import { amount, type Closest } from "./words";

export function Meter({ c }: { c: Closest }) {
  const b = c.bucket;
  return (
    <span className="meter-cell" title={`规则 ${c.rule}：剩余 ${amount(b.remaining)}，容量 ${amount(b.capacity)}`}>
      <meter min={0} max={b.capacity} low={b.capacity * 0.1} optimum={b.capacity} value={b.remaining} aria-label={`剩余 ${amount(b.remaining)}，容量 ${amount(b.capacity)}`} />
      <span className="num-inline">{amount(b.remaining)} / {amount(b.capacity)}</span>
    </span>
  );
}
