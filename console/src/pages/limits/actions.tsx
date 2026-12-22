// 封禁、解封、单独限额、停用、恢复：总览的图、请求的详情、调用方的详情共用这一套确认框，在哪一页点的就在哪一页做完，不必换到「限流与封禁」页。
// 用法：const act = useActions(做完之后重读什么)；act.start(...) 开框，把 act.result 放在页面最上面，act.dialogs 放在哪里都行。
import { useRef, useState, type ReactNode } from "react";
import type { Block } from "../../api";
import type { WriteProblem } from "../../writes";
import { WriteResult } from "../../writeui";
import { RemoveDialog } from "./BlocksTab";
import { RestoreDialog, StopDialog, type Kind, type Row } from "./EgressTab";
import { QuickBlock, type BlockTarget } from "./QuickBlock";
import { QuickLimit, type LimitTarget } from "./QuickLimit";

export type Ask =
  | { type: "block"; target: BlockTarget }
  | { type: "unblock"; pool: string; block: Block }
  | { type: "limit"; target: LimitTarget }
  | { type: "stop"; pool: string; kind: Kind; name: string }
  | { type: "restore"; pool: string; row: Row };

export type Actions = { start: (a: Ask) => void; copy: (value: string) => void; result: ReactNode; dialogs: ReactNode };

export function useActions(onChanged: () => void): Actions {
  const [ask, setAsk] = useState<Ask | null>(null);
  const [done, setDone] = useState("");
  const [problem, setProblem] = useState<WriteProblem | null>(null);
  const changed = useRef(onChanged);
  changed.current = onChanged;
  const say = (text: string, p: WriteProblem | null) => {
    setDone(text);
    setProblem(p);
  };
  const cancel = () => setAsk(null);
  const finished = (text: string, p: WriteProblem | null) => {
    setAsk(null);
    say(text, p);
    if (!p || p.reread) changed.current();
  };
  const unblock = ask?.type === "unblock" ? ask : null;
  const stop = ask?.type === "stop" ? ask : null;
  const restore = ask?.type === "restore" ? ask : null;
  return {
    start: (a) => {
      say("", null);
      setAsk(a);
    },
    // 剪贴板接口只在安全上下文里有，也可能被拒：那时把值写出来，让人自己选中复制
    copy: (value) => {
      say("", null);
      void Promise.resolve()
        .then(() => navigator.clipboard.writeText(value))
        .then(() => say(`已复制 ${value}`, null), () => say("", { kind: "other", tone: "warn", reread: false, title: "浏览器不让自动复制", text: `请选中后按 Ctrl+C：${value}` }));
    },
    result: <WriteResult done={done} problem={problem} />,
    dialogs: (
      <>
        <QuickBlock target={ask?.type === "block" ? ask.target : null} onClose={cancel} onFinished={finished} />
        <QuickLimit target={ask?.type === "limit" ? ask.target : null} onClose={cancel} onFinished={finished} />
        <RemoveDialog pool={unblock?.pool ?? ""} block={unblock?.block ?? null} onClose={cancel} onFinished={finished} />
        <StopDialog pool={stop?.pool ?? ""} open={!!stop} initial={stop ? { kind: stop.kind, name: stop.name } : undefined} onClose={cancel} onFinished={finished} />
        <RestoreDialog pool={restore?.pool ?? ""} row={restore?.row ?? null} onClose={cancel} onFinished={finished} />
      </>
    ),
  };
}
