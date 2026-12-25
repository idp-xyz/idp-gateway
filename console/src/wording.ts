// 对照表和写话的纯函数（ADR-0032 决策 2、5、12）。不依赖 React 与浏览器接口：单元测试（tests/wording.spec.ts）直接引用它。
// 码到话的几张表在 wording.json，「需要处理」的十九种在下面的 ATTENTION；tests/contracts/test_console_wording.py 从 Go 源码里找出
// 这些码，核对每一个在这里都有一句话。对照表里没有的码原样显示并带「未收录」标记（CodeText，见 ui.tsx），不悄悄吞掉。
import table from "./wording.json" with { type: "json" };
import type { AttentionItem, AttentionKind, ChangeEvent, Dimension, LimitRule, PoolOverview, DocsReason, DocsStatus } from "./api";
import { fmtTime, span } from "./time";

export type Section = "limiter_result" | "limiter_reason" | "authz_result" | "authz_reason" | "console_operation" | "console_result" | "keeper_condition" | "reconcile_outcome" | "console_error" | "request_mark" | "verdict_limiter" | "verdict_authz" | "release_state" | "release_command" | "fabric_state" | "route_field" | "path_match" | "stats_reason" | "caller_names_status" | "caller_kind" | "bodies_state" | "bodies_why" | "reveal_state";
export type Looked = { raw: string; text: string; known: boolean };

const sections = table as unknown as Record<Section, Record<string, string>>;

// 查一个码。认得就给话，不认得原样给出并 known=false，页面据此加标记。
export function lookup(section: Section, code: string | undefined): Looked {
  const raw = code ?? "";
  const text = raw ? sections[section]?.[raw] : undefined;
  return text !== undefined ? { raw, text, known: true } : { raw, text: raw, known: false };
}

// 判定行（限流服务或 gateway-authz 写的）属于哪一边：看 source 字段，没有就看池的种类。
export function decisionSection(source: string | undefined, poolKind?: string): "limiter" | "authz" {
  if (source && source.includes("limiter")) return "limiter";
  if (source && source.includes("authz")) return "authz";
  return poolKind === "ingress" ? "limiter" : "authz";
}

// ---- 额度：上限写成人话 ----

// 速率 = max_requests / window_seconds，原样写，不凑近似：窗口 1 秒是「每秒」，60 是「每分钟」，3600 是「每小时」，别的是「每 W 秒」。
export function rateText(maxRequests: number, windowSeconds: number): string {
  const unit = windowSeconds === 1 ? "每秒" : windowSeconds === 60 ? "每分钟" : windowSeconds === 3600 ? "每小时" : `每 ${windowSeconds} 秒`;
  return `${unit} ${maxRequests.toLocaleString("en-US")} 次`;
}
// 突发 = burst，没写就等于 max_requests（tokenbucket.Spec.Capacity）。
export function burstText(rule: Pick<LimitRule, "max_requests" | "burst">): string {
  return `最多连发 ${(rule.burst ?? rule.max_requests).toLocaleString("en-US")} 次`;
}
export function limitText(rule: Pick<LimitRule, "max_requests" | "window_seconds" | "burst">): { rate: string; burst: string } {
  return { rate: rateText(rule.max_requests, rule.window_seconds), burst: burstText(rule) };
}
export function limitLine(rule: Pick<LimitRule, "max_requests" | "window_seconds" | "burst">): string {
  const t = limitText(rule);
  return `${t.rate}，${t.burst}`;
}

const DIM_WORD: Record<Dimension, string> = { subject: "调用方", tenant: "租户", backend: "后端", route: "路由" };
const DIM_ORDER: Dimension[] = ["subject", "tenant", "backend", "route"];

// 「对谁生效」：由 match 与 key_dimensions 写成一句话。
//   match 里写死的（只对调用方 X、后端 myshop 的……）与 key_dimensions 里「每个……各有一份」两部分合成。
export function whoText(rule: Pick<LimitRule, "key_dimensions" | "match">): string {
  const m = rule.match ?? {};
  const dims = new Set<Dimension>(rule.key_dimensions);
  const fixed: string[] = [];
  const each: Dimension[] = [];
  for (const d of DIM_ORDER) {
    const v = d === "route" ? undefined : m[d];
    if (v !== undefined && v !== "") fixed.push(`${DIM_WORD[d]} ${v}`);
    else if (dims.has(d)) each.push(d);
  }
  if (fixed.length === 0 && each.length === 0) return "所有请求共用一份额度";
  const extra = (rest: Dimension[]) => (rest.length ? `，按${rest.map((d) => DIM_WORD[d]).join("、")}分开算` : "");
  if (each.length === 0) return `只对${fixed.join("、")}`;
  const head = `每个${DIM_WORD[each[0]]}`;
  if (fixed.length === 0) return head + extra(each.slice(1));
  return `${fixed.join("、")} 的${head}` + extra(each.slice(1));
}

