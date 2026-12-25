// 搜索或执行操作（Ctrl K）：池、页面、调用方、后端和常用操作在一个框里找，方向键选、回车去。docs/adr/ADR-0036.md。
// 它只带人去对的地方（写操作仍在那里填理由、确认），自己不发任何写请求。
// 键盘照 WAI-ARIA 的 combobox + listbox：焦点一直在输入框里，选中的那一项用 aria-activedescendant 指出。
// 输入法选字时的回车不算「去」（isComposing）。
// 粘进来的是一个编号（判定编号、trace id）时不让人猜它在哪个池：所有池一起找，找到了排在最前面；没找完就按了回车，找到之后自己打开。
import { useEffect, useMemo, useRef, useState } from "react";
import { getStats, type StatsReport } from "./api";
import { useHelpLib, type HelpLib } from "./helpstore";
import { findById, requestHref, type Found } from "./lookup";
import { useCallerNames } from "./names";
import { noneText } from "./pages/requests/Elsewhere";
import { idOf, markOf } from "./requestwords";
import { hrefOf } from "./router";
import { fmtShort, type Ctx } from "./ui";
import { isTestBackend, testText } from "./wording";

type Item = { id: string; group: string; label: string; hint?: string; words: string; href: string };
const PER_GROUP = 8;
// 页面就这么些，全列出来
const limitOf = (group: string) => (group === "页面" ? 16 : PER_GROUP);
const typed = (q: string) => q.trim() !== "";

function buildItems(ctx: Ctx, pool: string, stats: StatsReport | null, names: ReturnType<typeof useCallerNames>, help?: HelpLib): Item[] {
  const pools = ctx.pools ?? [];
  const out: Item[] = [];
  const add = (group: string, label: string, href: string, words = "", hint?: string) => out.push({ id: `${group}-${out.length}`, group, label, href, hint, words: `${label} ${words} ${hint ?? ""}`.toLowerCase() });
  const kindOf = (name: string) => pools.find((p) => p.name === name)?.kind;
  const firstIn = pools.find((p) => p.name === pool && p.kind === "ingress") ?? pools.find((p) => p.kind === "ingress");
  const firstOut = pools.find((p) => p.name === pool && p.kind === "egress") ?? pools.find((p) => p.kind === "egress");

  if (ctx.canWrite) {
    if (firstIn) {
      add("操作", "封禁调用方或租户…", hrefOf("limits", { pool: firstIn.name, tab: "blocks" }), "block ban fengjin", firstIn.name);
      add("操作", "给客户开接口、关接口…", hrefOf("access", { pool: firstIn.name }), "access permission quanxian 权限 开通 授权", firstIn.name);
      add("操作", "添加额度规则…", hrefOf("rule", { pool: firstIn.name }), "limit rate 限流 限额 xiane", firstIn.name);
    }
    if (firstOut) add("操作", "停用承运商账户或操作…", hrefOf("limits", { pool: firstOut.name, tab: "egress" }), "revoke stop tingyong", firstOut.name);
  }
  for (const p of pools) {
    const dir = p.kind === "ingress" ? "入口池" : "出站池";
    add("池", p.name, hrefOf("overview", { sel: `pool:${p.name}` }), "pool chi", `${dir}，在图上看`);
    add("池", `${p.name} 的路由和发布历史`, hrefOf("pool", { pool: p.name }), "release rollback 回滚 发布 证书", dir);
    add("池", `${p.name} 的接口`, hrefOf("routes", { pool: p.name }), "routes api 路由 慢 延迟 p95", dir);
    add("池", `${p.name} 的请求`, hrefOf("requests", { pool: p.name }), "requests log 日志", dir);
  }
  // 调用方：统计里出现过的（知道在哪个池），加上名单里有、这段时间没来过的（入口池）
  const seen = new Set<string>();
  const callers = (stats?.callers.items ?? []).filter((c) => c.id !== null).map((c) => ({ pool: c.pool, id: c.id as string, sub: c.subject }));
  for (const c of callers) seen.add(c.id);
  if (firstIn) for (const n of names.state.data?.callers ?? []) if (!seen.has(n.subject)) callers.push({ pool: firstIn.name, id: n.subject, sub: undefined });
  for (const c of callers) {
    const inbound = kindOf(c.pool) === "ingress";
    const n = inbound ? names.find(c.id) : undefined;
    const label = n?.name ?? c.id;
    const words = `${c.id} ${c.sub ?? ""} ${n?.tenant_name ?? ""}`;
    add("调用方", label, hrefOf("overview", { sel: `caller:${c.pool}:${c.id}` }), words, `${c.pool}，在图上看`);
    add("调用方", `${label} 的请求`, hrefOf("requests", { pool: c.pool, q: c.id, range: "24h" }), words, c.pool);
    if (ctx.canWrite && inbound) add("调用方", `封禁 ${label}…`, hrefOf("limits", { pool: c.pool, tab: "blocks", kind: "subject", value: c.id }), words, c.pool);
  }
  for (const b of stats?.backends ?? []) {
    if (b.backend === null) continue;
    add("后端", testText(b.backend, isTestBackend(pools.find((p) => p.name === b.pool), b.backend)), hrefOf("overview", { sel: `backend:${b.pool}:${b.backend}` }), "backend houduan", `${b.pool}，在图上看`);
  }
  add("页面", "首页", hrefOf("home"), "home shouye");
  if (firstIn) {
    add("页面", "接入客户", hrefOf("onboard", { pool: firstIn.name }), "onboard customer client jieru 新客户 客户端 接一个客户", firstIn.name);
    add("页面", "接口权限", hrefOf("access", { pool: firstIn.name }), "access permission quanxian 谁能调 开通", firstIn.name);
    add("页面", "客户说调不通", hrefOf("trouble", { pool: firstIn.name }), "trouble why 查原因 排查 报错 不通", firstIn.name);
    add("页面", "停掉一个客户", hrefOf("stop", { pool: firstIn.name }), "stop 封禁 停用 不合作", firstIn.name);
  }
  add("页面", "发布接口", hrefOf("publish", { pool }), "publish release fabric 发布 上线 文档");
  for (const [page, label] of [["overview", "总览"], ["requests", "请求"], ["callers", "调用方"], ["routes", "接口"], ["limits", "限流与封禁"], ["pool", "池"], ["changes", "修改记录"], ["roles", "谁能用控制台"], ["help", "帮助"]] as const)
    add("页面", label, hrefOf(page, page === "overview" || page === "roles" || page === "changes" || page === "help" ? {} : { pool }), page);
  for (const a of help?.ARTICLES ?? []) add("帮助文章", a.title, hrefOf("help", { a: a.slug }), `${a.keywords} ${a.summary} help bangzhu`);
  return out;
}

