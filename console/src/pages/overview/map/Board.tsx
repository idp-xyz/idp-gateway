// 总览的主体：左边是分层图（或表格），右边是一栏详情：没选东西时是「需要处理」，选了就是那个对象。
// 选中什么、确认框、拖放都归这里管；读什么由 details.ts，画线由 Edges.tsx。
import { useEffect, useMemo, useRef, useState, type DragEvent, type KeyboardEvent, type ReactNode } from "react";
import type { Block, Failure, Overview, StatsReport } from "../../../api";
import { useCallerNames } from "../../../names";
import { buildChecks } from "../../../poolinfo";
import { hrefOf, updateParams } from "../../../router";
import { attentionText, errorLevel, heaviest, poolState, POOL_STATE_TEXT, shortId, isTestBackend, testText } from "../../../wording";
import { Badge, isNarrow, type Ctx, TestMark } from "../../../ui";
import { closestBuckets } from "../../callers/words";
import { useActions } from "../../limits/actions";
import { KIND_WORD } from "../../limits/BlocksTab";
import { WORD, type Row } from "../../limits/EgressTab";
import { fmtClock, fmtShort } from "../../../time";
import { publishedByFabric } from "../../pool/words";
import { rangeParams, type Range } from "../../../range";
import { TRAFFIC_DEFAULT, availability, longSpan, n0, outcomeLine, outcomeParts } from "../traffic";
import { Verdict } from "../Verdict";
import { EMPTY_DETAIL, useDetails, type PoolDetail } from "./details";
import { Edges } from "./Edges";
import { Inspector } from "./Inspector";
import { Node, type Action } from "./Node";
import { Drop, p95Text, ratioText, STATE_TONE, useDragOver, type BoardApi } from "./parts";
import { accepts, BACKENDS_SHOWN, buildLanes, laneFlows, LANES_OPEN_ALL, LAYERS, openAtFirst, parseSel, quietPools, routeGroups, selKey, type Drag, type Lane, type LaneBackend, type LaneCaller, type Sel, type Zone } from "./model";

const CHIPS = 2;
// 人自己展开或收起过的池：离开这一页再回来还是那样；重新打开控制台就忘掉
const folds = new Map<string, boolean>();

