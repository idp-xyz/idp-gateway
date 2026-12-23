// 限流与封禁（ADR-0032 决策 1）：原来的「封禁」「额度」和「出站」页里的撤销与操作封禁并成一页。
// 入口池两个标签：封禁、额度规则；出站池一个：出站停用。标签和池都写进地址。
// 旧书签：#/blocks 带着 tab=blocks 来（router.ts 的 LEGACY），#/limits 没写 tab 时落在额度规则。
import { useEffect, useState } from "react";
import { clearTable } from "../table/useTableState";
import { getSharedPool, setSharedPool, updateParams } from "../router";
import { PoolScope, TabPanel, Tabs, type Ctx } from "../ui";
import { BlocksTab } from "./limits/BlocksTab";
import { EgressTab } from "./limits/EgressTab";
import { RulesTab } from "./limits/RulesTab";

// 换标签、换池：上一张表的筛选、排序、页码不带过去
const CLEAR = { q: undefined, state: undefined, range: undefined, since: undefined, until: undefined, ...clearTable() };
type TabId = "blocks" | "rules" | "egress";
const LABEL: Record<TabId, string> = { blocks: "封禁", rules: "额度规则", egress: "出站停用" };

export function Limits({ ctx, params }: { ctx: Ctx; params: URLSearchParams }) {
  const pools = ctx.pools ?? [];
  const wantedTab = params.get("tab");
  // 没写池时：地址里的、换页带来的；都不是这一页能用的就按标签挑一个种类对的池（旧的 #/limits 要落在入口池的额度规则上）。
  const [chosen, setChosen] = useState(params.get("pool") ?? getSharedPool());
  const preferKind = wantedTab === "egress" ? "egress" : "ingress";
  const pool = pools.some((p) => p.name === chosen) ? chosen : (pools.find((p) => p.kind === preferKind)?.name ?? pools[0]?.name ?? "");
  const kind = pools.find((p) => p.name === pool)?.kind;

  const tabs: TabId[] = kind === "egress" ? ["egress"] : ["blocks", "rules"];
  const [picked, setPicked] = useState<string | null>(wantedTab);
  // 没写 tab 的入口池落在额度规则（旧的 #/limits）；写了但这个池没有的（出站池上写 blocks）退到它的第一个。
  const tab: TabId = tabs.includes(picked as TabId) ? (picked as TabId) : kind === "egress" ? "egress" : "rules";

  useEffect(() => {
    if (!pool || !kind) return;
    const cur = new URLSearchParams(window.location.hash.split("?")[1] ?? "");
    if (cur.get("pool") !== pool || cur.get("tab") !== tab) updateParams("limits", { pool, tab });
  }, [pool, kind, tab]);

  if (ctx.pools && pools.length === 0) return <p className="empty">池清单是空的。</p>;
  return (
    <div className="stack">
      <PoolScope
        pools={pools}
        value={pool}
        onChange={(v) => {
          updateParams("limits", CLEAR);
          setSharedPool(v);
          setChosen(v);
          setPicked(null);
        }}
      />
      {pool ? (
        <>
          <Tabs label="限流与封禁" tabs={tabs.map((id) => ({ id, label: LABEL[id] }))} current={tab} onChange={(id) => { updateParams("limits", { ...CLEAR, tab: id }); setPicked(id); }} />
          <TabPanel id={tab}>
            {tab === "blocks" ? <BlocksTab key={"b" + pool} ctx={ctx} pool={pool} params={params} /> : null}
            {tab === "rules" ? <RulesTab key={"r" + pool} ctx={ctx} pool={pool} params={params} /> : null}
            {tab === "egress" ? <EgressTab key={"e" + pool} ctx={ctx} pool={pool} params={params} /> : null}
          </TabPanel>
        </>
      ) : null}
    </div>
  );
}
