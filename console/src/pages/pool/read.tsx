// 池页几块共用的读口：加载中、没配、读不到、读到了，和骨架。
import { useEffect, useState } from "react";
import { isNotConfigured, type Failure, type PortNotConfigured, type Result } from "../../api";
import { LoadError } from "../../ui";

export type Load<T> = { kind: "loading" } | { kind: "none" } | { kind: "error"; failure: Failure } | { kind: "ok"; data: T };

// 读一个口：没配（configured:false）、读不到、读到了。rev 变了就再读（页面上的「立即刷新」）；再读的时候旧数据留着，不闪回骨架。
export function useRead<T extends object>(read: () => Promise<Result<T | PortNotConfigured>>, deps: unknown[], enabled = true): [Load<T>, () => void] {
  const [state, setState] = useState<Load<T>>({ kind: "loading" });
  const [again, setAgain] = useState(0);
  useEffect(() => {
    if (!enabled) return;
    let current = true;
    setState((prev) => (prev.kind === "ok" ? prev : { kind: "loading" }));
    void read().then((r) => {
      if (!current) return;
      if (!r.ok) setState({ kind: "error", failure: r });
      else if (isNotConfigured(r.data)) setState({ kind: "none" });
      else setState({ kind: "ok", data: r.data });
    });
    return () => {
      current = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [...deps, again, enabled]);
  return [state, () => setAgain((n) => n + 1)];
}

// 读不到：照现有的「读不到……」加重试；看守说它读不到历史时，多说一句是为什么。
export function ReadFailed({ what, failure, onRetry }: { what: string; failure: Failure; onRetry: () => void }) {
  const downstream = failure.body.downstream as { error?: string } | undefined;
  return (
    <div className="stack panel-note">
      <LoadError what={what} error={failure} onRetry={onRetry} />
      {downstream?.error === "history_unavailable" ? <p className="muted">守护程序说它读不到这个池的发布历史（没有给历史目录，或者历史文件坏了）。</p> : null}
    </div>
  );
}

// 骨架：框架先出来，数据到了再填。放在已经有标题的面板里，所以不再套一层面板。
export function Skeleton({ label }: { label: string }) {
  return (
    <div className="panel-note" aria-busy="true">
      <p className="sr-only" role="status">{label}</p>
      <div aria-hidden="true">
        <span className="skeleton pct-60" />
        <span className="skeleton pct-90" />
        <span className="skeleton pct-40" />
      </div>
    </div>
  );
}