export function Board({ ctx, data, stats, statsError, staleAt, statsMissing, view, tick, manual, sel: rawSel, range: chosen, attentionPanel, table, traffic }: {
  ctx: Ctx;
  data: Overview;
  stats: StatsReport | null;
  statsError: Failure | null;
  // 总览这一次没有刷新成功时，手里的是哪一刻的
  staleAt?: string;
  statsMissing: string;
  view: "map" | "table";
  tick: number;
  manual: number;
  sel: string | null;
  range: Range;
  attentionPanel: ReactNode;
  table: ReactNode;
  // 图下面的流量：给它选中的那个池（没选是空）
  traffic: (pool: string) => ReactNode;
}) {
  const names = useCallerNames();
  const waiting = !stats && !statsError; // 流量还没有读到
  // 链接里带的时间范围：请求页的缺省也是 1 小时，所以缺省的不写
  const span = rangeParams(chosen, TRAFFIC_DEFAULT);
  const rangeId = JSON.stringify(chosen);
  const usable = !!stats && availability(stats).ok;
  const lanes = useMemo(() => buildLanes(data.pools, stats, usable, data.attention), [data.pools, stats, usable, data.attention]);
  const [sel, setSel] = useState<Sel | null>(parseSel(rawSel));
  // 哪些池展开着：一开始按 openAtFirst，之后只听人的，不跟着状态自己开合
  const [narrow] = useState(isNarrow);
  const [opened, setOpened] = useState(() => openAtFirst(data.pools, data.attention, narrow, quietPools(lanes, data.attention)));
  const [startsAll] = useState(opened.length === data.pools.length);
  // 池不多、屏幕够宽时，收起来的一行仍按四层排着（准入、在用的发布），所以也读细节；池多或窄屏时收着的不读，选中的那个、和看一整层的时候要读
  const brief = !narrow && data.pools.length <= LANES_OPEN_ALL;
  // 地址里就指着的那个池。收起来的一行里已经看得见的（池、准入、路由）不为它展开，和点它的时候一样
  const [asked] = useState(sel && "pool" in sel && ("id" in sel || !brief) ? sel.pool : "");
  const [, setFolds] = useState(0);
  const isOpen = (pool: string) => folds.get(pool) ?? (startsAll || pool === asked || opened.includes(pool));
  const fold = (pools: string[], open: boolean) => {
    for (const p of pools) folds.set(p, open);
    setFolds((n) => n + 1);
  };
  const openCount = data.pools.filter((p) => isOpen(p.name)).length;
  // 换了时间范围、数字到了之后：原来没有请求而收着的池，在新的范围里有请求就展开。只在人换范围时做一次，自动刷新从不开合
  const drawnRange = useRef(rangeId);
  useEffect(() => {
    if (!stats || drawnRange.current === rangeId) return;
    drawnRange.current = rangeId;
    if (!narrow && data.pools.length <= LANES_OPEN_ALL) setOpened((was) => [...was, ...lanes.filter((l) => l.requests > 0 && !was.includes(l.pool.name)).map((l) => l.pool.name)]);
  }, [stats, rangeId, lanes, narrow, data.pools.length]);
  const quiet = quietPools(lanes, data.attention);
  // 只在真是因为这个收起来的时候才写：窄屏和池多的时候收着，和有没有请求无关
  const foldedAreQuiet = brief && openCount < data.pools.length && data.pools.every((p) => isOpen(p.name) || quiet.includes(p.name));
  const [details, reload] = useDetails(data.pools.filter((p) => isOpen(p.name) || brief || sel?.type === "layer" || (!!sel && "pool" in sel && sel.pool === p.name)), tick, manual);
  const [drag, setDrag] = useState<Drag | null>(null);
  useDragOver(!!drag, () => setDrag(null));
  const [menu, setMenu] = useState<string | null>(null);
  const [focusId, setFocusId] = useState("");
  const act = useActions(reload);
  const { start } = act;
  const board = useRef<HTMLDivElement>(null);
  const rail = useRef<HTMLDivElement>(null);

  // 调用方只有整小时的数（后端按分钟），两头的钟点写出来，免得几项相加比池的总数大时以为算错了
  const at = stats && longSpan(stats) ? fmtShort : fmtClock;
  const callerHours = stats ? `${at(stats.callers.from)} 到 ${at(stats.callers.to)}` : "";
  const max = useMemo(() => Math.max(1, ...lanes.flatMap((l) => laneFlows(l).map((f) => f.value))), [lanes]);
  const closest = useMemo(() => new Map(Object.entries(details).map(([p, d]) => [p, closestBuckets(d.usage.kind === "ok" ? d.usage.data : null)])), [details]);

  // 图里只有一个停靠点（方向键在对象之间走）。还没有人碰过图时是第一个对象（调用方比准入后到，要跟着变）；停着的那个不在了也回到第一个
  const touched = useRef(false);
  const onFocusNode = (id: string) => {
    touched.current = true;
    setFocusId(id);
  };
  useEffect(() => {
    const nodes = nodesOf(board.current);
    if (nodes.length && (!touched.current || !nodes.some((n) => n.dataset.node === focusId))) setFocusId(nodes[0].dataset.node!);
  });

  const select = (s: Sel | null) => {
    const next = s && sel && selKey(s) === selKey(sel) ? null : s;
    setSel(next);
    updateParams("overview", { sel: next ? selKey(next) : undefined });
    // 从详情里点到一个收着的池里的对象：把那个池展开，图上才看得见它
    if (next && "id" in next && !isOpen(next.pool)) fold([next.pool], true);
    // 详情栏在图下面的时候（窄屏）让它进到视野里
    if (next && !window.matchMedia("(min-width: 80rem)").matches) window.requestAnimationFrame(() => rail.current?.scrollIntoView({ block: "nearest" }));
  };
  const detail = (pool: string) => details[pool] ?? EMPTY_DETAIL;
  const egress = (pool: string) => data.pools.find((p) => p.name === pool)?.kind === "egress";
  const nameOf = (pool: string, id: string) => (egress(pool) ? id : names.find(id)?.name) ?? shortId(id);
  const blocksOf = (pool: string) => { const b = detail(pool).blocks; return b.kind === "ok" ? b.data.filter((x) => !x.expired) : []; };
  // 一个调用方可以有几条封禁（所有后端的、只封一个后端的）：所有后端的那条在先
  const blockOf = (pool: string, id: string) => blocksOf(pool).filter((b) => b.kind === "subject" && b.value === id).sort((a, b) => (a.backend ? 1 : 0) - (b.backend ? 1 : 0))[0];
  const stopped = (pool: string): Row[] => {
    const d = detail(pool);
    return [
      ...(d.accounts.kind === "ok" ? d.accounts.data : []).map((r) => ({ kind: "account" as const, name: r.account_id, reason: r.reason, by: r.revoked_by, at: r.revoked_at })),
      ...(d.bans.kind === "ok" ? d.bans.data : []).map((r) => ({ kind: "operation" as const, name: r.operation_id, reason: r.reason, by: r.banned_by, at: r.banned_at })),
    ];
  };

  const askBlock = (lane: Lane, id: string, backend = "") =>
    start({ type: "block", target: { pool: lane.pool.name, id, name: nameOf(lane.pool.name, id), backend, backends: lane.backends.map((b) => b.id), recent: lane.callers.find((c) => c.id === id)?.requests ?? null } });
  const askLimit = (pool: string, id: string) => start({ type: "limit", target: { pool, id, name: nameOf(pool, id) } });
  const copy = (id: string): Action => ({ id: "copy", label: "复制编号", run: () => act.copy(id) });

  const api: BoardApi = {
    canWrite: ctx.canWrite,
    waiting,
    callerHours,
    // 「调用方」页的缺省是 24 小时
    callersRange: rangeParams(chosen, "24h"),
    sub: ctx.sub,
    lanes,
    detail,
    attention: data.attention,
    nameOf,
    names,
    blockOf,
    closestOf: (pool, id) => closest.get(pool)?.get(id),
    stopped,
    select,
    reload,
    callerActions: (lane, id) => {
      const pool = lane.pool.name;
      const out: Action[] = [];
      if (ctx.canWrite && lane.pool.kind === "ingress") {
        const b = blockOf(pool, id);
        if (b) out.push({ id: "unblock", label: "解封…", key: "U", run: () => start({ type: "unblock", pool, block: b }) });
        if (!b || b.backend) out.push({ id: "block", label: "封禁…", key: "B", danger: true, run: () => askBlock(lane, id) });
        out.push({ id: "limit", label: "单独限额…", key: "L", run: () => askLimit(pool, id) });
      }
      if (ctx.canWrite && lane.pool.kind === "egress") {
        const r = stopped(pool).find((x) => x.kind === "account" && x.name === id);
        out.push(r ? { id: "restore", label: "恢复这个账户…", key: "U", run: () => start({ type: "restore", pool, row: r }) } : { id: "stop", label: "停用这个账户…", key: "B", danger: true, run: () => start({ type: "stop", pool, kind: "account", name: id }) });
      }
      out.push({ id: "requests", label: "看它的请求", key: "R", href: hrefOf("requests", { pool, q: id, ...span }) }, copy(id));
      return out;
    },
    blockActions: (pool, b) => [
      ...(ctx.canWrite ? [{ id: "unblock", label: "解封…", key: "U", run: () => start({ type: "unblock", pool, block: b }) }] : []),
      { id: "requests", label: "看它的请求", key: "R", href: hrefOf("requests", { pool, q: b.value, ...span }) },
      copy(b.value),
    ],
    stoppedActions: (pool, r) => [
      ...(ctx.canWrite ? [{ id: "restore", label: "恢复…", key: "U", run: () => start({ type: "restore", pool, row: r }) }] : []),
      { id: "requests", label: "看被拦下的请求", key: "R", href: hrefOf("requests", { pool, q: r.name, class: "blocked", ...span }) },
      copy(r.name),
    ],
    operationActions: (pool, id) => {
      const r = stopped(pool).find((x) => x.kind === "operation" && x.name === id);
      return [
        ...(ctx.canWrite ? [r ? { id: "restore", label: "恢复这个操作…", key: "U", run: () => start({ type: "restore", pool, row: r }) } : { id: "stop", label: "停用这个操作…", key: "B", danger: true, run: () => start({ type: "stop", pool, kind: "operation", name: id }) }] : []),
        { id: "requests", label: "看它的请求", key: "R", href: hrefOf("requests", { pool, q: id, ...span }) },
      ];
    },
    backendActions: (lane, id) =>
      lane.pool.kind === "egress"
        ? [
            { id: "requests", label: "看这个池的请求", key: "R", href: hrefOf("requests", { pool: lane.pool.name, ...span }) },
            { id: "errors", label: "看出错的请求", key: "E", href: hrefOf("requests", { pool: lane.pool.name, class: "upstream_error", ...span }) },
            { id: "routes", label: "看各接口的快慢", key: "I", href: hrefOf("routes", { pool: lane.pool.name, ...span }) },
          ]
        : [
            ...(ctx.canWrite ? [{ id: "limit", label: "给它加额度规则…", key: "L", href: hrefOf("rule", { pool: lane.pool.name, backend: id, back: hrefOf("overview", { sel: `backend:${lane.pool.name}:${id}`, ...span }) }) }] : []),
            { id: "requests", label: "看它的请求", key: "R", href: hrefOf("requests", { pool: lane.pool.name, backend: id, ...span }) },
            { id: "errors", label: "看出错的请求", key: "E", href: hrefOf("requests", { pool: lane.pool.name, backend: id, class: "upstream_error", ...span }) },
            { id: "routes", label: "看它各接口的快慢", key: "I", href: hrefOf("routes", { pool: lane.pool.name, app: id, ...span }) },
          ],
  };

  // 放下：只开确认框（或带着对象去规则表单），不直接改
  function dropped(zone: Zone, lane: Lane, backend = "") {
    const d = drag;
    setDrag(null);
    if (!d || !accepts(d, zone, lane.pool.name)) return;
    if (d.type === "caller") {
      if (zone === "limit") askLimit(d.pool, d.id);
      else if (zone === "stop") start({ type: "stop", pool: d.pool, kind: "account", name: d.id });
      else askBlock(lane, d.id, backend);
    } else if (d.type === "operation") start({ type: "stop", pool: d.pool, kind: "operation", name: d.id });
    else if (d.type === "block") start({ type: "unblock", pool: d.pool, block: d.block });
  }

  // 方向键：往那个方向找最近的对象
  function onArrow(e: KeyboardEvent) {
    const cur = (e.target as HTMLElement).closest<HTMLElement>("[data-node]");
    const dir = { ArrowRight: [1, 0], ArrowLeft: [-1, 0], ArrowDown: [0, 1], ArrowUp: [0, -1] }[e.key];
    if (!cur || !dir || e.altKey || e.ctrlKey || e.metaKey) return;
    const a = cur.getBoundingClientRect();
    let best: HTMLElement | null = null;
    let bestScore = Infinity;
    nodesOf(board.current).forEach((n) => {
      if (n === cur) return;
      const b = n.getBoundingClientRect();
      const dx = b.left + b.width / 2 - (a.left + a.width / 2);
      const dy = b.top + b.height / 2 - (a.top + a.height / 2);
      const along = dx * dir[0] + dy * dir[1];
      const off = Math.abs(dx * dir[1]) + Math.abs(dy * dir[0]);
      if (along < 4 || (dir[0] !== 0 && off > along * 2)) return;
      const score = along + off * 3;
      if (score < bestScore) { bestScore = score; best = n; }
    });
    e.preventDefault();
    (best as HTMLElement | null)?.focus();
  }

  const picked = sel && "pool" in sel && data.pools.some((p) => p.name === sel.pool) ? sel.pool : "";
  return (
    <>
      <Verdict pools={data.pools} attention={data.attention} stats={stats} statsError={statsError} range={chosen} staleAt={staleAt} picked={sel?.type === "pool" ? sel.pool : ""} onPick={(pool) => select({ type: "pool", pool })} />
      {act.result}
      <div className={`board-split${sel ? " has-sel" : ""}`}>
        {view === "table" ? <div className="stack">{table}</div> : data.pools.length === 0 ? <p className="empty">池清单是空的。</p> : (
          <section className="board" aria-label="网关分层图">
            {data.pools.length > 1 && (!startsAll || openCount < data.pools.length) ? (
              <div className="lanes-bar">
                <span role="status">{data.pools.length} 个池，展开了 {openCount} 个{foldedAreQuiet ? "，没有请求又正常的收成一行" : ""}</span>
                {openCount < data.pools.length ? <button type="button" className="btn btn-link" onClick={() => fold(data.pools.map((p) => p.name), true)}>全部展开</button> : null}
                {openCount > 0 ? <button type="button" className="btn btn-link" onClick={() => fold(data.pools.map((p) => p.name), false)}>全部收起</button> : null}
              </div>
            ) : null}
            <div className="layers" role="group" aria-label="层：一个请求从左到右经过">
              {LAYERS.map((l) => (
                <button key={l.id} type="button" className="layer" aria-pressed={sel?.type === "layer" && sel.layer === l.id} onClick={() => select({ type: "layer", layer: l.id })}>
                  <strong>{l.name}</strong> <span>{l.asks}</span>
                </button>
              ))}
            </div>
            {statsMissing ? <p className="board-note" role="status">{statsMissing}</p> : null}
            <div ref={board} className="lanes" data-dragging={drag?.type} onKeyDown={onArrow}>
              {lanes.map((lane) => (
                <LaneRow key={lane.pool.name} open={isOpen(lane.pool.name)} brief={brief && !isOpen(lane.pool.name)} onFold={(o) => fold([lane.pool.name], o)} lane={lane} api={api} sel={sel} max={max} drag={drag} setDrag={setDrag} onDrop={dropped} menu={menu} setMenu={setMenu} focusId={focusId} setFocusId={onFocusNode} />
              ))}
            </div>
            {openCount > 0 ? <p className="board-help">
              {usable && lanes.some((l) => l.callers.length > 0) ? `调用方的数按整小时计（${callerHours}），相加可能比池的总数大。` : ""}
              {/* 触屏上没有拖放、右键和方向键：只说点「⋯」 */}
              <span className="help-touch">点「⋯」能{ctx.canWrite ? "封禁、限额、解封，或" : ""}看它的请求。</span>
              <span className="help-mouse">{ctx.canWrite ? "把调用方拖到「准入」是封禁或限额，拖到一个后端是只封到那里；把封禁拖回调用方是解封。松手之后还要填理由、确认。" : ""}
              {ctx.canWrite ? "右键或「⋯」是同样的操作。" : "右键或「⋯」能看它的请求。"}方向键在对象间移动，<kbd>Enter</kbd> 看详情，<kbd>Shift</kbd> <kbd>F10</kbd> 开菜单。</span>
            </p> : null}
          </section>
        )}
        <div ref={rail} className="rail">
          {sel ? <Inspector sel={sel} api={api} attention={data.attention.length} generatedAt={data.generated_at} /> : attentionPanel}
        </div>
        <div className="below">{traffic(picked)}</div>
      </div>
      {act.dialogs}
    </>
  );
}

