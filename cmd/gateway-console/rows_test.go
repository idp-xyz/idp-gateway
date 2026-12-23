package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	logs "go.idp.xyz/idp-gateway/internal/gatewaylogs/domain"
	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
)

// ---- 一条请求的几个后端算好的东西：每条规则一个例子，每个例子只证明一条 ----

func gwLine(status int, id string) *logs.Entry {
	return &logs.Entry{Source: logs.SourceGateway, Event: logs.EventRequest, Status: status, DecisionID: id}
}

func decision(result, reason string) logs.Entry {
	return logs.Entry{Source: logs.SourceLimiter, Event: logs.EventLimit, Result: result, Reason: reason, DecisionID: "x"}
}

type ruleCase struct {
	Name      string       `json:"name"`
	Gateway   *logs.Entry  `json:"gateway"`
	Decisions []logs.Entry `json:"decisions"`
	Class     string       `json:"class"`
	Forwarded string       `json:"forwarded"`
}

func ruleCases(t *testing.T) []ruleCase {
	t.Helper()
	raw, err := os.ReadFile("../../contracts/console/request-rules.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Rows []ruleCase `json:"rows"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil || len(doc.Rows) < 15 {
		t.Fatalf("%v (%d cases)", err, len(doc.Rows))
	}
	return doc.Rows
}

// 每条规则一个例子，每个例子只证明一条。同一份例子（contracts/console/request-rules.json）替身后端也跑。
func TestClassAndForwardedFollowTheRules(t *testing.T) {
	seen := map[string]bool{}
	for _, c := range ruleCases(t) {
		req := logs.Request{Gateway: c.Gateway, Decisions: c.Decisions}
		if got := classOf(req); got != c.Class {
			t.Errorf("%s: class %s, want %s", c.Name, got, c.Class)
		}
		if got := forwardedOf(req); got != c.Forwarded {
			t.Errorf("%s: forwarded %s, want %s", c.Name, got, c.Forwarded)
		}
		seen[c.Class] = true
	}
	for _, class := range domain.Classes {
		if !seen[class] {
			t.Errorf("no example for class %s", class)
		}
	}
}

func TestDurationIsOnlyTheGatewayLinesAndNeverMadeUp(t *testing.T) {
	g := gwLine(200, "x")
	g.DurationMS = 42
	if d := durationOf(logs.Request{Gateway: g, Decisions: []logs.Entry{decision("ALLOW", "")}}); d == nil || *d != 42 {
		t.Fatalf("%v", d)
	}
	if d := durationOf(logs.Request{Gateway: gwLine(200, "x")}); d != nil {
		t.Fatalf("a gateway line without duration_ms has none: %v", *d)
	}
	if d := durationOf(logs.Request{Decisions: []logs.Entry{decision("ALLOW", "")}}); d != nil {
		t.Fatalf("a decision line has no duration: %v", *d)
	}
}

// 一个框搜：十个字段各有一个只在那里出现的值，搜它能找到；找得到的只是那一条。
func TestSearchBoxMatchesEachOfTheTenFields(t *testing.T) {
	const trace = "4bf92f3577b34da6a3ce929d0e0e4736"
	req := logs.Request{
		Gateway: &logs.Entry{Source: logs.SourceGateway, Subject: "caller-uuid-aaa", Tenant: "tenant-bbb", Path: "/v1/orders/ccc", DecisionID: "dec-ddd", RequestID: "b50b61d4580678cfcc13719760193d36"},
		Decisions: []logs.Entry{
			{Source: logs.SourceAuthz, Backend: "backend-eee", Account: "acct-fff", OperationID: "op-ggg", RefusedBy: "rule-hhh", Traceparent: "00-" + trace + "-00f067aa0ba902b7-01", DecisionID: "dec-ddd"},
		},
	}
	other := logs.Request{Gateway: &logs.Entry{Source: logs.SourceGateway, Subject: "someone", Path: "/other", DecisionID: "dec-zzz"}}
	for field, token := range map[string]string{
		"subject": "uuid-aaa", "tenant": "nant-bb", "path": "orders/ccc", "decision id": "dec-ddd",
		"backend": "kend-ee", "account": "acct-ff", "operation": "op-gg", "limit rule": "rule-hh", "trace id": trace[8:20], "request id": "b50b61d4580678cfcc13719760193d36",
	} {
		if !matchesQ(req, token) {
			t.Errorf("q for the %s (%q) does not match", field, token)
		}
		if matchesQ(other, token) {
			t.Errorf("q for the %s (%q) matches an unrelated request", field, token)
		}
	}
	// 不分大小写；不是正则；trace id 只看那一段，不看 traceparent 里的版本、span id、标志。
	if !matchesQ(req, "CALLER-UUID") {
		t.Error("case")
	}
	for _, no := range []string{".*", "caller-.+-aaa", "[a-z]", "00-", "00f067aa0ba902b7", "-01"} {
		if matchesQ(req, no) {
			t.Errorf("%q must not match: it is not a substring of a field", no)
		}
	}
}

