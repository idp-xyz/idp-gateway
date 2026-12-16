// 请求详情里的「请求头与正文」（ADR-0033 决策 6 到 8）：请求、应答两个可折叠的块，每块有头、正文、大小、没记的原因、复制按钮。
// 只在打开详情时才取（列表不带）。操作员得到头与正文，查看者只得到事实（后端定，这里只是把得到的显示出来）。
// 正文是后端给的那段文字：个人信息的值已经在后端遮过（夹在 MASK_START 与 MASK_END 之间，这里标出来）；
// 「显示完整」是另一个请求，后端先写审计才给；展开的整份只放在这一块的状态里，离开这个请求或刷新就没有了。
import { memo, useEffect, useMemo, useRef, useState } from "react";
import { getBodyPart, getRequestBodies, revealBody, type BodiesFacts, type BodiesFull, type Failure, type RequestBodies as Bodies, type RequestRow } from "../api";
import { KIND_WORD, contentTypeOf, fmtSize, headersMayBeCut, headersText, segments, shapeOf, stripMarks, valuesOf, type BodyShape } from "../bodieswords";
import { lookup } from "../wording";
import { Badge, ErrorNotice, LoadError, Modal, Notice } from "../ui";

const isFull = (s: BodiesFacts | BodiesFull): s is BodiesFull => "headers" in s;
const bytes = (n: number) => `${n} 字节`;

// 头没有记（headers_state: not_recorded）：后端给的 why 只管正文，头的原因它不给，不能借正文的来说（没有 why 就会说成「不认识的码」）。
// 出处 internal/gatewaylogs/domain/bodies.go side()：网关写的头两半（原样的、凭证头缩短后的）缺一半，整个头都不留；凭证头在不在、什么样不知道。
const HEADERS_WHY = "网关写下的这一行里，头的两部分（普通的头、缩短过的凭证头）没有都在，凭证头在不在、是什么不知道，所以整个头都没有留。";

// 请求头是网关发往上游的那一份，不是调用方发来的（ADR-0033 第 14 条：request.headers 在路由的改写与 backendAuth 之后求值）。
// 出站池：调用方的令牌换成了承运商的凭证（缩短后显示）；入口池：只剩 accept、content-type、traceparent 和网关加的 x-idp-verified-*。被网关拒绝的请求没走到改写，记的是调用方的头。
const REQUEST_HEADERS_NOTE = "这是网关转发给后端时的请求头，不是调用方发来的原样：调用方的令牌转发前已去掉（出站池换成承运商的凭证，入口池只留网关加的 x-idp-verified-*），所以看不到调用方的 authorization 是正常的。被网关拒绝的请求没有转发，记的是调用方发来的头。";

// 一侧没有正文（body_state: empty）：只说没有。正文有没有被读、为什么没记，是 not_recorded 的 why 的事。
const noBody = (title: string) => `${title}没有正文。`;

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
          <Block title="请求" side={data.req} where={{ pool, ts, req_id: id, side: "req" }} />
          <Block title="应答" side={data.resp} where={{ pool, ts, req_id: id, side: "resp" }} />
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

const byteLen = (t: string) => new TextEncoder().encode(t).length;
const WHOLE_LIMIT = 8 << 20; // 一次取到底（后端的上限）

