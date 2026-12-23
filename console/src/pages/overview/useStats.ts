// 读流量数字（GET /v1/stats）：一个池的或所有池的，一段时间的（预设的到现在为止，自定义的是填的那一段）。总览上同时有几份：所有池的（图和结论用）、选中的那个池的、没有请求时往前看的 24 小时。
import { useCallback, useEffect, useRef, useState } from "react";
import { getStats, type Failure, type StatsReport } from "../../api";
import { TRAFFIC_PRESETS, windowOf, type Range } from "../../range";

export type StatsState = { stats: StatsReport | null; error: Failure | null };
export type StatsWant = { pool?: string; range: Range };
const NOTHING: StatsState = { stats: null, error: null };

// want 是 null 就不读。round 变了重读一次（自动刷新、立即刷新）；池或时间范围变了，旧的数字不再算数，读到之前两样都是 null。
export function useStats(want: StatsWant | null, round: number): StatsState & { retry: () => void } {
  const pool = want?.pool;
  const range = want?.range;
  const key = range ? `${range.id} ${range.from} ${range.to}/${pool ?? ""}` : "";
  const [got, setGot] = useState<StatsState & { key: string }>({ key: "", ...NOTHING });
  const [again, setAgain] = useState(0);
  const now = useRef(key);
  const sent = useRef(0);
  const landed = useRef(0);
  useEffect(() => {
    now.current = key;
    return () => { now.current = ""; };
  }, [key]);
  useEffect(() => {
    if (!range) return;
    const n = ++sent.current;
    const w = windowOf(range, TRAFFIC_PRESETS);
    // 自定义的没填全：不查，表单上会说
    if (!w.since || !w.until) return;
    void getStats({ pool, since: w.since.toISOString(), until: w.until.toISOString(), callers: 50 }).then((res) => {
      // 换了池或范围的不要；同一份的两次应答倒着到，只认后发的
      if (now.current !== key || n < landed.current) return;
      landed.current = n;
      // 刷新失败时留着上一次读到的；404 是没有配这个读口，没有「上一次」
      setGot((prev) => (res.ok ? { key, stats: res.data, error: null } : { key, stats: res.status === 404 || prev.key !== key ? null : prev.stats, error: res }));
    });
    // key 里已经有范围和池
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key, round, again]);
  const retry = useCallback(() => setAgain((x) => x + 1), []);
  return { ...(got.key === key && key ? { stats: got.stats, error: got.error } : NOTHING), retry };
}
