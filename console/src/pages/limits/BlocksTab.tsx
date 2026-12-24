// 封禁标签：左边是封禁表（正在拦的和过了期的；能搜、按状态和封禁时间筛、排序、分页），右边（窄屏时在下面）是新增封禁；解封是一个确认框。照 docs/design/console-v2-prototype/Limits.dc.html。
import { FormEvent, useCallback, useEffect, useMemo, useRef, useState } from "react";
import { addBlock, getBlocks, getStats, removeBlock, type Block, type Failure } from "../../api";
import { Combo } from "../../combo";
import { useCallerNames, usePeople } from "../../names";
import { ANY, RECORD_PRESETS, inWindow, rangeParams, readRange, windowOf, type Range } from "../../range";
import { hrefOf, updateParams, useParam } from "../../router";
import { DataTable, TIME_ORDER, columnsOf } from "../../table/DataTable";
import { useRange } from "../../table/useRange";
import { useTableState, type Sorts } from "../../table/useTableState";
import { availability, n0 } from "../overview/traffic";
import { useTargets } from "./targets";
import { fmtClock } from "../../time";
import { lookup } from "../../wording";
import { classifyWrite, type WriteProblem } from "../../writes";
import { ExpiredNotice, WriteResult } from "../../writeui";
import { Badge, Chips, Field, Filters, LoadError, Loading, Modal, NoMatch, Notice, Person, SearchBox, Segmented, Time, Trunc, ago, fromLocalInput, toLocalInput, until, type Ctx } from "../../ui";

export const KIND_WORD = { subject: "调用方", tenant: "租户" } as const;
// 填的编号哪里都没有时说的：不拦着（名单可能不全），但打错一个字就会封错人
export const UNKNOWN = {
  subject: "名单里和 24 小时内的请求里都没有这个调用方，会原样当编号用。",
  tenant: "24 小时内的请求里没有这个租户，会原样当编号用。",
} as const;
const WEEK_MS = 7 * 24 * 3600 * 1000;

export type Preset = "1h" | "24h" | "7d" | "never" | "custom";
export const PRESETS: { id: Preset; label: string; ms?: number; line: string }[] = [
  { id: "1h", label: "1 小时", ms: 3600_000, line: "1 小时后自动解封" },
  { id: "24h", label: "24 小时", ms: 24 * 3600_000, line: "24 小时后自动解封" },
  { id: "7d", label: "7 天", ms: 7 * 24 * 3600_000, line: "7 天后自动解封" },
  { id: "never", label: "不自动解封", line: "不会自动解封，要有人手动解封" },
  { id: "custom", label: "自定义时间", line: "到你选的时间自动解封" },
];

export function BlocksTab({ ctx, pool, params }: { ctx: Ctx; pool: string; params: URLSearchParams }) {
  const [blocks, setBlocks] = useState<Block[] | null>(null);
  const [error, setError] = useState<Failure | null>(null);
  const [done, setDone] = useState("");
  const [problem, setProblem] = useState<WriteProblem | null>(null);
  const [removing, setRemoving] = useState<Block | null>(null);

  const load = useCallback(async () => {
    const r = await getBlocks(pool);
    if (r.ok) {
      setError(null);
      setBlocks(r.data.blocks);
    } else {
      setBlocks(null);
      setError(r);
    }
  }, [pool]);
  useEffect(() => {
    void load();
  }, [load]);

  function finished(text: string, p: WriteProblem | null) {
    setDone(text);
    setProblem(p);
    if (!p || p.reread) void load();
  }
  // 表单等封禁表第一次有了结果再出现：窄一点的屏上它在表下面，先出来会被表推下去。出现过就一直在，重读的时候填到一半的不丢
  const settled = useRef(false);
  if (blocks || error) settled.current = true;

  return (
    <>
      <WriteResult done={done} problem={problem} />
      <LoadError what="封禁表" error={error} onRetry={() => void load()} />
      <div className="split">
        <section aria-labelledby="blocks-h" className="stack">
          <h2 id="blocks-h">封禁表</h2>
          {blocks === null && !error ? <Loading label="正在读取封禁表" lines={3} /> : null}
          {blocks === null ? null : blocks.length === 0 ? (
            <p className="empty">{pool} 上没有封禁。</p>
          ) : (
            <BlockTable pool={pool} blocks={blocks} params={params} canWrite={ctx.canWrite} onRemove={setRemoving} />
          )}
          {blocks?.some(isOld) ? <p className="muted">封了超过 7 天的会标出来，提醒确认还要不要封。</p> : null}
        </section>
        {ctx.canWrite && settled.current ? (
          <AddForm
            key={["kind", "value", "backend"].map((k) => params.get(k)).join("|") + pool}
            pool={pool}
            blocks={blocks ?? []}
            initial={{ kind: params.get("kind") === "tenant" ? "tenant" : "subject", value: params.get("value") ?? "", backend: params.get("backend") ?? "" }}
            onStart={() => {
              setDone("");
              setProblem(null);
            }}
            onFinished={finished}
          />
        ) : null}
      </div>
      <RemoveDialog
        pool={pool}
        block={removing}
        onClose={() => setRemoving(null)}
        onFinished={(text, p) => {
          setRemoving(null);
          finished(text, p);
        }}
      />
    </>
  );
}