function Block({ title, side, where }: { title: string; side: BodiesFacts | BodiesFull; where: Where }) {
  const full = isFull(side) ? side : null;
  const [revealed, setRevealed] = useState<string | null>(null); // 展开的整份正文：只在这里，随这个请求一起没有
  const [wide, setWide] = useState(false);
  // 遮过的正文：详情只给头一段（body_more 为真时），「加载全部正文」按需再取，仍然是遮过的；已取到多少字节记在 loaded
  const [maskedText, setMaskedText] = useState(full?.body ?? "");
  const [loaded, setLoaded] = useState(full?.body_shown ?? 0);
  const [more, setMore] = useState(full?.body_more ?? false);
  const [loading, setLoading] = useState(false);
  const [loadErr, setLoadErr] = useState<Failure | string | null>(null);
  const wasPaged = full?.body_more ?? false;
  const partial = revealed === null && more;
  const text = full && full.body_state === "recorded" ? (revealed ?? maskedText) : null;
  const ct = full ? contentTypeOf(full.headers) : "";
  const shape = useMemo(() => (text !== null ? shapeOf(text, ct, !!full?.body_truncated || partial) : null), [text, ct, full?.body_truncated, partial]);
  async function showAll() {
    setLoading(true);
    setLoadErr(null);
    let acc = maskedText;
    let at = loaded;
    for (let round = 0; round < 8; round++) {
      const r = await getBodyPart({ ...where, offset: at, limit: WHOLE_LIMIT });
      if (!r.ok) {
        setLoadErr(r);
        break;
      }
      if (r.data.state !== "ok" || r.data.text === null) {
        setLoadErr(lookup(r.data.state === "no_body" ? "reveal_state" : "bodies_state", r.data.state).text);
        break;
      }
      acc += r.data.text;
      at += byteLen(r.data.text);
      setMaskedText(acc);
      setLoaded(at);
      if (r.data.next === null) {
        setMore(false);
        break;
      }
      at = r.data.next;
    }
    setLoading(false);
  }
  const paging = { wasPaged, partial, loaded, total: full?.body_total ?? 0, loading, loadErr, onShowAll: () => void showAll() };
  const summary = full
    ? full.body_state === "recorded"
      ? `${shape ? KIND_WORD[shape.kind] : ""}${side.body_size !== null ? `，${bytes(side.body_size)}` : ""}${side.body_truncated ? "，已截断" : ""}${partial ? `，只加载了前 ${fmtSize(loaded)}` : ""}`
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
          <FullBlock title={title} side={full} shape={shape} where={where} revealed={revealed} onReveal={setRevealed} paging={paging} onWide={() => setWide(true)} />
          <Modal open={wide} onClose={() => setWide(false)} title={`${title}：请求头与正文`}>
            <div className="bd-wide">
              <FullBlock title={title} side={full} shape={shape} where={where} revealed={revealed} onReveal={setRevealed} paging={paging} inModal />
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
        {title}头：{side.headers_state === "recorded" ? "有记录" : `没有记录。${HEADERS_WHY}`}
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

// 渐进地排：一大段文字（几 MB）不一次放进页面，先排前面的行，滚到底再排后面的（IntersectionObserver，没有它就一次排完）。
// 每一块 LINES_PER_CHUNK 行；遮住的值不跨行，所以按行切不会把一个标记切开。
const LINES_PER_CHUNK = 400;
const FIRST_CHUNKS = 3;
function useProgressive(total: number, step: number, first: number) {
  const [count, setCount] = useState(Math.min(total, first));
  const sentinel = useRef<HTMLSpanElement | null>(null);
  useEffect(() => setCount((c) => Math.min(total, Math.max(c, first))), [total, first]);
  useEffect(() => {
    const el = sentinel.current;
    if (!el || count >= total) return;
    if (typeof IntersectionObserver === "undefined") return setCount(total);
    const root = el.closest<HTMLElement>(".bd-view");
    const io = new IntersectionObserver((e) => e.some((x) => x.isIntersecting) && setCount((c) => Math.min(total, c + step)), { root, rootMargin: "600px" });
    io.observe(el);
    return () => io.disconnect();
  }, [count, total, step]);
  return { count, sentinel };
}

function ChunkedText({ text }: { text: string }) {
  const chunks = useMemo(() => {
    const lines = text.split("\n");
    const out: string[] = [];
    for (let i = 0; i < lines.length; i += LINES_PER_CHUNK) out.push(lines.slice(i, i + LINES_PER_CHUNK).join("\n") + (i + LINES_PER_CHUNK < lines.length ? "\n" : ""));
    return out;
  }, [text]);
  const { count, sentinel } = useProgressive(chunks.length, 4, FIRST_CHUNKS);
  return (
    <>
      {chunks.slice(0, count).map((c, i) => (
        <Marked key={i} text={c} />
      ))}
      {count < chunks.length ? <span ref={sentinel} className="bd-sentinel" aria-hidden="true" data-more-lines={chunks.length - count} /> : null}
    </>
  );
}

function FormRows({ rows }: { rows: { key: string; value: string }[] }) {
  const { count, sentinel } = useProgressive(rows.length, 1000, 1000);
  return (
    <dl className="bd-form">
      {rows.slice(0, count).map((r, i) => (
        <div key={i} className="bd-h">
          <dt className="mono"><Marked text={r.key} /></dt>
          <dd className="mono"><Marked text={r.value} /></dd>
        </div>
      ))}
      {count < rows.length ? <span ref={sentinel} className="bd-sentinel" aria-hidden="true" /> : null}
    </dl>
  );
}

// 遮住的值标出来（不只是文字里的星号：读的人要分得出遮住的值和正文里真有的 ****）
const Marked = memo(function Marked({ text }: { text: string }) {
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
});

function FullBlock(p: {
  title: string;
  side: BodiesFull;
  shape: BodyShape | null;
  where: Where;
  revealed: string | null;
  onReveal: (whole: string) => void;
  paging: { wasPaged: boolean; partial: boolean; loaded: number; total: number; loading: boolean; loadErr: Failure | string | null; onShowAll: () => void };
  onWide?: () => void;
  inModal?: boolean;
}) {
  const { title, side, shape, where, revealed, paging } = p;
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
  const copyWhat = paging.partial ? `已加载的前 ${fmtSize(paging.loaded)}` : `${title}正文`;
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
          {paging.wasPaged ? (
            <div className="bd-partline" data-partial={paging.partial ? "true" : "false"}>
              <p>
                正文共 {fmtSize(revealed !== null ? new TextEncoder().encode(revealed).length : side.body_total)}，
                {paging.partial ? `现在只加载了前 ${fmtSize(paging.loaded)}（仍是遮住的）` : revealed !== null ? "已全部加载（整份，没遮）" : "已全部加载（仍是遮住的）"}。
              </p>
              {paging.partial ? (
                <button type="button" className="btn btn-sm" disabled={paging.loading} onClick={paging.onShowAll}>
                  {paging.loading ? "正在加载…" : "加载全部正文"}
                </button>
              ) : null}
            </div>
          ) : null}
          {paging.loadErr ? <ErrorNotice error={paging.loadErr} /> : null}
          {side.body_truncated && shape.kind === "json" && shape.partial ? <p className="hint">只记了前面一部分，JSON 在这里断了，缩进只排到断的地方。</p> : null}
          {side.body_truncated && shape.kind === "text" && /^\s*[{[]/.test(side.body ?? "") ? <p className="hint">只记了前面一部分，不是完整的 JSON，所以按文字显示。</p> : null}
          {hidden ? (
            <div className="bd-maskline" data-masked-count={side.masked_count}>
              <p>
                {paging.partial ? "整份正文里" : ""}有 {side.masked_count} 个值被局部遮住了，遮住的值是这个样子：<mark className="bd-mask" data-legend="true">138****0123</mark>。存下来的整份是完整的。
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
              <FormRows rows={shape.rows} />
            </div>
          ) : (
            <pre className="bd-view" role="region" aria-label={`${title}正文${inM}`} tabIndex={0} data-kind={shape.kind}><ChunkedText text={shape.text} /></pre>
          )}
          <div className="bd-actions">
            <CopyText text={copyText} what={copyWhat} />
          </div>
          {paging.partial ? <p className="hint bd-copy-note">复制的只是已加载的这一部分，正文没加载完；要全部先点「加载全部正文」（它加载的仍是遮住的，要看没遮的用「显示完整」）。</p> : null}
          {revealed !== null ? <p className="hint bd-reveal-note">这一次展开已经记入修改记录。离开这个请求或刷新页面就回到遮住的样子。</p> : null}
          {err ? <ErrorNotice error={err} /> : null}
        </>
      ) : side.body_state === "empty" ? (
        <p className="muted bd-note">
          {noBody(title)}
        </p>
      ) : (
        <p className="muted bd-note">
          没有记。<Why why={side.why} size={side.body_size} />
        </p>
      )}
      <h4 className="bd-sub">{title}头</h4>
      {side.headers_state === "not_recorded" ? (
        <p className="muted bd-note">{title}头没有记。{HEADERS_WHY}</p>
      ) : !hasHeaders ? (
        <p className="muted bd-note">{title}没有头。</p>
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
          {title === "请求" ? <p className="hint bd-headers-forwarded">{REQUEST_HEADERS_NOTE}</p> : null}
          {headersMayBeCut(side.headers, side.masked) ? <p className="hint bd-headers-note">头的记录长到了日志一路的上限，后面的头可能没有记下来。</p> : null}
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