// ---- 「需要处理」：十九种 ----

export type AttentionText = { title: string; consequence?: string; detail?: string; list?: string[] };

const num = (v: unknown): number | undefined => (typeof v === "number" ? v : undefined);
const str = (v: unknown): string | undefined => (typeof v === "string" ? v : undefined);
const strs = (v: unknown): string[] => (Array.isArray(v) ? v.filter((x): x is string => typeof x === "string") : []);

// 只用来测试的后端：看得见标记的地方在名字旁边放 TestMark（ui.tsx），只能写字的地方用 testText。
export const isTestBackend = (pool: Pick<PoolOverview, "test_backends"> | undefined, backend: string | undefined): boolean => (backend !== undefined && pool?.test_backends?.includes(backend)) || false;
export const testText = (backend: string, test: boolean): string => (test ? `${backend}（测试用）` : backend);

// backend_errors 里过了阈值的后端，后端给的次序：出错比例高的在前。图上的后端也用它标记，和「需要处理」是同一份判断。
export type ErringBackend = { backend: string; forwarded: number; errors: number; ratio: number; test: boolean };
export function erringBackends(i: AttentionItem): ErringBackend[] {
  if (i.kind !== "backend_errors" || !Array.isArray(i.facts.backends)) return [];
  return (i.facts.backends as Record<string, unknown>[]).map((b) => ({ backend: str(b.backend) ?? "?", forwarded: num(b.forwarded) ?? 0, errors: num(b.errors) ?? 0, ratio: num(b.ratio) ?? 0, test: b.test === true }));
}
// 出错比例到多少算什么：与后端 attention.go 的 backendErrors* 相同（所有者 2026-12-22 定的）。样本不够时不判断。
export const ERROR_MIN = 20;
export type ErrorLevel = "" | "watch" | "action";
export const errorLevel = (forwarded: number, ratio: number): ErrorLevel => (forwarded < ERROR_MIN ? "" : ratio >= 0.2 ? "action" : ratio >= 0.05 ? "watch" : "");
const percent = (v: number) => `${(v * 100).toFixed(v < 0.1 ? 1 : 0)}%`;

const KEEPER_STOPS = "这期间池里的容器停了没有谁拉起来，配置被改了也没有谁发现。";

// 证书到期的后果按证书各不相同。只写代码里核实过的几张；别的只写「N 天后到期」，不编后果。
//   gateway.crt        网关的身份证书（URI …/agentgateway）：网关去问 gateway-authz（出站）或限流服务（入口）时出示，两处都是
//                      失败即拒绝（deny 503：internal/routecompile/domain/emit.go、ingress.go）。
//   gateway-authz.crt  gateway-authz 出示给 Gatekeeper 授权服务的证书（cmd/gateway-authz 的 --gatekeeper-tls-cert）；问不到授权时
//                      判定是 GRANT_STATE_UNAVAILABLE，按拒绝处理（egressauthz/application）。
//   gateway-limiter.crt 限流服务的服务端证书（deploy/install/install/mkpki.sh）：网关连不上它，请求被拒绝（503，ADR-0028）。
export const CERT_CONSEQUENCE: Record<string, string> = {
  "gateway.crt": "网关向 gateway-authz（出站池）或限流服务（入口池）出示的身份证书：到期后网关的这些询问会失败，请求按失败即拒绝处理（503）",
  "gateway-authz.crt": "gateway-authz 向 Gatekeeper 授权服务出示的证书：到期后它问不到账户的使用授权，出站请求做不成准入检查，按拒绝处理（503）",
  "gateway-limiter.crt": "限流服务的服务端证书：到期后网关连不上限流服务，请求被拒绝（503）",
};

// 证书文件名 → 用来做什么（池页的证书表）。认不得的文件名页面只写文件名（等宽字体，没有说明那一行）。
// 每一条的出处：deploy/install/install/mkpki.sh（叶子证书的身份与用处）和 install.sh（谁挂了哪一张）。
export const CERT_USE: Record<string, string> = {
  "ca.crt": "池的根证书（签发池里各张证书）",
  "gateway.crt": "网关的身份证书",
  "gateway-readback.crt": "发布时用来读网关实际在跑的配置的证书",
  "publisher.crt": "发布器的身份证书",
  "gatekeeper.crt": "gateway-authz 对网关出示的服务端证书",
  "gateway-authz.crt": "gateway-authz 对 Gatekeeper 授权服务出示的证书",
  "gateway-limiter.crt": "限流服务的服务端证书",
  "pdp.crt": "Gatekeeper 授权服务前的 mTLS 代理（pdp-mtls）的服务端证书",
  "provider-signer.crt": "承运商请求签名器（provider-signer）的服务端证书",
  "backend-bridge.crt": "同机后端的桥（backend-bridge）的服务端证书，每个后端一个名字",
  "keeper-ops.crt": "守护程序的服务端证书（控制台经它读发布历史、做回滚）",
  "gateway-fabric.crt": "gateway-fabric（接收 Fabric 发布）的服务端证书",
  "ops-ca.crt": "控制台客户端证书的签发者：限流服务和 gateway-authz 靠它认出控制台",
};

