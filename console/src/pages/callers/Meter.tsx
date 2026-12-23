// 额度用了多少：「已用 / 上限」，一个 <meter> 加文字。条越满离上限越近；颜色分三档，后两档旁边都有字，不只靠颜色。
// 三档与 usage.ts 的 nearLimit 是同一组界：low 以下是平常，low 到 high 是快到上限，high 以上是已到上限。
import { amount, nearLimit, NEAR_SHARE, usedOf } from "./usage";
import type { Closest } from "./words";

export function Meter({ c }: { c: Closest }) {
  const b = c.bucket;
  const used = usedOf(b);
  const high = Math.max(0, b.capacity - 1);
  const near = nearLimit(b);
  const text = `最多连发 ${amount(b.capacity)} 个，已用 ${amount(used)} 个${near.text ? `，${near.text}` : ""}`;
  return (
    <span className="meter-cell" title={`规则 ${c.rule}：${text}`}>
      <meter min={0} max={b.capacity} low={Math.min(b.capacity * NEAR_SHARE, high)} high={high} optimum={0} value={used} aria-label={text} />
      <span className="num-inline">已用 {amount(used)} / {amount(b.capacity)}</span>
      {near.text ? <span className={`near near-${near.level}`}>{near.text}</span> : null}
    </span>
  );
}
