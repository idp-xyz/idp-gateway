// 池页的 Fabric 一块（只有出站池显示；ADR-0032 决策 10、工作包 5 的页面）。三种分开：
// 「由 Fabric 发布：已连接」、「没有配（这个池由人用命令发布）」、「读不到 Fabric 状态」；配了但还没收到过发布意图，另说一句。
import { useEffect, useState } from "react";
import { getFabricStatus, isNotConfigured, type Failure, type FabricStatus, type PoolOverview } from "../../api";
import { Badge, LoadError, Time, Trunc, ago } from "../../ui";
import { fabricStateText, fabricTone } from "./words";

type State = { kind: "loading" } | { kind: "none" } | { kind: "error"; failure: Failure } | { kind: "ok"; data: FabricStatus };

export function FabricPanel({ pool, rev }: { pool: PoolOverview; rev: number }) {
  const [state, setState] = useState<State>({ kind: "loading" });
  const [again, setAgain] = useState(0);
  useEffect(() => {
    let current = true;
    setState((prev) => (prev.kind === "ok" ? prev : { kind: "loading" }));
    void getFabricStatus(pool.name).then((r) => {
      if (!current) return;
      if (!r.ok) setState({ kind: "error", failure: r });
      else if (isNotConfigured(r.data)) setState({ kind: "none" });
      else setState({ kind: "ok", data: r.data });
    });
    return () => {
      current = false;
    };
  }, [pool.name, rev, again]);

  let body;
  switch (state.kind) {
    case "loading":
      body = (
        <div className="panel-note" aria-busy="true">
          <p className="sr-only" role="status">正在读取 Fabric 状态</p>
          <div aria-hidden="true">
            <span className="skeleton pct-50" />
            <span className="skeleton pct-70" />
          </div>
        </div>
      );
      break;
    case "none":
      body = (
        <p className="panel-note" data-fabric="none">
          <Badge tone="unknown">没有配</Badge> 这个池由人用命令发布，池清单里没有写 Fabric 的状态口。
        </p>
      );
      break;
    case "error":
      body = (
        <div className="panel-note" data-fabric="unreadable">
          <LoadError what="Fabric 状态" error={state.failure} onRetry={() => setAgain((n) => n + 1)} />
        </div>
      );
      break;
    case "ok":
      body = <FabricBody status={state.data} />;
      break;
  }
  return (
    <section aria-labelledby="fabric-h" className="panel panel-flush" data-block="fabric">
      <div className="panel-title">
        <h2 id="fabric-h">Fabric</h2>
      </div>
      {body}
    </section>
  );
}

function FabricBody({ status }: { status: FabricStatus }) {
  const last = status.last_intent;
  return (
    <>
      <div className="panel-note" data-fabric="connected">
        <p>
          <Badge tone="ok">已连接</Badge> 这个池由 Fabric 发布（目标 <span className="mono">{status.target_id}</span>）。
        </p>
        {last ? (
          <p data-fabric="last">
            最近一次收到的发布是 <Time iso={last.received_at} />（{ago(last.received_at)}），结局：
            <Badge tone={fabricTone(last)}>{fabricStateText(last.state)}</Badge>
            {last.terminal ? "" : "（还没有结束）"}。
            <span className="cell-sub">
              意图 <span className="mono">{last.intent_id}</span>，发布单 <span className="mono">{last.release_ref}</span>
            </span>
          </p>
        ) : (
          <p data-fabric="idle">还没有收到过发布。</p>
        )}
      </div>
      <div className="panel-note">
        <h3 className="diff-h">现在记着的目标</h3>
      </div>
      {status.active_intents.length === 0 ? (
        <p className="panel-note muted">现在没有记着的目标。</p>
      ) : (
        <div className="table-wrap">
          <table className="intents">
            <thead>
              <tr>
                <th scope="col">方法</th>
                <th scope="col">路径</th>
                <th scope="col">操作</th>
              </tr>
            </thead>
            <tbody>
              {status.active_intents.map((i) => (
                <tr key={i.intent_id}>
                  <td>{i.method}</td>
                  <td className="wrap"><span className="mono">{i.logical_path}</span></td>
                  <td><Trunc value={i.operation_id} size="lg" /></td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </>
  );
}