// 图里看得见的对象。收起来的一行在窄的图里只有名字，它的两格还在页面里、但不显示，不能停在上面
const nodesOf = (root: HTMLElement | null) => Array.from(root?.querySelectorAll<HTMLElement>("[data-node]") ?? []).filter((n) => n.offsetParent !== null);

// ---- 一个池一行 ----

type LaneProps = {
  lane: Lane; api: BoardApi; sel: Sel | null; max: number;
  drag: Drag | null; setDrag: (d: Drag | null) => void; onDrop: (z: Zone, lane: Lane, backend?: string) => void;
  menu: string | null; setMenu: (id: string | null) => void; focusId: string; setFocusId: (id: string) => void;
  open: boolean; onFold: (open: boolean) => void;
  // 收着，但仍按四层排成一行
  brief: boolean;
};

function LaneRow(props: LaneProps) {
  const { lane, api, sel, max, drag, setDrag, onDrop, menu, setMenu, focusId, setFocusId, open, onFold, brief } = props;
  const { pool } = lane;
  const p = pool.name;
  const inbound = pool.kind === "ingress";
  const d = api.detail(p);
  const body = useRef<HTMLDivElement>(null);
  const flows = useMemo(() => laneFlows(lane), [lane]);
  // 载入期间这一行的高度固定（map.css 的 .is-loading）：调用方、封禁、路由先后到，下面的行不跟着跳
  const loading = open && (api.waiting || Object.values(d).some((x) => x.kind === "loading"));
  const noData = api.waiting ? "正在读流量…" : "没有流量数据";
  const state = poolState(pool, api.attention);
  const checks = buildChecks(pool, api.attention);
  const off = checks.filter((c) => c.state !== "good");
  const selected = sel ? selKey(sel) : null;
  const common = (id: string) => ({ id, selected: selected === id, tabbable: focusId === id, onFocusNode: setFocusId, menuOpen: menu === id, setMenu });
  // Chrome 里在 dragstart 当场改 DOM 会取消拖动：等一拍再把能放的地方显出来
  const drags = (what: Drag, text: string) =>
    api.canWrite
      ? {
          draggable: true,
          onDragStart: (e: DragEvent) => {
            e.dataTransfer.setData("text/plain", text);
            e.dataTransfer.effectAllowed = "move";
            setMenu(null);
            window.setTimeout(() => setDrag(what), 0);
          },
          onDragEnd: () => setDrag(null),
        }
      : {};
  const zone = (z: Zone, title: string, note: string, danger = false) =>
    accepts(drag, z, p) ? <Drop key={z} title={title} note={note} danger={danger} onDrop={() => onDrop(z, lane)} /> : null;

  const caller = (c: LaneCaller) => {
    const id = `caller:${p}:${c.id}`;
    const name = api.nameOf(p, c.id);
    const block = api.blockOf(p, c.id);
    const halted = !inbound && api.stopped(p).some((r) => r.kind === "account" && r.name === c.id);
    const mark = block ? (block.backend ? "部分封禁" : "已封禁") : halted ? "已停用" : "";
    return (
      <Node key={id} {...common(id)} className={`n-caller${mark ? " is-stopped" : ""}`} label={`${inbound ? "调用方" : "账户"} ${name}，${n0(c.requests)} 个请求${c.denied ? `，被拦下 ${n0(c.denied)}` : ""}${mark ? `，${mark}` : ""}`} onSelect={() => api.select({ type: "caller", pool: p, id: c.id })} actions={api.callerActions(lane, c.id)} {...drags({ type: "caller", pool: p, id: c.id, name, egress: !inbound }, c.id)}>
        <span className="n-name" title={c.id}>{name}</span>
        {mark ? <span className="n-mark">{mark}</span> : <span className="n-num">{n0(c.requests)}</span>}
      </Node>
    );
  };

  const more = (inbound ? (d.blocks.kind === "ok" ? d.blocks.data.filter((b) => !b.expired).length : 0) : api.stopped(p).length) - CHIPS;
  const release = d.releases.kind === "ok" ? d.releases.data.releases.find((r) => r.current) : undefined;
  // 没有发布过，和不知道有没有，是两回事
  const releaseText = pool.keeper.release ? `发布 #${pool.keeper.release.id}` : release ? `发布 #${release.number}` : d.releases.kind === "ok" ? "还没有发布" : "不知道发布";
  const byFabric = d.fabric.kind === "ok" || (release && publishedByFabric(release));
  // 能拖去停用的操作：只有出站池停得了（gateway-authz）
  const operations = !inbound && d.fabric.kind === "ok" ? d.fabric.data.active_intents : [];

  // 收起来的一行：最要紧的一件事写出来，不用展开就知道要不要管
  const worst = open ? undefined : heaviest(p, api.attention);
  const routeCount = d.routes.kind === "ok" ? `${d.routes.data.length} 条` : d.routes.kind === "loading" ? "…" : d.routes.kind === "none" ? "没有接上" : "读不到";
  const gateLabel = `${p} 的准入，${lane.known ? outcomeLine(lane.outcome) : noData}`;
  const routesLabel = `${p} 的路由，${releaseText}${d.routes.kind === "ok" ? `，${d.routes.data.length} 条` : ""}`;
  const rate = <span className="lane-rate">{!lane.known ? noData : !open && lane.requests === 0 ? "没有请求" : <><strong>{n0(lane.requests)}</strong> 个请求{open ? null : <>，被拦下 <strong>{n0(lane.outcome.denied)}</strong></>}</>}</span>;
  const badge = <Badge tone={STATE_TONE[state]}>{POOL_STATE_TEXT[state]}</Badge>;
  return (
    <section className={`lane lane-${pool.kind}${loading ? " is-loading" : ""}${open ? "" : " is-folded"}${brief ? " is-brief" : ""}`} aria-busy={loading || undefined} aria-label={`${inbound ? "入口池" : "出站池"} ${p}`} data-pool={p}>
      <header className="lane-head">
        <button type="button" className="lane-fold" aria-expanded={open} aria-controls={open ? `lane-${p}` : undefined} aria-label={`${p} 的分层图`} title={open ? "收起" : "展开"} onClick={() => onFold(!open)}>
          <svg viewBox="0 0 16 16" aria-hidden="true"><path d="M6 3.5 10.5 8 6 12.5" /></svg>
        </button>
        <span className="lane-dir">{inbound ? "入口" : "出站"}</span>
        <button type="button" className="lane-name" aria-pressed={selected === `pool:${p}`} onClick={() => api.select({ type: "pool", pool: p })}>{p}</button>
        {brief ? null : <>{badge}{rate}</>}
        {worst && !brief ? <span className="lane-worst">{attentionText(worst).title}</span> : null}
      </header>
      {brief ? (
        <>
          <Node {...common(`gate:${p}`)} className="n-mini" label={gateLabel} onSelect={() => api.select({ type: "gate", pool: p })} actions={[]}><span className="n-name">{gateCounts(lane, d)}</span></Node>
          <Node {...common(`routes:${p}`)} className="n-mini" label={routesLabel} onSelect={() => api.select({ type: "routes", pool: p })} actions={[]}><strong className="n-name">{releaseText}</strong><span className="n-num">{routeCount}</span></Node>
          <span className="lane-now">{badge}{rate}</span>
          {worst ? <span className="lane-worst">{attentionText(worst).title}</span> : null}
        </>
      ) : null}
      {open ? <><div ref={body} id={`lane-${p}`} className="lane-body">
        <Edges lane={body} flows={flows} max={max} focus={sel?.type === "caller" || sel?.type === "backend" ? (sel.pool === p ? selected : null) : null} />
        <div className="cell-col c-callers">
          <span className="col-name">调用方</span>
          {lane.callers.map(caller)}
          {lane.known && lane.callers.length === 0 ? <p className="col-none">这段时间没有调用方</p> : null}
          {!lane.known ? <p className="col-none">{api.waiting ? "正在读…" : "没有数据"}</p> : null}
          {lane.moreCallers > 0 ? <a className="col-more" href={hrefOf("callers", { pool: p, ...api.callersRange })}>另外 {lane.moreCallers} 个</a> : null}
          {zone("unblock", "放回来：解封", "重新让它通过")}
        </div>

        <div className="cell-col c-gate">
          <span className="col-name">准入</span>
          <Node {...common(`gate:${p}`)} className="n-gate" label={gateLabel} onSelect={() => api.select({ type: "gate", pool: p })} actions={[]}>
            <GateSummary lane={lane} detail={d} />
          </Node>
          {inbound && d.blocks.kind === "ok"
            ? d.blocks.data.filter((b) => !b.expired).slice(0, CHIPS).map((b) => {
                const id = `block:${p}:${b.id}`;
                const name = b.kind === "tenant" ? `租户 ${b.value}` : api.nameOf(p, b.value);
                return (
                  <Node key={id} {...common(id)} port={false} className="n-chip" label={`封禁 ${name}，${b.backend ? `只封后端 ${b.backend}` : "所有后端"}`} actions={api.blockActions(p, b)} {...drags({ type: "block", pool: p, block: b }, b.value)}>
                    <span className="n-name" title={`${KIND_WORD[b.kind]} ${b.value}：${b.reason}`}>{name}</span>
                  </Node>
                );
              })
            : null}
          {!inbound
            ? api.stopped(p).slice(0, CHIPS).map((r) => {
                const id = `stopped:${p}:${r.kind}:${r.name}`;
                return (
                  <Node key={id} {...common(id)} port={false} className="n-chip" label={`停用的${WORD[r.kind]} ${r.name}`} actions={api.stoppedActions(p, r)}>
                    <span className="n-name" title={`${r.name}：${r.reason}`}>{WORD[r.kind]} {r.name}</span>
                  </Node>
                );
              })
            : null}
          {more > 0 ? <button type="button" className="col-more" onClick={() => api.select({ type: "gate", pool: p })}>另外 {more} 条</button> : null}
          <div className="drops">
            {zone("block", "封禁", "到所有后端都拦下", true)}
            {zone("limit", "单独限额", "给它一条自己的规则")}
            {zone("stop", drag?.type === "operation" ? "停用这个操作" : "停用这个账户", "下一个请求起被拒绝", true)}
          </div>
        </div>

        <div className="cell-col c-routes">
          <span className="col-name">路由</span>
          <Node {...common(`routes:${p}`)} className="n-routes" label={routesLabel} onSelect={() => api.select({ type: "routes", pool: p })} actions={[]}>
            <span className="n-line">
              <strong>{releaseText}</strong>
              <span className="n-num">{routeCount}</span>
            </span>
            <span className="n-sub">{byFabric ? (inbound ? "接上了 API Fabric" : "由 API Fabric 发布") : d.releases.kind === "ok" ? "手工发布" : ""}</span>
            {operations.length === 0 && d.routes.kind === "ok"
              ? routeGroups(d.routes.data).slice(0, 3).map((g) => (
                  <span key={g.target} className="n-line n-target" title={g.target}><span className="n-name">{g.target.replace(/:\d+$/, "")}</span><span className="n-num">{g.count}</span></span>
                ))
              : null}
          </Node>
          {operations.slice(0, 3).map((o) => {
            const id = `op:${p}:${o.operation_id}:${o.method}`;
            const banned = api.stopped(p).some((r) => r.kind === "operation" && r.name === o.operation_id);
            return (
              <Node key={id} {...common(id)} port={false} className={`n-op${banned ? " is-stopped" : ""}`} label={`操作 ${o.operation_id}${banned ? "，已停用" : ""}`} actions={api.operationActions(p, o.operation_id)} {...drags({ type: "operation", pool: p, id: o.operation_id }, o.operation_id)}>
                <span className="n-name" title={`${o.method} ${o.logical_path}`}>{o.operation_id}</span>
                {banned ? <span className="n-mark">已停用</span> : <span className="n-num">{o.method}</span>}
              </Node>
            );
          })}
          {operations.length > 3 ? <a className="col-more" href={hrefOf("pool", { pool: p })}>另外 {operations.length - 3} 个操作</a> : null}
        </div>

        <div className="cell-col c-backends">
          <span className="col-name">后端</span>
          {lane.backends.slice(0, BACKENDS_SHOWN).map((b) => <BackendNode key={b.id} b={b} {...props} common={common(`backend:${p}:${b.id}`)} />)}
          {lane.backends.length > BACKENDS_SHOWN ? <button type="button" className="col-more" onClick={() => api.select({ type: "layer", layer: "backends" })}>另外 {lane.backends.length - BACKENDS_SHOWN} 个</button> : null}
          {lane.backends.length === 0 ? <p className="col-none">{lane.known ? "这段时间没有请求到后端" : api.waiting ? "正在读…" : "没有数据"}</p> : null}
        </div>
      </div>
      <button type="button" className="lane-base" aria-pressed={selected === `pool:${p}`} onClick={() => api.select({ type: "pool", pool: p })}>
        <span className="base-name">支撑</span>
        {off.length === 0 ? <span>守护程序、证书、发布等 {checks.length} 项都好</span> : (
          <>
            {off.slice(0, 2).map((c) => <span key={c.id} className={`base-off base-${c.state}`}><strong>{c.name}</strong> {c.text}</span>)}
            <span className="base-rest">{[off.length > 2 ? `另有 ${off.length - 2} 项要看` : "", off.length < checks.length ? `其余 ${checks.length - off.length} 项都好` : ""].filter(Boolean).join("，")}</span>
          </>
        )}
      </button></> : null}
    </section>
  );
}

