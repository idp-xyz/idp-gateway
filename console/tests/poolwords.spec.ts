// 不需要浏览器的一组：池页发布历史、路由、Fabric 的话怎么写（src/pages/pool/words.ts）。码有没有在对照表里，由 tests/contracts/test_console_wording.py 核对。
import { expect, test } from "@playwright/test";
import type { ReleaseView, RouteChange, SnapshotRoute } from "../src/api";
import { canRollbackTo, checkSnapshot, parseConsoleNote, commandText, fabricStateText, fabricTone, fieldChanges, hasTemplate, publishedByFabric, releaseStateText, releaseTone, timeoutText } from "../src/pages/pool/words";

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
  expect(checkSnapshot(list, "b".repeat(12)).kind).toBe("match"); // 看守报的是前 12 位
  expect(checkSnapshot(list, "c".repeat(64), "2026-12-01T10:00:00Z").kind).toBe("mismatch"); // 看守在它生效之后看过，报的还是别的
  expect(checkSnapshot(list, undefined).kind).toBe("unknown");
  expect(checkSnapshot([rel({ current: false })], "b".repeat(64)).kind).toBe("unknown");
});

test("the keeper's 12-character digest is a prefix of the history's 64-character id: the host's real values match; short, non-hex or foreign values never do", () => {
  const full = "6f5f337bb5741e78f5f919c37741f6d94c62d934a8cbf9ace0e92491a99390a7";
  const cur = rel({ number: 13, current: true, snapshot: "6f5f337bb574", snapshot_id: full, finished_at: "2026-12-16T08:31:20Z" });
  const look = "2026-12-16T08:35:15Z";
  expect(checkSnapshot([cur], "6f5f337bb574", look).kind).toBe("match");
  expect(checkSnapshot([cur], "6F5F337BB574", look).kind).toBe("match");
  expect(checkSnapshot([cur], full, look).kind).toBe("match");
  expect(checkSnapshot([cur], "6f5f337bb575", look).kind).toBe("mismatch");
  expect(checkSnapshot([cur], "6f5f337bb575", "2026-12-16T08:31:00Z").kind).toBe("pending");
  expect(checkSnapshot([cur], "6f5f337bb575", undefined).kind).toBe("pending");
  for (const bad of ["6f5f337bb57", "6f5f", "6", "6f5f337bb57g", "6f5f337bb574 ", "6f5f337bb574" + "0".repeat(60), "sha256:6f5f337bb574"]) {
    expect(checkSnapshot([cur], bad, look).kind, bad).toBe("unknown");
  }
  // 历史那边不是完整的 64 位，也不拿来比
  expect(checkSnapshot([{ ...cur, snapshot_id: "6f5f337bb574" }], "6f5f337bb574", look).kind).toBe("unknown");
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

// ---- 池回滚的话（src/pages/pool/rollbackwords.ts）----
import type { Failure, PoolRollbackDone } from "../src/api";
import { classifyRollback, noteBytes, reasonRoom } from "../src/pages/pool/rollbackwords";

const failure = (status: number, body: Record<string, unknown>): Failure => ({ ok: false, status, message: `HTTP ${status}`, body });
const doneBody = (over: Partial<PoolRollbackDone> = {}): PoolRollbackDone => ({ result: "done", outcome: "ACTIVE", release: 7, rolled_back_to: 3, snapshot: "a", snapshot_id: "a", observed_digest: "d", history_complete: true, ...over });

test.describe("rollback outcomes in words", () => {
  test("the reason has to fit the history note with the signed-in name: bytes, not characters", () => {
    expect(noteBytes("op", "")).toBe("ops-console (op): ".length);
    expect(reasonRoom("op")).toBe(512 - "ops-console (op): ".length);
    expect(noteBytes("op", "回")).toBe("ops-console (op): ".length + 3);
  });
  test("done, with and without the last history line", () => {
    const ok = classifyRollback({ ok: true, status: 200, data: doneBody() }, 3);
    expect(ok).toMatchObject({ kind: "done", tone: "ok", reload: true });
    expect(ok.text).toContain("#7");
    const partial = classifyRollback({ ok: true, status: 200, data: doneBody({ outcome: "ACTIVE_NOT_RECORDED", history_complete: false }) }, 3);
    expect(partial).toMatchObject({ kind: "done_unrecorded", tone: "warn" });
    expect(partial.text + partial.todo).toContain("核对会补上");
  });
  test("untouched, put back, current changed, unknown and audit missing are five different things", () => {
    const untouched = classifyRollback(failure(422, { result: "rejected", error: "never_active", pool_touched: false }), 3);
    expect(untouched.kind).toBe("untouched");
    expect(untouched.text).toContain("池没有被动过");
    const back = classifyRollback(failure(422, { result: "rejected", error: "not_effective", pool_touched: true, release: 8 }), 3);
    expect(back.kind).toBe("not_effective");
    expect(back.text).not.toContain("池没有被动过");
    expect(back.text).toContain("#8");
    expect(classifyRollback(failure(409, { result: "rejected", error: "current_changed", current: 9, pool_touched: false }), 3)).toMatchObject({ kind: "current_changed", reload: true, moveFocus: true });
    for (const f of [failure(502, { error: "downstream_unreachable" }), failure(502, { error: "downstream_error", downstream_status: 500, downstream: { result: "unknown" } }), failure(502, { error: "downstream_error", downstream_status: 503, downstream: null }), failure(0, {})]) {
      const o = classifyRollback(f, 3);
      expect(o.kind).toBe("unknown");
      expect(o.title).toBe("不知道回滚做成没有");
      expect(o.text).not.toContain("失败");
    }
    const missing = classifyRollback(failure(500, { error: "change_in_effect_console_audit_not_written", downstream: { result: "done", release: 7, rolled_back_to: 3 } }), 3);
    expect(missing.kind).toBe("audit_missing");
    expect(missing.text).toContain("#7");
  });
  test("would_lose_records is the keeper's refusal: pool untouched, a plain sentence and what to do instead, the list is read again", () => {
    const o = classifyRollback(failure(422, { result: "rejected", error: "would_lose_records", pool_touched: false }), 3);
    expect(o).toMatchObject({ kind: "untouched", reload: true });
    expect(o.unknownCode).toBeUndefined();
    expect(o.text).toContain("池没有被动过");
    expect(o.text).toContain("一条也不会被记录");
    expect(o.todo).toContain("syslog");
    expect(o.todo).toContain("otlp");
    expect(o.text + o.todo).not.toContain("would_lose_records");
  });
  test("a restart-needing kind lists the settings; a code the table does not know is kept and marked", () => {
    const restart = classifyRollback(failure(422, { result: "rejected", error: "restart_required", pool_touched: false, restart: ["a", "b"] }), 3);
    expect(restart.items).toEqual(["a", "b"]);
    expect(restart.todo).toContain("gateway-control rollback");
    expect(classifyRollback(failure(422, { result: "rejected", error: "brand_new", pool_touched: false }), 3).unknownCode).toBe("brand_new");
  });
  test("too long a reason, from the keeper's code or the console's own 400", () => {
    for (const f of [failure(400, { result: "rejected", error: "reason_too_long" }), failure(400, { error: "bad_request", detail: "the reason is too long to be written into the release history" })]) {
      const o = classifyRollback(f, 3);
      expect(o.kind).toBe("invalid");
      expect(o.text).toContain("理由太长");
    }
  });
});

test.describe("snapshot agreement, console notes, who may be rolled back to", () => {
  const cur = rel({ number: 5, current: true, snapshot_id: "b".repeat(64), finished_at: "2026-12-01T09:00:00Z" });
  test("a report older than the release is pending, not a mismatch; only a later look that still differs is", () => {
    const other = "c".repeat(64);
    expect(checkSnapshot([cur], other, "2026-12-01T08:00:00Z").kind).toBe("pending");
    expect(checkSnapshot([cur], other, undefined).kind).toBe("pending");
    expect(checkSnapshot([cur], other, "2026-12-01T09:00:01Z").kind).toBe("mismatch");
    expect(checkSnapshot([cur], "b".repeat(64), "2026-12-01T08:00:00Z").kind).toBe("match");
  });
  test("the console's note form is cut at the first '): ' and anything else is left alone", () => {
    expect(parseConsoleNote("ops-console (user-1): it broke")).toEqual({ by: "user-1", reason: "it broke" });
    expect(parseConsoleNote("ops-console (user-1): fix (a): b): c")).toEqual({ by: "user-1", reason: "fix (a): b): c" });
    for (const n of ["", "gateway-fabric", "ops-console (user-1)", "ops-console (user-1): ", "ops-console (): x", "x ops-console (u): r", "ops-console u: r"]) expect(parseConsoleNote(n), n).toBeNull();
  });
  test("a release with the in-use snapshot gets no button", () => {
    const old = rel({ number: 3, state: "SUPERSEDED", snapshot_id: "a".repeat(64) });
    expect(canRollbackTo(old, cur)).toBe(true);
    expect(canRollbackTo({ ...old, snapshot_id: cur.snapshot_id }, cur)).toBe(false);
    expect(canRollbackTo(cur, cur)).toBe(false);
    expect(canRollbackTo(rel({ recorded_state: "FAILED", snapshot_id: "d".repeat(64) }), cur)).toBe(false);
  });
});