export function Palette({ open, onClose, ctx, pool }: { open: boolean; onClose: () => void; ctx: Ctx; pool: string }) {
  const ref = useRef<HTMLDialogElement>(null);
  useEffect(() => {
    const el = ref.current;
    if (!el) return;
    if (open && !el.open) el.showModal();
    if (!open && el.open) el.close();
  }, [open]);
  return (
    <dialog
      ref={ref}
      className="palette"
      aria-label="搜索或执行操作"
      onCancel={(e) => { e.preventDefault(); onClose(); }}
      onClick={(e) => { if (e.target === ref.current) onClose(); }}
    >
      {open ? <Body ctx={ctx} pool={pool} onClose={onClose} /> : null}
    </dialog>
  );
}

function Body({ ctx, pool, onClose }: { ctx: Ctx; pool: string; onClose: () => void }) {
  const [q, setQ] = useState("");
  const [at, setAt] = useState(0);
  const [stats, setStats] = useState<StatsReport | null>(null);
  const names = useCallerNames();
  const help = useHelpLib(true).lib;
  const input = useRef<HTMLInputElement>(null);
  useEffect(() => {
    input.current?.focus();
    let alive = true;
    // 读不到也不要紧：池、页面、名单里的调用方照样能找
    void getStats({ since: new Date(Date.now() - 24 * 3600_000).toISOString(), callers: 50 }).then((r) => { if (alive && r.ok) setStats(r.data); });
    return () => { alive = false; };
  }, []);

  // 是编号、又不是已经认识的调用方：在所有池里找
  const id = idOf(q);
  const [found, setFound] = useState<{ id: string; f: Found } | null>(null);
  const goWhenFound = useRef(false);
  const all = useMemo(() => buildItems(ctx, pool, stats, names, help), [ctx, pool, stats, names, help]);
  const shown = useMemo(() => {
    const words = q.trim().toLowerCase().split(/\s+/).filter(Boolean);
    const count = new Map<string, number>();
    const list = all.filter((i) => {
      // 没打字时只列操作、池和页面：调用方、后端、帮助文章太多，打字之后才出现
      if (words.length === 0 && (i.group === "调用方" || i.group === "后端" || i.group === "帮助文章")) return false;
      if (!words.every((w) => i.words.includes(w))) return false;
      const n = (count.get(i.group) ?? 0) + 1;
      count.set(i.group, n);
      return n <= limitOf(i.group);
    });
    if (id && list.length === 0) {
      const f = found?.id === id ? found.f : null;
      for (const [n, h] of (f?.hits ?? []).entries())
        list.push({ id: `hit-${n}`, group: "找到的请求", label: `${h.row.gateway?.method ?? ""} ${h.row.gateway?.path ?? "只有准入检查的记录"}`.trim(), hint: `${h.pool}，${markOf(h.row, ctx.pools?.find((p) => p.name === h.pool)?.kind).text}，${fmtShort(h.row.at)}`, words: "", href: requestHref(h.pool, h.row) });
      // 找完了确实没有的，不再列「到某个池里搜」：去了也是空的
      if (!f || f.hits.length > 0 || (f.partial.length === 0 && f.failed.length === 0)) return list;
    }
    if (words.length > 0)
      for (const p of ctx.pools ?? []) list.push({ id: `log-${p.name}`, group: "在请求里搜", label: `“${q.trim()}”`, hint: `${p.name}，最近 24 小时`, words: "", href: hrefOf("requests", { pool: p.name, q: q.trim(), range: "24h" }) });
    return list;
  }, [all, q, ctx.pools, id, found]);
  const searching = !!id && found?.id !== id && shown.length === 0;
  useEffect(() => {
    goWhenFound.current = false;
    if (!searching || !id) return;
    let alive = true;
    const t = window.setTimeout(() => {
      void findById(id, (ctx.pools ?? []).map((p) => p.name), () => alive).then((f) => {
        if (!alive) return;
        setFound({ id, f });
        if (goWhenFound.current && f.hits.length > 0) {
          onClose();
          window.location.hash = requestHref(f.hits[0].pool, f.hits[0].row);
        }
      });
    }, 200);
    return () => {
      alive = false;
      window.clearTimeout(t);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [searching, id]);
  const active = Math.min(at, Math.max(0, shown.length - 1));

  useEffect(() => {
    document.getElementById(`pal-${active}`)?.scrollIntoView({ block: "nearest" });
  }, [active]);

  function go(i: Item) {
    onClose();
    window.location.hash = i.href;
  }
  function onKey(e: React.KeyboardEvent) {
    if (e.nativeEvent.isComposing) return;
    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault();
      if (shown.length > 0) setAt((active + (e.key === "ArrowDown" ? 1 : -1) + shown.length) % shown.length);
    } else if (e.key === "Enter" && shown[active]) {
      e.preventDefault();
      go(shown[active]);
    } else if (e.key === "Enter" && searching) {
      e.preventDefault();
      goWhenFound.current = true;
    }
  }

  const groups = [...new Set(shown.map((i) => i.group))];
  return (
    <div className="palette-body">
      <input
        ref={input}
        type="search"
        role="combobox"
        aria-label="搜索或执行操作"
        aria-expanded="true"
        aria-controls="pal-list"
        aria-activedescendant={shown.length ? `pal-${active}` : undefined}
        autoComplete="off"
        spellCheck={false}
        maxLength={128}
        placeholder="池、调用方、后端、准入编号、trace id、要做的事"
        value={q}
        onChange={(e) => { setQ(e.target.value); setAt(0); }}
        onKeyDown={onKey}
      />
      <p className="palette-status" role="status">
        {searching ? "正在所有池的日志里找这个编号，按回车就在找到之后直接打开…" : id && found?.id === id && found.f.hits.length === 0 ? noneText(found.f, ctx.pools?.length ?? 0) : typed(q) && shown.length === 0 ? "没有找到。" : ""}
      </p>
      <div id="pal-list" role="listbox" aria-label="结果" className="palette-list">
        {groups.map((g) => (
          <div key={g} role="group" aria-label={g}>
            <div className="palette-group" aria-hidden="true">{g}</div>
            {shown.map((i, n) =>
              i.group === g ? (
                <div key={i.id} id={`pal-${n}`} role="option" aria-selected={n === active} className="palette-item" onClick={() => go(i)} onPointerMove={() => { if (n !== active) setAt(n); }}>
                  <span className="palette-label">{i.label}</span>
                  {i.hint ? <span className="palette-hint">{i.hint}</span> : null}
                </div>
              ) : null,
            )}
          </div>
        ))}
      </div>
      <p className="palette-foot"><kbd>↑</kbd> <kbd>↓</kbd> 选，<kbd>Enter</kbd> 去，<kbd>Esc</kbd> 关。改动仍要填理由、确认之后才发出去。</p>
    </div>
  );
}
