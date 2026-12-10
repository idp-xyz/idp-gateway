// 请求详情里的「请求头与正文」（ADR-0033 决策 6 到 8）：请求、应答两个可折叠的块，每块有头、正文、大小、没记的原因、复制按钮。
// 只在打开详情时才取（列表不带）。操作员得到头与正文，查看者只得到事实（后端定，这里只是把得到的显示出来）。
// 正文是后端给的那段文字：个人信息的值已经在后端遮过（夹在 MASK_START 与 MASK_END 之间，这里标出来）；
// 「显示完整」是另一个请求，后端先写审计才给；展开的整份只放在这一块的状态里，离开这个请求或刷新就没有了。
import { useEffect, useRef, useState } from "react";
import { getRequestBodies, revealBody, type BodiesFacts, type BodiesFull, type Failure, type RequestBodies as Bodies, type RequestRow } from "../api";
import { KIND_WORD, contentTypeOf, headersText, segments, shapeOf, stripMarks, valuesOf, type BodyShape } from "../bodieswords";
import { lookup } from "../wording";
import { Badge, ErrorNotice, LoadError, Modal, Notice } from "../ui";

const isFull = (s: BodiesFacts | BodiesFull): s is BodiesFull => "headers" in s;
const bytes = (n: number) => `${n} 字节`;

// 网关在读正文之前就拒绝了：401、403、404、429 一类，没有转给后端
const refusedEarly = (row: RequestRow) => row.forwarded === "no" || [401, 403, 404, 429].includes(row.gateway?.status ?? 0);

export function RequestBodies({ row, pool }: { row: RequestRow; pool: string }) {
  const ts = row.gateway?.ts ?? "";
  const id = row.gateway?.req_id ?? "";
  const [data, setData] = useState<Bodies | null>(null);
  const [error, setError] = useState<Failure | null>(null);
  const [nonce, setNonce] = useState(0);
  const seq = useRef(0);

  // 详情打开时取一次。没有 req_id 的行也问：后端答 no_req_id（这项记录上线之前）或 pool_off（池清单说这个池不记），都不去找文件
  useEffect(() => {
    setData(null);
    setError(null);
    if (!ts) return;
    const mine = ++seq.current;
    void getRequestBodies({ pool, ts, req_id: id }).then((r) => {
      if (mine !== seq.current) return;
      if (r.ok) setData(r.data);
      else setError(r);
    });
    return () => {
      seq.current++;
    };
  }, [pool, ts, id, nonce]);

  if (!row.gateway) return null; // 只有判定行：没有网关行，也就没有头与正文
  const state = data?.state;
  return (
    <section className="bodies" aria-labelledby="bodies-h" data-state={state ?? (error ? "error" : "loading")}>
      <h3 id="bodies-h">请求头与正文</h3>
      {!state && !error ? <p className="muted" role="status">加载中…</p> : null}
      {error ? <LoadError what="请求头与正文" error={error} onRetry={() => setNonce((n) => n + 1)} /> : null}
      {state && state !== "ok" ? <Notice tone="unknown">{lookup("bodies_state", state).text}</Notice> : null}
      {state === "ok" && data?.req && data.resp ? (
        <>
          {data.view === "facts" ? <p className="muted bodies-role">请求头和正文的内容只给操作员看；这里只写有没有记、有多大。</p> : null}
          <Block title="请求" side={data.req} early={refusedEarly(row)} where={{ pool, ts, req_id: id, side: "req" }} />
          <Block title="应答" side={data.resp} early={false} where={{ pool, ts, req_id: id, side: "resp" }} />
        </>
      ) : null}
    </section>
  );
}

type Where = { pool: string; ts: string; req_id: string; side: "req" | "resp" };

function Why({ why, size }: { why: string | null; size?: number | null }) {
  const l = lookup("bodies_why", why ?? "unknown");
  const sizeText = size === null || size === undefined ? "" : why === "not_read" ? ` 调用方发来 ${bytes(size)}。` : ` 原始 ${bytes(size)}。`;
  return l.known ? <>{l.text}{sizeText}</> : <>没有记；原因码 {l.raw}（对照表里没有）。{sizeText}</>;
}