// BEGIN ATTENTION（契约测试按这两行之间每个两格缩进的键核对种类）
export const ATTENTION: Record<AttentionKind, (i: AttentionItem) => AttentionText> = {
  keeper_down: (i) => ({
    title: `${i.pool} 的守护程序读不到`,
    consequence: KEEPER_STOPS,
    detail: str(i.facts.last_reachable_at) ? `控制台最后一次读到它是 ${fmtTime(str(i.facts.last_reachable_at))}。` : undefined,
  }),
  keeper_stalled: (i) => ({
    title: `${i.pool} 的守护程序已经 ${span(num(i.facts.seconds_since_last_look) ?? 0)}没有做完一次检查`,
    consequence: KEEPER_STOPS,
    detail: "超过 10 分钟没有做完一次检查就算停滞，多半是 docker 没有回应。",
  }),
  keeper_look_failing: (i) => ({
    title: `${i.pool} 的守护程序连着 2 分钟检查都没成功`,
    consequence: KEEPER_STOPS,
    detail: "问不到 docker、池被别的操作占着，或者记录文件坏了；原因在守护程序日志的 error 里。",
  }),
  pool_not_whole: (i) => {
    const bits: string[] = [];
    if (i.facts.busy === true) bits.push("一次发布正占着这个池。");
    const tried = num(i.facts.unrepaired_attempts);
    if (tried) bits.push(`守护程序已经试过 ${tried} 次修复，没修好；卡在哪一步写在它日志的 start_error 里。`);
    const cond = str(i.facts.condition);
    return {
      title: `${i.pool} 不完整：${cond ? lookup("keeper_condition", cond).text : "常驻的容器没有都在跑"}`,
      consequence: "前置代理没开时请求进不来，网关没在跑时请求得到 502。",
      detail: bits.join("") || undefined,
    };
  },
  pool_not_confirmed: (i) => {
    const outcome = str(i.facts.outcome);
    return {
      title: `${i.pool} 没能确认网关在跑的是记录的那一份配置`,
      consequence: "这个池的配置没有可核对的记录。",
      detail:
        outcome === "UNCONFIRMED"
          ? "这个池还没有确认过任何发布，或者记录是在网关的另一个构建上做的，要再发布一次。"
          : "读不到网关，或者记录的那一份放回去之后没有生效。",
    };
  },
  pool_restart_pending: (i) => ({
    title: `${i.pool} 的网关要重启才能和确认过的配置对上`,
    consequence: "守护程序不会自己重启网关：重启会中断这个池，什么时候做由人定。",
    detail: "做法是不给快照的 gateway-control restart。",
  }),
  pool_brought_back: (i) => ({
    title: `守护程序拉起过 ${i.pool} 里的容器`,
    consequence: "池里有容器停过，或者开机时池没有起来。池现在好没好，看这个池有没有「不完整」。",
    detail: i.facts.basis === "keeper_started_recently" ? "守护程序启动不到 15 分钟，这期间已经拉起过。" : `最近 15 分钟里增加了 ${num(i.facts.increase_in_window) ?? "?"} 次。`,
  }),
  pool_snapshot_put_back: (i) => ({
    title: `守护程序把 ${i.pool} 的配置换回过记录的那一份`,
    consequence: "池的目录里出现过一份没有确认过的配置：发布中途断了留下的，或者有人绕过发布写进去的。是谁改的要查。",
    detail: "要那一份生效，就再发布一次。",
  }),
  keeper_stale: (i) => ({
    title: `${i.pool} 的守护程序已经 ${span(num(i.facts.seconds_since_last_look) ?? 0)}没有检查过这个池`,
    consequence: "页面上这个池的状态是守护程序最后一次检查时的，现在是什么样不知道。",
    detail: `它平时每隔 ${num(i.facts.look_interval_seconds) ?? "?"} 秒检查一次，超过 ${num(i.facts.threshold_looks) ?? 5} 个间隔没检查就算数据太旧。`,
  }),
  upstream_unfollowed: (i) => ({
    title: `${i.pool} 有 ${num(i.facts.count) ?? "?"} 个后端换了地址，网关还没有跟上`,
    consequence: "到那个后端的请求可能失败。",
  }),
  tended_service_down: (i) => {
    const names = strs(i.facts.services);
    // 只对两个核实过的服务写后果：它们是每个请求的必经一跳，问不到就拒绝（503）。
    const known: string[] = [];
    if (names.includes("gateway-limiter")) known.push("限流服务没在跑，经这个池的请求会被拒绝（503）");
    if (names.includes("gateway-authz")) known.push("gateway-authz 没在跑，出站请求会被拒绝（503）");
    return {
      title: `${i.pool} 里的配套服务没在跑：${names.join("、") || "（名字没有给出）"}`,
      consequence: known.length ? known.join("；") + "。" : undefined,
      detail: "最近一次查看时，这些服务的容器没有都在跑。",
    };
  },
  certificate_expiring: (i) => {
    const certs = (Array.isArray(i.facts.certificates) ? i.facts.certificates : []) as { file?: string; days_left?: number; expired?: boolean }[];
    const left = (c: { days_left?: number; expired?: boolean }) => (c.expired || (c.days_left ?? 1) < 0 ? "已经过期" : `${c.days_left} 天后到期`);
    const one = certs.length === 1 ? certs[0] : undefined;
    // 一张：标题写了哪张、几天，后果接在后面；几张：一张一行（文件名、几天后到期、这张到期的后果，没核实过后果的只写到期）。
    const known = (c: { file?: string }) => (c.file && CERT_CONSEQUENCE[c.file] ? `${CERT_CONSEQUENCE[c.file]}。` : "");
    return {
      title: one ? `${i.pool} 的 ${one.file} ${left(one)}` : `${i.pool} 有 ${certs.length} 张证书快到期`,
      consequence: one ? known(one) || undefined : undefined,
      list: one ? undefined : certs.map((c) => `${c.file}：${left(c)}。${known(c)}`),
    };
  },
  certificates_unreadable: (i) => {
    const files = strs(i.facts.files);
    return {
      title: i.facts.directory_unreadable === true ? `${i.pool} 的证书目录读不了` : `${i.pool} 有 ${files.length} 个证书文件读不出来`,
      consequence: "读不出来的证书算不出到期时间，不知道有没有快到期。",
      detail: files.length ? files.join("、") : undefined,
    };
  },
  limiter_unreachable: (i) => ({
    title: `${i.pool} 的限流服务读不到`,
    consequence: "控制台读不到这个池的封禁和额度，也改不了。如果是限流服务整个停了，经这个池的请求会被拒绝（503）。",
  }),
  limiter_limits_load_failed: (i) => ({
    title: `${i.pool} 的限流服务读额度文件失败，还在用上一份表`,
    consequence: `文件里新改的额度没有生效，现在生效的是上一份表${str(i.facts.limits_version) ? `（版本 ${str(i.facts.limits_version)}）` : ""}。`,
  }),
  blocks_stale: (i) => ({
    title: `${i.pool} 有 ${num(i.facts.count) ?? "?"} 条封禁已经超过 ${num(i.facts.older_than_days) ?? 7} 天`,
    consequence: "这些封禁一直在拦截，确认一下还要不要封。",
    detail: `生效中的封禁一共 ${num(i.facts.active_blocks) ?? "?"} 条。`,
  }),
  log_collection_down: (i) => {
    const marker = str(i.facts.marker);
    const pools = strs(i.facts.pools);
    return {
      title: pools.length ? `日志收集（gateway-logd）没在跑，影响 ${pools.join("、")}` : "日志收集（gateway-logd）没在跑",
      consequence: "流量数字和请求查询看不到最近的请求，数字不能当作「没有流量」；池里的转发不受影响。",
      detail:
        marker === "stale"
          ? `控制台最后一次见到它活着是 ${fmtTime(str(i.facts.last_alive_at))}，已经 ${span(num(i.facts.seconds_since_alive) ?? 0)}没有动静。`
          : marker === "missing"
            ? "没有找到它的运行记录：这台机器上的 gateway-logd 是不写运行记录的旧版本，或者从来没有启动过。"
            : "它的运行记录读不了，权限不对或者文件坏了。",
    };
  },
  docs_stale: (i) => {
    const release = num(i.facts.release);
    const why = str(i.facts.problem) === "stopped" ? "更新它的程序停了" : str(i.facts.problem) === "unreadable" ? "更新它的程序留下的结果读不了" : docsReason({ reason: str(i.facts.reason) as DocsReason | undefined, app: str(i.facts.app) });
    return {
      title: `${i.pool} 的客户文档没有跟上`,
      consequence: "客户在文档里看到的接口可能和现在开放的不一样；接口照常能调。",
      detail: `${why}。${release ? `网上还是发布 #${release} 的那一页。` : "网上还没有写过。"}`,
    };
  },
  backend_errors: (i) => {
    const bad = erringBackends(i);
    const minutes = Math.round((num(i.facts.window_seconds) ?? 900) / 60);
    const line = (b: ErringBackend) => `${percent(b.ratio)} 出错或超时（转给它 ${b.forwarded.toLocaleString("en-US")} 个，${b.errors.toLocaleString("en-US")} 个没成）`;
    return {
      title: bad.length === 1 ? `${i.pool} 的后端 ${testText(bad[0].backend, bad[0].test)} ${percent(bad[0].ratio)} 的请求出错` : `${i.pool} 有 ${bad.length} 个后端在出错`,
      consequence: "请求放行了，也转过去了，是后端自己答不上来或太慢。网关这边没有拦。",
      list: bad.length > 1 ? bad.map((b) => `${testText(b.backend, b.test)}：${line(b)}。`) : undefined,
      detail: `最近 ${minutes} 分钟${bad.length === 1 ? `：${line(bad[0])}` : ""}。`,
    };
  },
};
// END ATTENTION

