// 写操作的结局怎么给人看：成功是一行话，失败按 writes.ts 分类，每一种非常规的结局有固定的话。
import { useEffect, useState } from "react";
import { loginUrl } from "./api";
import type { WriteProblem } from "./writes";
import { Notice } from "./ui";

// 登录过期时填了一半的东西不能丢：在新标签页登录，这一页原样留着，回来再点一次。
const LoginAgain = () => <a href={loginUrl()} target="_blank" rel="noopener">在新标签页重新登录</a>;

export function ProblemNotice({ problem }: { problem: WriteProblem | null }) {
  if (!problem) return null;
  return (
    <Notice tone={problem.tone}>
      <strong>{problem.title}。</strong> {problem.text}
      {problem.todo ? <> {problem.todo}</> : null}
      {problem.kind === "expired" ? <> <LoginAgain /></> : null}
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

// 确认框里登录过期：框不关、理由还在。again 是要再点一次的那个按钮。
export function ExpiredNotice({ show, again }: { show: boolean; again: string }) {
  if (!show) return null;
  return (
    <Notice tone="alarm">
      <strong>登录已过期。</strong> 这次没有改，你填的还在。<LoginAgain />，回到这里再点一次「{again}」。
    </Notice>
  );
}

// 页面上一块「刚才做了什么」：成功一行，失败（含非常规结局）一块。
// 它在页面最上面，往下滚了也贴在顶栏下面（.write-result 是 sticky），所以在长页面的下半截点的操作也看得到结果；看完可以关掉。
export function WriteResult({ done, problem }: { done: string; problem: WriteProblem | null }) {
  const [closed, setClosed] = useState(false);
  useEffect(() => setClosed(false), [done, problem]);
  if (closed || (!done && !problem)) return null;
  return (
    <div className="write-result">
      {done ? <Notice>{done}</Notice> : null}
      <ProblemNotice problem={problem} />
      <button type="button" className="btn btn-sm" onClick={() => setClosed(true)}>知道了</button>
    </div>
  );
}
