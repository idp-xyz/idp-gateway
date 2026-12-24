// 添加与修改额度规则（#/limits/rule?pool=…&id=…，没有 id 是添加）。照 docs/design/console-v2-prototype/RuleForm.dc.html：
// 五步，右边「保存之后会怎样」随表单变化。expected_version、409（别人刚改过）、422（原因放在表单旁边）的行为照旧。
import { FormEvent, useCallback, useEffect, useState } from "react";
import { getLimits, upsertRule, type Dimension, type Failure, type LimitRule, type LimitTable } from "../api";
import { getSharedPool, hrefOf } from "../router";
import { classifyWrite, type WriteProblem } from "../writes";
import { ProblemNotice } from "../writeui";
import { burstText, limitLine, limitText, rateText, whoText } from "../wording";
import { Combo } from "../combo";
import { Field, LoadError, Loading, Modal, Notice, Segmented, type Ctx } from "../ui";
import { UNKNOWN } from "./limits/BlocksTab";
import { RESET_NOTE } from "./limits/RulesTab";
import { useTargets } from "./limits/targets";

const DIMS: { id: Dimension; label: string; note: string }[] = [
  { id: "subject", label: "每个调用方", note: "各有一份" },
  { id: "backend", label: "每个后端", note: "各有一份" },
  { id: "tenant", label: "每个租户", note: "各有一份" },
  { id: "route", label: "每条路由", note: "各有一份，适合单独限某个写接口" },
];

type Scope = "all" | "subject" | "tenant" | "backend" | "multi";
const SCOPES: { id: Scope; label: string }[] = [
  { id: "all", label: "所有调用方" },
  { id: "subject", label: "只管一个调用方" },
  { id: "tenant", label: "只管一个租户" },
  { id: "backend", label: "只管一个后端" },
  { id: "multi", label: "几个条件一起" },
];

// 多长时间算一段：和额度表里写的一样（每分钟 60 次），不用自己换算成秒
type Unit = "1" | "60" | "3600" | "86400" | "custom";
const UNITS: { id: Unit; label: string }[] = [
  { id: "1", label: "每秒" },
  { id: "60", label: "每分钟" },
  { id: "3600", label: "每小时" },
  { id: "86400", label: "每天" },
  { id: "custom", label: "别的长度" },
];
const unitOf = (seconds: number): Unit => UNITS.find((u) => u.id === String(seconds))?.id ?? "custom";

export function RuleForm({ ctx, params }: { ctx: Ctx; params: URLSearchParams }) {
  const id = params.get("id") ?? "";
  const pools = ctx.pools ?? [];
  const asked = params.get("pool") ?? getSharedPool();
  const pool = pools.find((p) => p.name === asked && p.kind === "ingress")?.name ?? pools.find((p) => p.kind === "ingress")?.name ?? "";
  const [table, setTable] = useState<LimitTable | null>(null);
  const [error, setError] = useState<Failure | null>(null);

  const load = useCallback(async () => {
    if (!pool) return null;
    const r = await getLimits(pool);
    if (r.ok) {
      setError(null);
      setTable(r.data);
      return r.data;
    }
    setTable(null);
    setError(r);
    return null;
  }, [pool]);
  useEffect(() => {
    void load();
  }, [load]);

  // back：从图上、从一条请求来的，取消或存完回到那里（只认本站的 #/ 地址）
  const from = params.get("back") ?? "";
  const back = /^#\/[a-z]/.test(from) ? from : hrefOf("limits", { pool, tab: "rules" });
  if (ctx.pools && !pool) return <p className="empty">没有入口池。额度只在入口池上有。</p>;
  if (!ctx.canWrite) {
    return (
      <div className="stack">
        <Notice tone="unknown">查看者不能添加或修改规则。</Notice>
        <a className="link-inline" href={back}>回到额度规则</a>
      </div>
    );
  }
  const orig = id && table ? (table.rules.find((r) => r.id === id) ?? null) : null;
  return (
    <div className="stack">
      <nav aria-label="位置" className="crumbs">
        <a href={hrefOf("limits", { pool, tab: "blocks" })}>限流与封禁</a> / <a href={hrefOf("limits", { pool, tab: "rules" })}>额度规则</a> / {id ? "修改" : "添加"}
      </nav>
      <LoadError what="额度表" error={error} onRetry={() => void load()} />
      {!table && !error ? <Loading label="正在读取额度表" lines={4} /> : null}
      {table && id && !orig ? (
        <Notice tone="warn">
          池 {pool} 的额度表里没有规则 {id}（可能刚被删了，现在的版本是 {table.version}）。 <a href={back}>回到额度规则</a>
        </Notice>
      ) : null}
      {table && (!id || orig) ? <Body key={id || "new"} pool={pool} table={table} orig={orig} preset={presetOf(params)} reload={load} back={back} /> : null}
    </div>
  );
}

