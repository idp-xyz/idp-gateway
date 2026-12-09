// 不需要浏览器的一组：池页发布历史、路由、Fabric 的话怎么写（src/pages/pool/words.ts）。码有没有在对照表里，由 tests/contracts/test_console_wording.py 核对。
import { expect, test } from "@playwright/test";
import type { ReleaseView, RouteChange, SnapshotRoute } from "../src/api";
import { checkSnapshot, commandText, fabricStateText, fabricTone, fieldChanges, hasTemplate, publishedByFabric, releaseStateText, releaseTone, timeoutText } from "../src/pages/pool/words";

const rel = (over: Partial<ReleaseView>): ReleaseView => ({
  number: 1, state: "ACTIVE", recorded_state: "ACTIVE", started_at: "", finished_at: "", command: "publish", initiator_workload: "", initiator_account: "", has_note: false, note: "",
  snapshot: "aaaaaaaaaaaa", snapshot_id: "a".repeat(64), current: false, reason: "", ...over,
});
const route = (over: Partial<SnapshotRoute>): SnapshotRoute => ({ name: "r", method: "GET", path_match: "exact", path: "/p", backend: "h:1", timeout: "9s", ...over });

test("states and commands are words, never the codes; a rollback says where to", () => {
  for (const s of ["STAGED", "APPLYING", "OBSERVING", "ACTIVE", "FAILED", "UNKNOWN", "OVERTAKEN", "SUPERSEDED"]) expect(releaseStateText(s), s).not.toMatch(/[A-Z]{4,}/);
  expect(releaseStateText("ACTIVE")).toBe("生效中");
  expect(releaseStateText("SUPERSEDED")).toBe("已被取代");
  expect(releaseStateText("FAILED")).toBe("没有生效");
  expect(releaseTone("ACTIVE")).toBe("ok");
  expect(releaseTone("FAILED")).toBe("alarm");
  expect(releaseTone("SUPERSEDED")).toBe("unknown");
  expect(commandText(rel({ command: "publish" }))).toBe("发布");
  expect(commandText(rel({ command: "restart" }))).toBe("重启");
  expect(commandText(rel({ command: "rollback", rolled_back_to: 3 }))).toBe("回滚到 #3");
});

test("only a publish with gateway-fabric's own note is a Fabric release; a person's note that says so is not enough on another command", () => {
  expect(publishedByFabric({ command: "publish", note: "gateway-fabric" })).toBe(true);
  expect(publishedByFabric({ command: "publish", note: "by hand" })).toBe(false);
  expect(publishedByFabric({ command: "rollback", note: "gateway-fabric" })).toBe(false);
});

test("the history and the keeper must report the same snapshot: match, mismatch, and not known (never taken for a match)", () => {
  const list = [rel({ number: 3, current: true, snapshot_id: "b".repeat(64) }), rel({ number: 2 })];
  expect(checkSnapshot(list, "b".repeat(64)).kind).toBe("match");
  expect(checkSnapshot(list, "c".repeat(64)).kind).toBe("mismatch");
  expect(checkSnapshot(list, undefined).kind).toBe("unknown");
  expect(checkSnapshot([rel({ current: false })], "b".repeat(64)).kind).toBe("unknown");
});

test("timeouts and the template note", () => {
  expect(timeoutText("9s")).toBe("9 秒");
  expect(timeoutText("500ms")).toBe("500 毫秒");
  expect(timeoutText("2m")).toBe("2 分钟");
  expect(timeoutText("")).toBe("—");
  expect(timeoutText("soon")).toBe("soon");
  expect(hasTemplate([route({}), route({ path: "/a/{*}/b", path_match: "template" })])).toBe(true);
  expect(hasTemplate([route({})])).toBe(false);
});

test("a changed field is told as from what to what, in words", () => {
  const change: RouteChange = {
    name: "r", fields: ["timeout", "path"],
    before: route({ timeout: "9s", path: "/a" }), after: route({ timeout: "20s", path: "/b" }),
  };
  expect(fieldChanges(change)).toEqual([
    { field: "timeout", label: "超时", before: "9 秒", after: "20 秒" },
    { field: "path", label: "路径", before: "/a", after: "/b" },
  ]);
});

test("Fabric states are words and the tone follows how it ended", () => {
  for (const s of ["DRAFT", "ACTIVE", "REJECTED", "PARTIAL", "REVOKED"]) expect(fabricStateText(s), s).not.toMatch(/[A-Z]{4,}/);
  expect(fabricTone({ state: "ACTIVE", terminal: true })).toBe("ok");
  expect(fabricTone({ state: "REJECTED", terminal: true })).toBe("alarm");
  expect(fabricTone({ state: "PARTIAL", terminal: false })).toBe("warn");
});
