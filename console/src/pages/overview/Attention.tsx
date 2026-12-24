// 「需要处理」：总览右边的一整块（AttentionList），首页顶上只用其中的一条一条（AttentionRow）。话由 wording.ts 按 kind 写。
import { useState } from "react";
import type { AttentionItem, PoolOverview } from "../../api";
import { ATTENTION_HELP } from "../../helpmap";
import { HowTo } from "../../helpui";
import { hrefOf } from "../../router";
import { Badge, Time, ago, isNarrow } from "../../ui";
import { attentionLink, attentionText } from "../../wording";

export function AttentionList({ items, pools }: { items: AttentionItem[]; pools: PoolOverview[] }) {
  const actions = items.filter((i) => i.severity === "action").length;
  const watches = items.length - actions;
  // 窄屏上先列最要紧的 3 项，不把下面的图推到几屏之外
  const [all, setAll] = useState(() => !isNarrow());
  const shown = all ? items : items.slice(0, 3);
  return (
    <section className="panel panel-flush" aria-labelledby="attn-h">
      <div className="panel-title">
        <h2 id="attn-h">需要处理</h2>
        {items.length > 0 ? (
          <small>
            {actions > 0 ? `${actions} 项要处理` : ""}
            {actions > 0 && watches > 0 ? "，" : ""}
            {watches > 0 ? `${watches} 项要留意` : ""}
          </small>
        ) : null}
      </div>
      {items.length === 0 ? (
        <p className="panel-note all-good">
          现在没有需要处理的事。
          <span className="muted">点图上的一样东西，这里换成它的详情和能做的事。</span>
        </p>
      ) : (
        <ul className="attn-list">
          {shown.map((i) => (
            <AttentionRow key={i.pool + i.kind} item={i} inbound={pools.find((p) => p.name === i.pool)?.kind === "ingress"} />
          ))}
        </ul>
      )}
      {shown.length < items.length ? <div className="panel-note"><button type="button" className="btn btn-link" onClick={() => setAll(true)}>还有 {items.length - shown.length} 项</button></div> : null}
    </section>
  );
}

export function AttentionRow({ item, inbound }: { item: AttentionItem; inbound: boolean }) {
  const t = attentionText(item);
  const link = attentionLink(item, inbound);
  const action = item.severity === "action";
  return (
    <li className="attn" data-kind={item.kind}>
      <span className="attn-level">
        <Badge tone={action ? "alarm" : "warn"}>{action ? "要处理" : "要留意"}</Badge>
      </span>
      <div className="attn-body">
        <div className="attn-title">{t.title}</div>
        {t.consequence ? <div className="attn-consequence">{t.consequence}</div> : null}
        {t.list ? (
          <ul className="attn-list-items">
            {t.list.map((x) => (
              <li key={x}>{x}</li>
            ))}
          </ul>
        ) : null}
        {t.detail ? <div className="muted attn-detail">{t.detail}</div> : null}
        {item.since ? (
          <div className="muted attn-detail">
            {item.since_is_lower_bound ? "至少从 " : "从 "}
            <Time iso={item.since} /> 起（{ago(item.since)}）
            {item.since_is_lower_bound ? "。控制台手里最早的记录是这个时间，事情可能更早就开始了。" : ""}
          </div>
        ) : null}
      </div>
      <span className="attn-go">
        <HowTo to={ATTENTION_HELP[item.kind]} about={t.title} />
        <a className="link-inline" href={hrefOf(link.page, link.params)}>
          {link.label}
        </a>
      </span>
    </li>
  );
}