// 从总览的图上「单独限额…」来的：地址里带着调用方、租户或后端，第 1 步已经选好；计数按同一个维度分。
type RulePreset = { subject: string; tenant: string; backend: string };
const presetOf = (p: URLSearchParams): RulePreset => ({ subject: p.get("subject") ?? "", tenant: p.get("tenant") ?? "", backend: p.get("backend") ?? "" });
function presetScope(p: RulePreset): Scope {
  const keys = (["subject", "tenant", "backend"] as const).filter((k) => p[k]);
  return keys.length === 0 ? "all" : keys.length > 1 ? "multi" : keys[0];
}

function scopeOf(orig: LimitRule | null): Scope {
  const keys = Object.entries(orig?.match ?? {}).filter(([, v]) => v);
  if (keys.length === 0) return "all";
  if (keys.length > 1) return "multi";
  return keys[0][0] as Scope;
}

function Body({ pool, table, orig, preset, reload, back }: { pool: string; table: LimitTable; orig: LimitRule | null; preset: RulePreset; reload: () => Promise<LimitTable | null>; back: string }) {
  const [scope, setScope] = useState<Scope>(orig ? scopeOf(orig) : presetScope(preset));
  const [mSubject, setMSubject] = useState(orig ? (orig.match?.subject ?? "") : preset.subject);
  const [mTenant, setMTenant] = useState(orig ? (orig.match?.tenant ?? "") : preset.tenant);
  const [mBackend, setMBackend] = useState(orig ? (orig.match?.backend ?? "") : preset.backend);
  const [unit, setUnit] = useState<Unit>(orig ? unitOf(orig.window_seconds) : "60");
  const [seconds, setSeconds] = useState(orig ? String(orig.window_seconds) : "");
  const targets = useTargets(pool, scope === "tenant" || scope === "multi");
  const [max, setMax] = useState(orig ? String(orig.max_requests) : "");
  const [burst, setBurst] = useState(orig?.burst !== undefined ? String(orig.burst) : "");
  const [dims, setDims] = useState<Dimension[]>(orig?.key_dimensions ?? (["subject", "tenant", "backend"] as const).filter((k) => preset[k]));
  const [replaces, setReplaces] = useState<string[]>(orig?.replaces ?? []);
  const [ruleId, setRuleId] = useState(orig?.id ?? "");
  const [reason, setReason] = useState("");
  const [formError, setFormError] = useState("");
  const [problem, setProblem] = useState<WriteProblem | null>(null);
  const [conflictNote, setConflictNote] = useState("");
  const [confirming, setConfirming] = useState(false);
  const [busy, setBusy] = useState(false);
  const [saved, setSaved] = useState<{ id: string; version: string } | null>(null);

  const match = (() => {
    const m: { subject?: string; tenant?: string; backend?: string } = {};
    if ((scope === "subject" || scope === "multi") && mSubject.trim()) m.subject = mSubject.trim();
    if ((scope === "tenant" || scope === "multi") && mTenant.trim()) m.tenant = mTenant.trim();
    if ((scope === "backend" || scope === "multi") && mBackend.trim()) m.backend = mBackend.trim();
    return m;
  })();
  const hasMatch = Object.keys(match).length > 0;
  const nMax = Number(max), nWin = Number(unit === "custom" ? seconds : unit), nBurst = burst.trim() ? Number(burst) : undefined;
  const numbersOk = Number.isInteger(nMax) && nMax >= 1 && Number.isInteger(nWin) && nWin >= 1;
  // 取代的对象：别的、不带 match 的共用规则。
  const shared = table.rules.filter((r) => r.id !== ruleId.trim() && !r.match);

  function build(): LimitRule | string {
    if (!ruleId.trim()) return "规则的名字要填";
    if (scope === "subject" && !mSubject.trim()) return "第 1 步：要选一个调用方";
    if (scope === "tenant" && !mTenant.trim()) return "第 1 步：要选一个租户";
    if (scope === "backend" && !mBackend.trim()) return "第 1 步：要选一个后端";
    if (scope === "multi" && !hasMatch) return "第 1 步：调用方、租户、后端至少选一个";
    if (!numbersOk) return unit === "custom" ? "第 2 步：秒数和次数都要是正整数" : "第 2 步：次数要是正整数";
    if (nBurst !== undefined && (!Number.isInteger(nBurst) || nBurst < 1 || nBurst > nMax)) return "第 2 步：连发的次数要在 1 和上面的次数之间";
    if (dims.length === 0) return "第 3 步：额度怎么分，至少选一项";
    const rule: LimitRule = { id: ruleId.trim(), key_dimensions: dims, max_requests: nMax, window_seconds: nWin };
    if (nBurst !== undefined) rule.burst = nBurst;
    if (hasMatch) rule.match = match;
    const rep = replaces.filter((r) => shared.some((s) => s.id === r));
    if (hasMatch && rep.length > 0) rule.replaces = rep;
    return rule;
  }

  function review(e: FormEvent) {
    e.preventDefault();
    setProblem(null);
    setConflictNote("");
    const rule = build();
    if (typeof rule === "string") return setFormError(rule);
    if (!orig && table.rules.some((r) => r.id === rule.id)) return setFormError(`规则 ${rule.id} 已经有了；要改它请回到列表用那一行的「修改」。`);
    setFormError("");
    setConfirming(true);
  }

  async function send() {
    const rule = build();
    if (typeof rule === "string") return;
    setBusy(true);
    const r = await upsertRule({ pool, rule, expected_version: table.version, reason: reason.trim() });
    setBusy(false);
    setConfirming(false);
    if (r.ok) return setSaved({ id: rule.id, version: String(r.data.version ?? "") });
    const p = classifyWrite(r, "保存规则");
    setProblem(p);
    if (p.kind === "conflict") {
      // 别人刚改过：重新读取，表单里填的留着，版本换成新的；说明这条规则现在是什么样。
      const fresh = await reload();
      const now = fresh?.rules.find((x) => x.id === rule.id);
      setConflictNote(
        now ? `这条规则现在是：${whoText(now)}，${limitLine(now)}。` : orig ? "这条规则现在已经不在额度表里了。" : "",
      );
    }
  }

  const toggle = <T,>(list: T[], v: T) => (list.includes(v) ? list.filter((x) => x !== v) : [...list, v]);
  const draft: LimitRule = {
    id: ruleId.trim() || "（名字）", key_dimensions: dims, max_requests: numbersOk ? nMax : 1, window_seconds: numbersOk ? nWin : 1,
    ...(nBurst !== undefined && Number.isInteger(nBurst) ? { burst: nBurst } : {}), ...(hasMatch ? { match } : {}),
  };
  const who = whoText(draft);
  const built = build();
  const raw = typeof built === "string" ? "（填完前面几步之后这里会写出这条规则在额度文件里的样子）" : JSON.stringify(built, null, 2);

  if (saved) {
    return (
      <div className="stack">
        <Notice>
          规则 <strong>{saved.id}</strong> 已{orig ? "修改" : "添加"}，新版本 {saved.version}，立即生效。所有计数已经重新开始。
        </Notice>
        <div className="row">
          <a className="btn btn-primary" href={back}>{back.startsWith("#/limits") ? "回到额度规则" : "回到刚才那一页"}</a>
        </div>
      </div>
    );
  }

  return (
    <>
      <form className="split split-rule" onSubmit={review} aria-label={orig ? `修改规则 ${orig.id}` : "添加规则"}>
        <div className="stack">
          <section className="panel stack" aria-labelledby="s1">
            <h2 id="s1">1　这条规则管谁</h2>
            <Segmented legend="范围" name="rule-scope" value={scope} onChange={setScope} options={SCOPES} />
            {scope === "subject" || scope === "multi" ? (
              <Field label="哪个调用方" hint="打名字或编号，从列表里选">
                <Combo value={mSubject} onChange={setMSubject} choices={targets.callers} unknown={UNKNOWN.subject} />
              </Field>
            ) : null}
            {scope === "tenant" || scope === "multi" ? (
              <Field label="哪个租户" hint="列着 24 小时内来过的，也可以直接填租户的编号">
                <Combo value={mTenant} onChange={setMTenant} choices={targets.tenants} unknown={UNKNOWN.tenant} />
              </Field>
            ) : null}
            {scope === "backend" || scope === "multi" ? (
              <Field label="哪个后端">
                <Combo value={mBackend} onChange={setMBackend} choices={targets.backends} unknown="现在的发布里和 24 小时内的请求里都没有这个后端，请核对。" />
              </Field>
            ) : null}
          </section>

          <section className="panel stack" aria-labelledby="s2">
            <h2 id="s2">2　上限是多少</h2>
            <Segmented legend="按多长时间算" name="rule-window" value={unit} onChange={setUnit} options={UNITS} />
            <div className="form-grid">
              {unit === "custom" ? (
                <Field label="每几秒">
                  <input type="number" min={1} value={seconds} required onChange={(e) => setSeconds(e.target.value)} />
                </Field>
              ) : null}
              <Field label="最多几次">
                <input type="number" min={1} value={max} required onChange={(e) => setMax(e.target.value)} />
              </Field>
              <Field label="一下子最多连发几次（可不填）" hint="攒着没用的额度一次能用掉多少，不能比最多几次大；不填就等于最多几次">
                <input type="number" min={1} value={burst} onChange={(e) => setBurst(e.target.value)} />
              </Field>
            </div>
            <p className="muted">{numbersOk ? `写成：${limitLine(draft)}。` : "填好次数，这里写出上限。"}</p>
          </section>

          <section className="panel stack" aria-labelledby="s3">
            <h2 id="s3">3　额度怎么分</h2>
            <p className="muted">勾上的每一项各有自己的一份额度；只勾一项就是按这一项分。至少要勾一项。</p>
            <fieldset className="field">
              <legend className="sr-only">额度怎么分</legend>
              <div className="check-list">
                {DIMS.map((d) => (
                  <label key={d.id} className="check">
                    <input type="checkbox" checked={dims.includes(d.id)} onChange={() => setDims(toggle(dims, d.id))} />
                    <span>{d.label} <span className="muted">{d.note}</span></span>
                  </label>
                ))}
              </div>
            </fieldset>
          </section>

          <section className="panel stack" aria-labelledby="s4">
            <h2 id="s4">4　和现有规则的关系</h2>
            {hasMatch && shared.length > 0 ? (
              <fieldset className="field">
                <legend className="sr-only">取代哪几条共用规则</legend>
                <div className="check-list">
                  {shared.map((r) => (
                    <label key={r.id} className="check">
                      <input type="checkbox" checked={replaces.includes(r.id)} onChange={() => setReplaces(toggle(replaces, r.id))} />
                      <span>对它管的对象，取代「{r.id}」（{limitLine(r)}）</span>
                    </label>
                  ))}
                </div>
                <span className="hint">不取代的话两条都算，谁先到上限谁拦。新规则比旧的宽时，必须取代才起作用。</span>
              </fieldset>
            ) : (
              <p className="muted">{hasMatch ? "额度表里没有别的共用规则，没有什么可取代的。" : "这是共用规则，对所有调用方生效，不需要取代别的规则。"}</p>
            )}
          </section>

          <section className="panel stack" aria-labelledby="s5">
            <h2 id="s5">5　名字和理由</h2>
            <div className="form-grid">
              <Field label="规则的名字" hint={orig ? "修改时名字不能改" : undefined}>
                <input value={ruleId} maxLength={256} required readOnly={!!orig} onChange={(e) => setRuleId(e.target.value)} />
              </Field>
              <Field label="理由（必填，会记进修改记录）">
                <input value={reason} maxLength={512} required onChange={(e) => setReason(e.target.value)} />
              </Field>
            </div>
          </section>
        </div>

        <aside className="panel stack rule-aside" aria-labelledby="pv">
          <h2 id="pv">保存之后会怎样</h2>
          <div className="effects" role="status">
            <strong>{numbersOk ? `${who}：${rateText(nMax, nWin)}，${burstText({ max_requests: nMax, burst: nBurst })}` : "填好第 2 步，这里写出上限"}</strong>
            <ul>
              <li>{dims.length ? `${dims.map((d) => DIMS.find((x) => x.id === d)!.label).join("、")}各有一份额度。` : "还没有选额度怎么分（第 3 步）。"}</li>
              <li>{hasMatch ? `只对${who.replace(/^只对/, "")}生效，其他的不变。` : "这是共用规则，对所有调用方生效。"}</li>
              {hasMatch
                ? shared.map((r) => (
                    <li key={r.id}>
                      {replaces.includes(r.id)
                        ? `对这些请求，原来「${r.id}」（${limitText(r).rate}）不再适用，以这条为准。`
                        : `原来「${r.id}」（${limitText(r).rate}）仍然同时生效，谁先到上限谁拦；新规则比它宽的话，必须取代它才起作用。`}
                    </li>
                  ))
                : null}
            </ul>
          </div>
          <p className="muted">{RESET_NOTE}</p>
          <p className="muted">基于版本 <code>{table.version}</code>。保存时如果别人刚改过，会让你对照新的表再改一次，不会把别人的改动盖掉。</p>
          {formError ? <Notice tone="alarm">{formError}</Notice> : null}
          <ProblemNotice problem={problem} />
          {conflictNote ? <p role="status">{conflictNote}</p> : null}
          <div className="form-actions">
            <button type="submit" className="btn btn-primary">
              保存规则…
            </button>
            <a className="btn" href={back}>
              取消
            </a>
          </div>
          <details className="tech">
            <summary>写进额度文件的原样</summary>
            <pre>{raw}</pre>
          </details>
        </aside>
      </form>
      <Modal open={confirming} onClose={() => setConfirming(false)} title={orig ? `确认修改规则 ${ruleId.trim()}` : `确认添加规则 ${ruleId.trim()}`} busy={busy}>
        <ul>
          <li>
            点「确认保存」之后：{who}，{numbersOk ? `${rateText(nMax, nWin)}，${burstText({ max_requests: nMax, burst: nBurst })}` : ""}，立即生效。
          </li>
          <li>{RESET_NOTE}</li>
          <li>基于版本 {table.version}；别人刚改过的话会被拒绝，不会盖掉别人的改动。</li>
          <li>理由：{reason.trim()}</li>
        </ul>
        <div className="form-actions">
          <button type="button" className="btn" data-autofocus="true" disabled={busy} onClick={() => setConfirming(false)}>
            取消
          </button>
          <button type="button" className="btn btn-danger" disabled={busy} onClick={() => void send()}>
            确认保存
          </button>
        </div>
      </Modal>
    </>
  );
}
