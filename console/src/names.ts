// 调用方的名字（ADR-0032 决策 7、工作包 4）：名单只读一次、所有格子共用，不是每个格子各发一次请求。
// 名单是接入脚本导出的文件，控制台按文件变化的节奏重读；页面这边每 60 秒问一次读口（只在有格子在用的时候），
// 再次有格子挂上来时如果上一次读到的已经超过 30 秒就先重读。名单里没有的主体原样显示编号。
import { useCallback, useMemo, useSyncExternalStore } from "react";
import { getCallerNames, getRoles, type CallerName, type CallerNames, type Failure, type RoleList } from "./api";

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

let users = 0;
function subscribe(cb: () => void) {
  listeners.add(cb);
  if (++users === 1) {
    if (Date.now() - state.at > FRESH_MS) void refreshNames();
    timer = window.setInterval(() => void refreshNames(), POLL_MS);
  }
  return () => {
    listeners.delete(cb);
    if (--users === 0 && timer !== undefined) {
      window.clearInterval(timer);
      timer = undefined;
    }
  };
}

// 只看已经读到的，不因为自己去读
const watch = (cb: () => void) => {
  listeners.add(cb);
  return () => void listeners.delete(cb);
};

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

// ---- 操作者的名字（ADR-0036） ----
// 封禁、停用、回滚和修改记录里写的「谁」是登录的编号。名字来自谁能用控制台的那份名单（/v1/roles，写在 roles.json 的 names 里）；
// 那里没有、而这个页面正好读了调用方名单，就看那一份；都没有就原样给编号。整个页面共用一份，有格子挂上来时超过一分钟才重读；读不到不报错，照样显示编号。
type People = { find: Map<string, string>; settled: boolean };
let people: People = { find: new Map(), settled: false };
let peopleAt = 0;
let peopleBusy = false;
const peopleListeners = new Set<() => void>();

// 两个人同名时后面带上编号的开头，不然分不出是谁。
export function peopleNames(list: RoleList): Map<string, string> {
  const all = [...list.roles, ...(list.former ?? [])].filter((p): p is { sub: string; name: string } => !!p.name);
  const times = new Map<string, number>();
  for (const p of all) times.set(p.name, (times.get(p.name) ?? 0) + 1);
  return new Map(all.map((p) => [p.sub, times.get(p.name)! > 1 ? `${p.name}（${p.sub.slice(0, 8)}）` : p.name]));
}

export function setPeople(list: RoleList | null): void {
  people = { find: list ? peopleNames(list) : people.find, settled: true };
  peopleAt = Date.now();
  peopleListeners.forEach((l) => l());
}

function subscribePeople(cb: () => void) {
  peopleListeners.add(cb);
  if (!peopleBusy && Date.now() - peopleAt > POLL_MS) {
    peopleBusy = true;
    void getRoles().then((r) => {
      peopleBusy = false;
      setPeople(r.ok ? r.data : null);
    });
  }
  return () => void peopleListeners.delete(cb);
}

// whoIs：编号换成名字。settled：名单读过一次了（读到或没读到），在那之前不知道有没有名字。
export function usePeople(): { whoIs: (id: string) => string; settled: boolean } {
  const p = useSyncExternalStore(subscribePeople, () => people);
  const callers = useSyncExternalStore(watch, () => state).data;
  const whoIs = useCallback((id: string) => p.find.get(id) ?? callers?.callers.find((c) => c.subject === id)?.name ?? id, [p, callers]);
  return { whoIs, settled: p.settled };
}