const SORTS: Sorts = { who: "up", at: "down", expires: "up" };
type StateId = "" | "on" | "old" | "expired";
const isOld = (b: Block) => !b.expired && Date.now() - new Date(b.at).getTime() > WEEK_MS;
const inState = (b: Block, s: StateId) => (s === "on" ? !b.expired : s === "old" ? isOld(b) : s === "expired" ? !!b.expired : true);
const col = columnsOf<Block>();

function BlockTable({ pool, blocks, params, canWrite, onRemove }: { pool: string; blocks: Block[]; params: URLSearchParams; canWrite: boolean; onRemove: (b: Block) => void }) {
  const names = useCallerNames();
  const { whoIs } = usePeople();
  const [q, setQ] = useParam("limits", params, "q");
  const [rawState, setState] = useParam("limits", params, "state");
  const state: StateId = rawState === "on" || rawState === "old" || rawState === "expired" ? rawState : "";
  const [range, setRange] = useState(() => readRange(params, RECORD_PRESETS, ANY.id));
  const pickRange = (r: Range) => {
    setRange(r);
    updateParams("limits", rangeParams(r, ANY.id));
  };
  const time = useRange({ legend: "封禁时间", name: "block-at", presets: RECORD_PRESETS, value: range, onChange: pickRange, limits: { bounded: false }, shift: false });
  // 状态按钮上的条数，数的是其余条件都符合的
  const found = useMemo(() => {
    const needle = q.trim().toLowerCase();
    const w = windowOf(range, RECORD_PRESETS);
    return blocks.filter((b) => {
      if (!inWindow(b.at, w)) return false;
      const n = b.kind === "subject" ? names.find(b.value) : undefined;
      return !needle || [b.value, n?.name, n?.tenant_name, b.backend, b.reason, b.by, whoIs(b.by), b.id].some((t) => t?.toLowerCase().includes(needle));
    });
  }, [blocks, q, range, names.find, whoIs]);
  const shown = useMemo(() => found.filter((b) => inState(b, state)), [found, state]);
  const tableState = useTableState({ page: "limits", params, sorts: SORTS, by: "at", size: 10, resetKey: JSON.stringify([q, state, range]) });
  const nameOf = names.find;
  const columns = useMemo(
    () => col.columns([
      col.accessor((b) => (b.kind === "subject" ? nameOf(b.value)?.name : undefined) ?? b.value, {
        id: "who",
        header: "对象",
        cell: ({ row: { original: b } }) => {
          const named = b.kind === "subject" ? nameOf(b.value) : undefined;
          return (
            <>
              {named ? <span className="trunc trunc-lg" title={`${named.name}（编号 ${b.value}）`}>{named.name}</span> : <Trunc value={b.value} size="lg" copy label="对象" />}
              <span className="cell-sub sub-line">
                {named ? <Trunc value={b.value} size="sm" copy label="编号" /> : null}
                <span>{KIND_WORD[b.kind] ?? b.kind}，{b.backend ? `只封后端 ${b.backend}` : "所有后端"}</span>
              </span>
            </>
          );
        },
      }),
      col.accessor("reason", { id: "reason", header: "理由", meta: { className: "wrap", fold: true }, cell: ({ row: { original: b } }) => <span className="lines-2" title={b.reason}>{b.reason || "（没有写）"}</span> }),
      col.accessor((b) => Date.parse(b.at), {
        id: "at",
        header: "谁封的、什么时候",
        meta: { fold: true, label: "封禁时间", foldLabel: "谁封的", order: TIME_ORDER },
        cell: ({ row: { original: b } }) => (
          <>
            <Person id={b.by} size="md" />
            <span className="cell-sub"><Time iso={b.at} short />，{ago(b.at)}</span>
          </>
        ),
      }),
      col.accessor((b) => (b.expires_at ? Date.parse(b.expires_at) : undefined), {
        id: "expires",
        header: "状态、到期",
        meta: { label: "到期时间", order: ["快到期的在前", "晚到期的在前"] },
        cell: ({ row: { original: b } }) => (
          <>
            <span className="badges">
              {b.expired ? <Badge tone="unknown" icon="–">已过期</Badge> : <Badge tone="alarm">拦截中</Badge>}
              {isOld(b) ? <Badge tone="warn">超过 7 天</Badge> : null}
            </span>
            <span className="cell-sub is-wrap">
              {b.expired ? <><span className="nw">不再拦截</span>{b.expires_at ? <>，<span className="nw"><Time iso={b.expires_at} short /> 到期</span></> : null}</> : b.expires_at ? <><span className="nw"><Time iso={b.expires_at} short /> 解封</span><span className="nw">（{until(b.expires_at)}）</span></> : "不自动解封"}
            </span>
          </>
        ),
      }),
      col.display({
        id: "do",
        header: () => <span className="sr-only">能做的</span>,
        meta: { className: "actions-cell", fold: true },
        cell: ({ row: { original: b } }) => {
          const called = (b.kind === "subject" ? nameOf(b.value)?.name : undefined) ?? b.value;
          return (
            <span className="row-actions">
              {b.kind === "subject" ? <a className="link-inline" href={hrefOf("overview", { sel: `caller:${pool}:${b.value}` })}>在图上看<span className="sr-only">：{called}</span></a> : null}
              <a className="link-inline" href={hrefOf("requests", { pool, q: b.value, class: "blocked", range: "24h" })} title="在请求页看它最近 24 小时被拦下的">看请求<span className="sr-only">：{called} 被拦下的</span></a>
              {canWrite ? <button type="button" className="btn btn-sm" onClick={() => onRemove(b)}>解封…</button> : null}
            </span>
          );
        },
      }),
    ]),
    [nameOf, pool, canWrite, onRemove],
  );
  const count = (s: StateId) => found.filter((b) => inState(b, s)).length;
  return (
    <>
      <Filters label="封禁筛选" below={time.row}>
        <SearchBox value={q} onChange={setQ} placeholder="名字、编号、后端、理由、谁封的" />
        {time.picker}
      </Filters>
      <Chips
        label="状态"
        id="block-state"
        value={state}
        onChange={setState}
        options={[{ id: "", label: "全部", count: count("") }, { id: "on", label: "拦截中", count: count("on") }, { id: "old", label: "超过 7 天", count: count("old") }, { id: "expired", label: "已过期", count: count("expired") }]}
      />
      {shown.length === 0 ? (
        <NoMatch onClear={() => { setQ(""); setState(""); pickRange({ id: ANY.id, from: "", to: "" }); }}>没有符合条件的封禁。</NoMatch>
      ) : (
        <div className="panel panel-flush">
          <DataTable label="封禁" caption="封禁表" className="blocks" columns={columns} data={shown} rowId={(b) => b.id} state={tableState} rowProps={(b) => ({ className: b.expired ? "dim" : undefined, "data-block-id": b.id })} />
        </div>
      )}
    </>
  );
}

