// 调用方页的纯函数：离限额最近的桶、补满要多久的话、名单状态那一行。不依赖 React，tests/callers.spec.ts 的页面测试间接用到。
import type { BucketUsage, LimitUsage } from "../../api";
import { lookup } from "../../wording";
import { fmtTime } from "../../time";
import { STALE_AFTER_MS, type NamesState } from "../../names";
import type { Tone } from "../../ui";

export type Row = { id: string; requests: number; denied: number; gateway_5xx: number; subject?: string };

export type Closest = { rule: string; bucket: BucketUsage };

// 每个主体离限额最近的那个桶：只看键里有 subject 的规则（按后端或按租户计数的桶不属于某个调用方），
// 比的是剩余占容量的比例，最小的那个。限流服务只给每条规则最接近上限的若干个，没列出的主体就没有。
export function closestBuckets(usage: LimitUsage | null): Map<string, Closest> {
  const out = new Map<string, Closest>();
  for (const rule of usage?.rules ?? []) {
    for (const b of rule.nearest) {
      const id = b.key.subject;
      if (!id || b.capacity <= 0) continue;
      const prev = out.get(id);
      if (!prev || b.remaining / b.capacity < prev.bucket.remaining / prev.bucket.capacity) out.set(id, { rule: rule.rule_id, bucket: b });
    }
  }
  return out;
}

// 剩余是小数（桶在不停地补）：整数写整数，否则一位小数。
export const amount = (v: number) => v.toLocaleString("en-US", { maximumFractionDigits: 1 });

// 照现在的速度多久补满。
export function fillText(seconds: number): string {
  if (seconds <= 0) return "已满";
  if (seconds < 60) return `约 ${Math.max(1, Math.round(seconds))} 秒补满`;
  if (seconds < 3600) return `约 ${Math.round(seconds / 60)} 分钟补满`;
  return `约 ${(seconds / 3600).toFixed(1)} 小时补满`;
}

export type NamesLine = { tone: Tone; badge: string; text: string; old: boolean };

// 名单的状态：一个标记加一句话。读口都读不到（控制台后端没答）时也要说，页面照常，只是没有名字。
export function namesLine(s: NamesState, now = Date.now()): NamesLine {
  const d = s.data;
  if (!d) {
    if (s.error) return { tone: "unknown", badge: "名单读不到", text: "名单没有读到（控制台没有答），下面只显示编号。", old: false };
    return { tone: "unknown", badge: "正在读名单", text: "正在读名单。", old: false };
  }
  const badge = lookup("caller_names_status", d.status).text;
  const generated = d.generated_at ? fmtTime(d.generated_at) : "";
  const old = !!d.generated_at && now - Date.parse(d.generated_at) > STALE_AFTER_MS;
  switch (d.status) {
    case "not_configured":
      return { tone: "unknown", badge, text: "还没有配置调用方名单，所以下面只显示编号；其它都照常。", old: false };
    case "ok":
      return { tone: old ? "warn" : "ok", badge, text: `名单生成于 ${generated}，共 ${d.count} 个。${old ? "名单可能旧了（生成已超过 30 天）。" : ""}`, old };
    case "stale":
      return {
        tone: "warn",
        badge,
        text: `名单文件最近一次读不成，用的是 ${d.loaded_at ? fmtTime(d.loaded_at) : "之前"}读到的那一份（生成于 ${generated}，共 ${d.count} 个）。${old ? "名单可能旧了（生成已超过 30 天）。" : ""}`,
        old,
      };
    default:
      return { tone: "warn", badge, text: "名单文件读不成，也没有读成过的一份，所以下面只显示编号。", old: false };
  }
}
