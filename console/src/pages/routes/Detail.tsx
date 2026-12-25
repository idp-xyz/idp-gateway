// 接口页右边（窄屏时在下面）的详情：这一个接口的数、走势、在发布里是怎么写的、能去看什么。
import type { PoolOverview } from "../../api";
import { hrefOf } from "../../router";
import { isTestBackend, lookup } from "../../wording";
import { CopyButton, TestMark } from "../../ui";
import { mayCall } from "../access/model";
import { useGrantTable } from "../access/who";
import { TrendChart, type Step } from "../callers/Trend";
import { msText, n0, outcomeParts, share } from "../overview/traffic";
import { matchText, timeoutText } from "../pool/words";
import { appOf, type RouteLine } from "./rows";
import { STATE_NOTE } from "./words";

export function RouteDetail({ line, pool, release, steps, range, onClose }: {
  line: RouteLine;
  pool: PoolOverview;
  // 现在在用的是哪一条发布；不知道是 null
  release: number | null;
  steps: Step[];
  // 页面上选的时间范围：「看它的请求」看的是同一段
  range: Record<string, string | undefined>;
  onClose: () => void;
}) {
  const { route, stat } = line;
  const app = appOf(line);
  const [grants] = useGrantTable(pool.name, pool.kind === "ingress" && !!route?.route_id);
  const entries = grants.kind === "ok" ? grants.data.entries.filter((g) => g.backend === app) : null;
  const own = entries?.filter((g) => g.kind !== "default") ?? [];
  const see = (extra: Record<string, string> = {}) => hrefOf("requests", { pool: pool.name, route: line.name, ...range, ...extra });
  return (
    <aside id="route-detail" className="panel req-detail" aria-label="接口详情" tabIndex={0}>
      <div className="req-detail-head">
        <TestMark on={isTestBackend(pool, app)} />
        <button type="button" className="btn btn-sm" onClick={onClose}>收起</button>
      </div>
      <h2 className="req-title copy-always">
        {route ? <span className="mono">{route.method || "任意方法"}</span> : null} <span className="mono req-full">{route ? route.path : line.name}</span>
        <CopyButton value={route ? route.path : line.name} label={route ? "路径" : "名字"} />
      </h2>
      {STATE_NOTE[line.state] ? <p className="muted">{STATE_NOTE[line.state]}。</p> : null}

      <dl className="fields copy-always">
        <div className="kv-row"><dt>请求</dt><dd>{stat ? n0(stat.requests) : line.uncounted ? "—" : "0"}{stat ? <span className="cell-sub">{outcomeParts(stat.outcome).map((p) => `${p.word} ${n0(p.count)}`).join("，")}</span> : <span className="cell-sub">{line.uncounted ? "接口太多，统计只列了请求多的那些，没有列到它" : "这段时间没人调用"}</span>}</dd></div>
        {stat ? (
          <>
            <div className="kv-row"><dt>出错</dt><dd>{n0(stat.gateway_5xx)}<span className="cell-sub">占 {share(stat.gateway_5xx, stat.requests)}，网关答 5xx 的；其中应用自己出错 {n0(stat.upstream_errors)}</span></dd></div>
            <div className="kv-row"><dt>耗时</dt><dd>P50 {msText(stat.p50_ms)}，P95 {msText(stat.p95_ms, stat.p95_capped)}<span className="cell-sub">{stat.forwarded > 0 ? `转给应用的 ${n0(stat.forwarded)} 个请求` : "没有转给应用的请求，所以没有耗时"}</span></dd></div>
          </>
        ) : null}
        {app ? <div className="kv-row"><dt>应用</dt><dd>{app}{route?.backend ? <span className="cell-sub mono">{route.backend}</span> : null}</dd></div> : null}
        {route && entries ? (
          <div className="kv-row">
            <dt>谁能调</dt>
            <dd>
              {mayCall(entries.find((g) => g.kind === "default"), route) ? (own.length ? "没有单独设的客户都能调" : "所有客户都能调") : "没有单独设的客户不能调"}
              {own.length ? <span className="cell-sub">单独设过的 {n0(own.length)} 个里，{n0(own.filter((g) => mayCall(g, route)).length)} 个能调</span> : null}
            </dd>
          </div>
        ) : null}
        {route ? (
          <>
            <div className="kv-row"><dt>怎么匹配</dt><dd>{route.path_match ? matchText(route.path_match) : lookup("path_match", "").text}</dd></div>
            <div className="kv-row"><dt>超时</dt><dd>{route.timeout ? timeoutText(route.timeout) : "没有单独写"}</dd></div>
          </>
        ) : null}
        <div className="kv-row"><dt>名字</dt><dd><span className="mono id-line">{line.name}</span><CopyButton value={line.name} label="名字" />{release !== null && route ? <span className="cell-sub">在发布 #{release} 里</span> : null}</dd></div>
      </dl>

      {stat ? <TrendChart steps={steps} whose="这个接口" crowd="那时没有按接口数" /> : null}

      <div className="row req-actions">
        {stat ? <a className="btn btn-sm" href={see()}>看它的请求</a> : null}
        {stat && stat.upstream_errors > 0 ? <a className="btn btn-sm" href={see({ class: "upstream_error" })}>看出错的</a> : null}
        {stat && stat.outcome.denied > stat.unauthenticated ? <a className="btn btn-sm" href={see({ class: "blocked" })}>看被拦下的</a> : null}
        {stat && stat.unauthenticated > 0 ? <a className="btn btn-sm" href={see({ class: "unauthenticated" })}>看令牌没过的</a> : null}
        {route && entries ? <a className="btn btn-sm" href={hrefOf("access", { pool: pool.name, app, q: route.path })}>看接口权限</a> : null}
        {route ? <a className="btn btn-sm" href={hrefOf("pool", { pool: pool.name, routes_q: line.name })}>在池的路由表里看</a> : null}
      </div>
    </aside>
  );
}
