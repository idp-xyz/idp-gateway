package application_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/opsconsole/application"
	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
	"go.idp.xyz/idp-gateway/internal/opsconsole/ports"
)

// statsStub 是流量计数的读口：一个目录一个存活标记，一个池一份格子。
type statsStub struct {
	alive map[string]domain.AliveInfo
	err   map[string]error
	pools map[string]domain.PoolStats
}

func (s *statsStub) HistogramEdgesMS() []int64 {
	return []int64{1, 2, 5, 10, 20, 50, 100, 200, 500, 1000, 2000, 5000, 10000}
}
func (s *statsStub) Alive(root string) (domain.AliveInfo, error) {
	return s.alive[root], s.err[root]
}
func (s *statsStub) Read(_ context.Context, p domain.Pool, _, _ time.Time) (domain.PoolStats, error) {
	out := s.pools[p.Name]
	out.Pool = p
	out.Alive = s.alive[p.LogRoot]
	return out, nil
}

var _ ports.Stats = (*statsStub)(nil)

func statsEnv(t *testing.T, stub *statsStub, pools ...domain.Pool) *env {
	t.Helper()
	e := newEnv(t, pools...)
	e.svc = application.New(application.Config{Pools: pools, Keeper: e.keeper, Certs: e.certs, Limiter: e.limiter, Journal: e.journal, Clock: e.clock, Stats: stub})
	for _, p := range pools {
		e.keeper.put(p.Name, metrics{now: t0}.String())
	}
	return e
}

// 日志收集没在跑：存活标记比现在早多于两分钟、或者没有、或者读不了；在跑了就消失。
func TestLogCollectionDownShowsAndGoesAway(t *testing.T) {
	pools := []domain.Pool{
		{Name: "wan", Kind: domain.KindEgress, KeeperMetricsURL: "http://k", LogRoot: "/logs"},
		{Name: "other", Kind: domain.KindEgress, KeeperMetricsURL: "http://k", LogRoot: "/logs"},
		{Name: "nolog", Kind: domain.KindEgress, KeeperMetricsURL: "http://k"},
	}
	stub := &statsStub{alive: map[string]domain.AliveInfo{"/logs": {Present: true, At: t0.Add(-30 * time.Second)}}, err: map[string]error{}}
	e := statsEnv(t, stub, pools...)
	wantKinds(t, e.at(0)) // 30 秒前还活着：正常
	// 两分钟零一秒之前：停了。共用这个 logd 的两个池合成一项（pool 为空，facts.pools 列出它们），没有 log_root 的不算；级别是「要留意」，facts 带最后一次存活的时间
	stub.alive["/logs"] = domain.AliveInfo{Present: true, At: t0.Add(-domain.AliveStaleAfter - time.Second)}
	items := e.at(0)
	wantKinds(t, items, "log_collection_down@")
	it := items[0]
	if !reflect.DeepEqual(it.Facts["pools"], []string{"other", "wan"}) || it.Pool != "" {
		t.Fatalf("one item for the one gateway-logd the two pools share: %+v", it)
	}
	if it.Severity != application.SeverityWatch || it.Facts["marker"] != "stale" || it.Facts["last_alive_at"] != t0.Add(-domain.AliveStaleAfter-time.Second).Format(time.RFC3339) ||
		it.Facts["seconds_since_alive"] != int64(121) || it.Facts["stale_after_seconds"] != 120 || it.Since != it.Facts["last_alive_at"] {
		t.Fatalf("%+v", it)
	}
	// 恰好两分钟还算活着（阈值是「多于」）
	stub.alive["/logs"] = domain.AliveInfo{Present: true, At: t0.Add(-domain.AliveStaleAfter)}
	wantKinds(t, e.at(0))
	// 没有标记文件
	stub.alive["/logs"] = domain.AliveInfo{}
	items = e.at(0)
	wantKinds(t, items, "log_collection_down@")
	if items[0].Facts["marker"] != "missing" || items[0].Facts["last_alive_at"] != nil {
		t.Fatalf("%+v", items[0])
	}
	// 读不了
	stub.err["/logs"] = errors.New("permission denied")
	if got := e.at(0)[0].Facts["marker"]; got != "unreadable" {
		t.Fatalf("%v", got)
	}
	// 起来了：消失
	delete(stub.err, "/logs")
	stub.alive["/logs"] = domain.AliveInfo{Present: true, At: t0}
	wantKinds(t, e.at(0))
}