export function attentionText(i: AttentionItem): AttentionText {
  const f = ATTENTION[i.kind];
  return f ? f(i) : { title: `${i.pool}：${i.kind}（未收录的种类）` };
}
export const KNOWN_ATTENTION_KINDS = (): string[] => Object.keys(ATTENTION);

// 一件事该去哪看：池页，或限流与封禁。
// inbound：这一项的池是不是入口池（请求页按后端筛只对入口池有用：出站的行里写的是承运商，不是后端）。
export function attentionLink(i: AttentionItem, inbound = false): { label: string; page: "pool" | "limits" | "requests" | "publish"; params: Record<string, string> } {
  if (i.kind === "backend_errors") {
    const bad = erringBackends(i);
    return { label: "看出错的请求", page: "requests", params: { pool: i.pool, class: "upstream_error", range: "15m", ...(inbound && bad.length === 1 ? { backend: bad[0].backend } : {}) } };
  }
  if (i.kind === "docs_stale") return { label: "看客户文档", page: "publish", params: { pool: str(i.facts.pool) ?? "" } };
  if (i.kind === "blocks_stale") return { label: "看封禁", page: "limits", params: { pool: i.pool, tab: "blocks" } };
  if (i.kind === "limiter_limits_load_failed") return { label: "看额度规则", page: "limits", params: { pool: i.pool, tab: "rules" } };
  // 日志收集没在跑不属于哪一个池（pool 为空）：去它影响的第一个池。
  if (i.kind === "log_collection_down") return { label: "看这个池", page: "pool", params: { pool: strs(i.facts.pools)[0] ?? "" } };
  return { label: "看这个池", page: "pool", params: { pool: i.pool } };
}

