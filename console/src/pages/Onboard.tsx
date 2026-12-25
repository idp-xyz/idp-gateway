// 接入客户（#/callers/onboard?pool=…，docs/adr/ADR-0041.md）：填四样，得到在服务器上跑的命令和发给客户的说明，再当场看它接上没有。
// 应用、受众、签发者、接口都从在用的发布里读。建客户端要 Gatekeeper 的管理密钥，控制台没有：缺省给一条在服务器上跑的命令；
// 接上了代建程序（site.onboarding，ADR-0044）而且登录的是操作员，第 2 步就在页面上建，公司从允许的里面选。
import { useEffect, useId, useMemo, useRef, useState, type ReactNode, type RefObject } from "react";
import { getLimits, getOnboarding, getPoolReleases, getReleaseRoutes, getRequestPage, type Failure, type Grant, type LimitTable, type OnboardChoices, type PoolReleases, type ReleaseRoutes, type RequestRow, type SnapshotApp } from "../api";
import { download } from "../csv";
import { Term } from "../helpui";
import { requestHref } from "../lookup";
import { markOf, pick } from "../requestwords";
import { hrefOf } from "../router";
import { Badge, CopyButton, Field, LoadError, Loading, Notice, PoolScope, Time, usePoolChoice, type Ctx, TestMark } from "../ui";
import { closest, mayCall } from "./access/model";
import { useGrantTable } from "./access/who";
import { Create, keptFor, type Made } from "./onboard/Create";
import { matchRoutes, naming, readOpenApi, type ApiDoc } from "./onboard/openapi";
import { handoutPage, sitePage } from "./onboard/page";
import { audiencesOf, cleanUrl, createCommand, credentialsFile, handout, slugOf, type Draft } from "./onboard/text";
import { useRead } from "./pool/read";

// 三个地址接每个客户都一样，记在这个浏览器里；客户的名字和租户编号不记。
const KEPT = "idp-ops-onboard";
type Kept = { base?: string; token?: string; admin?: string };
function readKept(): Kept {
  try {
    const v: unknown = JSON.parse(localStorage.getItem(KEPT) ?? "{}");
    return v && typeof v === "object" ? (v as Kept) : {};
  } catch {
    return {};
  }
}
const originOf = (url: string) => {
  try {
    return new URL(url).origin;
  } catch {
    return "";
  }
};

export function Onboard({ ctx, params }: { ctx: Ctx; params: URLSearchParams }) {
  const [pools, pool, setPool] = usePoolChoice(ctx.pools, "ingress", params, "onboard");
  const [list, retryList] = useRead<PoolReleases>(() => getPoolReleases(pool, 1), [pool], pool !== "");
  const current = list.kind === "ok" ? list.data.current : null;
  const [routes, retryRoutes] = useRead<ReleaseRoutes>(() => getReleaseRoutes(pool, current ?? 0), [pool, current], current !== null);
  const [limits, retryLimits] = useRead<LimitTable>(() => getLimits(pool), [pool], pool !== "");

  const [grants, retryGrants] = useGrantTable(pool);
  const [choices, retryChoices] = useRead<OnboardChoices>(getOnboarding, [], !!ctx.site.onboarding && ctx.canWrite);

  if (ctx.pools && !pool) return <p className="empty">没有入口池。外部客户只从入口池进来。</p>;
  const byHand = !ctx.site.onboarding || !ctx.canWrite || choices.kind === "error";
  const apps = routes.kind === "ok" ? (routes.data.apps ?? []) : [];
  const failed = list.kind === "error" ? list.failure : routes.kind === "error" ? routes.failure : null;
  const missing = list.kind === "none" || routes.kind === "none" || (list.kind === "ok" && current === null) || (routes.kind === "ok" && apps.length === 0);
  return (
    <div className="stack">
      {pools.length > 1 ? <PoolScope pools={pools} value={pool} onChange={setPool} /> : null}
      <nav aria-label="位置" className="crumbs">
        <a href={hrefOf("callers", { pool })}>调用方</a> / 接入客户
      </nav>
      <LoadError what="这个池的应用" error={failed} onRetry={list.kind === "error" ? retryList : retryRoutes} />
      <LoadError what="限额" error={limits.kind === "error" ? limits.failure : null} onRetry={retryLimits} />
      <LoadError what="接口权限（第 3 步的说明会写上全部接口，发出去之前要自己核对）" error={grants.kind === "error" ? grants.failure : null} onRetry={retryGrants} />
      <LoadError what="可以建在哪些公司下面（先照下面的命令在服务器上建）" error={choices.kind === "error" ? choices.failure : null} onRetry={retryChoices} />
      {missing ? (
        <Notice tone="unknown">
          <strong>读不到 {pool} 有哪些应用和受众。</strong> 这个池的守护程序还是旧版本，或者还没有生效的发布。升级这个池之后这一页就能用；在那之前照装机说明的「外部客户的接入」一节做。
        </Notice>
      ) : routes.kind === "ok" && (byHand || choices.kind === "ok") ? (
        <Body key={`${pool} ${byHand}`} choices={!byHand && choices.kind === "ok" ? choices.data : null} site={ctx.site} pool={pool} testBackends={pools.find((p) => p.name === pool)?.test_backends ?? []} routes={routes.data} apps={apps} grants={grants.kind === "ok" ? grants.data.entries : null} limits={limits.kind === "ok" ? limits.data : null} />
      ) : failed ? null : (
        <Loading label="正在读取这个池的应用" lines={5} />
      )}
    </div>
  );
}

