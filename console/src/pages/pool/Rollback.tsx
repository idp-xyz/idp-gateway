// 池页发布历史里的回滚（ADR-0032 工作包 6 的页面）：确认框和结局提示。
// 确认框照封禁、解封那一套：原生 <dialog>（Modal）、理由必填、取消在先；多出来的是「会改哪些路由」（看守读出的、目标与现在在用的两份之间的差别），
// 读不到这个差别就不能确认。发出去之后控制键全部灰掉，等看守做完（几秒，最多一分半）；结局在框关了之后写在发布历史上面。
import { FormEvent, useRef, useState } from "react";
import { getReleaseDiff, rollbackPool, type PoolOverview, type ReleaseDiff, type ReleaseView } from "../../api";
import { Field, Modal, Notice, Time, Trunc } from "../../ui";
import { ExpiredNotice } from "../../writeui";
import { DiffLists, diffTotal } from "./Diff";
import { ReadFailed, Skeleton, useRead } from "./read";
import { classifyRollback, noteBytes, NOTE_MAX_BYTES, reasonBytes, reasonRoom, type RollbackOutcome } from "./rollbackwords";

type DialogProps = {
  pool: PoolOverview;
  // 要回到的那一条；null 是框关着
  target: ReleaseView | null;
  // 现在在用的那一条（编号一定有；不在列表里时只有编号）
  current: { number: number; release?: ReleaseView } | null;
  sub: string;
  onClose: () => void;
  onOutcome: (outcome: RollbackOutcome) => void;
};

export function RollbackDialog({ pool, target, current, sub, onClose, onOutcome }: DialogProps) {
  const [busy, setBusy] = useState(false);
  return (
    <Modal open={!!target && !!current} onClose={onClose} title={target ? `回滚到 #${target.number}` : "回滚"} busy={busy}>
      {target && current ? <RollbackForm key={target.number} pool={pool.name} target={target} current={current} sub={sub} busy={busy} setBusy={setBusy} onClose={onClose} onOutcome={onOutcome} /> : null}
    </Modal>
  );
}

function Who({ release, number }: { release?: ReleaseView; number: number }) {
  return (
    <>
      <strong>#{number}</strong>
      {release ? <>，<Time iso={release.started_at} short /></> : null}
    </>
  );
}

