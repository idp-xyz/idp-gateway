import type { RouteState } from "./rows";

// 不是平常的那几种，名字下面说一句
export const STATE_NOTE: Record<RouteState, string> = {
  now: "",
  gone: "现在的发布里没有",
  check: "只有准入检查的记录，说不出是哪种方法",
  unknown: "",
};