// ---- 经过读日志的一侧：条件、类别、翻页 ----

type fixture struct {
	pool domain.Pool
	now  time.Time
}

func (f fixture) query(t *testing.T, mod func(*domain.LogQuery)) domain.RequestResult {
	t.Helper()
	q := domain.LogQuery{Pool: f.pool.Name, Limit: 50}
	if mod != nil {
		mod(&q)
	}
	q, err := q.Bound(f.now)
	if err != nil {
		t.Fatal(err)
	}
	res, err := logReader{}.Search(context.Background(), f.pool, q)
	if err != nil {
		t.Fatal(err)
	}
	if res.Next != nil {
		res.NextCursor, res.Truncated = q.EncodeCursor(*res.Next), true
	}
	return res
}

func ids(res domain.RequestResult) []string {
	var out []string
	for _, r := range res.Requests {
		switch {
		case r.Gateway != nil && r.Gateway["decision_id"] != nil:
			out = append(out, r.Gateway["decision_id"].(string))
		case r.Gateway != nil:
			out = append(out, fmt.Sprintf("none-%v", r.Gateway["status"]))
		default:
			out = append(out, "only-"+r.Decisions[0]["decision_id"].(string))
		}
	}
	return out
}

// 一个入口池：每一类各有几条，时间相同的很多，还有只有判定行的。
func ingressFixture(t *testing.T) fixture {
	root := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	day := now.Truncate(24 * time.Hour)
	ts := func(sec int) string { return now.Add(-time.Duration(sec) * time.Second).Format(time.RFC3339Nano) }
	var lines []logs.Entry
	add := func(sec int, id string, status int, result, reason string) {
		if result != "" {
			lines = append(lines, logs.Entry{Ts: ts(sec), Pool: "ingress", Source: logs.SourceLimiter, Event: logs.EventLimit, DecisionID: id, Status: status, Result: result, Reason: reason, Backend: "orders", Subject: "caller-" + id})
		}
		if status != 0 {
			lines = append(lines, logs.Entry{Ts: ts(sec), Pool: "ingress", Source: logs.SourceGateway, Event: logs.EventRequest, DecisionID: map[bool]string{true: id}[result != ""], Status: status, Path: "/v1/" + id, Subject: "caller-" + id, DurationMS: 7})
		}
	}
	for i := 0; i < 8; i++ { // 同一秒里八条 ok
		add(600, fmt.Sprintf("ok%d", i), 200, "ALLOW", "WITHIN_LIMITS")
	}
	add(500, "blocked1", 429, "DENY", "RATE_LIMITED")
	add(500, "blocked2", 403, "DENY", "CALLER_BLOCKED")
	add(400, "up1", 502, "ALLOW", "WITHIN_LIMITS")
	add(400, "up2", 504, "ALLOW", "WITHIN_LIMITS")
	add(300, "", 401, "", "")
	add(300, "", 403, "", "")
	add(200, "oth1", 404, "", "")
	add(200, "oth2", 400, "ALLOW", "WITHIN_LIMITS")
	lines = append(lines, logs.Entry{Ts: ts(100), Pool: "ingress", Source: logs.SourceLimiter, Event: logs.EventLimit, DecisionID: "lonely", Status: 429, Result: "DENY", Reason: "RATE_LIMITED", Subject: "caller-lonely"})
	writeDay(t, root, "ingress", day, lines...)
	return fixture{domain.Pool{Name: "ingress", Kind: domain.KindIngress, LogRoot: root}, now}
}

