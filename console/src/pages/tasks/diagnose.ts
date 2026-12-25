// 「客户说调不通」（docs/adr/ADR-0044.md）：把一个客户最近的请求归成几种原因，每种给两段话：我们这边做什么，可以怎么回客户。
// 只看请求日志里有的；「现在是不是还封着、是哪条额度、开通了没有」由页面拿现在的表去对（requests/Remedy.tsx）。纯函数，tests/diagnose.spec.ts 直接测。
import type { RequestRow } from "../../api";
import { isDeny, isWrite, markOf, pick, statusOf, verdictOf } from "../../requestwords";

export type Cause = "blocked" | "limited" | "not_allowed" | "refused" | "token" | "backend" | "not_found" | "app_refused" | "gateway" | "unknown";
export type Finding = {
  key: string;
  cause: Cause;
  title: string;
  // 这边要做什么
  ours: string;
  // 可以原样发给客户的一句
  reply: string;
  // 属于这一种的请求，新的在前
  rows: RequestRow[];
};
export type Diagnosis = { total: number; failed: number; findings: Finding[]; last?: RequestRow; lastFailed: boolean };

const reasonOf = (row: RequestRow) => row.decisions.find(isDeny)?.reason ?? "";
const where = (row: RequestRow) => `${row.gateway?.method ?? ""} ${row.gateway?.path ?? ""}`.trim();

function sort(row: RequestRow): { cause: Cause; key: string } | null {
  const status = statusOf(row) ?? 0;
  const backend = pick(row, "backend");
  switch (row.class) {
    case "ok":
      return null;
    case "unauthenticated":
      return { cause: "token", key: "token" };
    case "upstream_error":
      return { cause: "backend", key: `backend ${backend} ${status}` };
    case "blocked": {
      const reason = reasonOf(row);
      if (reason === "CALLER_BLOCKED") return { cause: "blocked", key: "blocked" };
      if (reason === "RATE_LIMITED") return { cause: "limited", key: `limited ${row.decisions.find(isDeny)?.refused_by ?? ""}` };
      // 一个没开通的接口是一件事：开哪一个、开给谁，要一个一个定
      if (reason === "ROUTE_NOT_ALLOWED") return { cause: "not_allowed", key: `not_allowed ${row.decisions.find(isDeny)?.route ?? ""} ${pick(row, "method")}` };
      return { cause: "refused", key: `refused ${reason}` };
    }
    default: {
      // 放行、转过去了，应用自己答的 4xx；没有准入检查的记录又是 404 的，是没有匹配到开放的接口
      if (row.forwarded === "yes" && status >= 400 && status < 500) return { cause: "app_refused", key: `app ${backend} ${status}` };
      if (status === 404) return { cause: "not_found", key: "not_found" };
      if (status >= 500) return { cause: "gateway", key: `gateway ${status}` };
      return { cause: "unknown", key: `unknown ${status}` };
    }
  }
}

function words(cause: Cause, rows: RequestRow[]): Pick<Finding, "title" | "ours" | "reply"> {
  const row = rows[0];
  const status = statusOf(row);
  const app = pick(row, "backend");
  const said = app ? `应用 ${app} ` : "应用";
  switch (cause) {
    case "blocked":
      return { title: "被封禁，网关直接拒绝（403）", ours: "", reply: "你们的客户端现在是停用的，请求会得到 403。我们核对之后告诉你们什么时候恢复。" };
    case "limited":
      return { title: "超过额度，被限流（429）", ours: "", reply: "你们的请求超过了限额，得到了 429。请照应答头 Retry-After 的秒数等一会儿再试，并把请求摊开一些。需要更高的额度，告诉我们大概的用量。" };
    case "not_allowed":
      return {
        title: `${where(row)} 没有对它开通（403）`,
        ours: "",
        reply: `你们调的 ${where(row)} 没有对你们开通，所以得到 403。要用的话告诉我们用在哪里，我们确认之后开通，开通了马上就能调。`,
      };
    case "token":
      return {
        title: `令牌没过（${status ?? 401}）`,
        ours: "网关不认它带的令牌：没有带、过期了，或者受众不是这个应用的。这边不用改什么。",
        reply: `网关没有认你们的令牌（${status ?? 401}）。请重新取一个再试，取的时候 audience 要和接入说明里这个应用的一样。`,
      };
    case "backend":
      return {
        title: `${said}出错或没有及时答（${status ?? "5xx"}）`,
        ours: `请求放行、也转过去了，是${said.trim()}自己的问题。把下面的例子发给应用的负责人。`,
        reply: rows.some(isWrite) ? "是我们这边的服务出错，不是你们的问题，正在处理。失败的提交可能已经生效了，请先查结果，不要直接重发。" : "是我们这边的服务出错，不是你们的问题，正在处理，稍后可以重试。",
      };
    case "not_found":
      return {
        title: "地址或方法不对（404）",
        ours: "网关没有开放它调的地址：地址写错了，或者这个接口还没有发布。",
        reply: `你们调的 ${where(row)} 我们没有开放。请对照接口文档检查地址和方法。`,
      };
    case "app_refused":
      return {
        title: `${said}自己答的 ${status}`,
        ours: "请求到了应用，是应用不接受：多半是参数不对、没有权限，或者要的东西不存在。打开下面的例子看应答的正文，原因通常写在里面。",
        reply: `请求到了应用，应用答了 ${status}，多半是参数不对，或者要的东西不存在。应答的正文里写着原因，请对照接口文档改。`,
      };
    case "gateway":
      return {
        title: `网关答了 ${status}，看不出有没有转给应用`,
        ours: "多半是网关这边连不上什么。先看总览里有没有要处理的事。",
        reply: "是我们这边的问题，正在处理，稍后可以重试。",
      };
    case "refused":
      return { title: `${markOf(row, "ingress").label}（${status ?? "—"}）`, ours: verdictOf(row, "ingress").text, reply: "请求被我们这边的检查拦下了，我们正在查原因。" };
    default:
      return { title: `没有成功，日志里看不出原因（${status ?? "没有状态码"}）`, ours: verdictOf(row, "ingress").text, reply: "我们正在查原因。请把失败的时间（精确到秒）、方法和地址发给我们。" };
  }
}

// rows：新的在前（读口就是这样给的）。原因照影响排：封禁一条就全断了，在最前面；别的按次数。
export function diagnose(rows: RequestRow[]): Diagnosis {
  const by = new Map<string, { cause: Cause; rows: RequestRow[] }>();
  for (const row of rows) {
    const s = sort(row);
    if (!s) continue;
    const g = by.get(s.key);
    if (g) g.rows.push(row);
    else by.set(s.key, { cause: s.cause, rows: [row] });
  }
  const findings = [...by].map(([key, g]) => ({ key, cause: g.cause, rows: g.rows, ...words(g.cause, g.rows) }));
  findings.sort((a, b) => Number(b.cause === "blocked") - Number(a.cause === "blocked") || b.rows.length - a.rows.length);
  const last = rows[0];
  return { total: rows.length, failed: findings.reduce((n, f) => n + f.rows.length, 0), findings, last, lastFailed: !!last && last.class !== "ok" };
}
