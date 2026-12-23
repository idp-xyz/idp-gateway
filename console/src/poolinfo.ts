// 池的「逐项检查」和总览池表里要的小计算。纯函数，不依赖 React：tests/wording.spec.ts 直接测。
// 规则（ADR-0032 决策 16）：看守失联或数据过期时，靠看守才知道的几项写「不知道」并写最后一次看到的时间，不显示成好。
import type { AttentionItem, LimiterSummary, PoolOverview } from "./api";
import { lookup } from "./wording";
import { ago, fmtTime, span } from "./time";
import type { Tone } from "./ui";

// 证书：不足 7 天告警，不足 30 天提醒；已过期按告警。（与后端 attention.go 的 certActionDays、certWatchDays 相同。）
export function certTone(days: number | undefined): Tone {
  if (days === undefined) return "unknown";
  if (days < 7) return "alarm";
  if (days < 30) return "warn";
  return "ok";
}

export function limiterLine(l: LimiterSummary): { rules: string; blocks: string } {
  return { rules: `${l.rules ?? "?"} 条规则`, blocks: `${l.active_blocks ?? "?"} 条封禁生效中` };
}

export type CheckState = "good" | "warn" | "bad" | "unknown";
export const CHECK_TEXT: Record<CheckState, string> = { good: "好", warn: "注意", bad: "坏", unknown: "不知道" };
export const CHECK_TONE: Record<CheckState, Tone> = { good: "ok", warn: "warn", bad: "alarm", unknown: "unknown" };

export type Check = {
  id: string;
  name: string;
  state: CheckState;
  text: string;
  // 原始的英文值（对账结局、condition 之类），放在 title 里。
  raw?: string;
};

const item = (items: AttentionItem[], pool: string, kind: string) => items.find((i) => i.pool === pool && i.kind === kind);

