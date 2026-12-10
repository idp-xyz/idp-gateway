// 请求详情里的「请求头与正文」（ADR-0033 决策 8）：请求、应答两个可折叠的块，每块有头、正文、大小、没记的原因、一个复制按钮。
// 只在打开详情时才取（列表不带）。操作员得到头与正文，查看者只得到事实（后端定，这里只是把得到的显示出来）。
// 正文是后端给的那段文字：工作包 2 的遮罩由后端换掉它，这里不用改。
import { useEffect, useRef, useState } from "react";
import { getRequestBodies, type BodiesFacts, type BodiesFull, type Failure, type RequestBodies as Bodies, type RequestRow } from "../api";
import { KIND_WORD, contentTypeOf, headersText, shapeOf, valuesOf } from "../bodieswords";
import { lookup } from "../wording";
import { Badge, LoadError, Notice } from "../ui";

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

  // 没有 req_id 的行不用问后端（后端同样会答 no_req_id）；其余在详情打开时取一次
  useEffect(() => {
    setData(null);
    setError(null);
    if (!ts || !id) return;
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
  const state = id ? data?.state : "no_req_id";
  return (
    <section className="bodies" aria-labelledby="bodies-h" data-state={state ?? (error ? "error" : "loading")}>
      <h3 id="bodies-h">请求头与正文</h3>
      {!state && !error ? <p className="muted" role="status">加载中…</p> : null}
      {error ? <LoadError what="请求头与正文" error={error} onRetry={() => setNonce((n) => n + 1)} /> : null}
      {state && state !== "ok" ? <Notice tone="unknown">{lookup("bodies_state", state).text}</Notice> : null}
      {state === "ok" && data?.req && data.resp ? (
        <>
          {data.view === "facts" ? <p className="muted bodies-role">请求头和正文的内容只给操作员看；这里只写有没有记、有多大。</p> : null}
          <Block title="请求" side={data.req} early={refusedEarly(row)} />
          <Block title="应答" side={data.resp} early={false} />
        </>
      ) : null}
    </section>
  );
}

function Why({ why }: { why: string | null }) {
  const l = lookup("bodies_why", why ?? "unknown");
  return l.known ? <>{l.text}</> : <>没有记；原因码 {l.raw}（对照表里没有）。</>;
}

function Block({ title, side, early }: { title: string; side: BodiesFacts | BodiesFull; early: boolean }) {
  const full = isFull(side) ? side : null;
  const shape = full && full.body_state === "recorded" && full.body !== null ? shapeOf(full.body, contentTypeOf(full.headers)) : null;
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
      {full ? <FullBlock title={title} side={full} early={early} shape={shape} /> : <FactsBlock title={title} side={side} />}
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
          <>没有记。<Why why={side.why} />{side.body_size !== null ? ` 原始 ${bytes(side.body_size)}。` : ""}</>
        )}
      </li>
    </ul>
  );
}

function FullBlock({ title, side, early, shape }: { title: string; side: BodiesFull; early: boolean; shape: ReturnType<typeof shapeOf> | null }) {
  const names = Object.keys(side.headers);
  const hasHeaders = names.length > 0 || side.masked.length > 0;
  return (
    <div className="bd-body-wrap">
      <h4 className="bd-sub">{title}头</h4>
      {side.headers_state === "not_recorded" ? (
        <p className="muted bd-note"><Why why={side.why} /></p>
      ) : !hasHeaders ? (
        <p className="muted bd-note">没有请求头。</p>
      ) : (
        <>
          <dl className="bd-headers" aria-label={`${title}头`}>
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
          <CopyText text={headersText(side.headers, side.masked)} what={`${title}头`} />
        </>
      )}
      <h4 className="bd-sub">{title}正文</h4>
      {side.body_state === "recorded" && shape ? (
        <>
          <p className="bd-meta">
            <span>{KIND_WORD[shape.kind]}</span>
            {side.body_size !== null ? <span>{bytes(side.body_size)}</span> : null}
            {side.body_truncated ? <Badge tone="warn" icon="✂">已截断，原始 {side.body_size ?? "?"} 字节</Badge> : null}
          </p>
          {side.body_truncated && shape.kind === "text" && /^\s*[{[]/.test(side.body ?? "") ? <p className="hint">只记了前面一部分，不是完整的 JSON，所以按文字显示。</p> : null}
          {shape.kind === "form" ? (
            <div className="bd-view" role="region" aria-label={`${title}正文（表单）`} tabIndex={0}>
              <dl className="bd-form">
                {shape.rows.map((r, i) => (
                  <div key={i} className="bd-h">
                    <dt className="mono">{r.key}</dt>
                    <dd className="mono">{r.value}</dd>
                  </div>
                ))}
              </dl>
            </div>
          ) : (
            <pre className="bd-view" role="region" aria-label={`${title}正文`} tabIndex={0} data-kind={shape.kind}>{shape.text}</pre>
          )}
          <CopyText text={shape.text} what={`${title}正文`} />
        </>
      ) : side.body_state === "empty" ? (
        <p className="muted bd-note">
          没有正文。{early ? "网关在读正文之前就拒绝了这个请求，所以请求正文没有记；被拒绝的请求只有应答正文。" : ""}
        </p>
      ) : (
        <p className="muted bd-note">
          没有记。<Why why={side.why} />
          {side.body_size !== null ? ` 原始 ${bytes(side.body_size)}。` : ""}
        </p>
      )}
    </div>
  );
}

// 复制按钮：复制的是页面上显示的那段文字（JSON 是缩进之后的，表单是「键: 值」一行一个，头是「名: 值」一行一个）。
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