// 准入这一层现在拦着几样东西
function gateCounts(lane: Lane, detail: PoolDetail): string {
  const count = (l: { kind: string; data?: unknown }, n: (x: never) => number) => (l.kind === "ok" ? String(n(l.data as never)) : l.kind === "loading" ? "…" : "读不到");
  return lane.pool.kind === "ingress"
    ? `封禁 ${count(detail.blocks, (b: Block[]) => b.filter((x) => !x.expired).length)}，额度规则 ${count(detail.limits, (t: { rules: unknown[] }) => t.rules.length)}`
    : `停用账户 ${count(detail.accounts, (a: unknown[]) => a.length)}，操作 ${count(detail.bans, (a: unknown[]) => a.length)}`;
}

function GateSummary({ lane, detail }: { lane: Lane; detail: PoolDetail }) {
  return (
    <>
      {lane.known ? (
        <>
          {outcomeParts(lane.outcome).map((o) => <span key={o.key} className={`n-line n-${o.key}`} title={o.about}><span>{o.word}</span><strong className="n-num">{n0(o.count)}</strong></span>)}
          {lane.requests > 0 ? (
            <svg className="gate-bar" viewBox="0 0 100 4" preserveAspectRatio="none" aria-hidden="true">
              {outcomeParts(lane.outcome).map((o, i, all) => <rect key={o.key} className={`gate-${o.key}`} x={(all.slice(0, i).reduce((a, x) => a + x.count, 0) / lane.requests) * 100} width={(o.count / lane.requests) * 100} height="4" />)}
            </svg>
          ) : null}
        </>
      ) : null}
      <span className="n-sub">{gateCounts(lane, detail)}</span>
    </>
  );
}