function Block({ title, side, early, where }: { title: string; side: BodiesFacts | BodiesFull; early: boolean; where: Where }) {
  const full = isFull(side) ? side : null;
  const [revealed, setRevealed] = useState<string | null>(null); // 展开的整份正文：只在这里，随这个请求一起没有
  const [wide, setWide] = useState(false);
  const text = revealed ?? full?.body ?? null;
  const shape = full && full.body_state === "recorded" && text !== null ? shapeOf(text, contentTypeOf(full.headers), side.body_truncated) : null;
  const summary = full
    ? full.body_state === "recorded"
      ? `${shape ? KIND_WORD[shape.kind] : ""}${side.body_size !== null ? `，${bytes(side.body_size)}` : ""}${side.body_truncated ? "，已截断" : ""}`
      : full.body_state === "empty"
        ? "没有正文"
        : "正文没有记"
    : factsLine(side);
  return (
    <details className="bd-block" open data-block={title === "请求" ? "req" : "resp"}>
      <summary>
        <span className="bd-title">{title}</span>
        <span className="muted bd-summary">{summary}</span>
      </summary>
      {full ? (
        <>
          <FullBlock title={title} side={full} early={early} shape={shape} where={where} revealed={revealed} onReveal={setRevealed} onWide={() => setWide(true)} />
          <Modal open={wide} onClose={() => setWide(false)} title={`${title}：请求头与正文`}>
            <div className="bd-wide">
              <FullBlock title={title} side={full} early={early} shape={shape} where={where} revealed={revealed} onReveal={setRevealed} inModal />
            </div>
            <div className="form-actions">
              <button type="button" className="btn" data-autofocus onClick={() => setWide(false)}>关闭</button>
            </div>
          </Modal>
        </>
      ) : (
        <FactsBlock title={title} side={side} />
      )}
    </details>
  );
}

// 查看者：只写事实。没有头的名字，没有值，没有正文。
function factsLine(s: BodiesFacts): string {
  if (s.body_state === "recorded") return `有正文${s.body_size !== null ? `，${bytes(s.body_size)}` : ""}${s.body_truncated ? "，只记了前一部分" : ""}`;
  return s.body_state === "empty" ? "没有正文" : "正文没有记";
}

function FactsBlock({ title, side }: { title: string; side: BodiesFacts }) {
  return (
    <ul className="bd-facts">
      <li>
        {title}头：{side.headers_state === "recorded" ? "有记录" : <>没有记录。{side.why ? <Why why={side.why} /> : null}</>}
      </li>
      <li>
        正文：
        {side.body_state === "recorded" ? (
          <>有，{side.body_size !== null ? bytes(side.body_size) : "大小不详"}{side.body_truncated ? <>。<Badge tone="warn" icon="✂">只记了前一部分，原始 {side.body_size ?? "?"} 字节</Badge></> : null}</>
        ) : side.body_state === "empty" ? (
          "没有"
        ) : (
          <>没有记。<Why why={side.why} size={side.body_size} /></>
        )}
      </li>
    </ul>
  );
}

// 遮住的值标出来（不只是文字里的星号：读的人要分得出遮住的值和正文里真有的 ****）
function Marked({ text }: { text: string }) {
  return (
    <>
      {segments(text).map((s, i) =>
        s.masked ? (
          <mark key={i} className="bd-mask" data-mask="true">{s.text}</mark>
        ) : (
          <span key={i}>{s.text}</span>
        ),
      )}
    </>
  );
}