const NEW = "new:";

function Body({ choices, site, pool, testBackends, routes, apps, grants, limits }: { choices: OnboardChoices | null; site: Ctx["site"]; pool: string; testBackends: string[]; routes: ReleaseRoutes; apps: SnapshotApp[]; grants: Grant[] | null; limits: LimitTable | null }) {
  const [name, setName] = useState("");
  const [tenant, setTenant] = useState("");
  const [fresh, setFresh] = useState("");
  const [made, setMade] = useState<Made | null>(() => (choices ? keptFor(pool) : null));
  // 在页面上建：公司是选的，或者新写一个名字
  const isNew = !!choices && (tenant === NEW || choices.tenants.length === 0);
  const company = isNew ? fresh.trim() : (choices?.tenants.find((t) => t.id === tenant)?.name ?? "");
  const [picked, setPicked] = useState<string[]>(apps.length === 1 ? [apps[0].app] : []);
  const [kept, setKept] = useState(readKept);
  const [docs, setDocs] = useState<Record<string, ApiDoc>>({});
  const keep = (patch: Kept) => {
    const next = { ...kept, ...patch };
    setKept(next);
    try {
      localStorage.setItem(KEPT, JSON.stringify(next));
    } catch {
      // 存不了只是下次要再填
    }
  };
  const chosen = apps.filter((a) => picked.includes(a.app));
  const issuer = (chosen[0] ?? apps[0]).issuer;
  const issuers = new Set(chosen.map((a) => a.issuer)).size;
  // 对外的地址和令牌端点：控制台配了就不用填
  const token = kept.token ?? site.token_url ?? (issuer ? `${issuer.replace(/\/+$/, "")}/oauth2/token` : "");
  const admin = kept.admin ?? originOf(issuer);
  const base = kept.base ?? site.api_base ?? "";
  const url = { base: cleanUrl(base), token: cleanUrl(token), admin: cleanUrl(admin) };

  const lacks = [
    name.trim() ? "" : "客户系统的名字",
    choices ? (company ? "" : "公司") : tenant.trim() ? "" : "租户编号",
    chosen.length ? "" : "应用",
    url.base ? "" : "对外的地址",
    url.token ? "" : "令牌端点",
    choices || url.admin ? "" : "Gatekeeper 的地址",
  ].filter(Boolean);
  const draft: Draft = {
    name: name.trim() || "〈客户系统的名字〉",
    tenant: (choices ? (made?.tenant_id ?? (isNew ? "" : tenant)) : tenant.trim()) || "〈租户编号〉",
    apps: chosen,
    base: url.base ?? "〈对外的地址〉",
    token: url.token ?? "〈令牌端点〉",
    admin: url.admin ?? "〈Gatekeeper 的地址〉",
  };
  const command = createCommand(draft);
  // 这个客户能调的：公司单独设过就按公司的，没有就按「没有单独设的客户」那一项。说明里只写这些
  const ruleFor = (app: string) => closest(grants ?? [], app, { subject: made?.client_id, tenant: draft.tenant });
  const allowed = routes.routes.filter((r) => !r.app || mayCall(ruleFor(r.app), r));
  const openIn = (app: string) => allowed.filter((r) => r.app === app).length;
  const limited = chosen.filter((a) => ruleFor(a.app));
  const note = handout(draft, allowed, limits?.rules ?? null);
  const counts = useMemo(() => {
    const m = new Map<string, number>();
    for (const r of routes.routes) if (r.app) m.set(r.app, (m.get(r.app) ?? 0) + 1);
    return m;
  }, [routes]);
  const commandRef = useRef<HTMLPreElement>(null);
  const noteRef = useRef<HTMLPreElement>(null);
  const bad = (raw: string, ok: string | null) => (raw.trim() !== "" && ok === null ? "要写完整，以 https:// 开头，不带 ? 和 #" : undefined);

  return (
    <div className="onboard">
      <form className="panel stack" aria-label="接入信息" onSubmit={(e) => e.preventDefault()}>
        <h2 id="ob-1">1　谁来接，能调什么</h2>
        <p className="muted">一个客户公司是一个<Term name="租户" />；应用按<Term name="受众" />认不认它的令牌。</p>
        <div className="form-grid">
          <Field label="客户系统的名字" hint="在调用方名单里显示的就是它，同一家公司下不能重名">
            <input value={name} maxLength={128} autoComplete="off" placeholder="例如 Acme 订单同步" onChange={(e) => setName(e.target.value)} />
          </Field>
          {!choices ? (
            <Field label="租户编号" hint="客户公司在 Gatekeeper 里的编号；没有就先在那里建">
              <input value={tenant} maxLength={128} autoComplete="off" spellCheck={false} className="mono" onChange={(e) => setTenant(e.target.value)} />
            </Field>
          ) : choices.tenants.length ? (
            <Field label="哪家公司">
              <select value={tenant} onChange={(e) => setTenant(e.target.value)}>
                <option value="">选一家</option>
                {choices.tenants.map((t) => <option key={t.id} value={t.id}>{t.name}</option>)}
                {choices.new_tenants ? <option value={NEW}>新公司…</option> : null}
              </select>
            </Field>
          ) : null}
          {isNew ? (
            <Field label="新公司的名字" hint="建账号时一起在 Gatekeeper 里建">
              <input value={fresh} maxLength={128} autoComplete="off" onChange={(e) => setFresh(e.target.value)} />
            </Field>
          ) : null}
        </div>
        <fieldset className="field">
          <legend className="field-label">可以调的应用</legend>
          <div className="check-list">
            {apps.map((a) => (
              <label key={a.app} className="check">
                <input type="checkbox" checked={picked.includes(a.app)} onChange={() => setPicked((p) => (p.includes(a.app) ? p.filter((x) => x !== a.app) : [...p, a.app]))} />
                <span>
                  {a.app} <TestMark on={testBackends.includes(a.app)} /> <span className="muted">{ruleFor(a.app) ? `${counts.get(a.app) ?? 0} 个接口里能调 ${openIn(a.app)} 个` : `${counts.get(a.app) ?? 0} 个接口，全部能调`}，受众 {a.audiences.join("、")}</span>
                </span>
              </label>
            ))}
          </div>
          <span className="hint">没勾的应用不收这个客户的令牌。</span>
        </fieldset>
        {grants ? (
          <p className="muted">
            {limited.length ? `${limited.map((a) => a.app).join("、")} 不是全部接口都开，第 3 步的说明只写它能调的。要给它多开几个或者少开几个，建好账号之后到` : "要让它只能调其中几个，建好账号之后到"}
            <a href={hrefOf("access", { pool, app: chosen[0]?.app, ...(made ? { kind: "subject", who: made.client_id } : {}) })}>接口权限</a>里给它单独设，再回来复制说明。
          </p>
        ) : null}
        {issuers > 1 ? <Notice tone="warn">勾上的应用认的签发者不一样，要分开接：每次只勾同一个签发者的。</Notice> : null}
        <div className="form-grid">
          <Field label="对外的地址" hint={bad(base, url.base) ?? "客户访问的公网名字，网关自己不知道它"}>
            <input type="url" value={base} spellCheck={false} placeholder="https://" aria-invalid={bad(base, url.base) ? true : undefined} onChange={(e) => keep({ base: e.target.value })} />
          </Field>
          <Field label="令牌端点" hint={bad(token, url.token) ?? "照应用认的签发者写好了，一般不用改"}>
            <input type="url" value={token} spellCheck={false} aria-invalid={bad(token, url.token) ? true : undefined} onChange={(e) => keep({ token: e.target.value })} />
          </Field>
          {choices ? null : (
            <Field label="Gatekeeper 的地址" hint={bad(admin, url.admin) ?? "只用在下面的命令里，不写给客户"}>
              <input type="url" value={admin} spellCheck={false} aria-invalid={bad(admin, url.admin) ? true : undefined} onChange={(e) => keep({ admin: e.target.value })} />
            </Field>
          )}
        </div>
        <p className="muted">这{choices ? "两" : "三"}个地址记在这个浏览器里；客户的名字和{choices ? "公司" : "租户编号"}不记。</p>
      </form>

      {choices ? (
        <Create ask={{ pool, name: name.trim(), apps: picked, ...(isNew ? { new_tenant: company } : { tenant }) }} company={company} lacks={lacks} made={made} onMade={setMade} />
      ) : <section className="panel stack" aria-labelledby="ob-2">
        <OutHead id="ob-2" title="2　在服务器上建客户端" lacks={lacks} value={command} from={commandRef} what="命令" />
        <pre ref={commandRef} className="out-text" tabIndex={0} role="region" aria-label="建客户端的命令">{command}</pre>
        <ul className="notes-list">
          <li>由有管理密钥的人用 root 在装机包的目录里跑。第一行等你输入管理密钥，不显示，也不留在历史里。</li>
          <li>它会改 Gatekeeper，跑之前要负责人点头。控制台没有管理密钥，不能在这里直接建。</li>
          <li>客户端编号和密钥写在 <code>{credentialsFile(draft)}</code>，只有 root 能读。交给客户之后删掉这个文件。</li>
        </ul>
      </section>}

      <section className="panel stack out-note" aria-labelledby="ob-3">
        <OutHead id="ob-3" title="3　发给客户的说明" lacks={lacks} value={note} from={noteRef} what="说明" file={`${slugOf(name)}-接入说明.txt`}>
          <button type="button" className="btn btn-sm" onClick={() => download(`${slugOf(name)}-接入说明.html`, handoutPage(draft, allowed, limits?.rules ?? null, docs), "text/html")}>下载网页版</button>
        </OutHead>
        <p className="muted">里面没有密钥。密钥走另一条路给，不和这份说明放在一起。</p>
        {chosen.length ? (
          <fieldset className="field">
            <legend className="field-label">应用的接口文档（可以不选）</legend>
            <span className="hint">选了，网页版就写上每个接口的参数、正文和应答，只写网关放行的。要 OpenAPI 3 的 JSON 文件；只在这个浏览器里读，不上传。</span>
            {chosen.map((a) => (
              <DocFile key={a.app} app={a.app} routes={routes} doc={docs[a.app] ?? null} onDoc={(doc) => setDocs(({ [a.app]: _, ...rest }) => (doc ? { ...rest, [a.app]: doc } : rest))} />
            ))}
            {chosen.some((a) => docs[a.app] && !a.forwarded_headers) ? <Notice tone="warn">这个池读不出网关会转哪些请求头，网页版会照文档全写上。网关去掉的那些，发出去之前要自己删。换上新版的守护程序就能读出来。</Notice> : null}
            <div className="row">
              <button
                type="button"
                className="btn btn-sm"
                disabled={!url.base || !url.token}
                aria-describedby="ob-site"
                onClick={() => download("index.html", sitePage(draft, routes.routes, limits?.rules ?? null, docs), "text/html")}
              >
                下载文档站网页
              </button>
              <span className="hint" id="ob-site">
                {url.base && url.token ? "给所有客户看的一版：不写客户的名字，限额只写对谁都一样的。放到网站上的步骤在装机说明的「客户文档站」。" : "填好对外的地址和令牌端点就能下载。"}
              </span>
            </div>
          </fieldset>
        ) : null}
        <pre ref={noteRef} className="out-text out-long" tabIndex={0} role="region" aria-label="说明的全文">{note}</pre>
      </section>
      <Arrived key={made?.client_id ?? ""} pool={pool} client={made?.client_id ?? ""} audiences={audiencesOf(chosen)} />
    </div>
  );
}