func TestEachClassOnlyGivesItsRowsAndTheFiveAddUpToEverything(t *testing.T) {
	f := ingressFixture(t)
	all := f.query(t, func(q *domain.LogQuery) { q.Limit = 200 })
	if len(all.Requests) != 8+2+2+2+2+1 {
		t.Fatalf("%d rows: %v", len(all.Requests), ids(all))
	}
	want := map[string]int{domain.ClassOK: 8, domain.ClassBlocked: 3, domain.ClassUpstreamError: 2, domain.ClassUnauthenticated: 2, domain.ClassOther: 2}
	total := 0
	for _, class := range domain.Classes {
		res := f.query(t, func(q *domain.LogQuery) { q.Class, q.Limit = class, 200 })
		for _, r := range res.Requests {
			if r.Class != class {
				t.Errorf("class %s returned a %s row: %v", class, r.Class, r.Gateway)
			}
		}
		if len(res.Requests) != want[class] {
			t.Errorf("class %s: %d rows, want %d: %v", class, len(res.Requests), want[class], ids(res))
		}
		total += len(res.Requests)
	}
	if total != len(all.Requests) {
		t.Fatalf("the five classes give %d rows, no filter gives %d", total, len(all.Requests))
	}
	if _, err := (domain.LogQuery{Pool: "ingress", Class: "nope"}).Bound(f.now); err == nil {
		t.Fatal("an unknown class is a bad query")
	}
}

func TestRowsCarryWhatThePageNeeds(t *testing.T) {
	f := ingressFixture(t)
	res := f.query(t, func(q *domain.LogQuery) { q.DecisionID = "up1" })
	if len(res.Requests) != 1 {
		t.Fatalf("%+v", res)
	}
	r := res.Requests[0]
	if r.Class != domain.ClassUpstreamError || r.Forwarded != domain.ForwardedYes || r.DurationMS == nil || *r.DurationMS != 7 || r.TraceID != nil || r.Gateway == nil || len(r.Decisions) != 1 || r.At == "" {
		t.Fatalf("%+v", r)
	}
	blocked := f.query(t, func(q *domain.LogQuery) { q.DecisionID = "blocked1" }).Requests[0]
	if blocked.Forwarded != domain.ForwardedNo {
		t.Fatalf("a denied request was not forwarded: %+v", blocked)
	}
	// 只有判定行的请求在普通查询里：gateway 是 null，类别按判定行，不知道有没有转发（被拒绝的是 no）。
	var lonely *domain.RequestRow
	for _, row := range f.query(t, func(q *domain.LogQuery) { q.Limit = 200 }).Requests {
		if row.Gateway == nil {
			lonely = &row
		}
	}
	if lonely == nil || lonely.Class != domain.ClassBlocked || lonely.Forwarded != domain.ForwardedNo || lonely.DurationMS != nil || len(lonely.Decisions) != 1 {
		t.Fatalf("%+v", lonely)
	}
}

