package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	logfiles "go.idp.xyz/idp-gateway/internal/gatewaylogs/adapters/filestore"
	"go.idp.xyz/idp-gateway/internal/gatewaylogs/application"
	logs "go.idp.xyz/idp-gateway/internal/gatewaylogs/domain"
	opsapp "go.idp.xyz/idp-gateway/internal/opsconsole/application"
	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
)

type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) Now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *testClock) Set(t time.Time)     { c.mu.Lock(); c.t = t; c.mu.Unlock() }
func (c *testClock) Add(d time.Duration) { c.Set(c.Now().Add(d)) }

// 类别的字面值只有一份：gateway-logd 的计数与控制台的请求查询、契约里的枚举说的是同一批词。
func TestClassNamesAreTheSharedOnes(t *testing.T) {
	if !reflect.DeepEqual(logs.Classes, domain.Classes) {
		t.Fatalf("%v vs %v", logs.Classes, domain.Classes)
	}
	for _, p := range [][2]string{{logs.ClassOK, domain.ClassOK}, {logs.ClassBlocked, domain.ClassBlocked}, {logs.ClassUpstreamError, domain.ClassUpstreamError},
		{logs.ClassUnauthenticated, domain.ClassUnauthenticated}, {logs.ClassOther, domain.ClassOther}} {
		if p[0] != p[1] {
			t.Errorf("%s != %s", p[0], p[1])
		}
	}
	if logs.ForwardedYes != domain.ForwardedYes || logs.ForwardedNo != domain.ForwardedNo || logs.ForwardedUnknown != domain.ForwardedUnknown {
		t.Error("forwarded words differ")
	}
}

