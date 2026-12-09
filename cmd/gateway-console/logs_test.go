package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	logfiles "go.idp.xyz/idp-gateway/internal/gatewaylogs/adapters/filestore"
	logs "go.idp.xyz/idp-gateway/internal/gatewaylogs/domain"
	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
)

func writeDay(t *testing.T, root, pool string, day time.Time, entries ...logs.Entry) {
	t.Helper()
	path := logfiles.DayFile(root, pool, day)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, e := range entries {
		line, _ := json.Marshal(e)
		_, _ = f.Write(append(line, '\n'))
	}
}

func TestRequestLookupJoinsTheGatewayLineWithTheDecisionLine(t *testing.T) {
	root := t.TempDir()
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	at := func(sec int) string { return now.Add(time.Duration(sec-3600) * time.Second).Format(time.RFC3339Nano) }
	writeDay(t, root, "ingress", now,
		logs.Entry{Ts: at(10), Pool: "ingress", Source: logs.SourceLimiter, Event: logs.EventLimit, DecisionID: "d1", Subject: "caller-1", Result: "allow"},
		logs.Entry{Ts: at(11), Pool: "ingress", Source: logs.SourceGateway, Event: logs.EventRequest, DecisionID: "d1", Subject: "caller-1", Backend: "orders", Status: 200},
		logs.Entry{Ts: at(20), Pool: "ingress", Source: logs.SourceLimiter, Event: logs.EventLimitRefused, DecisionID: "d2", Subject: "caller-2", Reason: "CALLER_BLOCKED"},
		logs.Entry{Ts: at(21), Pool: "ingress", Source: logs.SourceGateway, Event: logs.EventRequest, DecisionID: "d2", Subject: "caller-2", Backend: "orders", Status: 403},
		// 没有 decision_id 的网关行（令牌没验过就被拒）自成一组。
		logs.Entry{Ts: at(30), Pool: "ingress", Source: logs.SourceGateway, Event: logs.EventRequest, Status: 401},
	)
	pool := domain.Pool{Name: "ingress", Kind: domain.KindIngress, LogRoot: root}
	base := domain.LogQuery{Pool: "ingress", Since: now.Add(-2 * time.Hour), Until: now, Limit: 50}
	search := func(mod func(*domain.LogQuery)) domain.RequestResult {
		q := base
		if mod != nil {
			mod(&q)
		}
		got, err := logReader{}.Search(context.Background(), pool, q)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	all := search(nil)
	if len(all.Requests) != 3 || all.Truncated {
		t.Fatalf("%+v", all)
	}
	// 新的在前；有判定行的带着它们。
	if all.Requests[0].Gateway["status"] != float64(401) || len(all.Requests[0].Decisions) != 0 {
		t.Fatalf("newest: %+v", all.Requests[0])
	}
	if all.Requests[1].Gateway["decision_id"] != "d2" || len(all.Requests[1].Decisions) != 1 || all.Requests[1].Decisions[0]["reason"] != "CALLER_BLOCKED" {
		t.Fatalf("d2: %+v", all.Requests[1])
	}
	if all.Requests[2].Decisions[0]["source"] != "gateway-limiter" {
		t.Fatalf("d1: %+v", all.Requests[2])
	}
	// 按调用方筛：判定行不按调用方筛，但只取 decision_id 对得上的。
	one := search(func(q *domain.LogQuery) { q.Subject = "caller-1" })
	if len(one.Requests) != 1 || one.Requests[0].Gateway["decision_id"] != "d1" || len(one.Requests[0].Decisions) != 1 {
		t.Fatalf("%+v", one)
	}
	if got := search(func(q *domain.LogQuery) { q.Status = 403 }); len(got.Requests) != 1 || got.Requests[0].Gateway["decision_id"] != "d2" {
		t.Fatalf("status: %+v", got)
	}
	if got := search(func(q *domain.LogQuery) { q.Backend = "nothing" }); len(got.Requests) != 0 {
		t.Fatalf("backend: %+v", got)
	}
	// 条数上限：只给最新的，并说明被略去了。
	two := search(func(q *domain.LogQuery) { q.Limit = 2 })
	if len(two.Requests) != 2 || two.Next == nil || two.Requests[1].Gateway["decision_id"] != "d2" {
		t.Fatalf("limit: %+v", two)
	}
	// 按 decision_id 找：不限来源，两行都在。
	byID := search(func(q *domain.LogQuery) { q.DecisionID = "d1" })
	if len(byID.Requests) != 1 || byID.Requests[0].Gateway == nil || len(byID.Requests[0].Decisions) != 1 {
		t.Fatalf("decision id: %+v", byID)
	}
	// 时间窗外的不出现。
	if got := search(func(q *domain.LogQuery) { q.Since = now.Add(-30 * time.Minute) }); len(got.Requests) != 0 {
		t.Fatalf("window: %+v", got)
	}
	// 请求到的是前一天、没有文件的日子被报告出来（logd 没在听，或者过期删了）。
	if got := search(func(q *domain.LogQuery) { q.Since = now.Add(-30 * time.Hour) }); len(got.MissingDays) != 1 || got.MissingDays[0] != "2026-12-02" {
		t.Fatalf("missing days: %+v", got.MissingDays)
	}
}

func TestRequestLookupOnlyJoinsTheDecisionSourceOfThePoolKind(t *testing.T) {
	root := t.TempDir()
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	ts := now.Add(-time.Minute).Format(time.RFC3339Nano)
	writeDay(t, root, "wan", now,
		logs.Entry{Ts: ts, Pool: "wan", Source: logs.SourceAuthz, Event: logs.EventAuthz, DecisionID: "a1", Reason: "ALLOWED"},
		logs.Entry{Ts: ts, Pool: "wan", Source: logs.SourceGateway, Event: logs.EventRequest, DecisionID: "a1", Backend: "carrier", Status: 200},
		// 同一个 id 出现在限流服务的行里：出站池不认它。
		logs.Entry{Ts: ts, Pool: "wan", Source: logs.SourceLimiter, Event: logs.EventLimit, DecisionID: "a1"},
	)
	got, err := logReader{}.Search(context.Background(), domain.Pool{Name: "wan", Kind: domain.KindEgress, LogRoot: root},
		domain.LogQuery{Pool: "wan", Since: now.Add(-time.Hour), Until: now, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Requests) != 1 || len(got.Requests[0].Decisions) != 1 || got.Requests[0].Decisions[0]["source"] != "gateway-authz" {
		t.Fatalf("%+v", got)
	}
}