// 翻页：同一个范围，游标翻完与一次查完相同，顺序也相同；时间相同的八条也不丢不重；换了条件的游标不收。
func TestCursorPagesAreTheSameAsOneQuery(t *testing.T) {
	f := ingressFixture(t)
	one := f.query(t, func(q *domain.LogQuery) { q.Limit = 200 })
	for _, size := range []int{1, 3, 5, 50} {
		var got []string
		cursor := ""
		for i := 0; ; i++ {
			if i > 100 {
				t.Fatalf("size %d: the cursor never ends", size)
			}
			res := f.query(t, func(q *domain.LogQuery) { q.Limit, q.Cursor = size, cursor })
			got = append(got, ids(res)...)
			if res.NextCursor == "" {
				if res.Truncated {
					t.Fatal("truncated without a cursor")
				}
				break
			}
			if !res.Truncated || len(res.Requests) != size {
				t.Fatalf("size %d: a page with a cursor is full: %d rows", size, len(res.Requests))
			}
			cursor = res.NextCursor
		}
		if strings.Join(got, ",") != strings.Join(ids(one), ",") {
			t.Fatalf("size %d:\n pages %v\n once  %v", size, got, ids(one))
		}
	}
	first := f.query(t, func(q *domain.LogQuery) { q.Limit = 2 })
	for name, mod := range map[string]func(*domain.LogQuery){
		"other class":   func(q *domain.LogQuery) { q.Class = domain.ClassOK },
		"other q":       func(q *domain.LogQuery) { q.Q = "x" },
		"other subject": func(q *domain.LogQuery) { q.Subject = "caller-ok1" },
		"other since":   func(q *domain.LogQuery) { q.Since = f.now.Add(-2 * time.Hour) },
		"garbage":       func(q *domain.LogQuery) { q.Cursor = "not-a-cursor" },
	} {
		q := domain.LogQuery{Pool: "ingress", Limit: 2, Cursor: first.NextCursor}
		mod(&q)
		if _, err := q.Bound(f.now); err == nil {
			t.Errorf("%s: the cursor was accepted", name)
		}
	}
	// 同一个条件、同一个范围（显式给出）的游标收。
	q := domain.LogQuery{Pool: "ingress", Limit: 2, Cursor: first.NextCursor}
	if _, err := q.Bound(f.now); err != nil {
		t.Fatal(err)
	}
}

// 翻页的同时有新的日志写进来：翻过的页不重复，后面的页里没有新的。
func TestNewLogLinesDoNotDisturbAPagedWalk(t *testing.T) {
	f := ingressFixture(t)
	one := f.query(t, func(q *domain.LogQuery) { q.Limit = 200 })
	var got []string
	cursor := ""
	for i := 0; i < 50; i++ {
		res := f.query(t, func(q *domain.LogQuery) { q.Limit, q.Cursor = 4, cursor })
		got = append(got, ids(res)...)
		writeDay(t, f.pool.LogRoot, "ingress", f.now.Truncate(24*time.Hour),
			logs.Entry{Ts: f.now.Add(-time.Second).Format(time.RFC3339Nano), Pool: "ingress", Source: logs.SourceGateway, Event: logs.EventRequest, DecisionID: fmt.Sprintf("late%d", i), Status: 200})
		if res.NextCursor == "" {
			break
		}
		cursor = res.NextCursor
	}
	if strings.Join(got, ",") != strings.Join(ids(one), ",") {
		t.Fatalf("pages %v\n once  %v", got, ids(one))
	}
}

func TestSearchBoxAndFiltersThroughTheReader(t *testing.T) {
	f := ingressFixture(t)
	if got := ids(f.query(t, func(q *domain.LogQuery) { q.Q = "V1/BLOCKED" })); strings.Join(got, ",") != "blocked2,blocked1" {
		t.Fatalf("path: %v", got)
	}
	if got := ids(f.query(t, func(q *domain.LogQuery) { q.Q = "caller-lonely" })); strings.Join(got, ",") != "only-lonely" {
		t.Fatalf("a decision-only request is found by its caller: %v", got)
	}
	if got := ids(f.query(t, func(q *domain.LogQuery) { q.Q, q.Class = "orders", domain.ClassBlocked })); len(got) != 2 {
		// 后端只在限流服务的行里（只有判定行的那条没有 backend）；q 与 class 一起用。
		t.Fatalf("backend and class: %v", got)
	}
	if got := f.query(t, func(q *domain.LogQuery) { q.Subject = "caller-up2" }); len(got.Requests) != 1 {
		t.Fatalf("subject: %v", ids(got))
	}
	if got := f.query(t, func(q *domain.LogQuery) { q.Status, q.Limit = 502, 10 }); len(got.Requests) != 1 {
		t.Fatalf("status: %v", ids(got))
	}
	if _, err := (domain.LogQuery{Pool: "ingress", Q: strings.Repeat("x", 129)}).Bound(f.now); err == nil {
		t.Fatal("q is bounded")
	}
}

