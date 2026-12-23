// 总览的一句结论：有没有事、在哪个池、这段时间有多少请求。放在顶栏里，往下滚、打开详情都看得见。
// 数的是所有的池，不跟着图上选中的池变。
import type { AttentionItem, Failure, PoolOverview, StatsReport } from "../../api";
import { Badge, TopbarSlot, fmtClock } from "../../ui";
import { attentionText, heaviest, POOL_STATE_TEXT, verdictOf } from "../../wording";
import { STATE_TONE } from "./map/parts";
import type { Range } from "../../range";
import { trafficLine } from "./traffic";

// 最多列这么多个池，要紧的在先；再多就写个数，全部的在「需要处理」里
const POOLS_NAMED = 3;

// 还没读到的时候先把地方占住：结论出来时顶栏不变高，下面不跳
export const VerdictSpace = () => <TopbarSlot><div className="verdict is-empty" aria-hidden="true" /></TopbarSlot>;

export function Verdict({ pools, attention, stats, statsError, range, staleAt, picked, onPick }: {
  pools: PoolOverview[];
  attention: AttentionItem[];
  stats: StatsReport | null;
  statsError: Failure | null;
  range: Range;
  // 这一次没有刷新成功时，说的是哪一刻的情况
  staleAt?: string;
  picked: string;
  onPick: (pool: string) => void;
}) {
  if (pools.length === 0) return null;
  const v = verdictOf(pools, attention);
  const traffic = stats ? trafficLine(stats, range) : statsError && statsError.status !== 404 ? "流量数字没有读到" : "";
  return (
    <TopbarSlot>
      <div className="verdict" data-verdict={v.state}>
        {/* 只有这一句会念出来：它在情况变了的时候才变；请求数每次刷新都变，放在外面 */}
        <span role="status" className="verdict-text">
          <Badge tone={STATE_TONE[v.state]}>{POOL_STATE_TEXT[v.state]}</Badge>
          <strong>{staleAt ? `${fmtClock(staleAt)} 时：` : ""}{v.text}</strong>
        </span>
        {v.pools.slice(0, POOLS_NAMED).map((p) => {
          const worst = heaviest(p.name, attention);
          return (
            <button key={p.name} type="button" className={`btn btn-sm verdict-pool is-${p.state}`} aria-pressed={picked === p.name} title={worst ? attentionText(worst).title : p.name} onClick={() => onPick(p.name)}>
              <span className="verdict-name">{p.name}</span> <span className="verdict-count">{p.text}</span>
            </button>
          );
        })}
        {v.pools.length > POOLS_NAMED ? <span className="verdict-traffic">另外 {v.pools.length - POOLS_NAMED} 个池</span> : null}
        {traffic ? <span className="verdict-traffic">{traffic}</span> : null}
      </div>
    </TopbarSlot>
  );
}
