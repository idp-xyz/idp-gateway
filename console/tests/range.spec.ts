// 时间范围：预设、自定义的起止、校验、往前往后挪、写成话。纯函数，直接测（src/range.ts）。
// 机器的时区不管是什么，填的都是本地时间：用 new Date(年, 月, 日, …) 造「现在」。
import { expect, test } from "@playwright/test";
import { ANY, CUSTOM, D7, H1, H24, RECORD_PRESETS, TRAFFIC_PRESETS, checkRange, inWindow, quickRange, rangeParams, rangeText, readRange, shiftRange, toCustom, windowOf, type Range } from "../src/range";

const NOW = new Date(2026, 11, 23, 15, 20, 30); // 星期三
const custom = (from: string, to: string): Range => ({ id: CUSTOM, from, to });
const preset = (id: string): Range => ({ id, from: "", to: "" });
const HOUR = 3600_000;

test("the address: unknown ids fall back, the default is not written, a custom range is written as local times", () => {
  expect(readRange(new URLSearchParams("range=3w"), RECORD_PRESETS, ANY.id)).toEqual(preset("all"));
  expect(readRange(new URLSearchParams("range=7d"), RECORD_PRESETS, ANY.id)).toEqual(preset("7d"));
  const r = custom("2026-12-20T09:00", "");
  expect(readRange(new URLSearchParams("range=custom&since=2026-12-20T09:00"), RECORD_PRESETS, ANY.id)).toEqual(r);
  expect(rangeParams(r, ANY.id)).toEqual({ range: "custom", since: "2026-12-20T09:00", until: undefined });
  expect(rangeParams(preset("all"), ANY.id)).toEqual({ range: undefined, since: undefined, until: undefined });
  // 别人发来的带 Z 的：换成这里的本地时间，还是同一刻
  const z = readRange(new URLSearchParams("range=custom&since=2026-12-20T01:00Z&until=2026-12-20T02:00Z"), TRAFFIC_PRESETS, H1.id);
  expect(new Date(z.from).getTime()).toBe(Date.parse("2026-12-20T01:00:00Z"));
});

test("a preset is the time up to now; seven days never asks for more than seven days; 'any' asks for nothing", () => {
  const hour = windowOf(preset("1h"), TRAFFIC_PRESETS, NOW);
  expect(hour.until).toEqual(NOW);
  expect(hour.since!.getSeconds()).toBe(0);
  const span = NOW.getTime() - hour.since!.getTime();
  expect(span).toBeGreaterThanOrEqual(HOUR);
  expect(span).toBeLessThan(HOUR + 60_000);
  const week = windowOf(preset("7d"), TRAFFIC_PRESETS, NOW);
  expect(week.until!.getTime() - week.since!.getTime()).toBeLessThanOrEqual(168 * HOUR);
  expect(windowOf(preset("all"), RECORD_PRESETS, NOW)).toEqual({});
});

test("what was typed: each mistake names its field; an open end is fine only where the reader allows it", () => {
  const free = { bounded: false };
  const strict = { bounded: true };
  expect(checkRange(custom("2026-12-20T09:00", ""), free, NOW)).toBeNull();
  expect(checkRange(custom("", ""), free, NOW)).toBeNull();
  expect(checkRange(custom("2026-12-20T09:00", ""), strict, NOW)).toEqual({ field: "to", text: "要填结束时间" });
  expect(checkRange(custom("", "2026-12-20T09:00"), strict, NOW)?.field).toBe("from");
  expect(checkRange(custom("2026-12-20T09:00", "2026-12-20T09:00"), free, NOW)).toEqual({ field: "to", text: "结束时间要晚于开始时间" });
  expect(checkRange(custom("2027-01-01T00:00", ""), free, NOW)).toEqual({ field: "from", text: "开始时间还没有到" });
  expect(checkRange(custom("2026-12-10T00:00", "2026-12-17T00:00"), strict, NOW)).toBeNull();
  expect(checkRange(custom("2026-12-10T00:00", "2026-12-17T00:01"), strict, NOW)?.text).toBe("时间范围最多 7 天");
  expect(checkRange(custom("2026-01-10T00:00", "2026-12-17T00:01"), free, NOW)).toBeNull();
});

