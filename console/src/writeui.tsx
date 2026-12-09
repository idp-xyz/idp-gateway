// 写操作的结局怎么给人看：成功是一行话，失败按 writes.ts 分类，每一种非常规的结局有固定的话。
import type { WriteProblem } from "./writes";
import { Notice } from "./ui";

export function ProblemNotice({ problem }: { problem: WriteProblem | null }) {
  if (!problem) return null;
  return (
    <Notice tone={problem.tone}>
      <strong>{problem.title}。</strong> {problem.text}
      {problem.todo ? <> {problem.todo}</> : null}
      {problem.unknownCode ? (
        <>
          {" "}
          <span className="badge tone-warn" title={`对照表里没有这个码：${problem.unknownCode}`}>
            <span aria-hidden="true">!</span> 未收录
          </span>{" "}
          <span className="mono">{problem.unknownCode}</span>
        </>
      ) : null}
    </Notice>
  );
}

// 页面上一块「刚才做了什么」：成功一行，失败（含非常规结局）一块。
export function WriteResult({ done, problem }: { done: string; problem: WriteProblem | null }) {
  return (
    <>
      {done ? <Notice>{done}</Notice> : null}
      <ProblemNotice problem={problem} />
    </>
  );
}