function AddForm({ pool, blocks, initial, onStart, onFinished }: { pool: string; blocks: Block[]; initial: { kind: "subject" | "tenant"; value: string; backend: string }; onStart: () => void; onFinished: (text: string, p: WriteProblem | null) => void }) {
  const [kind, setKind] = useState<"subject" | "tenant">(initial.kind);
  const [value, setValue] = useState(initial.value);
  const [scope, setScope] = useState<"all" | "one">(initial.backend ? "one" : "all");
  const [backend, setBackend] = useState(initial.backend);
  // 默认「不自动解封」：所有者 2026-12-03 定的（ADR-0031 问题 4）；设计稿里选中 24 小时只是示例。
  const [preset, setPreset] = useState<Preset>("never");
  const [custom, setCustom] = useState("");
  const [reason, setReason] = useState("");
  const [confirming, setConfirming] = useState(false);
  const [busy, setBusy] = useState(false);
  const [formError, setFormError] = useState("");
  const names = useCallerNames();
  const named = kind === "subject" ? names.find(value.trim()) : undefined;
  // 确认处写出这个调用方最近一小时的请求数（GET /v1/stats 的调用方计数，按整小时）；取不到、不确定就不写，不挡提交
  const [recent, setRecent] = useState<{ n: number; from: string; to: string } | null>(null);
  useEffect(() => {
    setRecent(null);
    const id = value.trim();
    if (!confirming || kind !== "subject" || !id) return;
    let alive = true;
    void getStats({ pool, since: new Date(Date.now() - 3600_000).toISOString(), callers: 50 }).then((r) => {
      if (!alive || !r.ok || !availability(r.data).ok) return;
      const c = r.data.callers;
      const hit = c.items.find((i) => i.id === id);
      // 没在列表里：只有名单没有被截断、也没有并进「其它」的时候才能说是 0
      if (hit) setRecent({ n: hit.requests, from: c.from, to: c.to });
      else if (!c.truncated && !c.other) setRecent({ n: 0, from: c.from, to: c.to });
    });
    return () => {
      alive = false;
    };
  }, [confirming, kind, value, pool]);

  const word = KIND_WORD[kind];
  const targets = useTargets(pool, kind === "tenant");
  const target = value.trim() ? `${word} ${named?.name ?? value.trim()}` : `这个${word}`;
  const listed = (kind === "subject" ? targets.callers : targets.tenants).some((c) => c.id === value.trim());
  const only = scope === "one" && backend.trim() ? backend.trim() : "";
  const p = PRESETS.find((x) => x.id === preset)!;
  // 已经封着（所有后端的，或同一个后端的）：再封一次会被拒绝，先说出来
  const already = blocks.find((b) => !b.expired && b.kind === kind && b.value === value.trim() && (!b.backend || b.backend === only));
  const customAt = fromLocalInput(custom);
  const expiryLine = preset === "custom" ? (customAt ? `${customAt.getMonth() + 1} 月 ${customAt.getDate()} 日 ${toLocalInput(customAt).slice(11)} 自动解封` : "还没有选解封的时间") : p.line;

  function review(e: FormEvent) {
    e.preventDefault();
    setFormError("");
    if (scope === "one" && !backend.trim()) return setFormError("只封一个后端时要选是哪个后端");
    if (preset === "custom") {
      if (!customAt) return setFormError("自定义的解封时间读不懂，请选一个时间");
      if (customAt.getTime() <= Date.now()) return setFormError("解封时间要晚于现在");
    }
    setConfirming(true);
  }

  async function send() {
    onStart();
    setBusy(true);
    let expiresAt: string | undefined;
    if (preset === "custom") expiresAt = customAt?.toISOString();
    else if (p.ms) expiresAt = new Date(Date.now() + p.ms).toISOString();
    const r = await addBlock({
      pool, kind, value: value.trim(), reason: reason.trim(),
      ...(only ? { backend: only } : {}),
      ...(expiresAt ? { expires_at: expiresAt } : {}),
    });
    setBusy(false);
    setConfirming(false);
    if (!r.ok) {
      onFinished("", classifyWrite(r, "封禁"));
      return;
    }
    onFinished(`已封禁${word} ${value.trim()}，从下一个请求起生效。`, null);
    setValue("");
    setReason("");
  }

  return (
    <>
      <form onSubmit={review} className="panel stack" aria-labelledby="add-block">
        <h2 id="add-block">新增封禁</h2>
        <Segmented legend="封谁" name="block-kind" value={kind} onChange={setKind} options={[{ id: "subject", label: "调用方" }, { id: "tenant", label: "租户" }]} />
        <Field label={`哪个${word}`} hint={kind === "subject" ? "打名字或编号，从列表里选" : "列着 24 小时内来过的，也可以直接填租户的编号"}>
          <Combo key={kind} value={value} onChange={setValue} choices={kind === "subject" ? targets.callers : targets.tenants} required unknown={UNKNOWN[kind]} />
        </Field>
        <Field label="范围">
          <select value={scope} onChange={(e) => setScope(e.target.value as "all" | "one")}>
            <option value="all">所有后端</option>
            <option value="one">只封一个后端</option>
          </select>
        </Field>
        {scope === "one" ? (
          <Field label="哪个后端">
            <Combo value={backend} onChange={setBackend} choices={targets.backends} required unknown="现在的发布里和 24 小时内的请求里都没有这个后端，请核对。" />
          </Field>
        ) : null}
        <Segmented legend="多久之后自动解封" name="block-expiry" value={preset} onChange={setPreset} options={PRESETS.map((x) => ({ id: x.id, label: x.label }))} />
        {preset === "custom" ? (
          <Field label="解封的时间（本地时间）">
            <input type="datetime-local" value={custom} required onChange={(e) => setCustom(e.target.value)} />
          </Field>
        ) : null}
        <Field label="理由（必填，会记进修改记录）">
          <input value={reason} maxLength={512} required onChange={(e) => setReason(e.target.value)} />
        </Field>
        <div className="effects" role="status">
          <h3>点「封禁」之后会发生什么</h3>
          <ul>
            <li>
              {target} {only ? `在后端 ${only} 上` : ""}的请求从下一个起全部被拒绝（403）。
            </li>
            <li>正在进行的请求不会被切断。</li>
            <li>{expiryLine}。</li>
          </ul>
        </div>
        {already ? (
          <Notice tone="warn">
            <strong>{target} 已经封着了：</strong>{already.backend ? `只封后端 ${already.backend}` : "所有后端"}，<Person id={already.by} /> 在 <Time iso={already.at} short /> 封的，理由是「{already.reason}」。要改期限或理由，先解封再封。
          </Notice>
        ) : null}
        {formError ? <Notice tone="alarm">{formError}</Notice> : null}
        <div className="form-actions">
          <button type="submit" className="btn btn-primary">
            封禁…
          </button>
        </div>
      </form>
      <Modal open={confirming} onClose={() => setConfirming(false)} title={`确认封禁${word} ${value.trim()}`} busy={busy}>
        <ul>
          <li>
            {word} <strong>{value.trim()}</strong> {only ? `在后端 ${only} 上` : "在所有后端上"}的请求，从下一个起全部被拒绝（403）；已经转给后端、正在进行的请求不会被切断。
          </li>
          <li>{expiryLine}。</li>
          {named ? <li>名单里它叫 <strong>{named.name}</strong>（{named.tenant_name ? `${named.tenant_name} · ` : ""}{lookup("caller_kind", named.kind).text}）。</li> : null}
          {listed ? null : <li><strong>请核对编号：</strong>{UNKNOWN[kind]}</li>}
          {recent ? (
            <li data-testid="recent-count">
              它最近一小时的请求：<strong>{n0(recent.n)}</strong> 个（按整小时统计，{fmtClock(recent.from)} 到 {fmtClock(recent.to)}）。
            </li>
          ) : null}
          <li>理由：{reason.trim()}</li>
        </ul>
        <div className="form-actions">
          {/* 默认焦点在「取消」：开框的那一下 Enter 或 Space 不会顺手确认 */}
          <button type="button" className="btn" data-autofocus="true" disabled={busy} onClick={() => setConfirming(false)}>
            取消
          </button>
          <button type="button" className="btn btn-danger" disabled={busy} onClick={() => void send()}>
            确认封禁
          </button>
        </div>
      </Modal>
    </>
  );
}