test("switching to custom keeps the same stretch, and it passes the check for every preset", () => {
  for (const p of TRAFFIC_PRESETS) {
    const c = toCustom(preset(p.id), TRAFFIC_PRESETS, NOW);
    expect(c.id).toBe(CUSTOM);
    expect(checkRange(c, { bounded: true }, NOW), p.id).toBeNull();
    // 最新的几十秒没有丢
    expect(new Date(c.to).getTime(), p.id).toBeGreaterThanOrEqual(NOW.getTime());
  }
  expect(toCustom(preset(ANY.id), RECORD_PRESETS, NOW)).toEqual(custom("", ""));
});

test("one step back and one step on: same length, no gap, never wholly in the future, nothing to move when an end is open", () => {
  const day = custom("2026-12-20T00:00", "2026-12-21T00:00");
  expect(shiftRange(day, RECORD_PRESETS, -1, NOW)).toEqual(custom("2026-12-19T00:00", "2026-12-20T00:00"));
  expect(shiftRange(day, RECORD_PRESETS, 1, NOW)).toEqual(custom("2026-12-21T00:00", "2026-12-22T00:00"));
  expect(shiftRange(preset(H24.id), RECORD_PRESETS, 1, NOW)).toBeNull();
  expect(shiftRange(preset(H24.id), RECORD_PRESETS, -1, NOW)).not.toBeNull();
  expect(shiftRange(preset(ANY.id), RECORD_PRESETS, -1, NOW)).toBeNull();
  expect(shiftRange(custom("2026-12-20T00:00", ""), RECORD_PRESETS, -1, NOW)).toBeNull();
  const week = shiftRange(preset(D7.id), TRAFFIC_PRESETS, -1, NOW)!;
  expect(checkRange(week, { bounded: true }, NOW)).toBeNull();
});

test("whole days: today, yesterday, this week from Monday, this month; across a year too", () => {
  expect(quickRange("today", NOW)).toEqual(custom("2026-12-23T00:00", "2026-12-24T00:00"));
  expect(quickRange("yesterday", NOW)).toEqual(custom("2026-12-22T00:00", "2026-12-23T00:00"));
  expect(quickRange("week", NOW)).toEqual(custom("2026-12-21T00:00", "2026-12-28T00:00"));
  expect(quickRange("month", NOW)).toEqual(custom("2026-12-01T00:00", "2027-01-01T00:00"));
  // 星期天属于上一个星期一开始的那一周
  expect(quickRange("week", new Date(2026, 11, 27, 1))).toEqual(custom("2026-12-21T00:00", "2026-12-28T00:00"));
  expect(quickRange("yesterday", new Date(2027, 0, 1, 1))).toEqual(custom("2026-12-31T00:00", "2027-01-01T00:00"));
});

test("in words, and whether a moment is inside: the start counts, the end does not", () => {
  expect(rangeText(preset("24h"), RECORD_PRESETS, NOW)).toBe("最近 24 小时");
  expect(rangeText(preset("all"), RECORD_PRESETS, NOW)).toBe("不限时间");
  expect(rangeText(custom("2026-12-20T09:00", "2026-12-21T18:30"), RECORD_PRESETS, NOW)).toBe("12-20 09:00 到 12-21 18:30");
  expect(rangeText(custom("2025-12-20T09:00", ""), RECORD_PRESETS, NOW)).toBe("2025-12-20 09:00 之后");
  const w = { since: new Date(2026, 11, 20), until: new Date(2026, 11, 21) };
  expect(inWindow(w.since.toISOString(), w)).toBe(true);
  expect(inWindow(w.until.toISOString(), w)).toBe(false);
  expect(inWindow(undefined, w)).toBe(false);
  expect(inWindow("not a time", w)).toBe(false);
  expect(inWindow(undefined, {})).toBe(true);
});
