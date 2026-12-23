// 额度用了多少、离上限多近、多久恢复。纯函数，直接测（tests/callers.spec.ts）。
import type { BucketUsage } from "../../api";

// 用量是小数（额度在不停地恢复）：整数写整数，否则一位小数。
export const amount = (v: number) => v.toLocaleString("en-US", { maximumFractionDigits: 1 });

// 限流服务给的是剩余，页面上写的、画的都是已用：越大离上限越近。
export const usedOf = (b: Pick<BucketUsage, "capacity" | "remaining">): number => Math.min(b.capacity, Math.max(0, b.capacity - b.remaining));

// 用过这么多成就说快到上限。剩下的不够一个请求时，下一个就会被拦下，那是已到上限。
export const NEAR_SHARE = 0.8;
export function nearLimit(b: Pick<BucketUsage, "capacity" | "remaining">): { level: "" | "near" | "full"; text: string } {
  const used = usedOf(b);
  if (used > b.capacity - 1) return { level: "full", text: "已到上限" };
  if (used > b.capacity * NEAR_SHARE) return { level: "near", text: "快到上限" };
  return { level: "", text: "" };
}

// 从现在起不再有请求的话，用掉的多久全部恢复。
export function fillText(seconds: number): string {
  if (seconds <= 0) return "现在没有占用";
  if (seconds < 60) return `约 ${Math.max(1, Math.round(seconds))} 秒后恢复`;
  if (seconds < 3600) return `约 ${Math.round(seconds / 60)} 分钟后恢复`;
  return `约 ${(seconds / 3600).toFixed(1)} 小时后恢复`;
}