// 控制台读到的总览数、序列、后端，与翻 /v1/requests 数出来的是同一个数。
func TestStatsAgreeWithTheRequestQuery(t *testing.T) {
	root := t.TempDir()
	clock := &testClock{t: time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)}
	store, err := logfiles.New(logfiles.Options{Dir: root, RetentionDays: 14, MaxBytes: 1 << 30, DirMode: 0o750, FileMode: 0o640})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	traffic, err := application.NewTraffic(application.TrafficConfig{Pools: []string{"ingress"}, Files: logfiles.NewFiles(store), Now: clock.Now,
		LastLines: func() map[string]time.Time {
			return map[string]time.Time{"ingress": time.Date(2026, 12, 10, 10, 11, 50, 0, time.UTC)}
		}})
	if err != nil {
		t.Fatal(err)
	}
	if err := traffic.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	put := func(e logs.Entry) {
		e.Ts, e.Pool = clock.Now().UTC().Format(time.RFC3339Nano), "ingress"
		if err := store.Append(e, clock.Now()); err != nil {
			t.Fatal(err)
		}
	}
	n := 0
	for sec := 0; sec < 12*60; sec++ {
		clock.Add(time.Second)
		if sec%5 == 0 {
			_ = traffic.Heartbeat()
		}
		if sec%30 == 0 {
			_ = traffic.Refresh(context.Background())
		}
		if sec%7 != 0 {
			continue
		}
		n++
		id, backend := fmt.Sprintf("d%03d", n), []string{"orders", "items"}[n%2]
		switch n % 5 {
		case 0:
			put(logs.Entry{Source: logs.SourceLimiter, Event: logs.EventLimitRefused, DecisionID: id, Result: "DENY", Reason: "RATE_LIMITED", Backend: backend, Subject: "s1"})
			put(logs.Entry{Source: logs.SourceGateway, Event: logs.EventRequest, DecisionID: id, Status: 429, Route: "default/" + backend + "-get"})
		case 1:
			put(logs.Entry{Source: logs.SourceGateway, Event: logs.EventRequest, Status: 401})
		case 2:
			put(logs.Entry{Source: logs.SourceLimiter, Event: logs.EventLimit, DecisionID: id, Result: "ALLOW", Reason: "WITHIN_LIMITS", Backend: backend, Subject: "s2"})
			put(logs.Entry{Source: logs.SourceGateway, Event: logs.EventRequest, DecisionID: id, Status: 502, DurationMS: 30, Route: "default/" + backend + "-get"})
		default:
			put(logs.Entry{Source: logs.SourceLimiter, Event: logs.EventLimit, DecisionID: id, Result: "ALLOW", Reason: "WITHIN_LIMITS", Backend: backend, Subject: "s3"})
			put(logs.Entry{Source: logs.SourceGateway, Event: logs.EventRequest, DecisionID: id, Status: 200, DurationMS: int64(5 * n), Route: "default/" + backend + "-get"})
		}
	}
	clock.Add(10 * time.Minute) // 10:12 + 10 分钟：前面的都定下来了
	_ = traffic.Heartbeat()
	if err := traffic.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	pool := domain.Pool{Name: "ingress", Kind: domain.KindIngress, LogRoot: root}
	svc := opsapp.New(opsapp.Config{Pools: []domain.Pool{pool}, Logs: logReader{}, Stats: statsReader{}, Clock: clock})
	since, until := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC), time.Date(2026, 12, 10, 10, 12, 0, 0, time.UTC)
	rep, err := svc.Traffic(context.Background(), domain.StatsQuery{Pool: "ingress", Since: since, Until: until})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Summary.Requests == nil || *rep.Summary.Requests != int64(n) || rep.Summary.Changing {
		t.Fatalf("summary %+v, want %d settled requests", rep.Summary, n)
	}
	// 请求页的数：同一个池、同一个范围（应答里的 from 与 to），每一类翻完数
	from, to := mustTime(t, rep.From), mustTime(t, rep.To)
	total := 0
	for _, class := range domain.Classes {
		count := 0
		cursor := ""
		for {
			res, err := svc.SearchRequests(context.Background(), "ingress", domain.LogQuery{Since: from, Until: to, Class: class, Limit: 7, Cursor: cursor})
			if err != nil {
				t.Fatal(err)
			}
			count += len(res.Requests)
			if res.NextCursor == "" {
				break
			}
			cursor = res.NextCursor
		}
		want := map[string]int64{"ok": rep.Summary.Classes.OK, "blocked": rep.Summary.Classes.Blocked, "upstream_error": rep.Summary.Classes.UpstreamError,
			"unauthenticated": rep.Summary.Classes.Unauthenticated, "other": rep.Summary.Classes.Other}[class]
		if int64(count) != want {
			t.Errorf("class %s: the request list has %d, the stats say %d", class, count, want)
		}
		total += count
	}
	if total != n {
		t.Errorf("classes add up to %d, want %d", total, n)
	}
	var seriesSum int64
	for _, p := range rep.Series {
		if p.Requests == nil {
			t.Fatalf("a listened minute is null: %+v", p)
		}
		seriesSum += *p.Requests
	}
	var backendSum int64
	for _, b := range rep.Backends {
		backendSum += b.Requests
	}
	if seriesSum != int64(n) || backendSum != int64(n) {
		t.Errorf("series %d backends %d, want %d", seriesSum, backendSum, n)
	}
	// 接口页的数与请求页按那条路由查出来的条数是同一个数；没有匹配到路由的也查得出来
	byRoute, err := svc.Traffic(context.Background(), domain.StatsQuery{Pool: "ingress", Since: from, Until: to, Routes: true})
	if err != nil {
		t.Fatal(err)
	}
	var routed int64
	for _, row := range byRoute.Routes.Items {
		q := domain.LogQuery{Since: from, Until: to, Limit: 200, NoRoute: row.Route == nil}
		if row.Route != nil {
			q.Route = *row.Route
		}
		res, err := svc.SearchRequests(context.Background(), "ingress", q)
		if err != nil || int64(len(res.Requests)) != row.Requests {
			t.Errorf("route %+v: the request list has %d, the stats say %d (%v)", q.Route, len(res.Requests), row.Requests, err)
		}
		routed += row.Requests
	}
	if len(byRoute.Routes.Items) != 3 || routed != int64(n) || byRoute.Routes.UnknownHours != 0 {
		t.Errorf("%d routes add up to %d, want 3 and %d", len(byRoute.Routes.Items), routed, n)
	}
	// 没有判定行的 401 在「没有判定」那一项里，不丢
	var none int64
	for _, b := range rep.Backends {
		if b.Backend == nil {
			none = b.Requests
		}
	}
	if none == 0 {
		t.Error("the requests with no decision line are missing from the backends")
	}
	// 看守的控制台读到的存活：刚写过心跳
	if !rep.Collection.Alive || rep.Pools[0].LastLineAt == nil || rep.Pools[0].DataUntil == nil {
		t.Errorf("%+v %+v", rep.Collection, rep.Pools[0])
	}
	// 停一个小时没有心跳：存活标记旧了
	clock.Add(time.Hour)
	if rep2, _ := svc.Traffic(context.Background(), domain.StatsQuery{Pool: "ingress", Since: since, Until: until}); rep2.Collection.Alive {
		t.Error("logd looks alive an hour after its last heartbeat")
	}
	items := svc.Attention(context.Background(), []opsapp.PoolOverview{{Name: "ingress", Kind: domain.KindIngress}}, clock.Now())
	if len(items) != 1 || items[0].Kind != opsapp.KindLogCollectionDown || items[0].Facts["marker"] != "stale" {
		t.Errorf("%+v", items)
	}
	if _, err := os.Stat(filepath.Join(root, "_logd", "alive.json")); err != nil {
		t.Error(err)
	}
}

func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}
