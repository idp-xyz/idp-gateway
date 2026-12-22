// 一个池那一行里的线：量出各个节点的位置，画贝塞尔曲线，线宽是请求数（开方）。
// 位置写在 d、stroke-width 这些 SVG 属性里，不写 style（CSP 与测试都不许页面上有 style 属性）。
// 只是图：读屏跳过它，数字在节点里。
import { useLayoutEffect, useRef, useState, type RefObject } from "react";
import { flowWidth, stack, type Flow } from "./model";

type Path = { key: string; d: string; w: number; zero: boolean; owner?: string };

export function Edges({ lane, flows, max, focus }: { lane: RefObject<HTMLElement>; flows: Flow[]; max: number; focus: string | null }) {
  const [paths, setPaths] = useState<Path[]>([]);
  const last = useRef("");
  const measure = useRef<() => void>(() => undefined);
  // 每次渲染都重新量：同一行里多一条封禁、几个操作后到，节点就挪了位置，而这一行的大小可以没有变。量出来一样就不再画。
  useLayoutEffect(() => {
    const el = lane.current;
    if (!el) return;
    measure.current = () => {
      const base = el.getBoundingClientRect();
      const box = new Map<string, DOMRect>();
      el.querySelectorAll<HTMLElement>("[data-port]").forEach((n) => box.set(n.dataset.port!, n.getBoundingClientRect()));
      const live = flows.filter((f) => box.has(f.from) && box.has(f.to));
      const width = new Map(live.map((f) => [f, flowWidth(f.value, max)]));
      const ends = (side: "from" | "to") => {
        const at = new Map<Flow, number>();
        for (const port of new Set(live.map((f) => f[side]))) {
          const group = live.filter((f) => f[side] === port);
          const r = box.get(port)!;
          stack(group.map((f) => width.get(f)!), r.top - base.top + r.height / 2).forEach((y, i) => at.set(group[i], y));
        }
        return at;
      };
      const y1 = ends("from");
      const y2 = ends("to");
      const next = live.map((f) => {
        const x1 = box.get(f.from)!.right - base.left;
        const x2 = box.get(f.to)!.left - base.left;
        const mid = (x1 + x2) / 2;
        const n = (v: number) => Math.round(v * 10) / 10;
        return { key: `${f.from}>${f.to}`, w: width.get(f)!, zero: f.value <= 0, owner: f.owner, d: `M${n(x1)} ${n(y1.get(f)!)}C${n(mid)} ${n(y1.get(f)!)} ${n(mid)} ${n(y2.get(f)!)} ${n(x2)} ${n(y2.get(f)!)}` };
      });
      const sig = JSON.stringify(next);
      if (sig === last.current) return;
      last.current = sig;
      setPaths(next);
    };
    measure.current();
  });
  useLayoutEffect(() => {
    if (!lane.current) return;
    const ro = new ResizeObserver(() => measure.current());
    ro.observe(lane.current);
    return () => ro.disconnect();
  }, [lane]);
  return (
    <svg className="edges" aria-hidden="true" focusable="false">
      {paths.map((p) => (
        <path key={p.key} d={p.d} strokeWidth={p.w} className={`edge${p.zero ? " edge-zero" : ""}${focus && p.owner ? (p.owner === focus ? " edge-on" : " edge-off") : ""}`} />
      ))}
    </svg>
  );
}