// ---- 一个池好不好：由它最重的一项「需要处理」和看守的健康得出 ----
export type PoolState = "ok" | "watch" | "action" | "unreadable";
export const POOL_STATE_TEXT: Record<PoolState, string> = { ok: "正常", watch: "要留意", action: "要处理", unreadable: "读不到" };
export function poolState(pool: PoolOverview, items: AttentionItem[]): PoolState {
  const h = pool.keeper.health;
  if (h === "unreachable") return "unreadable";
  let state: PoolState = "ok";
  if (h === "unhealthy") state = "action";
  else if (h === "stale" || h === "unknown") state = "watch";
  for (const i of items) {
    if (i.pool !== pool.name) continue;
    if (i.severity === "action") return "action";
    state = "watch";
  }
  return state;
}
// 该池最重的一项（要处理在前，同级按种类名，和后端的排序一致）。
export function heaviest(pool: string, items: AttentionItem[]): AttentionItem | undefined {
  return items.filter((i) => i.pool === pool).sort((a, b) => (a.severity === b.severity ? 0 : a.severity === "action" ? -1 : 1))[0];
}

// 所有池合起来的一句结论，和要去看的池。不属于哪个池的事（日志收集没在跑）算在项数里，不算在池里。
export type Verdict = { state: PoolState; text: string; pools: { name: string; state: PoolState; text: string }[] };
const WORST: PoolState[] = ["action", "unreadable", "watch", "ok"];
export function verdictOf(pools: PoolOverview[], items: AttentionItem[]): Verdict {
  const off = pools
    .map((p) => ({ name: p.name, state: poolState(p, items), n: items.filter((i) => i.pool === p.name).length }))
    .filter((p) => p.state !== "ok")
    .sort((a, b) => WORST.indexOf(a.state) - WORST.indexOf(b.state));
  const actions = items.filter((i) => i.severity === "action").length;
  const watches = items.length - actions;
  const has = (s: PoolState) => off.some((p) => p.state === s);
  const state: PoolState = actions > 0 || has("action") ? "action" : has("unreadable") ? "unreadable" : watches > 0 || has("watch") ? "watch" : "ok";
  const text =
    items.length > 0
      ? [actions > 0 ? `${actions} 项要处理` : "", watches > 0 ? `${watches} 项要留意` : ""].filter(Boolean).join("，")
      : off.length > 0
        ? `${off.length} 个池${POOL_STATE_TEXT[state]}`
        : pools.length === 1
          ? `${pools[0].name} 正常`
          : `${pools.length} 个池都正常`;
  return { state, text, pools: off.map((p) => ({ name: p.name, state: p.state, text: p.state !== "unreadable" && p.n > 0 ? `${p.n} 项` : POOL_STATE_TEXT[p.state] })) };
}