export function buildChecks(pool: PoolOverview, items: AttentionItem[], now = Date.now()): Check[] {
  const k = pool.keeper;
  const down = k.health === "unreachable";
  const stalled = item(items, pool.name, "keeper_stalled");
  const stale = k.health === "stale" || !!stalled;
  const untrusted = down || stale;
  const checks: Check[] = [];

  // ---- 看守 ----
  const keeperDown = item(items, pool.name, "keeper_down");
  const lastReachable = typeof keeperDown?.facts.last_reachable_at === "string" ? keeperDown.facts.last_reachable_at : undefined;
  if (down) {
    checks.push({ id: "keeper", name: "守护程序", state: "bad", text: `读不到守护程序${lastReachable ? `，控制台最后一次读到它是 ${fmtTime(lastReachable)}（${ago(lastReachable, now)}）` : "，控制台这里没有它最后一次读到的时间"}。` });
  } else if (stalled) {
    const secs = typeof stalled.facts.seconds_since_last_look === "number" ? stalled.facts.seconds_since_last_look : 0;
    checks.push({ id: "keeper", name: "守护程序", state: "bad", text: `已经 ${span(secs)}没有做完一次检查${k.last_look_at ? `，最后一次是 ${fmtTime(k.last_look_at)}` : ""}。多半是 docker 没有回应。` });
  } else if (k.health === "stale") {
    const iv = item(items, pool.name, "keeper_stale")?.facts.look_interval_seconds;
    checks.push({ id: "keeper", name: "守护程序", state: "warn", text: `最后一次检查是 ${fmtTime(k.last_look_at)}（${ago(k.last_look_at, now)}），比平时久${typeof iv === "number" ? `：它每隔 ${iv} 秒检查一次` : ""}。` });
  } else if (k.last_look_failed) {
    checks.push({ id: "keeper", name: "守护程序", state: "warn", text: `在跑，但最近一次检查没成功（${ago(k.last_look_at, now) || "时间没有记录"}）：问不到 docker、池被别的操作占着，或者记录文件坏了。` });
  } else if (!k.last_look_at) {
    checks.push({ id: "keeper", name: "守护程序", state: "unknown", text: "守护程序没有给出最近一次检查的时间。" });
  } else {
    checks.push({ id: "keeper", name: "守护程序", state: "good", text: `${ago(k.last_look_at, now)}检查过。` });
  }

  // 靠看守才知道的几项：失联或过期时写「不知道」，并带着最后一次看到的东西。
  const lastSeen = (what: string | undefined, at: string | undefined): string => {
    if (down) return `守护程序读不到${lastReachable ? `（最后一次读到它是 ${fmtTime(lastReachable)}）` : ""}，没有这一项最后一次检查到的值。`;
    return `最后一次检查时${what ? `：${what}` : "没有记下这一项"}${at ? `（${fmtTime(at)}）` : ""}。`;
  };

  // ---- 配置与发布是否一致 ----
  const outcome = k.reconcile_outcome;
  const rel = k.release;
  const outcomeText = outcome ? lookup("reconcile_outcome", outcome) : undefined;
  const reconcileAgo = k.last_reconcile_at ? `${ago(k.last_reconcile_at, now)}核对过` : "";
  if (untrusted) {
    checks.push({ id: "reconcile", name: "配置与发布", state: "unknown", text: `不知道。${lastSeen(outcomeText?.text, k.last_reconcile_at)}`, raw: outcome });
  } else if (!outcome) {
    checks.push({ id: "reconcile", name: "配置与发布", state: "unknown", text: "守护程序没有给出核对的结果。" });
  } else if (outcome === "IN_SYNC") {
    checks.push({ id: "reconcile", name: "配置与发布", state: "good", text: `网关在跑的就是确认过的${rel ? `发布 #${rel.id}` : "那一份"}${reconcileAgo ? `，${reconcileAgo}` : ""}。`, raw: outcome });
  } else if (outcome === "RESTART_PENDING" || outcome === "RESTORED") {
    checks.push({ id: "reconcile", name: "配置与发布", state: "warn", text: `${outcomeText?.text ?? outcome}${reconcileAgo ? `（${reconcileAgo}）` : ""}。`, raw: outcome });
  } else {
    checks.push({ id: "reconcile", name: "配置与发布", state: "bad", text: `${outcomeText?.text ?? outcome}${outcomeText?.known === false ? "（控制台不认识这个结果）" : ""}。`, raw: outcome });
  }

  // ---- 有没有等着的重启 ----
  if (untrusted) {
    checks.push({ id: "restart", name: "重启", state: "unknown", text: `不知道。${lastSeen(outcome === "RESTART_PENDING" ? "有等着做的重启" : outcome ? "没有等着做的重启" : undefined, k.last_reconcile_at)}`, raw: outcome });
  } else if (!outcome) {
    checks.push({ id: "restart", name: "重启", state: "unknown", text: "守护程序没有给出核对的结果，不知道有没有等着的重启。" });
  } else if (outcome === "RESTART_PENDING") {
    checks.push({ id: "restart", name: "重启", state: "warn", text: "有等着做的重启：网关的启动设置不是确认那份配置时的那一套。守护程序不会自己重启它，重启会中断这个池，由人定时间。", raw: outcome });
  } else {
    checks.push({ id: "restart", name: "重启", state: "good", text: "没有等着做的重启。", raw: outcome });
  }

  // ---- 容器是否齐 ----
  const cond = k.condition;
  const condText = cond ? lookup("keeper_condition", cond) : undefined;
  if (untrusted) {
    checks.push({ id: "containers", name: "容器", state: "unknown", text: `不知道。${lastSeen(condText?.text, k.last_look_at)}`, raw: cond });
  } else if (cond === "whole") {
    checks.push({ id: "containers", name: "容器", state: "good", text: `${condText!.text}。`, raw: cond });
  } else if (cond === "down" || cond === "orphaned") {
    checks.push({ id: "containers", name: "容器", state: "bad", text: `${condText!.text}。前置代理没开时请求进不来，网关没在跑时请求得到 502。`, raw: cond });
  } else {
    checks.push({ id: "containers", name: "容器", state: "unknown", text: `${condText?.text ?? "守护程序没有给出容器的状态"}。`, raw: cond });
  }

  // ---- 上游地址、照看的服务（看守只在它照看别的服务时才有这两项） ----
  const unfollowed = item(items, pool.name, "upstream_unfollowed");
  const tended = item(items, pool.name, "tended_service_down");
  if (untrusted) {
    checks.push({ id: "upstream", name: "后端地址", state: "unknown", text: `不知道。${lastSeen(undefined, k.last_look_at)}` });
    checks.push({ id: "tended", name: "配套服务", state: "unknown", text: `不知道。${lastSeen(undefined, k.last_look_at)}` });
  } else {
    checks.push(
      unfollowed
        ? { id: "upstream", name: "后端地址", state: "warn", text: `有 ${String(unfollowed.facts.count ?? "?")} 个后端换了地址，网关还没有跟上，到那个后端的请求可能失败。` }
        : { id: "upstream", name: "后端地址", state: "good", text: "没有发现用着旧地址的后端。" },
    );
    const names = Array.isArray(tended?.facts.services) ? (tended!.facts.services as string[]).join("、") : "";
    checks.push(
      tended
        ? { id: "tended", name: "配套服务", state: "bad", text: `${names ? names + " " : "有服务"}没在跑（最近一次查看时）。` }
        : { id: "tended", name: "配套服务", state: "good", text: "没有发现停掉的服务。" },
    );
  }

  // ---- 证书（读文件，不靠看守） ----
  const certs = pool.certificates;
  const readable = certs.filter((c) => !c.error && c.days_left !== undefined);
  const broken = certs.filter((c) => c.error);
  if (pool.certificates_error) {
    checks.push({ id: "certs", name: "证书", state: "unknown", text: "证书目录读不了，不知道有没有快到期。" });
  } else if (certs.length === 0) {
    checks.push({ id: "certs", name: "证书", state: "unknown", text: "没有读到证书文件。" });
  } else {
    const near = readable.slice().sort((a, b) => a.days_left! - b.days_left!)[0];
    const tone = certTone(near?.days_left);
    const nearText = near ? `最近到期的是 ${near.file}，${near.days_left! < 0 ? "已经过期" : `${near.days_left} 天后`}` : "没有一张证书读得出到期时间";
    const extra = broken.length ? `；另有 ${broken.length} 个文件读不出来（${broken.map((c) => c.file).join("、")}）` : "";
    const state: CheckState = tone === "alarm" ? "bad" : tone === "warn" || broken.length ? "warn" : tone === "ok" ? "good" : "unknown";
    checks.push({ id: "certs", name: "证书", state, text: `${nearText}${extra}。` });
  }

  // ---- 限流服务（入口池） ----
  if (pool.kind === "ingress") {
    const l = pool.limiter;
    if (!l) checks.push({ id: "limiter", name: "限流服务", state: "unknown", text: "总览里没有这个池限流服务的信息。" });
    else if (l.reachable === false) checks.push({ id: "limiter", name: "限流服务", state: "bad", text: "读不到限流服务：控制台看不到也改不了这个池的封禁和额度。" });
    else if (l.last_load_error) checks.push({ id: "limiter", name: "限流服务", state: "warn", text: `读额度文件失败，现在用的是上一份表（版本 ${l.limits_version ?? "?"}）。` });
    else checks.push({ id: "limiter", name: "限流服务", state: "good", text: `在应答，额度文件读取正常，版本 ${l.limits_version ?? "?"}。` });
  }
  return checks;
}