function BackendNode({ b, lane, api, drag, onDrop, common }: LaneProps & { b: LaneBackend; common: Pick<Parameters<typeof Node>[0], "id" | "selected" | "tabbable" | "onFocusNode" | "menuOpen" | "setMenu"> }) {
  const p = lane.pool.name;
  const can = accepts(drag, "backend", p);
  // 出错：最近 15 分钟过了阈值的（和「需要处理」是同一份判断，与选的时间范围无关）写一行、换边框；选的这段时间里的 5xx 按同一组比例上色
  const level = errorLevel(b.forwarded, b.e5xxRatio);
  const test = isTestBackend(lane.pool, b.id);
  return (
    <div className="backend-slot">
      <Node {...common} className={`n-backend${b.erring ? ` is-erring-${b.erring.level}` : ""}`} label={`后端 ${testText(b.id, test)}，${b.erring ? `最近 15 分钟 ${ratioText(b.erring.ratio)} 出错，` : ""}放行 ${n0(b.passed)} 个请求，P95 ${p95Text(b)}，5xx ${ratioText(b.e5xxRatio)}`} onSelect={() => api.select({ type: "backend", pool: p, id: b.id })} actions={api.backendActions(lane, b.id)}>
        <span className="n-line"><span className="n-name" title={b.id}>{b.id}</span><TestMark on={test} /></span>
        <span className="n-sub n-stats"><span title="放行、转给它的请求">{n0(b.passed)}</span><span>{p95Text(b)}</span><span className={level ? `n-err n-err-${level}` : undefined}>5xx {ratioText(b.e5xxRatio)}</span></span>
        {b.erring ? <span className={`n-sub n-err n-err-${b.erring.level}`}>{b.erring.level === "action" ? "✕" : "!"} 最近 15 分钟 {ratioText(b.erring.ratio)} 出错</span> : null}
      </Node>
      {can ? <Drop title={`只封到 ${b.id}`} note="别的后端照常" danger onDrop={() => onDrop("backend", lane, b.id)} /> : null}
    </div>
  );
}

