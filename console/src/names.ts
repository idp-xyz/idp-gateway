// 调用方的名字（ADR-0032 决策 7、工作包 4）：名单只读一次、所有格子共用，不是每个格子各发一次请求。
// 名单是接入脚本导出的文件，控制台按文件变化的节奏重读；页面这边每 60 秒问一次读口（只在有格子在用的时候），
// 再次有格子挂上来时如果上一次读到的已经超过 30 秒就先重读。名单里没有的主体原样显示编号。
import { useMemo, useSyncExternalStore } from "react";
import { getCallerNames, type CallerName, type CallerNames, type Failure } from "./api";

export type NamesState = { data: CallerNames | null; error: Failure | null; at: number; loading: boolean };

const POLL_MS = 60_000;
const FRESH_MS = 30_000;

let state: NamesState = { data: null, error: null, at: 0, loading: false };
const listeners = new Set<() => void>();
let timer: number | undefined;

function set(next: NamesState) {
  state = next;
  listeners.forEach((l) => l());
}

export async function refreshNames(): Promise<void> {
  if (state.loading) return;
  set({ ...state, loading: true });
  const r = await getCallerNames();
  if (r.ok) set({ data: r.data, error: null, at: Date.now(), loading: false });
  // 读不到时留着上一份（页面照常）；错误另记，调用方页说一句
  else set({ ...state, error: r, at: Date.now(), loading: false });
}

function subscribe(cb: () => void) {
  listeners.add(cb);
  if (listeners.size === 1) {
    if (Date.now() - state.at > FRESH_MS) void refreshNames();
    timer = window.setInterval(() => void refreshNames(), POLL_MS);
  }
  return () => {
    listeners.delete(cb);
    if (listeners.size === 0 && timer !== undefined) {
      window.clearInterval(timer);
      timer = undefined;
    }
  };
}

export type Names = {
  state: NamesState;
  // 名单里有这个主体就给它的条目。
  find: (id: string | null | undefined) => CallerName | undefined;
};

export function useCallerNames(): Names {
  const s = useSyncExternalStore(subscribe, () => state);
  const find = useMemo(() => {
    const m = new Map<string, CallerName>();
    for (const c of s.data?.callers ?? []) m.set(c.subject, c);
    return (id: string | null | undefined) => (id ? m.get(id) : undefined);
  }, [s.data]);
  return { state: s, find };
}

// 名单生成超过这么久就提示可能旧了。
export const STALE_AFTER_MS = 30 * 24 * 3600 * 1000;