function FullBlock(p: {
  title: string;
  side: BodiesFull;
  early: boolean;
  shape: BodyShape | null;
  where: Where;
  revealed: string | null;
  onReveal: (whole: string) => void;
  onWide?: () => void;
  inModal?: boolean;
}) {
  const { title, side, early, shape, where, revealed } = p;
  const names = Object.keys(side.headers);
  const hasHeaders = names.length > 0 || side.masked.length > 0;
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<Failure | string | null>(null);
  async function reveal() {
    setBusy(true);
    setErr(null);
    const r = await revealBody(where);
    setBusy(false);
    if (!r.ok) return setErr(r.body.error === "audit_not_written" ? lookup("console_error", "audit_not_written").text : r);
    if (r.data.state !== "ok" || r.data.body === null) return setErr(lookup(r.data.state === "no_body" ? "reveal_state" : "bodies_state", r.data.state).text);
    p.onReveal(r.data.body);
  }
  const hidden = side.body_masked && revealed === null;
  const copyText = shape ? stripMarks(shape.text) : "";
  const inM = p.inModal ? "（放大）" : "";
  return (
    <div className="bd-body-wrap">
      {p.onWide ? (
        <div className="bd-tools">
          <button type="button" className="btn btn-sm" onClick={p.onWide} aria-haspopup="dialog">放大看</button>
        </div>
      ) : null}
      <h4 className="bd-sub">{title}正文</h4>
      {side.body_state === "recorded" && shape ? (
        <>
          <p className="bd-meta">
            <span>{KIND_WORD[shape.kind]}</span>
            {side.body_size !== null ? <span>{bytes(side.body_size)}</span> : null}
            {side.body_truncated ? <Badge tone="warn" icon="✂">已截断，原始 {side.body_size ?? "?"} 字节</Badge> : null}
            {revealed !== null ? <Badge tone="unknown" icon="i">已显示完整，已记入修改记录</Badge> : null}
          </p>
          {side.body_truncated && shape.kind === "json" && shape.partial ? <p className="hint">只记了前面一部分，JSON 在这里断了，缩进只排到断的地方。</p> : null}
          {side.body_truncated && shape.kind === "text" && /^\s*[{[]/.test(side.body ?? "") ? <p className="hint">只记了前面一部分，不是完整的 JSON，所以按文字显示。</p> : null}
          {hidden ? (
            <div className="bd-maskline" data-masked-count={side.masked_count}>
              <p>
                有 {side.masked_count} 个值被局部遮住了，遮住的值是这个样子：<mark className="bd-mask" data-legend="true">138****0123</mark>。存下来的整份是完整的。
              </p>
              <button type="button" className="btn btn-sm" disabled={busy} onClick={() => void reveal()}>
                {busy ? "正在显示…" : "显示完整"}
              </button>
            </div>
          ) : null}
          {hidden ? <p className="hint bd-reveal-note">显示完整会在修改记录里记一行：谁、哪个请求、什么时候。刷新或离开这个请求就回到遮住的样子。</p> : null}
          {hidden && side.body_truncated ? <p className="hint">被截断的正文里，读不到头的值整个遮住。</p> : null}
          {revealed === null && side.digit_hint ? <p className="hint bd-digit">这里可能有没遮住的个人信息：没遮的部分里有 8 位以上的数字串，不在任何字段规则里。</p> : null}
          {shape.kind === "form" ? (
            <div className="bd-view" role="region" aria-label={`${title}正文（表单）${inM}`} tabIndex={0}>
              <dl className="bd-form">
                {shape.rows.map((r, i) => (
                  <div key={i} className="bd-h">
                    <dt className="mono"><Marked text={r.key} /></dt>
                    <dd className="mono"><Marked text={r.value} /></dd>
                  </div>
                ))}
              </dl>
            </div>
          ) : (
            <pre className="bd-view" role="region" aria-label={`${title}正文${inM}`} tabIndex={0} data-kind={shape.kind}><Marked text={shape.text} /></pre>
          )}
          <div className="bd-actions">
            <CopyText text={copyText} what={`${title}正文`} />
          </div>
          {revealed !== null ? <p className="hint bd-reveal-note">这一次展开已经记入修改记录。离开这个请求或刷新页面就回到遮住的样子。</p> : null}
          {err ? <ErrorNotice error={err} /> : null}
        </>
      ) : side.body_state === "empty" ? (
        <p className="muted bd-note">
          没有正文。{early ? "网关在读正文之前就拒绝了这个请求，所以请求正文没有记；被拒绝的请求只有应答正文。" : ""}
        </p>
      ) : (
        <p className="muted bd-note">
          没有记。<Why why={side.why} size={side.body_size} />
        </p>
      )}
      <h4 className="bd-sub">{title}头</h4>
      {side.headers_state === "not_recorded" ? (
        <p className="muted bd-note"><Why why={side.why} /></p>
      ) : !hasHeaders ? (
        <p className="muted bd-note">没有请求头。</p>
      ) : (
        <>
          <dl className="bd-headers" aria-label={`${title}头${inM}`}>
            {names.map((n) => (
              <div key={n} className="bd-h" data-header={n}>
                <dt className="mono">{n}</dt>
                <dd className="mono">
                  {valuesOf(side.headers[n]).map((v, i) => (
                    <span key={i} className="bd-hv">{v}</span>
                  ))}
                  {Array.isArray(side.headers[n]) ? <span className="muted bd-rep">（出现 {valuesOf(side.headers[n]).length} 次）</span> : null}
                </dd>
              </div>
            ))}
            {side.masked.map((m) => (
              <div key={m.name} className="bd-h bd-cut" data-header={m.name} data-masked="true">
                <dt className="mono">{m.name}</dt>
                <dd className="mono">
                  <span className="bd-hv">{m.value}</span>
                  <Badge tone="warn" icon="✂">已缩短</Badge>
                </dd>
              </div>
            ))}
          </dl>
          {side.masked.length > 0 ? <p className="hint bd-why">已缩短：网关在记下之前就把这个值缩短了，完整的值哪里也没有存。</p> : null}
          <p className="hint bd-headers-note">头很多或很长时，这里只有前面一部分，列表可能不完整。</p>
          <CopyText text={headersText(side.headers, side.masked)} what={`${title}头`} />
        </>
      )}
    </div>
  );
}

// 复制按钮：复制的是页面上显示的那段文字（JSON 是缩进之后的，表单是「键: 值」一行一个，头是「名: 值」一行一个；遮住的复制遮住的）。
function CopyText({ text, what }: { text: string; what: string }) {
  const [state, setState] = useState<"idle" | "done" | "failed">("idle");
  useEffect(() => {
    if (state === "idle") return;
    const t = window.setTimeout(() => setState("idle"), 2500);
    return () => window.clearTimeout(t);
  }, [state]);
  async function copy() {
    try {
      await navigator.clipboard.writeText(text);
      setState("done");
    } catch {
      setState("failed");
    }
  }
  return (
    <div className="bd-copy">
      <button type="button" className="btn btn-sm" data-state={state} onClick={() => void copy()}>
        {state === "done" ? "已复制" : state === "failed" ? "没有复制成功" : `复制${what}`}
      </button>
      <span className="sr-only" role="status">{state === "done" ? `已复制${what}` : state === "failed" ? `没有复制成功：请选中文字后手动复制` : ""}</span>
    </div>
  );
}