// 控制台没有配流量读口（旧装法）：不报，也不出错。
func TestNoStatsPortNoLogCollectionItem(t *testing.T) {
	e := newEnv(t, domain.Pool{Name: "wan", Kind: domain.KindEgress, KeeperMetricsURL: "http://k", LogRoot: "/logs"})
	e.keeper.put("wan", metrics{now: t0}.String())
	wantKinds(t, e.at(0))
	if _, err := e.svc.Traffic(context.Background(), domain.StatsQuery{}); !errors.Is(err, application.ErrNotConfigured) {
		t.Fatalf("%v", err)
	}
}

func TestTrafficValidatesPoolAndRange(t *testing.T) {
	pools := []domain.Pool{{Name: "wan", Kind: domain.KindEgress, LogRoot: "/logs"}, {Name: "nolog", Kind: domain.KindEgress}}
	e := statsEnv(t, &statsStub{alive: map[string]domain.AliveInfo{}, err: map[string]error{}}, pools...)
	for name, q := range map[string]domain.StatsQuery{
		"unknown pool":        {Pool: "nope"},
		"pool without logs":   {Pool: "nolog"},
		"range over 7 days":   {Since: t0.Add(-8 * 24 * time.Hour), Until: t0},
		"backwards":           {Since: t0, Until: t0.Add(-time.Hour)},
		"too many callers":    {Callers: 51},
		"callers is negative": {Callers: -1},
	} {
		_, err := e.svc.Traffic(context.Background(), q)
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	rep, err := e.svc.Traffic(context.Background(), domain.StatsQuery{})
	if err != nil || len(rep.Pools) != 1 || rep.Pools[0].Name != "wan" {
		t.Fatalf("%v %+v", err, rep.Pools)
	}
	// 范围向外取整到分钟：1 小时前取到整分钟，现在取到下一个整分钟
	e.clock.set(time.Date(2026, 12, 9, 12, 0, 30, 0, time.UTC))
	rep, err = e.svc.Traffic(context.Background(), domain.StatsQuery{})
	if err != nil || rep.From != "2026-12-09T11:00:00Z" || rep.To != "2026-12-09T12:01:00Z" {
		t.Fatalf("%v %s %s", err, rep.From, rep.To)
	}
}

// 两个 logd（两个日志根目录）：各一项，各列自己的池。
func TestTwoCollectorsTwoItems(t *testing.T) {
	pools := []domain.Pool{
		{Name: "a", Kind: domain.KindEgress, KeeperMetricsURL: "http://k", LogRoot: "/one"},
		{Name: "b", Kind: domain.KindEgress, KeeperMetricsURL: "http://k", LogRoot: "/two"},
	}
	stub := &statsStub{alive: map[string]domain.AliveInfo{"/one": {}, "/two": {Present: true, At: t0}}, err: map[string]error{}}
	e := statsEnv(t, stub, pools...)
	items := e.at(0)
	wantKinds(t, items, "log_collection_down@")
	if !reflect.DeepEqual(items[0].Facts["pools"], []string{"a"}) {
		t.Fatalf("%+v", items[0])
	}
	stub.alive["/two"] = domain.AliveInfo{}
	if got := e.at(0); len(got) != 2 {
		t.Fatalf("%+v", got)
	}
}

// cell 是一个后端在一分钟里：转过去 ok 个成了、bad 个出错，另有 blocked 个被拦下（不转发，网关答 503 时也计进 E5xx）。
func cell(backend string, ok, bad, blocked int64) domain.BackendCell {
	c := domain.BackendCell{Backend: backend, N: ok + bad + blocked, Classes: [5]int64{ok, blocked, bad, 0, 0}, E5xx: bad + blocked, Hist: make([]int64, 14)}
	c.Hist[4] = ok + bad
	return c
}

func errorEnv(t *testing.T, minutes ...domain.MinuteCell) (*env, *statsStub) {
	t.Helper()
	stub := &statsStub{alive: map[string]domain.AliveInfo{"/logs": {Present: true, At: t0}}, err: map[string]error{}, pools: map[string]domain.PoolStats{"wan": {Minutes: minutes}}}
	return statsEnv(t, stub, domain.Pool{Name: "wan", Kind: domain.KindEgress, KeeperMetricsURL: "http://k", LogRoot: "/logs"}), stub
}

// 后端出错：不到 20 个不判断；5% 起要留意，20% 起要处理；恰好在线上的算过线。
func TestBackendErrorsThresholds(t *testing.T) {
	at := func(b ...domain.BackendCell) domain.MinuteCell {
		return domain.MinuteCell{Minute: t0.Add(-5 * time.Minute), Backends: b}
	}
	for name, c := range map[string]struct {
		cell domain.BackendCell
		want application.Severity
	}{
		"19 forwarded, all of them failed":              {cell("a", 0, 19, 0), ""},
		"20 forwarded, one failed is 5%":                {cell("a", 19, 1, 0), application.SeverityWatch},
		"just under 5%":                                 {cell("a", 96, 4, 0), ""},
		"just under 20%":                                {cell("a", 81, 19, 0), application.SeverityWatch},
		"20% needs handling":                            {cell("a", 80, 20, 0), application.SeverityAction},
		"refused requests are not the backend's errors": {cell("a", 100, 0, 500), ""},
		"nothing at all":                                {cell("a", 0, 0, 0), ""},
	} {
		e, _ := errorEnv(t, at(c.cell))
		items := e.at(0)
		if c.want == "" {
			if len(items) != 0 {
				t.Errorf("%s: %+v", name, items)
			}
			continue
		}
		if len(items) != 1 || items[0].Kind != application.KindBackendErrors || items[0].Severity != c.want || items[0].Pool != "wan" {
			t.Errorf("%s: %+v", name, items)
		}
	}
}

// 池清单里写着只用来测试的后端：照样算、照样报，事实里多一项 test；别的后端没有这一项。总览的池里也带着这份名单。
func TestBackendErrorsSayWhichBackendIsForTesting(t *testing.T) {
	stub := &statsStub{alive: map[string]domain.AliveInfo{"/logs": {Present: true, At: t0}}, err: map[string]error{}, pools: map[string]domain.PoolStats{
		"in": {Minutes: []domain.MinuteCell{{Minute: t0.Add(-5 * time.Minute), Backends: []domain.BackendCell{cell("standin", 0, 30, 0), cell("shop", 20, 10, 0)}}}}}}
	e := statsEnv(t, stub, domain.Pool{Name: "in", Kind: domain.KindIngress, KeeperMetricsURL: "http://k", LogRoot: "/logs", TestBackends: []string{"standin"},
		Limiter: &domain.LimiterTarget{AdminURL: "https://l", ServerName: "l"}})
	item := find(e.at(0), application.KindBackendErrors)
	want := []map[string]any{
		{"backend": "standin", "forwarded": int64(30), "errors": int64(30), "ratio": 1.0, "test": true},
		{"backend": "shop", "forwarded": int64(30), "errors": int64(10), "ratio": 1.0 / 3},
	}
	if item == nil || item.Severity != application.SeverityAction || !reflect.DeepEqual(item.Facts["backends"], want) {
		t.Fatalf("%+v", item)
	}
}

// 几个后端合成一项，重的在前，级别取最重的；窗口之外的分钟不算；没有后端的那一项不算。
func TestBackendErrorsIsOneItemPerPoolOverTheWindow(t *testing.T) {
	none := cell("", 0, 90, 0)
	none.NoBackend = true
	e, stub := errorEnv(t,
		domain.MinuteCell{Minute: t0.Add(-16 * time.Minute), Backends: []domain.BackendCell{cell("old", 0, 500, 0)}},
		domain.MinuteCell{Minute: t0.Add(-15 * time.Minute), Backends: []domain.BackendCell{cell("slow", 45, 5, 0), cell("fine", 100, 0, 0)}},
		domain.MinuteCell{Minute: t0.Add(-time.Minute), Backends: []domain.BackendCell{cell("slow", 45, 5, 0), cell("down", 10, 30, 0), none}},
	)
	items := e.at(0)
	wantKinds(t, items, "backend_errors@wan")
	want := []map[string]any{
		{"backend": "down", "forwarded": int64(40), "errors": int64(30), "ratio": 0.75},
		{"backend": "slow", "forwarded": int64(100), "errors": int64(10), "ratio": 0.1},
	}
	if items[0].Severity != application.SeverityAction || !reflect.DeepEqual(items[0].Facts["backends"], want) || items[0].Facts["window_seconds"] != 900 || items[0].Facts["min_requests"] != 20 {
		t.Fatalf("%+v", items[0])
	}
	// 日志收集停了：数是旧的，不拿它说后端的事；那件事由 log_collection_down 说
	stub.alive["/logs"] = domain.AliveInfo{Present: true, At: t0.Add(-10 * time.Minute)}
	wantKinds(t, e.at(0), "log_collection_down@")
}
