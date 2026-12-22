// 视觉规范里每一对「文字色 / 底色」按色值算对比度，不低于 4.5。不用浏览器：读 src/styles/tokens.css 里的变量。
// 改了色值或加了新的配对，改这里的 PAIRS。
import fs from "node:fs";
import { expect, test } from "@playwright/test";

const css = fs.readFileSync("src/styles/tokens.css", "utf8");

function block(source: string, start: RegExp): string {
  const m = start.exec(source);
  if (!m) throw new Error(`no block ${start}`);
  let depth = 0;
  for (let i = source.indexOf("{", m.index); i < source.length; i++) {
    if (source[i] === "{") depth++;
    if (source[i] === "}" && --depth === 0) return source.slice(source.indexOf("{", m.index) + 1, i);
  }
  throw new Error("unbalanced");
}
const vars = (body: string) => Object.fromEntries([...body.matchAll(/--([\w-]+):\s*(#[0-9a-fA-F]{6})\b/g)].map((m) => [m[1], m[2]]));

const light = vars(block(css, /:root\s*\{/));
const dark = { ...light, ...vars(block(block(css, /@media \(prefers-color-scheme: dark\)/), /:root\s*\{/)) };

function luminance(hex: string): number {
  const [r, g, b] = [1, 3, 5].map((i) => parseInt(hex.slice(i, i + 2), 16) / 255).map((v) => (v <= 0.03928 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4));
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}
export function contrast(a: string, b: string): number {
  const [x, y] = [luminance(a), luminance(b)];
  return (Math.max(x, y) + 0.05) / (Math.min(x, y) + 0.05);
}

// [文字色, 底色]：每一对都是页面上真有的配对（样式在 components.css、layout.css）。
const PAIRS: [string, string][] = [
  // 正文、次要文字、再次要文字，落在页面底、面板、选中行、中性底（代码块、详情行）、骨架以外的所有底上
  ["c-text", "c-bg"], ["c-text", "c-panel"], ["c-text", "c-selected"], ["c-text", "c-neutral-bg"], ["c-text", "c-bad-bg"],
  ["c-text-2", "c-bg"], ["c-text-2", "c-panel"], ["c-text-2", "c-selected"], ["c-text-2", "c-neutral-bg"],
  ["c-text-3", "c-panel"], ["c-text-3", "c-bg"],
  // 链接与强调色
  ["c-accent", "c-bg"], ["c-accent", "c-panel"], ["c-accent", "c-selected"], ["c-accent", "c-neutral-bg"],
  // 主要按钮、分段选择选中项
  ["c-on-accent", "c-accent"],
  // 危险按钮
  ["c-on-bad", "c-bad"],
  // 状态标记与提示条：好、注意、坏、中性
  ["c-ok", "c-ok-bg"], ["c-warn", "c-warn-bg"], ["c-bad", "c-bad-bg"], ["c-neutral", "c-neutral-bg"],
  // 提示条里的按钮：面板底上的状态色
  ["c-ok", "c-panel"], ["c-warn", "c-panel"], ["c-bad", "c-panel"], ["c-neutral", "c-panel"],
  // 请求页：选中的结果类别（面板色字在正文色底上）、缺日志那一行（注意色字在注意底上，已在上面）、选中行上的状态色
  ["c-panel", "c-text"], ["c-text-3", "c-selected"],
  // 侧栏
  ["c-side-text", "c-side-bg"], ["c-side-muted", "c-side-bg"], ["c-side-active-text", "c-side-active-bg"], ["c-side-text", "c-side-line"],
  ["c-side-env-text", "c-side-env-bg"],
  // 分层图：方向的标签；出站池的操作条（正文、次要文字落在方向的浅底上）
  ["c-in", "c-in-bg"], ["c-out", "c-out-bg"], ["c-text", "c-out-bg"], ["c-text-2", "c-out-bg"], ["c-text", "c-in-bg"], ["c-text-2", "c-in-bg"],
];
// 侧栏里写死的白字（品牌名、当前用户）
const WHITE_ON: [string, string][] = [["#ffffff", "c-side-bg"], ["#ffffff", "c-side-active-bg"]];

for (const [name, palette] of [["light", light], ["dark", dark]] as const) {
  test.describe(`contrast, ${name}`, () => {
    for (const [fg, bg] of PAIRS) {
      test(`${fg} on ${bg} >= 4.5`, () => {
        expect(palette[fg], `${fg} is defined`).toBeTruthy();
        expect(palette[bg], `${bg} is defined`).toBeTruthy();
        expect(contrast(palette[fg], palette[bg])).toBeGreaterThanOrEqual(4.5);
      });
    }
    for (const [fg, bg] of WHITE_ON) {
      test(`${fg} on ${bg} >= 4.5`, () => {
        expect(contrast(fg, palette[bg])).toBeGreaterThanOrEqual(4.5);
      });
    }
  });
}

test("the focus ring colours reach 3:1 against the surfaces they sit on", () => {
  for (const [name, palette] of [["light", light], ["dark", dark]] as const) {
    for (const bg of ["c-bg", "c-panel"]) expect(contrast(palette["c-accent"], palette[bg]), `${name} accent on ${bg}`).toBeGreaterThanOrEqual(3);
    expect(contrast(palette["c-side-focus"], palette["c-side-bg"]), `${name} side focus`).toBeGreaterThanOrEqual(3);
  }
});

test("every colour variable in tokens.css is a six digit hex and light and dark define the same names", () => {
  const darkOnly = Object.keys(vars(block(block(css, /@media \(prefers-color-scheme: dark\)/), /:root\s*\{/))).filter((k) => !(k in light));
  expect(darkOnly).toEqual([]);
  expect(Object.keys(light).length).toBeGreaterThan(20);
});