const MAX_DOC = 5 * 1024 * 1024;

// 选一个应用的接口文档，当场说认出了多少、和网关放行的对上多少。
function DocFile({ app, routes, doc, onDoc }: { app: string; routes: ReleaseRoutes; doc: ApiDoc | null; onDoc: (doc: ApiDoc | null) => void }) {
  const [wrong, setWrong] = useState("");
  const said = useId();
  const read = async (file: File | undefined) => {
    const got = !file ? null : file.size > MAX_DOC ? "文件太大，最多 5 MB" : readOpenApi(await file.text());
    setWrong(typeof got === "string" ? got : "");
    onDoc(typeof got === "string" ? null : got);
  };
  const match = useMemo(() => (doc ? matchRoutes(doc, routes.routes, app) : null), [doc, routes, app]);
  const inside = useMemo(() => naming(match?.shown ?? []), [match]);
  return (
    <div className="doc-file">
      <label>
        <span className="mono">{app}</span>
        <input type="file" accept=".json,application/json" aria-describedby={said} aria-invalid={wrong ? true : undefined} onChange={(e) => void read(e.target.files?.[0]).catch(() => setWrong("读不了这个文件"))} />
      </label>
      <span id={said} role="status" className={wrong ? "is-wrong" : "hint"}>
        {wrong ? `没有用上：${wrong}。` : match ? (match.shown.length ? `写上 ${match.shown.length} 个接口。${match.closed ? `文件里另有 ${match.closed} 个网关没有放行，不写。` : ""}${match.bare.length ? `放行的里有 ${match.bare.length} 条文件里没有，只写方法和路径。` : ""}` : "文件里的接口和网关放行的一个也对不上，是不是选错了应用？") : ""}
      </span>
      {inside.length ? <Notice tone="warn">{inside.length} 个接口的说明里写着内部地址，例如 {inside[0].method} {inside[0].path}。会照抄给客户，先让应用团队改掉。</Notice> : null}
    </div>
  );
}

