package application_test

import (
	"testing"

	"go.idp.xyz/idp-gateway/internal/opsconsole/application"
)

// pool.rollback 只有控制台一行（回滚是在看守的历史里记，不经限流服务）：它自成一条事件，三种结果都在。
func TestARollbackIsAConsoleOnlyEventInEachOfItsThreeResults(t *testing.T) {
	e := newEnv(t, ingressPools("ingress")...)
	rollback := func(sec float64, result, ref string) map[string]any {
		return row("time", at(sec), "sub", owner, "role", "operator", "operation", "pool.rollback", "pool", "ingress", "target", "4",
			"reason", "checkout is broken", "result", result, "downstream_status", 200, "ref", ref)
	}
	// 限流服务那边在同一时刻有一条同一个人的改动：回滚不能被它认走。
	e.setup([]map[string]any{rollback(30, "ok", "9"), rollback(20, "refused", "current_changed"), rollback(10, "failed", "unknown"), blockAddConsole(0.4, "blk-1")},
		map[string][]map[string]any{"ingress": {blockAddLimiter(0, "blk-1")}})
	got := e.changes(t, application.ChangesQuery{})
	var seen []application.ChangeEvent
	for _, ev := range got.Events {
		if ev.Operation == "pool.rollback" {
			seen = append(seen, ev)
		}
	}
	if len(seen) != 3 {
		t.Fatalf("%d rollback events among %d", len(seen), len(got.Events))
	}
	for i, want := range []struct{ result, ref string }{{"ok", "9"}, {"refused", "current_changed"}, {"failed", "unknown"}} {
		ev := seen[i]
		if ev.Result != want.result || !ev.ViaConsole || ev.Target != "4" || ev.Reason != "checkout is broken" || ev.Pool != "ingress" || ev.LimiterRecord != nil ||
			ev.ConsoleRecord["ref"] != want.ref {
			t.Errorf("event %d: %+v", i, ev)
		}
	}
}