// 出站池：授权审计并进来，trace id 与账户可搜，只有判定行的在普通查询里。
func TestEgressRowsCarryTheAuthorizationAndAreFoundByTraceID(t *testing.T) {
	root := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	ts := func(sec int) string { return now.Add(-time.Duration(sec) * time.Second).Format(time.RFC3339Nano) }
	authz := func(sec int, id, result, reason string) logs.Entry {
		return logs.Entry{Ts: ts(sec), Pool: "wan", Source: logs.SourceAuthz, Event: logs.EventAuthz, DecisionID: id, Status: map[string]int{"ALLOW": 200, "DENY": 403}[result], Result: result, Reason: reason,
			Account: "acct-" + id, OperationID: "createOrder", ProviderID: "wanbexpress", Environment: "prod", PolicyVersion: "p-17", RevocationEpoch: 4, Tenant: "acme", Subject: "svc",
			Traceparent: "00-" + strings.Repeat(string(id[len(id)-1]), 32) + "-00f067aa0ba902b7-01", Caller: "spiffe://idp.test/egress/agentgateway"}
	}
	writeDay(t, root, "wan", now.Truncate(24*time.Hour),
		authz(30, "dec-a", "ALLOW", "ACTIVE_ACCOUNT_GRANT"),
		logs.Entry{Ts: ts(30), Pool: "wan", Source: logs.SourceGateway, Event: logs.EventRequest, DecisionID: "dec-a", AuthzDecisionID: "dec-a", Status: 200, Path: "/v1/orders", DurationMS: 212},
		authz(20, "dec-b", "DENY", "ACCOUNT_REVOKED"),
		logs.Entry{Ts: ts(20), Pool: "wan", Source: logs.SourceGateway, Event: logs.EventRequest, DecisionID: "dec-b", AuthzDecisionID: "dec-b", Status: 403, Path: "/v1/orders", DurationMS: 3},
		authz(10, "dec-c", "DENY", "OPERATION_BANNED"), // 网关行没有
	)
	f := fixture{domain.Pool{Name: "wan", Kind: domain.KindEgress, LogRoot: root}, now}
	all := f.query(t, nil)
	if len(all.Requests) != 3 {
		t.Fatalf("%v", ids(all))
	}
	byID := map[string]domain.RequestRow{}
	for _, r := range all.Requests {
		d := r.Decisions[0]
		byID[d["decision_id"].(string)] = r
	}
	a := byID["dec-a"]
	d := a.Decisions[0]
	if a.Class != domain.ClassOK || a.Forwarded != domain.ForwardedYes || *a.DurationMS != 212 || *a.TraceID != strings.Repeat("a", 32) ||
		d["account"] != "acct-dec-a" || d["operation_id"] != "createOrder" || d["policy_version"] != "p-17" || d["reason"] != "ACTIVE_ACCOUNT_GRANT" || d["result"] != "ALLOW" || d["provider_id"] != "wanbexpress" {
		t.Fatalf("%+v %v", a, d)
	}
	if c := byID["dec-c"]; c.Gateway != nil || c.Class != domain.ClassBlocked || c.Forwarded != domain.ForwardedNo || c.TraceID == nil {
		t.Fatalf("a decision with no gateway line: %+v", c)
	}
	for q, want := range map[string]string{strings.Repeat("b", 32): "dec-b", "acct-dec-c": "dec-c", "createorder": "3", "dec-a": "dec-a"} {
		got := f.query(t, func(x *domain.LogQuery) { x.Q = q })
		if want == "3" {
			if len(got.Requests) != 3 {
				t.Errorf("q=%s: %v", q, ids(got))
			}
			continue
		}
		if len(got.Requests) != 1 || got.Requests[0].Decisions[0]["decision_id"] != want {
			t.Errorf("q=%s: %v", q, ids(got))
		}
	}
}