function RollbackForm({ pool, target, current, sub, busy, setBusy, onClose, onOutcome }: { pool: string; target: ReleaseView; current: NonNullable<DialogProps["current"]>; sub: string; busy: boolean; setBusy: (b: boolean) => void; onClose: () => void; onOutcome: (o: RollbackOutcome) => void }) {
  // release 是目标、against 是现在在用的：增、删、改就是回滚会做的
  const [diff, retry] = useRead<ReleaseDiff>(() => getReleaseDiff(pool, target.number, current.number), [pool, target.number, current.number]);
  const [reason, setReason] = useState("");
  const [blank, setBlank] = useState(false);
  const [expired, setExpired] = useState(false);
  const input = useRef<HTMLInputElement>(null);

  const trimmed = reason.trim();
  const over = noteBytes(sub, trimmed) - NOTE_MAX_BYTES;
  const tooLong = over > 0;
  const readable = diff.kind === "ok" && diff.data.diff !== null;

  async function send(e: FormEvent) {
    e.preventDefault();
    if (!readable || tooLong) return;
    if (!trimmed) {
      setBlank(true);
      input.current?.focus();
      return;
    }
    setBusy(true);
    const r = await rollbackPool({ pool, to: target.number, expect_current: current.number, reason: trimmed });
    setBusy(false);
    setExpired(!r.ok && r.status === 401);
    if (!r.ok && r.status === 401) return;
    onOutcome(classifyRollback(r, target.number));
  }

  let changes;
  if (diff.kind === "loading") changes = <Skeleton label="正在读取回滚会改哪些路由" />;
  else if (diff.kind === "none") changes = <p className="muted" data-rollback-diff="unreadable">这个池没有配发布历史的读口，读不出回滚会改哪些路由，所以不能确认。</p>;
  else if (diff.kind === "error") changes = <ReadFailed what="回滚会改哪些路由" failure={diff.failure} onRetry={retry} />;
  else if (diff.data.diff === null) changes = <p className="muted" data-rollback-diff="unreadable">看守没有给出这两条之间的差别，读不出回滚会改哪些路由，所以不能确认。</p>;
  else {
    const d = diff.data.diff;
    changes =
      diffTotal(d) === 0 ? (
        <p data-rollback-diff="same">路由没有差别：这两份的路由是一样的。回滚之后路由不会变。</p>
      ) : (
        <div className="diff" data-rollback-diff="compared">
          <p>回滚会增加 <strong>{d.added.length}</strong> 条路由，删掉 <strong>{d.removed.length}</strong> 条，改 <strong>{d.changed.length}</strong> 条：</p>
          <DiffLists diff={d} words="will" />
        </div>
      );
  }

  return (
    <form onSubmit={(e) => void send(e)} className="stack" aria-label="回滚" aria-busy={busy} noValidate>
      <dl className="kv" data-rollback="releases">
        <dt>现在在用</dt>
        <dd><Who release={current.release} number={current.number} /></dd>
        <dt>回滚到</dt>
        <dd>
          <Who release={target} number={target.number} />
          {target.has_note ? <span className="cell-sub"><Trunc value={target.note} size="lg" /></span> : null}
        </dd>
      </dl>
      <section aria-labelledby={`rb-diff-${target.number}`} className="stack">
        <h3 id={`rb-diff-${target.number}`} className="diff-h">回滚会改哪些路由</h3>
        <p className="muted">下面是 #{target.number} 的路由与现在在用的 #{current.number} 的路由之间的差别：回滚之后池里的路由就是 #{target.number} 的。</p>
        {changes}
      </section>
      <p>网关不会重启：回滚是把 #{target.number} 的快照换上去，换上去之后等网关报告已经在用。已经在处理的请求不会被切断。</p>
      <Field label="理由（必填，会记进发布历史和修改记录）" hint={`理由和你的名字一起写进发布历史的备注，最多 ${NOTE_MAX_BYTES} 个字节（一个汉字算 3 个）；这里还能写 ${Math.max(0, reasonRoom(sub) - reasonBytes(trimmed))} 个字节。`}>
        <input
          ref={input}
          value={reason}
          required
          disabled={busy}
          data-autofocus="true"
          aria-invalid={tooLong || blank ? true : undefined}
          onChange={(e) => {
            setReason(e.target.value);
            setBlank(false);
          }}
        />
      </Field>
      {tooLong ? <Notice tone="alarm">理由太长：加上你的名字之后写不进发布历史的备注，超出 {over} 个字节。请缩短。</Notice> : null}
      {blank ? <Notice tone="alarm">要写理由。它会记进发布历史和修改记录。</Notice> : null}
      <ExpiredNotice show={expired} again="确认回滚" />
      {busy ? (
        <p role="status" data-rollback="waiting">正在回滚：看守在换上去并等网关报告，通常要几秒，最多约一分半。请不要关掉这个页面。</p>
      ) : null}
      <div className="form-actions">
        <button type="button" className="btn" disabled={busy} onClick={onClose}>
          取消
        </button>
        <button type="submit" className="btn btn-danger" disabled={busy || !readable || tooLong}>
          确认回滚
        </button>
      </div>
    </form>
  );
}

// 结局：写在发布历史上面。焦点由父组件按 moveFocus 移过来（ref）。
export function RollbackOutcomeNotice({ outcome, onReload, boxRef }: { outcome: RollbackOutcome; onReload: () => void; boxRef: React.RefObject<HTMLDivElement> }) {
  return (
    <div className="panel-note" ref={boxRef} tabIndex={-1} data-rollback-outcome={outcome.kind}>
      <Notice
        tone={outcome.tone}
        action={
          outcome.kind === "unknown" ? (
            <button type="button" className="btn btn-sm" onClick={onReload}>
              重新读取发布历史
            </button>
          ) : undefined
        }
      >
        <strong>{outcome.title}。</strong> {outcome.text}
        {outcome.items ? (
          <>
            {" "}
            {outcome.itemsTitle}
            <ul>
              {outcome.items.map((i) => (
                <li key={i} className="mono">{i}</li>
              ))}
            </ul>
          </>
        ) : null}
        {outcome.todo ? <> {outcome.todo}</> : null}
        {outcome.unknownCode ? (
          <>
            {" "}
            <span className="badge tone-warn" title={`对照表里没有这个码：${outcome.unknownCode}`}>
              <span aria-hidden="true">!</span> 未收录
            </span>{" "}
            <span className="mono">{outcome.unknownCode}</span>
          </>
        ) : null}
      </Notice>
    </div>
  );
}