// 标题、还差什么、复制和下载。没填全时不给复制：带着占位的命令和说明发出去更麻烦。
function OutHead({ id, title, lacks, value, from, what, file, children }: { id: string; title: string; lacks: string[]; value: string; from: RefObject<HTMLElement>; what: string; file?: string; children?: ReactNode }) {
  return (
    <div className="out-head">
      <h2 id={id}>{title}</h2>
      {lacks.length ? <span className="muted">还差：{lacks.join("、")}</span> : (
        <span className="row">
          <CopyButton value={value} label={what} words={`复制${what}`} from={from} />
          {file ? <button type="button" className="btn btn-sm" onClick={() => download(file, value)}>下载{what}</button> : null}
          {children}
        </span>
      )}
    </div>
  );
}

type Seen = { id: string; at: string; rows: RequestRow[]; error: Failure | null };
const AGAIN_MS = 15_000;

// 接上没有：照客户端编号查它最近的请求。没有就每 15 秒再查一次，只查刚过去的几分钟，不反复翻一整天的日志。
function Arrived({ pool, client, audiences }: { pool: string; client: string; audiences: string[] }) {
  const [typed, setTyped] = useState(client);
  const [id, setId] = useState(client);
  const [seen, setSeen] = useState<Seen | null>(null);
  const [round, setRound] = useState(0);
  const head = useId();
  useEffect(() => {
    if (!id) return;
    let alive = true;
    let timer: number | undefined;
    const look = async (hours: number) => {
      if (!document.hidden || hours > 1) {
        const r = await getRequestPage({ pool, subject: id, since: new Date(Date.now() - hours * 3600_000).toISOString(), page_size: 5 });
        if (!alive) return;
        setSeen({ id, at: new Date().toISOString(), rows: r.ok ? r.data.requests : [], error: r.ok ? null : r });
        if (!r.ok || r.data.requests.length > 0) return;
      }
      timer = window.setTimeout(() => void look(0.1), AGAIN_MS);
    };
    void look(24);
    return () => {
      alive = false;
      window.clearTimeout(timer);
    };
  }, [pool, id, round]);
  const now = seen?.id === id ? seen : null;
  return (
    <section className="panel stack" aria-labelledby={head}>
      <h2 id={head}>4　看它接上没有</h2>
      <form
        className="row row-field"
        aria-label="查请求"
        onSubmit={(e) => {
          e.preventDefault();
          setSeen(null);
          setId(typed.trim());
          setRound((n) => n + 1);
        }}
      >
        <Field label="客户端编号（client_id）">
          <input value={typed} required maxLength={128} autoComplete="off" spellCheck={false} className="mono" onChange={(e) => setTyped(e.target.value)} />
        </Field>
        <button type="submit" className="btn">查询</button>
      </form>
      <div role="status" className="stack">
        {id && !now ? <p className="muted">正在查…</p> : null}
        {now && !now.error && now.rows.length === 0 ? (
          <p>
            <Badge tone="unknown">还没有</Badge> 最近 24 小时没有它的请求。每 15 秒再查一次，上一次是 <Time iso={now.at} clock />。
          </p>
        ) : null}
        {now && now.rows.length > 0 ? (
          <p>
            <Badge tone="ok">接上了</Badge> 网关认得它的令牌。最近的 {now.rows.length} 个请求：
          </p>
        ) : null}
      </div>
      <LoadError what="它的请求" error={now?.error ?? null} onRetry={() => setRound((n) => n + 1)} />
      {now && now.rows.length > 0 ? (
        <ul className="seen">
          {now.rows.map((r) => {
            const mark = markOf(r, "ingress");
            return (
              <li key={`${r.at}${pick(r, "decision_id")}`}>
                <Badge tone={mark.tone}>{mark.text}</Badge>
                <a href={requestHref(pool, r)} className="mono">{pick(r, "method")} {pick(r, "path")}</a>
                <Time iso={r.at} short />
              </li>
            );
          })}
        </ul>
      ) : null}
      <p className="muted">
        客户说在调、这里却没有，多半是令牌没过：受众不对{audiences.length ? `（应该是 ${audiences.join("、")}）` : ""}，或者过期了。这样的请求看不出是谁发的，
        <a href={hrefOf("requests", { pool, class: "unauthenticated", range: "1h" })}>看最近 1 小时令牌没过的请求</a>。
      </p>
      {client ? null : <p className="muted">名单重新导出之后，调用方页才显示它的名字，之前只有编号。</p>}
    </section>
  );
}
