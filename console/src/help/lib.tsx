// 帮助的全部内容和画法：单独的一块，用到才加载。文章是同目录的 *.md，编进包里，不另发请求。
import { useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { closeHelp, openHelp, type Spot } from "../helpstore";
import { Term } from "../helpui";
import { hrefOf, updateParams } from "../router";
import { article, GROUPS, plain, search, type Article, type Block, type Inline } from "./parse";

const sources = import.meta.glob("./*.md", { query: "?raw", import: "default", eager: true }) as Record<string, string>;
// 组里的先后：按做事的次序排，不按文件名。
const ORDER = [
  "start", "daily", "roles",
  "failed-request", "read-error",
  "onboard-client", "open-interface", "block-caller", "set-limit", "who-uses",
  "new-app", "publish-change", "rollback",
  "alerts", "certificates", "request-body", "export",
  "page-home", "page-trouble", "page-stop", "page-publish", "page-overview", "page-requests", "page-callers", "page-onboard", "page-access", "page-routes", "page-limits", "page-pool", "page-changes", "page-roles",
  "glossary", "shortcuts",
];

export const ARTICLES: Article[] = Object.entries(sources)
  .map(([file, text]) => article(file.slice(2, -3), text))
  .sort((a, b) => GROUPS.indexOf(a.group) - GROUPS.indexOf(b.group) || ORDER.indexOf(a.slug) - ORDER.indexOf(b.slug));
const bySlug = (slug: string | undefined) => ARTICLES.find((a) => a.slug === slug);
const hrefTo = (slug: string, section?: string) => hrefOf("help", { a: slug, s: section });

export function termText(name: string): string | undefined {
  const blocks = bySlug("glossary")?.blocks ?? [];
  const at = blocks.findIndex((b) => b.t === "h" && plain(b.parts) === name);
  const next = blocks[at + 1];
  return at >= 0 && next?.t === "p" ? plain(next.parts) : undefined;
}

export function TermBody({ name, close }: { name: string; close: () => void }) {
  return (
    <>
      <span className="term-def">{termText(name) ?? "名词表里还没有这个词。"}</span>
      <a className="link-inline" href={hrefTo("glossary", termId(name))} onClick={(e) => { e.preventDefault(); close(); openHelp({ slug: "glossary", section: termId(name) }); }}>名词表</a>
    </>
  );
}
const termId = (name: string) => bySlug("glossary")?.blocks.find((b): b is Extract<Block, { t: "h" }> => b.t === "h" && plain(b.parts) === name)?.id;

type Follow = (slug: string, section: string | undefined, e: React.MouseEvent) => void;

function Text({ parts, follow }: { parts: Inline[]; follow?: Follow }): ReactNode {
  return parts.map((p, i) => {
    if (p.t === "text") return p.text;
    if (p.t === "code") return <code key={i}>{p.text}</code>;
    if (p.t === "term") return <Term key={i} name={p.name} />;
    const inner = <Text parts={p.parts} follow={follow} />;
    if (p.t === "bold") return <strong key={i}>{inner}</strong>;
    if (p.t === "ui") return <span key={i} className="ui-word">{inner}</span>;
    if (p.href.startsWith("help:")) {
      const [slug, section] = p.href.slice(5).split("#", 2);
      return <a key={i} href={hrefTo(slug, section)} onClick={(e) => follow?.(slug, section, e)}>{inner}</a>;
    }
    // 到控制台别的页面：面板要让开
    return <a key={i} href={p.href} onClick={closeHelp}>{inner}</a>;
  });
}

// 正文。section：打开就滚到、焦点落在那个小节的标题上；没有就落在文章标题上。
function Doc({ a, section, follow, focus }: { a: Article; section?: string; follow?: Follow; focus: boolean }) {
  const title = useRef<HTMLHeadingElement>(null);
  const root = useRef<HTMLElement>(null);
  useEffect(() => {
    const at = section ? root.current?.querySelector<HTMLElement>(`[data-section="${section}"]`) : null;
    if (at) {
      at.focus({ preventScroll: true });
      at.scrollIntoView({ block: "start" });
    } else if (focus) title.current?.focus();
  }, [a, section, focus]);
  return (
    <article ref={root} className="help-doc">
      <h2 ref={title} tabIndex={-1}>{a.title}</h2>
      <p className="help-lead">{a.summary}</p>
      {a.blocks.map((b, i) => {
        if (b.t === "h") {
          const H = b.level === 2 ? "h3" : "h4";
          return <H key={i} data-section={b.id} tabIndex={-1}><Text parts={b.parts} follow={follow} /></H>;
        }
        if (b.t === "list") {
          const L = b.ordered ? "ol" : "ul";
          return <L key={i}>{b.items.map((it, n) => <li key={n}><Text parts={it} follow={follow} /></li>)}</L>;
        }
        if (b.t === "note") return <div key={i} className="help-note" role="note"><Text parts={b.parts} follow={follow} /></div>;
        return <p key={i}><Text parts={b.parts} follow={follow} /></p>;
      })}
    </article>
  );
}

export function PanelArticle({ spot, deeper }: { spot: Spot; deeper: boolean }) {
  const a = spot.page ? ARTICLES.find((x) => x.pages.includes(spot.page!)) : bySlug(spot.slug);
  if (!a) return <p className="empty">没有找到这篇帮助。</p>;
  return (
    <>
      {/* 刚打开时焦点在「关闭」上；在面板里换了一篇才挪到标题 */}
      <Doc a={a} section={spot.section} focus={deeper} follow={(slug, section, e) => { e.preventDefault(); openHelp({ slug, section }); }} />
      <p className="help-more">
        <a className="btn btn-sm" href={hrefTo(a.slug, spot.section)} onClick={closeHelp}>在帮助页打开</a>
        <a className="link-inline" href={hrefOf("help")} onClick={closeHelp}>所有帮助</a>
      </p>
    </>
  );
}

const grouped = () => GROUPS.map((g) => ({ name: g, list: ARTICLES.filter((a) => a.group === g) })).filter((g) => g.list.length > 0);

function Marked({ text, words }: { text: string; words: string[] }) {
  if (words.length === 0) return <>{text}</>;
  const re = new RegExp(`(${words.map((w) => w.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")).join("|")})`, "gi");
  return <>{text.split(re).map((s, i) => (i % 2 ? <mark key={i}>{s}</mark> : s))}</>;
}

export function HelpPage({ params }: { params: URLSearchParams }) {
  const slug = params.get("a") ?? "";
  const current = bySlug(slug);
  return current ? <Reading a={current} section={params.get("s") ?? undefined} /> : <Home params={params} missing={!!slug} />;
}

function Home({ params, missing }: { params: URLSearchParams; missing: boolean }) {
  const [q, setQ] = useState(params.get("q") ?? "");
  const found = useMemo(() => search(ARTICLES, q), [q]);
  const words = q.trim().split(/\s+/).filter(Boolean);
  return (
    <div className="stack help-home">
      {missing ? <p className="empty">没有找到这篇帮助，下面是全部。</p> : null}
      <div className="field help-search">
        <label className="field-label" htmlFor="help-q">搜索帮助</label>
        <input id="help-q" type="search" value={q} maxLength={128} placeholder="比如 429、封禁、证书" onChange={(e) => { setQ(e.target.value); updateParams("help", { q: e.target.value.trim() || undefined, a: undefined }); }} />
      </div>
      <p className="sr-only" role="status">{words.length ? (found.length ? `找到 ${found.length} 篇` : "没有找到") : ""}</p>
      {words.length ? (
        found.length ? (
          <ul className="help-results">
            {found.map(({ article: a, snippet }) => (
              <li key={a.slug} className="panel">
                <a href={hrefTo(a.slug)}><Marked text={a.title} words={words} /></a>
                <span className="muted">{a.group}</span>
                <p><Marked text={snippet} words={words} /></p>
              </li>
            ))}
          </ul>
        ) : <p className="empty">没有找到。换个说法试试，或者清空搜索框看全部。</p>
      ) : (
        <div className="help-groups">
          {grouped().map((g) => (
            <section key={g.name} className="panel" aria-label={g.name}>
              <h2>{g.name}</h2>
              <ul>
                {g.list.map((a) => (
                  <li key={a.slug}>
                    <a href={hrefTo(a.slug)}>{a.title}</a>
                    <span className="muted">{a.summary}</span>
                  </li>
                ))}
              </ul>
            </section>
          ))}
        </div>
      )}
    </div>
  );
}

function Reading({ a, section }: { a: Article; section?: string }) {
  return (
    <div className="help-reading">
      <nav className="panel help-toc" aria-label="帮助目录">
        <a className="link-inline" href={hrefOf("help")}>所有帮助和搜索</a>
        {grouped().map((g) => (
          <div key={g.name}>
            <h2>{g.name}</h2>
            <ul>
              {g.list.map((x) => (
                <li key={x.slug}><a href={hrefTo(x.slug)} aria-current={x.slug === a.slug ? "page" : undefined}>{x.title}</a></li>
              ))}
            </ul>
          </div>
        ))}
      </nav>
      <div className="panel">
        <Doc a={a} section={section} focus />
      </div>
    </div>
  );
}