// ---- 修改记录：一件事一句话 ----

const KIND_WORD: Record<string, string> = { subject: "调用方", tenant: "租户" };

// target 是「subject:值」「tenant:值@后端」这样的串（block.add），或规则 id、封禁 id、账户、操作。
function parseBlockTarget(target?: string): { kind: string; value: string; backend: string } | null {
  const m = /^(subject|tenant):(.*?)(?:@([^@]*))?$/.exec(target ?? "");
  return m ? { kind: m[1], value: m[2], backend: m[3] ?? "" } : null;
}

type Row = Record<string, unknown> | undefined | null;
// 接口权限的记录里不写整张表，只写开了几个、多了哪些、少了哪些；接口按「接口加方法」数
// 名字以字母、数字收尾时，后面接汉字要空一格
export const spaced = (name: string): string => (/[\x21-\x7e]$/.test(name) ? `${name} ` : name);
const grantCount = (row: Record<string, unknown>) => `开 ${num(row.routes) ?? "?"} 个接口`;
const countRoutes = (routes: unknown) => (routes && typeof routes === "object" ? Object.values(routes).reduce((n: number, m) => n + (Array.isArray(m) ? m.length : 0), 0) : 0);
const asRow = (v: unknown): Row => (v && typeof v === "object" ? (v as Record<string, unknown>) : null);

// 「24 小时后自动解封」：到期减封禁时间正好是 1 小时、24 小时、7 天就这样写，别的写到期的时刻。
function expiryText(at?: string, expires?: string): string {
  if (!expires) return "不自动解封";
  const a = at ? new Date(at).getTime() : NaN;
  const e = new Date(expires).getTime();
  if (!Number.isNaN(a) && !Number.isNaN(e)) {
    const d = Math.round((e - a) / 1000);
    if (d === 3600) return "1 小时后自动解封";
    if (d === 86400) return "24 小时后自动解封";
    if (d === 7 * 86400) return "7 天后自动解封";
  }
  const d = new Date(expires);
  return `到 ${d.getMonth() + 1} 月 ${d.getDate()} 日 ${String(d.getHours()).padStart(2, "0")}:${String(d.getMinutes()).padStart(2, "0")} 自动解封`;
}

export type EventText = {
  what: string;
  diff?: { before: string; after: string };
  // 删除的规则：只写删之前是什么。
  removed?: string;
  // 没改成时的原因；认得的码给话，不认得的原样给出并 unknownCode 非空。
  note?: { text: string; unknownCode?: string };
};

// 这件事动的是哪个对象：页面据此给去处（在图上看、看它的请求……）。说不出来的（解封记录里没有写原来是谁）是 null。
export type EventObject = { type: "caller" | "tenant" | "account" | "operation" | "rule" | "release"; id: string };
export function eventObject(ev: ChangeEvent): EventObject | null {
  const of = (type: EventObject["type"], id: string | undefined) => (id ? { type, id } : null);
  switch (ev.operation) {
    case "block.add":
    case "block.remove": {
      const row = asRow(ev.operation === "block.add" ? ev.after : ev.before);
      const t = parseBlockTarget(ev.target);
      const kind = str(row?.kind) ?? t?.kind;
      return kind === "subject" || kind === "tenant" ? of(kind === "subject" ? "caller" : "tenant", str(row?.value) ?? t?.value) : null;
    }
    case "grant.set":
    case "grant.remove": {
      const t = parseBlockTarget(ev.target);
      return t ? of(t.kind === "subject" ? "caller" : "tenant", t.value) : null;
    }
    case "limits.upsert_rule":
    case "limits.remove_rule":
      return of("rule", ev.target);
    case "account.revoke":
    case "account.restore":
      return of("account", ev.target);
    case "operation.ban":
    case "operation.unban":
      return of("operation", ev.target);
    case "pool.rollback":
      return of("release", ev.target);
    case "client.create":
      // 没建成时 target 是要建的名字，不是编号
      return ev.result === "ok" ? of("caller", ev.target) : null;
    default:
      return null;
  }
}

