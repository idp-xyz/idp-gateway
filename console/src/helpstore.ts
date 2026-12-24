// 帮助在首屏包里的那一小部分：右侧面板开着哪一篇，和把文章那一块（help/lib）用到时才读进来。
import { useEffect, useState, useSyncExternalStore } from "react";

export type Spot = { slug?: string; section?: string; page?: string };
// 面板里走过的几篇，末尾是现在这一篇；空的是没开。
let trail: Spot[] = [];
const listeners = new Set<() => void>();
const set = (next: Spot[]) => {
  trail = next;
  listeners.forEach((l) => l());
};

export const spotOf = (target: string): Spot => {
  const [slug, section] = target.split("#", 2);
  return { slug, section };
};
export const openHelp = (spot: Spot) => set([...trail, spot]);
export const backHelp = () => set(trail.slice(0, -1));
export const closeHelp = () => set([]);
export const useHelpTrail = () =>
  useSyncExternalStore(
    (cb) => {
      listeners.add(cb);
      return () => listeners.delete(cb);
    },
    () => trail,
  );

export type HelpLib = typeof import("./help/lib");
let loaded: HelpLib | undefined;
export const loadHelp = () => import("./help/lib").then((m) => (loaded = m));

export function useHelpLib(wanted: boolean): { lib?: HelpLib; failed: boolean } {
  const [state, setState] = useState<{ lib?: HelpLib; failed: boolean }>({ lib: loaded, failed: false });
  useEffect(() => {
    if (!wanted || state.lib) return;
    let alive = true;
    loadHelp().then(
      (lib) => alive && setState({ lib, failed: false }),
      // 控制台刚换过版本时旧页面要的那个文件已经没有了
      () => alive && setState({ failed: true }),
    );
    return () => {
      alive = false;
    };
  }, [wanted, state.lib]);
  return state;
}
