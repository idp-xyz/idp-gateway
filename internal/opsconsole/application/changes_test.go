package application_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/opsconsole/application"
	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
)

func ingressPools(names ...string) []domain.Pool {
	var out []domain.Pool
	for _, n := range names {
		out = append(out, domain.Pool{Name: n, Kind: domain.KindIngress, Limiter: &domain.LimiterTarget{AdminURL: "https://x", ServerName: "l"}})
	}
	return out
}

func at(sec float64) string {
	return t0.Add(time.Duration(sec * float64(time.Second))).UTC().Format(time.RFC3339Nano)
}

func row(kv ...any) map[string]any {
	m := map[string]any{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i].(string)] = kv[i+1]
	}
	return m
}

func raw(m map[string]any) string { b, _ := json.Marshal(m); return string(b) }

const owner = "3f6a1c9e"

func blockAddConsole(sec float64, id string) map[string]any {
	return row("time", at(sec), "sub", owner, "role", "operator", "operation", "block.add", "pool", "ingress", "target", "subject:x",
		"reason", "abuse", "result", "ok", "downstream_status", 200, "ref", id)
}

func blockAddLimiter(sec float64, id string) map[string]any {
	return row("time", at(sec), "operation", "add_block", "by", owner, "reason", "abuse", "before", nil,
		"after", row("id", id, "kind", "subject", "value", "x", "reason", "abuse", "by", owner), "persisted", true)
}

func ruleConsole(sec float64, version string) map[string]any {
	return row("time", at(sec), "sub", owner, "role", "operator", "operation", "limits.upsert_rule", "pool", "ingress", "target", "r1",
		"reason", "tighten", "result", "ok", "downstream_status", 200, "ref", version)
}

func ruleLimiter(sec float64, version string) map[string]any {
	return row("time", at(sec), "operation", "upsert_rule", "by", owner, "reason", "tighten",
		"before", row("id", "r1", "max_requests", 60), "after", row("id", "r1", "max_requests", 30), "version", version, "persisted", true)
}

// setup 放进两边的行（各自新的在前）。
func (e *env) setup(console []map[string]any, limiter map[string][]map[string]any) {
	e.journal.rows = console
	for pool, rows := range limiter {
		var lines []string
		for _, r := range rows {
			lines = append(lines, raw(r))
		}
		e.limiter.changes[pool] = lines
	}
}