// nameOf：调用方的编号换成名单里的名字；名单里没有的原样给回来。
export function describeEvent(ev: ChangeEvent, nameOf: (id: string) => string = (id) => id): EventText {
  const done = ev.result === "ok";
  const want = (past: string, plan: string) => (done ? past : plan);
  const after = asRow(ev.after);
  const before = asRow(ev.before);
  const target = ev.target ?? "";
  let what: string;
  let diff: EventText["diff"];
  let removed: string | undefined;
  switch (ev.operation) {
    case "block.add": {
      const t = parseBlockTarget(target);
      const kind = str(after?.kind) ?? t?.kind ?? "";
      const value = str(after?.value) ?? t?.value ?? target;
      const backend = after ? str(after.backend) ?? "" : t?.backend ?? "";
      const scope = backend ? `只封后端 ${backend}` : "所有后端";
      const tail = after ? `${scope}，${expiryText(str(after.at), str(after.expires_at))}` : scope;
      what = `${want("封禁了", "想封禁")}${KIND_WORD[kind] ?? "对象"} ${kind === "subject" ? nameOf(value) : value}（${tail}）`;
      break;
    }
    case "block.remove": {
      const value = str(before?.value);
      what = value ? `${want("解封了", "想解封")}${KIND_WORD[str(before?.kind) ?? ""] ?? "对象"} ${before?.kind === "subject" ? nameOf(value) : value}` : `${want("解除了", "想解除")}一条封禁（${target}）`;
      break;
    }
    case "grant.set":
    case "grant.remove": {
      // target 是「subject:值@应用」「tenant:值@应用」「default@应用」
      const t = parseBlockTarget(target);
      const app = str((after ?? before)?.backend) ?? t?.backend ?? target.split("@").pop() ?? "";
      const whose = t ? spaced(`${KIND_WORD[t.kind]} ${t.kind === "subject" ? nameOf(t.value) : t.value}`) : "没有单独设的客户";
      if (ev.operation === "grant.remove") {
        what = t ? `${want("去掉了", "想去掉")}${whose}在 ${app} 单独设的接口权限` : `${want("去掉了", "想去掉")} ${app} 对${whose}的接口限制`;
        if (before) removed = grantCount(before);
        break;
      }
      what = `${want("改了", "想改")}${whose}在 ${app} 能调的接口`;
      if (after) {
        const plus = countRoutes(after.added);
        const minus = countRoutes(after.removed);
        // 头一次设：从没有限制（或者跟着别的那一项）变成只开这几个
        diff = { before: before ? grantCount(before) : "（没有这一项）", after: `${grantCount(after)}${before ? `，${[plus ? `多 ${plus} 个` : "", minus ? `少 ${minus} 个` : ""].filter(Boolean).join("、") || "没有多也没有少"}` : ""}` };
      }
      break;
    }
    case "limits.upsert_rule": {
      const verb = before ? want("改了", "想改") : after ? want("添加了", "想添加") : "想保存";
      what = `${verb}额度规则「${target}」`;
      if (before && after) diff = { before: limitLine(before as unknown as LimitRule), after: limitLine(after as unknown as LimitRule) };
      else if (after) diff = { before: "（没有这条规则）", after: limitLine(after as unknown as LimitRule) };
      break;
    }
    case "limits.remove_rule":
      what = `${want("删除了", "想删除")}额度规则「${target}」`;
      if (before) removed = limitLine(before as unknown as LimitRule);
      break;
    case "account.revoke":
      what = `${want("停用了", "想停用")}账户 ${target}`;
      break;
    case "account.restore":
      what = `${want("恢复了", "想恢复")}账户 ${target}`;
      break;
    case "operation.ban":
      what = `${want("停用了", "想停用")}操作 ${target}`;
      break;
    case "operation.unban":
      what = `${want("恢复了", "想恢复")}操作 ${target}`;
      break;
    case "pool.rollback": {
      // target 是要回到的发布编号；做成时审计行的 ref 是新的发布编号
      const made = done ? str(ev.console_record?.ref) : undefined;
      what = `${want("把池回滚到了", "想把池回滚到")}发布 #${target}${made ? `（发布历史里新的一条是 #${made}）` : ""}`;
      break;
    }
    case "client.create":
      what = done ? `给客户建了账号 ${nameOf(target)}` : `想给客户建账号「${target}」`;
      break;
    case "request.body.reveal": {
      // target 是「req_id:req」或「req_id:resp」；读不是改动，没有「想」与「做成」之分：写成了才有这一行
      const m = /^(.*):(req|resp)$/.exec(target);
      const side = m?.[2] === "resp" ? "应答" : m?.[2] === "req" ? "请求" : "";
      what = `展开了${ev.pool ? `池 ${ev.pool} 里` : ""}请求 ${m ? m[1] : target} 的${side}正文（显示完整）`;
      break;
    }
    default: {
      const op = str(ev.limiter_record?.operation);
      what = `改了一项设置${op ? `（限流服务的操作 ${op}）` : ""}`;
    }
  }
  return { what, diff, removed, note: resultNote(ev) };
}