export function RemoveDialog({ pool, block, onClose, onFinished }: { pool: string; block: Block | null; onClose: () => void; onFinished: (text: string, p: WriteProblem | null) => void }) {
  const [reason, setReason] = useState("");
  const [busy, setBusy] = useState(false);
  const [expired, setExpired] = useState(false);
  useEffect(() => {
    setReason("");
    setExpired(false);
  }, [block?.id]);

  async function send(e: FormEvent) {
    e.preventDefault();
    if (!block) return;
    setBusy(true);
    const r = await removeBlock({ pool, id: block.id, reason: reason.trim() });
    setBusy(false);
    setExpired(!r.ok && r.status === 401);
    if (!r.ok && r.status === 401) return;
    if (!r.ok) return onFinished("", classifyWrite(r, "解封"));
    onFinished(`已解封${KIND_WORD[block.kind]} ${block.value}，从下一个请求起不再被拦截。`, null);
  }

  const word = block ? KIND_WORD[block.kind] : "";
  return (
    <Modal open={!!block} onClose={onClose} title={block ? `解封${word} ${block.value}` : "解封"} busy={busy}>
      {block ? (
        <form onSubmit={(e) => void send(e)} className="stack" aria-label="解封">
          <p>
            点「确认解封」之后：{word} <strong>{block.value}</strong>（{block.backend ? `只封后端 ${block.backend}` : "所有后端"}）从下一个请求起不再被拦截。{block.expired ? "这条封禁已经过期，本来就不再拦截，解封只是把它从表里去掉。" : ""}
            {block.expires_at && !block.expired ? `它本来 ${until(block.expires_at)}（${ago(block.at)}封的）自动解封。` : ""}
          </p>
          <Field label="理由（必填，会记进修改记录）">
            <input value={reason} maxLength={512} required data-autofocus="true" onChange={(e) => setReason(e.target.value)} />
          </Field>
          <ExpiredNotice show={expired} again="确认解封" />
          <div className="form-actions">
            <button type="button" className="btn" disabled={busy} onClick={onClose}>
              取消
            </button>
            <button type="submit" className="btn btn-danger" disabled={busy}>
              确认解封
            </button>
          </div>
        </form>
      ) : null}
    </Modal>
  );
}