func (e *env) changes(t *testing.T, q application.ChangesQuery) application.ChangesResult {
	t.Helper()
	got, err := e.svc.Changes(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestOneBlockIsOneEvent(t *testing.T) {
	e := newEnv(t, ingressPools("ingress")...)
	e.setup([]map[string]any{blockAddConsole(0.4, "blk-1")}, map[string][]map[string]any{"ingress": {blockAddLimiter(0, "blk-1")}})
	got := e.changes(t, application.ChangesQuery{})
	if len(got.Records) != 2 || len(got.Events) != 1 {
		t.Fatalf("records %d events %d", len(got.Records), len(got.Events))
	}
	ev := got.Events[0]
	if !ev.ViaConsole || ev.Sub != owner || ev.Role != "operator" || ev.Pool != "ingress" || ev.Operation != "block.add" || ev.Target != "subject:x" ||
		ev.Reason != "abuse" || ev.Result != "ok" || ev.Time != at(0.4) {
		t.Fatalf("%+v", ev)
	}
	if ev.Before != nil || ev.After == nil || ev.After.(map[string]any)["id"] != "blk-1" {
		t.Fatalf("before %v after %v", ev.Before, ev.After)
	}
	if ev.ConsoleRecord["ref"] != "blk-1" || ev.LimiterRecord["operation"] != "add_block" {
		t.Fatalf("raw rows: %v %v", ev.ConsoleRecord, ev.LimiterRecord)
	}
	if _, tagged := ev.LimiterRecord["source"]; tagged {
		t.Fatal("the raw limiter row must be the row as the limiter wrote it")
	}
}

func TestUnblockPairsOnBeforeID(t *testing.T) {
	e := newEnv(t, ingressPools("ingress")...)
	c := row("time", at(1), "sub", owner, "role", "operator", "operation", "block.remove", "pool", "ingress", "target", "blk-1", "reason", "ok again", "result", "ok", "ref", "blk-1")
	l := row("time", at(0.9), "operation", "remove_block", "by", owner, "reason", "ok again", "before", row("id", "blk-1", "kind", "subject", "value", "x"), "after", nil, "persisted", true)
	e.setup([]map[string]any{c}, map[string][]map[string]any{"ingress": {l}})
	got := e.changes(t, application.ChangesQuery{})
	if len(got.Events) != 1 || got.Events[0].Before == nil || got.Events[0].After != nil || !got.Events[0].ViaConsole {
		t.Fatalf("%+v", got.Events)
	}
}

func TestOneRuleChangeIsOneEventWithBeforeAndAfter(t *testing.T) {
	e := newEnv(t, ingressPools("ingress")...)
	e.setup([]map[string]any{ruleConsole(0.2, "v2")}, map[string][]map[string]any{"ingress": {ruleLimiter(0.1, "v2")}})
	got := e.changes(t, application.ChangesQuery{})
	if len(got.Events) != 1 {
		t.Fatalf("%d events", len(got.Events))
	}
	ev := got.Events[0]
	if ev.Operation != "limits.upsert_rule" || ev.Before.(map[string]any)["max_requests"] != float64(60) && ev.Before.(map[string]any)["max_requests"] != 60 {
		t.Fatalf("%+v", ev)
	}
	if ev.After.(map[string]any)["max_requests"] == ev.Before.(map[string]any)["max_requests"] {
		t.Fatalf("before and after must differ: %+v", ev)
	}
}

// 重复封禁被下游拒绝（409）：只有控制台一行，是一条，不带改后。
func TestADuplicateBlockRefusedIsOneEventWithoutAfter(t *testing.T) {
	e := newEnv(t, ingressPools("ingress")...)
	refused := blockAddConsole(5, "already_blocked")
	refused["result"], refused["downstream_status"] = "refused", 409
	e.setup([]map[string]any{refused, blockAddConsole(0.4, "blk-1")}, map[string][]map[string]any{"ingress": {blockAddLimiter(0, "blk-1")}})
	got := e.changes(t, application.ChangesQuery{})
	if len(got.Events) != 2 {
		t.Fatalf("%d events", len(got.Events))
	}
	ev := got.Events[0]
	if ev.Result != "refused" || ev.After != nil || ev.Before != nil || ev.LimiterRecord != nil || !ev.ViaConsole || ev.ConsoleRecord["ref"] != "already_blocked" {
		t.Fatalf("%+v", ev)
	}
	b, _ := json.Marshal(ev)
	if strings.Contains(string(b), `"after"`) || !strings.Contains(string(b), `"limiter_record":null`) {
		t.Fatalf("the refused event must carry no after and an explicit null limiter record: %s", b)
	}
	if got.Events[1].Result != "ok" || got.Events[1].After == nil {
		t.Fatalf("the first block: %+v", got.Events[1])
	}
}

// 出站的撤销与封禁：本来就只有控制台一行。
func TestEgressChangesAreSingleRowEvents(t *testing.T) {
	e := newEnv(t, append(ingressPools("ingress"), domain.Pool{Name: "wan", Kind: domain.KindEgress})...)
	c := row("time", at(0), "sub", owner, "role", "operator", "operation", "account.revoke", "pool", "wan", "target", "acct", "reason", "leak", "result", "ok", "ref", "REVOKED")
	e.setup([]map[string]any{c}, map[string][]map[string]any{"ingress": {}})
	got := e.changes(t, application.ChangesQuery{})
	if len(got.Events) != 1 || got.Events[0].Operation != "account.revoke" || got.Events[0].LimiterRecord != nil || !got.Events[0].ViaConsole {
		t.Fatalf("%+v", got.Events)
	}
}

// 查看者调写口：到下游之前就是 403，今天不记审计行。所以没有这样的事件；
// 如果以后记了（result 是 forbidden），照实说。
func TestAForbiddenAttemptIsOneEventWhenItIsRecorded(t *testing.T) {
	e := newEnv(t, ingressPools("ingress")...)
	c := row("time", at(0), "sub", "viewer-1", "role", "viewer", "operation", "block.add", "pool", "ingress", "target", "subject:x", "reason", "try", "result", "forbidden")
	e.setup([]map[string]any{c}, map[string][]map[string]any{"ingress": {}})
	got := e.changes(t, application.ChangesQuery{})
	if len(got.Events) != 1 || got.Events[0].Result != "forbidden" || got.Events[0].Role != "viewer" || got.Events[0].After != nil {
		t.Fatalf("%+v", got.Events)
	}
	// 认不得的 result 不照抄，是 unknown。
	c["result"] = "weird"
	if got := e.changes(t, application.ChangesQuery{}); got.Events[0].Result != "unknown" {
		t.Fatalf("%+v", got.Events[0])
	}
}

// 只有限流服务一行：不是经控制台改的。
func TestALimiterRowWithoutAConsoleRowIsMarked(t *testing.T) {
	e := newEnv(t, ingressPools("ingress")...)
	l := row("time", at(0), "operation", "upsert_rule", "by", "install-script", "reason", "new limits file",
		"before", nil, "after", row("id", "r9"), "version", "v9", "persisted", true)
	e.setup(nil, map[string][]map[string]any{"ingress": {l}})
	got := e.changes(t, application.ChangesQuery{})
	if len(got.Events) != 1 {
		t.Fatalf("%d", len(got.Events))
	}
	ev := got.Events[0]
	if ev.ViaConsole || ev.ConsoleRecord != nil || ev.LimiterRecord == nil || ev.Sub != "install-script" || ev.Role != "" || ev.Operation != "limits.upsert_rule" ||
		ev.Pool != "ingress" || ev.Target != "r9" || ev.Result != "ok" {
		t.Fatalf("%+v", ev)
	}
	b, _ := json.Marshal(ev)
	if !strings.Contains(string(b), `"via_console":false`) || !strings.Contains(string(b), `"console_record":null`) {
		t.Fatalf("%s", b)
	}
}

// 对不上的条件：by、理由、池、操作、时间、ref，少一样就各自成条。
func TestRowsThatDoNotMatchStayApart(t *testing.T) {
	mods := map[string]func(c, l map[string]any){
		"another by":      func(c, l map[string]any) { l["by"] = "someone-else" },
		"another reason":  func(c, l map[string]any) { l["reason"] = "different" },
		"too far in time": func(c, l map[string]any) { l["time"] = at(0.4 - 30) },
		"another ref":     func(c, l map[string]any) { c["ref"] = "blk-other" },
		"another op":      func(c, l map[string]any) { l["operation"] = "remove_block" },
		"another pool":    func(c, l map[string]any) { c["pool"] = "ingress2" },
	}
	for name, mod := range mods {
		e := newEnv(t, ingressPools("ingress", "ingress2")...)
		c, l := blockAddConsole(0.4, "blk-1"), blockAddLimiter(0, "blk-1")
		mod(c, l)
		e.setup([]map[string]any{c}, map[string][]map[string]any{"ingress": {l}, "ingress2": {}})
		got := e.changes(t, application.ChangesQuery{})
		if len(got.Events) != 2 {
			t.Errorf("%s: %d events, want the two rows apart", name, len(got.Events))
		}
	}
	// 时间正好在窗口里：对得上。
	e := newEnv(t, ingressPools("ingress")...)
	e.setup([]map[string]any{blockAddConsole(0+application.PairWindow.Seconds(), "blk-1")}, map[string][]map[string]any{"ingress": {blockAddLimiter(0, "blk-1")}})
	if got := e.changes(t, application.ChangesQuery{}); len(got.Events) != 1 {
		t.Fatalf("%d", len(got.Events))
	}
}

// 一行能对上不止一行：按时间最近的一对一。同一个版本号出现两次（改回去），两次改动各自对到自己那一行。
func TestAmbiguousRowsPairNearestOneToOne(t *testing.T) {
	e := newEnv(t, ingressPools("ingress")...)
	consoleRows := []map[string]any{ruleConsole(2, "v1"), ruleConsole(0, "v1")}
	limiterRows := []map[string]any{ruleLimiter(3, "v1"), ruleLimiter(1, "v1")}
	e.setup(consoleRows, map[string][]map[string]any{"ingress": limiterRows})
	got := e.changes(t, application.ChangesQuery{})
	if len(got.Events) != 2 {
		t.Fatalf("%d events", len(got.Events))
	}
	for _, ev := range got.Events {
		if ev.LimiterRecord == nil || !ev.ViaConsole {
			t.Fatalf("both must be paired: %+v", ev)
		}
	}
	// 控制台 t=2 对限流 t=3，控制台 t=0 对限流 t=1。
	if got.Events[0].LimiterRecord["time"] != at(3) || got.Events[1].LimiterRecord["time"] != at(1) {
		t.Fatalf("%v / %v", got.Events[0].LimiterRecord["time"], got.Events[1].LimiterRecord["time"])
	}
	// 两行控制台只有一行限流服务：多出的那行控制台自己成条，限流服务的那一行只用一次。
	e2 := newEnv(t, ingressPools("ingress")...)
	// 控制台的两行排在前后都行（这里故意把远的排在前面）：限流服务的那一行给最近的，不是先到的。
	e2.setup([]map[string]any{ruleConsole(0, "v1"), ruleConsole(2, "v1")}, map[string][]map[string]any{"ingress": {ruleLimiter(1.9, "v1")}})
	got = e2.changes(t, application.ChangesQuery{})
	paired := 0
	for _, ev := range got.Events {
		if ev.LimiterRecord != nil {
			paired++
			if ev.ConsoleRecord["time"] != at(2) {
				t.Fatalf("paired with the farther console row: %v", ev.ConsoleRecord["time"])
			}
		}
	}
	if len(got.Events) != 2 || paired != 1 {
		t.Fatalf("%d events, %d paired", len(got.Events), paired)
	}
}

// 控制台记 failed（超时、或者「已生效但没存盘」）而限流服务其实做了：不能被标成「不是经控制台改的」。
func TestAFailedConsoleRowPairsWithTheLimiterRowItProducedEvenWithoutAUsableRef(t *testing.T) {
	e := newEnv(t, ingressPools("ingress")...)
	c := blockAddConsole(0.5, "block_in_effect_not_persisted")
	c["result"], c["downstream_status"] = "failed", 502
	l := blockAddLimiter(0, "blk-9")
	l["persisted"] = false
	e.setup([]map[string]any{c}, map[string][]map[string]any{"ingress": {l}})
	got := e.changes(t, application.ChangesQuery{})
	if len(got.Events) != 1 || got.Events[0].Result != "failed" || got.Events[0].After == nil || !got.Events[0].ViaConsole {
		t.Fatalf("%+v", got.Events)
	}
	// 但 ok 的行没有 ref 就不凭猜测对。
	e2 := newEnv(t, ingressPools("ingress")...)
	c2 := blockAddConsole(0.5, "")
	e2.setup([]map[string]any{c2}, map[string][]map[string]any{"ingress": {blockAddLimiter(0, "blk-9")}})
	if got := e2.changes(t, application.ChangesQuery{}); len(got.Events) != 2 {
		t.Fatalf("%d events", len(got.Events))
	}
}

// 某个池的限流服务没应答：别的池与控制台照常，说明哪个池缺。
func TestAnUnansweredLimiterIsNamedAndTheRestIsComplete(t *testing.T) {
	e := newEnv(t, ingressPools("ingress", "ingress2")...)
	e.setup(
		[]map[string]any{blockAddConsole(0.4, "blk-1")},
		map[string][]map[string]any{"ingress": {blockAddLimiter(0, "blk-1")}}, // ingress2 没有条目：连不上
	)
	got := e.changes(t, application.ChangesQuery{})
	if !reflect.DeepEqual(got.Unavailable, []string{"ingress2"}) || len(got.Events) != 1 || got.Events[0].LimiterRecord == nil {
		t.Fatalf("%+v", got)
	}
	// 缺的那个池的控制台行仍在（只有一边），不被丢掉。
	c := blockAddConsole(9, "blk-2")
	c["pool"] = "ingress2"
	e.journal.rows = []map[string]any{c, blockAddConsole(0.4, "blk-1")}
	got = e.changes(t, application.ChangesQuery{})
	if len(got.Events) != 2 || got.Events[0].Pool != "ingress2" || got.Events[0].LimiterRecord != nil {
		t.Fatalf("%+v", got.Events)
	}
}

func TestEventsAreNewestFirstAndBounded(t *testing.T) {
	e := newEnv(t, ingressPools("ingress")...)
	var consoleRows []map[string]any
	var limiterRows []map[string]any
	for i := 5; i >= 1; i-- {
		id := fmt.Sprintf("blk-%d", i)
		consoleRows = append(consoleRows, blockAddConsole(float64(i*100)+0.2, id))
		limiterRows = append(limiterRows, blockAddLimiter(float64(i*100), id))
	}
	e.setup(consoleRows, map[string][]map[string]any{"ingress": limiterRows})
	all := e.changes(t, application.ChangesQuery{})
	if len(all.Events) != 5 {
		t.Fatalf("%d", len(all.Events))
	}
	for i := 1; i < len(all.Events); i++ {
		if all.Events[i-1].Time < all.Events[i].Time {
			t.Fatalf("not newest first: %v", all.Events)
		}
	}
	for _, n := range []int{1, 3} {
		got := e.changes(t, application.ChangesQuery{Limit: n})
		if len(got.Events) != n || got.Events[0].ConsoleRecord["ref"] != "blk-5" || got.Events[0].LimiterRecord == nil {
			t.Fatalf("limit %d: %d events, first %+v", n, len(got.Events), got.Events[0])
		}
		if len(got.Records) > n {
			t.Fatalf("records over the limit: %d", len(got.Records))
		}
	}
	for _, bad := range []int{-1, 501} {
		if _, err := e.svc.Changes(context.Background(), application.ChangesQuery{Limit: bad}); err == nil {
			t.Errorf("limit %d accepted", bad)
		}
	}
	empty := newEnv(t, ingressPools("ingress")...)
	empty.setup(nil, map[string][]map[string]any{"ingress": {}})
	if got := empty.changes(t, application.ChangesQuery{}); got.Events == nil || got.Records == nil || len(got.Events) != 0 {
		t.Fatalf("empty must be empty arrays: %#v", got)
	}
}

// 限流服务一次最多给 200 行：更早的改动只剩控制台那一行。它照样给（它确实是经控制台改的），应答里写明限流服务只读到哪里。
func TestAChangeOlderThanWhatTheLimiterGivesIsStillListed(t *testing.T) {
	e := newEnv(t, ingressPools("ingress")...)
	var consoleRows, limiterRows []map[string]any
	for i := 230; i >= 1; i-- {
		id := fmt.Sprintf("blk-%d", i)
		consoleRows = append(consoleRows, blockAddConsole(float64(i*100)+0.2, id))
		limiterRows = append(limiterRows, blockAddLimiter(float64(i*100), id))
	}
	e.setup(consoleRows, map[string][]map[string]any{"ingress": limiterRows})
	got := e.changes(t, application.ChangesQuery{Limit: 200, Offset: 199})
	if got.Total != 230 || len(got.Events) != 31 {
		t.Fatalf("total %d, %d events", got.Total, len(got.Events))
	}
	if first, second := got.Events[0], got.Events[1]; first.LimiterRecord == nil || second.LimiterRecord != nil || !second.ViaConsole || second.Before != nil || second.After != nil {
		t.Fatalf("the 200th has both rows, the 201st only the console's: %+v / %+v", first, second)
	}
	want := []application.CutShort{{Source: "limiter", Pool: "ingress", Before: t0.Add(31 * 100 * time.Second).UTC()}}
	if !reflect.DeepEqual(got.CutShort, want) {
		t.Fatalf("cut short %+v, want %+v", got.CutShort, want)
	}
	// 查的时间段够不到没读的那一段：不提。
	if got := e.changes(t, application.ChangesQuery{Since: t0.Add(31 * 100 * time.Second)}); len(got.CutShort) != 0 || got.Total != 200 {
		t.Fatalf("total %d, cut short %+v", got.Total, got.CutShort)
	}
}

// 控制台的审计也只读末尾一段。限流服务的一行早于它的，说不准是不是经控制台改的：不给，也不标成「不是经控制台改的」。
func TestALimiterRowOlderThanTheAuditReadIsNotMisreported(t *testing.T) {
	e := newEnv(t, ingressPools("ingress")...)
	const depth = 4000
	var consoleRows []map[string]any
	for i := depth + 5; i >= 1; i-- {
		consoleRows = append(consoleRows, blockAddConsole(float64(i*100)+0.2, fmt.Sprintf("blk-%d", i)))
	}
	// 读到的最旧一行是 i=6（600.2 秒）；300 秒的那一行控制台其实有，在读到的范围之外；605 秒的离边上不到 10 秒，也说不准
	e.setup(consoleRows, map[string][]map[string]any{"ingress": {blockAddLimiter(100_000.5, "elsewhere"), blockAddLimiter(605, "near"), blockAddLimiter(300, "blk-3")}})
	got := e.changes(t, application.ChangesQuery{Source: "limiter"})
	if got.Total != 1 || got.Events[0].ViaConsole || got.Events[0].Target != "subject:x" || got.Events[0].Time != at(100_000.5) {
		t.Fatalf("only the certain one: %+v", got.Events)
	}
	if len(got.CutShort) != 1 || got.CutShort[0].Source != "console" || !got.CutShort[0].Before.Equal(t0.Add(600*time.Second+200*time.Millisecond)) {
		t.Fatalf("%+v", got.CutShort)
	}
	if all := e.changes(t, application.ChangesQuery{}); all.Total != depth+1 {
		t.Fatalf("total %d", all.Total)
	}
}

// 时间段：起点算在里面，终点不算；按事件的时间挑，边上的一件事不会被切成半件。
func TestARangePicksEventsByTheirTime(t *testing.T) {
	e := newEnv(t, ingressPools("ingress")...)
	e.setup(
		[]map[string]any{blockAddConsole(300.4, "blk-3"), blockAddConsole(200.4, "blk-2"), blockAddConsole(100.4, "blk-1")},
		map[string][]map[string]any{"ingress": {blockAddLimiter(300, "blk-3"), blockAddLimiter(200, "blk-2"), blockAddLimiter(100, "blk-1")}},
	)
	sec := func(s float64) time.Time { return t0.Add(time.Duration(s * float64(time.Second))) }
	refs := func(q application.ChangesQuery) (out []string) {
		for _, ev := range e.changes(t, q).Events {
			if ev.LimiterRecord == nil {
				t.Errorf("%+v: %v lost its other half", q, ev.ConsoleRecord["ref"])
			}
			out = append(out, ev.ConsoleRecord["ref"].(string))
		}
		return out
	}
	for _, c := range []struct {
		q    application.ChangesQuery
		want []string
	}{
		{application.ChangesQuery{Since: sec(200.4)}, []string{"blk-3", "blk-2"}},
		{application.ChangesQuery{Until: sec(200.4)}, []string{"blk-1"}},
		{application.ChangesQuery{Since: sec(200.4), Until: sec(300.4)}, []string{"blk-2"}},
		// 起点落在限流服务那行与控制台那行之间：这件事的时间是控制台那行的，两行都在
		{application.ChangesQuery{Since: sec(200.2), Until: sec(200.5)}, []string{"blk-2"}},
		{application.ChangesQuery{Since: sec(400)}, nil},
	} {
		if got := refs(c.q); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%v to %v: %v, want %v", c.q.Since, c.q.Until, got, c.want)
		}
	}
	for _, bad := range []application.ChangesQuery{{Since: sec(2), Until: sec(1)}, {Since: sec(1), Until: sec(1)}, {Offset: -1}} {
		if _, err := e.svc.Changes(context.Background(), bad); !errors.Is(err, application.ErrBadRequest) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
}

// 接着往更早处读：拿应答里的 until 和已经读到的条数，新来的改动不会把后面的挤动，拼起来与一次读完的一样。
func TestPagesAddUpEvenWhenANewChangeArrivesBetweenThem(t *testing.T) {
	e := newEnv(t, ingressPools("ingress")...)
	var consoleRows []map[string]any
	for i := 7; i >= 1; i-- {
		consoleRows = append(consoleRows, blockAddConsole(float64(i), fmt.Sprintf("blk-%d", i)))
	}
	e.setup(consoleRows, map[string][]map[string]any{"ingress": {}})
	first := e.changes(t, application.ChangesQuery{Limit: 3})
	if first.Total != 7 || len(first.Events) != 3 || !first.Until.After(t0.Add(7*time.Second)) {
		t.Fatalf("total %d, %d events, until %v", first.Total, len(first.Events), first.Until)
	}
	e.journal.rows = append([]map[string]any{blockAddConsole(3600, "newer")}, consoleRows...)
	seen := first.Events
	for len(seen) < first.Total {
		next := e.changes(t, application.ChangesQuery{Limit: 3, Until: first.Until, Offset: len(seen)})
		if next.Total != 7 || len(next.Events) == 0 {
			t.Fatalf("total %d, %d events at offset %d", next.Total, len(next.Events), len(seen))
		}
		seen = append(seen, next.Events...)
	}
	for i, ev := range seen {
		if want := fmt.Sprintf("blk-%d", 7-i); ev.ConsoleRecord["ref"] != want {
			t.Errorf("row %d is %v, want %s", i, ev.ConsoleRecord["ref"], want)
		}
	}
	if past := e.changes(t, application.ChangesQuery{Offset: 99}); past.Events == nil || len(past.Events) != 0 || past.Total != 8 {
		t.Fatalf("past the end: %#v, total %d", past.Events, past.Total)
	}
}

func TestSourceFilters(t *testing.T) {
	e := newEnv(t, ingressPools("ingress")...)
	e.setup([]map[string]any{blockAddConsole(0.4, "blk-1")}, map[string][]map[string]any{"ingress": {blockAddLimiter(0, "blk-1")}})
	e.limiter.calls = nil
	got := e.changes(t, application.ChangesQuery{Source: "console"})
	if len(e.limiter.calls) != 0 || len(got.Records) != 1 || len(got.Events) != 1 || got.Events[0].LimiterRecord != nil {
		t.Fatalf("console only: %+v calls %v", got, e.limiter.calls)
	}
	got = e.changes(t, application.ChangesQuery{Source: "limiter"})
	if len(got.Records) != 1 || got.Records[0]["source"] != "limiter" || len(got.Events) != 1 || got.Events[0].ConsoleRecord == nil {
		t.Fatalf("limiter only: %+v", got)
	}
	got = e.changes(t, application.ChangesQuery{Pool: "nope"})
	if len(got.Events) != 0 {
		t.Fatalf("%+v", got.Events)
	}
}