function resultNote(ev: ChangeEvent): EventText["note"] {
  const ref = str(ev.console_record?.ref);
  const why = (prefix: string, fallback: string) => {
    if (!ref) return { text: `${prefix}${fallback}` };
    const l = lookup("console_error", ref);
    return l.known ? { text: `${prefix}${l.text}` } : { text: `${prefix}${fallback}`, unknownCode: ref };
  };
  switch (ev.result) {
    case "refused":
      return why("没有执行：", "对方的服务拒绝了这次改动，什么也没有改");
    case "failed":
      return why("没有拿到确定的结果：", "生效没生效不知道，请去列表里核对");
    case "forbidden":
      return { text: "没有权限，被拒绝" };
    case "unknown":
      return { text: "这个版本不认得这条记录的结果", unknownCode: ev.result };
    default:
      return undefined;
  }
}

// 修改记录的种类筛选：封禁、额度、接口权限、出站停用、池回滚、接入客户、看正文（展开整份正文，读不是改动，但要留痕）。other 只出现在「全部」里。
// 筛选的选项与地址里认的种类都从 CHANGE_KINDS 来（页面不再另写一份）。
export const CHANGE_KINDS = [
  { id: "block", label: "封禁" },
  { id: "limit", label: "额度" },
  { id: "grant", label: "接口权限" },
  { id: "egress", label: "出站停用" },
  { id: "rollback", label: "池回滚" },
  { id: "client", label: "接入客户" },
  { id: "reveal", label: "看正文" },
] as const;
export type ChangeKind = (typeof CHANGE_KINDS)[number]["id"];
export function changeKind(op: string): ChangeKind | "other" {
  if (op.startsWith("block.")) return "block";
  if (op.startsWith("limits.")) return "limit";
  if (op.startsWith("grant.")) return "grant";
  if (op.startsWith("account.") || op.startsWith("operation.")) return "egress";
  if (op === "pool.rollback") return "rollback";
  if (op === "client.create") return "client";
  if (op === "request.body.reveal") return "reveal";
  return "other";
}

// 长编号（UUID 样子的）写开头 8 位，完整的放在提示里；别的原样。
export const shortId = (id: string): string => (/^[0-9a-f]{8}-[0-9a-f]{4}-/.test(id) ? `${id.slice(0, 8)}…` : id);

// ---- 客户文档页的自动更新（ADR-0044）----
// 为什么没换成。码由 deploy/install/install/docs_site.py 写，tests/contracts/test_docs_site.py 核对一个不多、一个不少。
const DOCS_REASON: Record<DocsReason, string> = {
  source_unreadable: "读不到控制台写的那份接口清单",
  openapi_unreadable: "读不到应用自己的接口说明，应用可能没在跑",
  openapi_invalid: "应用给的接口说明读不懂",
  nothing_matched: "应用给的接口说明和网关开放的一个也对不上",
  inside_address: "接口说明里写着内部地址，不能发给客户，要应用先改掉",
  write_failed: "写不进网站的目录",
};
export const docsReason = (s: Pick<DocsStatus, "reason" | "app">): string => `${s.app ? `应用 ${s.app}：` : ""}${(s.reason && DOCS_REASON[s.reason]) ?? "原因不明"}`;

export function docsText(s: DocsStatus | null, current: number | null): { tone: "ok" | "warn" | "unknown"; state: string; text: string } {
  if (!s) return { tone: "unknown", state: "还没写过", text: "自动更新刚接上，第一次一般在两分钟之内。" };
  const page = s.release ? `网上还是发布 #${s.release} 的那一页。` : "网上还没有写过。";
  if (s.state === "failed") return { tone: "warn", state: "没换成", text: `${docsReason(s)}。${page}` };
  if (current !== null && s.release !== current) return { tone: "unknown", state: "正在换", text: `${page}一般两分钟之内换好。` };
  return { tone: "ok", state: "已经换好", text: `写的是发布 #${s.release}，${s.operations ?? 0} 个接口。` };
}
