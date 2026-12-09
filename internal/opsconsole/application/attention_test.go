package application_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/opsconsole/application"
	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
	"go.idp.xyz/idp-gateway/internal/opsconsole/ports"
)

// ---- 替身 ----

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time  { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *clock) set(t time.Time) { c.mu.Lock(); c.now = t; c.mu.Unlock() }

// keeperStub 给每个池一段指标文本，或者一个错误（连不上）。
type keeperStub struct {
	mu   sync.Mutex
	text map[string]string
	down map[string]bool
}

func (k *keeperStub) Metrics(_ context.Context, p domain.Pool) ([]byte, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.down[p.Name] {
		return nil, errors.New("keeper metrics are not reachable")
	}
	return []byte(k.text[p.Name]), nil
}

func (k *keeperStub) put(pool, text string) {
	k.mu.Lock()
	k.text[pool], k.down[pool] = text, false
	k.mu.Unlock()
}

func (k *keeperStub) drop(pool string) { k.mu.Lock(); k.down[pool] = true; k.mu.Unlock() }

type certsStub struct {
	list map[string][]ports.Certificate
	err  map[string]error
}

func (c certsStub) Certificates(dir string, _ time.Time) ([]ports.Certificate, error) {
	return c.list[dir], c.err[dir]
}

type limiterStub struct {
	mu      sync.Mutex
	limits  map[string]string // 池 -> /v1/ops/limits 的正文；没有就是连不上
	blocks  map[string]string
	changes map[string][]string // 池 -> 改动记录的行（JSON，新的在前）；没有这个池就是连不上
	calls   []string
}

func (l *limiterStub) Call(_ context.Context, pool, method, path string, _ []byte) (ports.Reply, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, method+" "+pool+" "+path)
	switch {
	case path == "/v1/ops/limits":
		if b, ok := l.limits[pool]; ok {
			return ports.Reply{Status: 200, Body: []byte(b)}, nil
		}
	case path == "/v1/ops/blocks":
		if b, ok := l.blocks[pool]; ok {
			return ports.Reply{Status: 200, Body: []byte(b)}, nil
		}
	case strings.HasPrefix(path, "/v1/ops/changes?limit="):
		if rows, ok := l.changes[pool]; ok {
			var n int
			fmt.Sscanf(strings.TrimPrefix(path, "/v1/ops/changes?limit="), "%d", &n)
			if n < len(rows) {
				rows = rows[:n]
			}
			return ports.Reply{Status: 200, Body: []byte(`{"records":[` + strings.Join(rows, ",") + `]}`)}, nil
		}
	}
	return ports.Reply{}, errors.New("down")
}

type journalStub struct{ rows []map[string]any } // 新的在前

func (j *journalStub) Append(domain.AuditRecord) error { return nil }
func (j *journalStub) Recent(_ string, limit int) ([]map[string]any, error) {
	if limit < len(j.rows) {
		return j.rows[:limit], nil
	}
	return j.rows, nil
}
func (j *journalStub) ConsoleAuditPath() string { return "console-audit.jsonl" }

type env struct {
	svc     *application.Service
	clock   *clock
	keeper  *keeperStub
	certs   certsStub
	limiter *limiterStub
	journal *journalStub
}

var t0 = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

func newEnv(t *testing.T, pools ...domain.Pool) *env {
	t.Helper()
	if len(pools) == 0 {
		pools = []domain.Pool{{Name: "wan", Kind: domain.KindEgress, KeeperMetricsURL: "http://k", PKIDir: "wan-pki"}}
	}
	e := &env{
		clock:   &clock{now: t0},
		keeper:  &keeperStub{text: map[string]string{}, down: map[string]bool{}},
		certs:   certsStub{list: map[string][]ports.Certificate{}, err: map[string]error{}},
		limiter: &limiterStub{limits: map[string]string{}, blocks: map[string]string{}, changes: map[string][]string{}},
		journal: &journalStub{},
	}
	e.svc = application.New(application.Config{Pools: pools, Keeper: e.keeper, Certs: e.certs, Limiter: e.limiter, Journal: e.journal, Clock: e.clock})
	return e
}

// at 把时钟拨到 t0 + d，抓一遍（总览），给出「需要处理」。
func (e *env) at(d time.Duration) []application.AttentionItem {
	e.clock.set(t0.Add(d))
	return e.svc.Report(context.Background()).Attention
}

// metrics 是一份看守的指标文本；零值是一个健康的、刚启动一个小时的看守，最近一眼就在「此刻」。
type metrics struct {
	now        time.Time
	startedAgo time.Duration // 看守启动于此刻之前多久；零是一小时
	lookAgo    time.Duration
	interval   int
	failed     bool
	condition  string // whole、down、orphaned、unknown；空是 whole
	outcome    string // 空是 IN_SYNC
	busy       bool
	unrepaired int
	starts     int
	putBack    int
	tended     map[string]bool // 照看的服务：名字 -> 在不在跑；nil 是没有 --tend
	unfollowed int
}

func (m metrics) String() string {
	if m.interval == 0 {
		m.interval = 10
	}
	if m.startedAgo == 0 {
		m.startedAgo = time.Hour
	}
	cond := m.condition
	if cond == "" {
		cond = "whole"
	}
	outcome := m.outcome
	if outcome == "" {
		outcome = "IN_SYNC"
	}
	flag := func(b bool) int {
		if b {
			return 1
		}
		return 0
	}
	var b strings.Builder
	fmt.Fprintf(&b, "idp_gateway_keeper_info{project=\"p\"} 1\n")
	fmt.Fprintf(&b, "idp_gateway_keeper_start_time_seconds %d.000\n", m.now.Add(-m.startedAgo).Unix())
	fmt.Fprintf(&b, "idp_gateway_keeper_look_interval_seconds %d\n", m.interval)
	fmt.Fprintf(&b, "idp_gateway_keeper_last_look_timestamp_seconds %d.000\n", m.now.Add(-m.lookAgo).Unix())
	fmt.Fprintf(&b, "idp_gateway_keeper_last_look_failed %d\n", flag(m.failed))
	for _, c := range []string{"whole", "down", "orphaned", "unknown"} {
		fmt.Fprintf(&b, "idp_gateway_pool_condition{condition=%q} %d\n", c, flag(c == cond))
	}
	fmt.Fprintf(&b, "idp_gateway_pool_busy %d\n", flag(m.busy))
	fmt.Fprintf(&b, "idp_gateway_pool_unrepaired_attempts %d\n", m.unrepaired)
	fmt.Fprintf(&b, "idp_gateway_pool_starts_total %d\n", m.starts)
	for _, o := range []string{"IN_SYNC", "RESTORED", "RESTART_PENDING", "UNKNOWN", "UNCONFIRMED"} {
		fmt.Fprintf(&b, "idp_gateway_pool_reconcile_outcome{outcome=%q} %d\n", o, flag(o == outcome))
	}
	fmt.Fprintf(&b, "idp_gateway_pool_last_reconcile_timestamp_seconds %d.000\n", m.now.Unix()-30)
	fmt.Fprintf(&b, "idp_gateway_pool_snapshots_put_back_total %d\n", m.putBack)
	if m.tended != nil {
		for name, running := range m.tended {
			fmt.Fprintf(&b, "idp_gateway_pool_tended_running{service=%q,pinned=\"false\"} %d\n", name, flag(running))
		}
		fmt.Fprintf(&b, "idp_gateway_pool_unfollowed_addresses %d\n", m.unfollowed)
		fmt.Fprintf(&b, "idp_gateway_pool_repins_total 0\n")
	}
	return b.String()
}

// feed 在 t0+d 抓一次，指标由 mod 改过的 metrics 给出。
func (e *env) feed(pool string, d time.Duration, mod func(*metrics)) []application.AttentionItem {
	m := metrics{now: t0.Add(d)}
	if mod != nil {
		mod(&m)
	}
	e.keeper.put(pool, m.String())
	return e.at(d)
}

func kinds(items []application.AttentionItem) []string {
	out := []string{}
	for _, i := range items {
		out = append(out, string(i.Kind)+"@"+i.Pool)
	}
	return out
}

func find(items []application.AttentionItem, kind application.Kind) *application.AttentionItem {
	for i := range items {
		if items[i].Kind == kind {
			return &items[i]
		}
	}
	return nil
}

func wantKinds(t *testing.T, items []application.AttentionItem, want ...string) {
	t.Helper()
	got := kinds(items)
	if want == nil {
		want = []string{}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("attention = %v, want %v", got, want)
	}
}

// ---- 看守的八条规则 ----

func TestHealthyPoolHasNothingToHandle(t *testing.T) {
	e := newEnv(t)
	items := e.feed("wan", 0, nil)
	if items == nil || len(items) != 0 {
		t.Fatalf("a healthy pool must give an empty (non-nil) list, got %#v", items)
	}
	if b, _ := json.Marshal(items); string(b) != "[]" {
		t.Fatalf("%s", b)
	}
}

// KeeperDown：up == 0 持续 1 分钟。
func TestKeeperDownNeedsAMinute(t *testing.T) {
	e := newEnv(t)
	wantKinds(t, e.feed("wan", 0, nil))
	e.keeper.drop("wan")
	for _, d := range []time.Duration{15 * time.Second, 30 * time.Second, 60 * time.Second} {
		wantKinds(t, e.at(d)) // 看见开始于 +15s；到 +60s 才 45 秒
	}
	items := e.at(75 * time.Second)
	wantKinds(t, items, "keeper_down@wan")
	i := items[0]
	if i.Severity != application.SeverityAction || i.Since != t0.Add(15*time.Second).Format(time.RFC3339) || i.SinceIsLowerBound {
		t.Fatalf("%+v", i)
	}
	if i.Facts["last_reachable_at"] != t0.Format(time.RFC3339) {
		t.Fatalf("%v", i.Facts)
	}
	// 看守回来了，项就没了。
	wantKinds(t, e.feed("wan", 90*time.Second, nil))
}

// 控制台刚启动、一直读不到看守：持续了多久验证不了，照实报出并标明起点只是下限，不假装知道。
func TestKeeperDownWithoutEnoughHistoryIsReportedAsALowerBound(t *testing.T) {
	e := newEnv(t)
	e.keeper.drop("wan")
	items := e.at(0)
	wantKinds(t, items, "keeper_down@wan")
	if !items[0].SinceIsLowerBound || items[0].Since != t0.Format(time.RFC3339) {
		t.Fatalf("%+v", items[0])
	}
}

// KeeperStalled：time() - 最后一眼 > 600，没有 for:。
func TestKeeperStalledIsMoreThanTenMinutes(t *testing.T) {
	e := newEnv(t)
	wantKinds(t, e.feed("wan", 0, func(m *metrics) { m.lookAgo = 600 * time.Second; m.interval = 3600 }))
	items := e.feed("wan", 20*time.Second, func(m *metrics) { m.lookAgo = 601 * time.Second; m.interval = 3600 })
	wantKinds(t, items, "keeper_stalled@wan")
	if f := items[0].Facts; f["seconds_since_last_look"] != int64(601) || f["threshold_seconds"] != 600 || items[0].Severity != application.SeverityAction {
		t.Fatalf("%+v", items[0])
	}
}

// 数据太旧（五个看的间隔），不到 stalled：另一种，更轻。
func TestKeeperStaleIsItsOwnKind(t *testing.T) {
	e := newEnv(t)
	items := e.feed("wan", 0, func(m *metrics) { m.lookAgo = 120 * time.Second }) // 间隔 10 秒，120 秒 > 50 秒
	wantKinds(t, items, "keeper_stale@wan")
	if items[0].Severity != application.SeverityWatch || items[0].Facts["look_interval_seconds"] != float64(10) {
		t.Fatalf("%+v", items[0])
	}
}

// KeeperLookFailing：last_look_failed == 1 持续 2 分钟。
func TestLookFailingNeedsTwoMinutes(t *testing.T) {
	e := newEnv(t)
	wantKinds(t, e.feed("wan", 0, nil))
	failing := func(m *metrics) { m.failed = true }
	wantKinds(t, e.feed("wan", 15*time.Second, failing))
	wantKinds(t, e.feed("wan", 120*time.Second, failing)) // 105 秒
	items := e.feed("wan", 135*time.Second, failing)
	wantKinds(t, items, "keeper_look_failing@wan")
	if items[0].Severity != application.SeverityWatch || items[0].Since != t0.Add(15*time.Second).Format(time.RFC3339) {
		t.Fatalf("%+v", items[0])
	}
	wantKinds(t, e.feed("wan", 150*time.Second, nil))
}

// PoolNotWhole：whole == 0 持续 2 分钟；带条件、busy、没修好的次数。
func TestPoolNotWholeNeedsTwoMinutes(t *testing.T) {
	e := newEnv(t)
	wantKinds(t, e.feed("wan", 0, nil))
	down := func(m *metrics) { m.condition, m.busy, m.unrepaired = "down", true, 3 }
	wantKinds(t, e.feed("wan", 30*time.Second, down))
	wantKinds(t, e.feed("wan", 140*time.Second, down)) // 110 秒
	items := e.feed("wan", 150*time.Second, down)
	wantKinds(t, items, "pool_not_whole@wan")
	f := items[0].Facts
	if items[0].Severity != application.SeverityAction || f["condition"] != "down" || f["busy"] != true || f["unrepaired_attempts"] != 3 {
		t.Fatalf("%+v", items[0])
	}
	// 「没看成」（unknown）也是 whole == 0。
	e2 := newEnv(t)
	wantKinds(t, e2.feed("wan", 0, func(m *metrics) { m.condition = "unknown" }), "pool_not_whole@wan") // 控制台刚启动：下限
}

// PoolNotConfirmed：UNKNOWN 或 UNCONFIRMED 持续 5 分钟。
func TestPoolNotConfirmedNeedsFiveMinutes(t *testing.T) {
	for _, outcome := range []string{"UNKNOWN", "UNCONFIRMED"} {
		e := newEnv(t)
		wantKinds(t, e.feed("wan", 0, nil))
		bad := func(m *metrics) { m.outcome = outcome }
		wantKinds(t, e.feed("wan", 10*time.Second, bad))
		wantKinds(t, e.feed("wan", 305*time.Second, bad)) // 295 秒
		items := e.feed("wan", 310*time.Second, bad)
		wantKinds(t, items, "pool_not_confirmed@wan")
		if items[0].Severity != application.SeverityAction || items[0].Facts["outcome"] != outcome {
			t.Fatalf("%s: %+v", outcome, items[0])
		}
	}
	// RESTORED 不是。
	e := newEnv(t)
	wantKinds(t, e.feed("wan", 0, func(m *metrics) { m.outcome = "RESTORED" }))
	wantKinds(t, e.feed("wan", 600*time.Second, func(m *metrics) { m.outcome = "RESTORED" }))
}

// PoolRestartPending：RESTART_PENDING 持续 5 分钟，是「要留意」。
func TestPoolRestartPendingNeedsFiveMinutes(t *testing.T) {
	e := newEnv(t)
	wantKinds(t, e.feed("wan", 0, nil))
	pending := func(m *metrics) { m.outcome = "RESTART_PENDING" }
	wantKinds(t, e.feed("wan", 10*time.Second, pending))
	wantKinds(t, e.feed("wan", 300*time.Second, pending))
	items := e.feed("wan", 310*time.Second, pending)
	wantKinds(t, items, "pool_restart_pending@wan")
	if items[0].Severity != application.SeverityWatch {
		t.Fatalf("%+v", items[0])
	}
}

// PoolBroughtBack / PoolSnapshotPutBack：15 分钟里计数增加过，15 分钟后自己停。
func TestCountersIncreasedInTheWindow(t *testing.T) {
	cases := []struct {
		kind string
		set  func(*metrics, int)
	}{
		{"pool_brought_back", func(m *metrics, n int) { m.starts = n }},
		{"pool_snapshot_put_back", func(m *metrics, n int) { m.putBack = n }},
	}
	for _, c := range cases {
		e := newEnv(t)
		wantKinds(t, e.feed("wan", 0, func(m *metrics) { c.set(m, 1) })) // 看守已经启动一个小时：这个 1 是以前的
		wantKinds(t, e.feed("wan", 30*time.Second, func(m *metrics) { c.set(m, 1) }))
		items := e.feed("wan", 60*time.Second, func(m *metrics) { c.set(m, 2) })
		wantKinds(t, items, c.kind+"@wan")
		i := items[0]
		if i.Severity != application.SeverityWatch || i.Since != t0.Add(60*time.Second).Format(time.RFC3339) ||
			i.Facts["basis"] != "increase_in_window" || i.Facts["increase_in_window"] != int64(1) || i.Facts["total"] != int64(2) {
			t.Fatalf("%s: %+v", c.kind, i)
		}
		// 增加发生在 +60 秒；+14 分钟时还在窗口里，过了 +16 分钟就停。
		wantKinds(t, e.feed("wan", 14*time.Minute, func(m *metrics) { c.set(m, 2) }), c.kind+"@wan")
		wantKinds(t, e.feed("wan", 16*time.Minute+30*time.Second, func(m *metrics) { c.set(m, 2) }))
	}
}

// 计数在重置（看守重启）之后从 0 起：新的值算增加。
func TestCounterResetCountsAsIncrease(t *testing.T) {
	e := newEnv(t)
	wantKinds(t, e.feed("wan", 0, func(m *metrics) { m.starts = 5 }))
	items := e.feed("wan", 30*time.Second, func(m *metrics) { m.starts = 1; m.startedAgo = 20 * time.Second })
	wantKinds(t, items, "pool_brought_back@wan")
}

// 规则的第二半：看守启动不到 15 分钟而计数不是 0，Prometheus 第一次读到时已经是 1，看不出长过。
func TestCounterNonZeroRightAfterTheKeeperStarted(t *testing.T) {
	e := newEnv(t)
	items := e.feed("wan", 0, func(m *metrics) { m.starts = 1; m.startedAgo = 5 * time.Minute })
	wantKinds(t, items, "pool_brought_back@wan")
	if items[0].Facts["basis"] != "keeper_started_recently" || items[0].Since != t0.Add(-5*time.Minute).Format(time.RFC3339) {
		t.Fatalf("%+v", items[0])
	}
	// 启动已经 20 分钟、计数是 1、控制台又没有更早的样本：看不出这一次什么时候发生，不报（不编）。
	e2 := newEnv(t)
	wantKinds(t, e2.feed("wan", 0, func(m *metrics) { m.starts = 1; m.startedAgo = 20 * time.Minute }))
	// 启动不到 15 分钟、计数是 0：没有。
	e3 := newEnv(t)
	wantKinds(t, e3.feed("wan", 0, func(m *metrics) { m.startedAgo = 5 * time.Minute }))
}

// ---- 规则之外的 ----

func TestUnfollowedAddressesAndTendedServices(t *testing.T) {
	e := newEnv(t)
	items := e.feed("wan", 0, func(m *metrics) {
		m.tended = map[string]bool{"sync-jwks": false, "signer": true, "cache": false}
		m.unfollowed = 2
	})
	wantKinds(t, items, "tended_service_down@wan", "upstream_unfollowed@wan")
	down := find(items, application.KindTendedDown)
	if down.Severity != application.SeverityAction || !reflect.DeepEqual(down.Facts["services"], []string{"cache", "sync-jwks"}) {
		t.Fatalf("%+v", down)
	}
	un := find(items, application.KindUpstreamUnfollow)
	if un.Severity != application.SeverityWatch || un.Facts["count"] != 2 {
		t.Fatalf("%+v", un)
	}
	// 跟上了、都在跑了。
	wantKinds(t, e.feed("wan", 20*time.Second, func(m *metrics) { m.tended = map[string]bool{"sync-jwks": true, "signer": true} }))
	// 没有 --tend：没有这两项指标，不是 0。
	wantKinds(t, newEnv(t).feed("wan", 0, nil))
}

// 最近一眼没看成时，看守把照看的服务一概算作没在跑：那是没看见，不报成「没在跑」。
func TestTendedServicesAreNotReportedWhenTheLookFailed(t *testing.T) {
	e := newEnv(t)
	items := e.feed("wan", 0, func(m *metrics) { m.failed = true; m.tended = map[string]bool{"sync-jwks": false} })
	if find(items, application.KindTendedDown) != nil {
		t.Fatalf("%v", kinds(items))
	}
}

func TestStatusWithoutAKeeperAddressRaisesNothingFromTheKeeper(t *testing.T) {
	e := newEnv(t, domain.Pool{Name: "wan", Kind: domain.KindEgress})
	wantKinds(t, e.at(0))
}

// ---- 证书 ----

func TestCertificates(t *testing.T) {
	cert := func(file string, days int) ports.Certificate { return ports.Certificate{File: file, DaysLeft: days} }
	cases := []struct {
		name  string
		certs []ports.Certificate
		want  string // 空是没有
		sev   application.Severity
	}{
		{"fine", []ports.Certificate{cert("a.crt", 30), cert("b.crt", 355)}, "", ""},
		{"29 days", []ports.Certificate{cert("a.crt", 29)}, "certificate_expiring", application.SeverityWatch},
		{"7 days is still a watch", []ports.Certificate{cert("a.crt", 7)}, "certificate_expiring", application.SeverityWatch},
		{"6 days", []ports.Certificate{cert("a.crt", 6)}, "certificate_expiring", application.SeverityAction},
		{"expired", []ports.Certificate{cert("a.crt", -1)}, "certificate_expiring", application.SeverityAction},
	}
	for _, c := range cases {
		e := newEnv(t)
		e.certs.list["wan-pki"] = c.certs
		e.keeper.put("wan", metrics{now: t0}.String())
		items := e.at(0)
		if c.want == "" {
			wantKinds(t, items)
			continue
		}
		wantKinds(t, items, c.want+"@wan")
		if items[0].Severity != c.sev || items[0].Since != "" {
			t.Errorf("%s: %+v", c.name, items[0])
		}
	}
	// 同一个池同一种情况只出一项：几张都不足，带名字和天数，最近到期的在前，级别取最重的。
	e := newEnv(t)
	e.certs.list["wan-pki"] = []ports.Certificate{cert("gateway.crt", 21), cert("authz.crt", 5), cert("ca.crt", 300), cert("old.crt", -3)}
	e.keeper.put("wan", metrics{now: t0}.String())
	items := e.at(0)
	wantKinds(t, items, "certificate_expiring@wan")
	got := items[0].Facts["certificates"].([]map[string]any)
	if items[0].Severity != application.SeverityAction || len(got) != 3 || got[0]["file"] != "old.crt" || got[0]["expired"] != true || got[0]["days_left"] != -3 || got[2]["file"] != "gateway.crt" {
		t.Fatalf("%+v", items[0])
	}
}

func TestCertificatesThatCannotBeRead(t *testing.T) {
	e := newEnv(t)
	e.certs.err["wan-pki"] = errors.New("permission denied")
	e.keeper.put("wan", metrics{now: t0}.String())
	items := e.at(0)
	wantKinds(t, items, "certificates_unreadable@wan")
	if items[0].Severity != application.SeverityWatch || items[0].Facts["directory_unreadable"] != true {
		t.Fatalf("%+v", items[0])
	}
	for _, f := range items[0].Facts {
		if s, ok := f.(string); ok && strings.Contains(s, "permission") {
			t.Fatal("the error text must not be copied into the facts")
		}
	}
	e2 := newEnv(t)
	e2.certs.list["wan-pki"] = []ports.Certificate{{File: "x.crt", Error: "holds no certificate"}, {File: "ok.crt", DaysLeft: 100}}
	e2.keeper.put("wan", metrics{now: t0}.String())
	items = e2.at(0)
	wantKinds(t, items, "certificates_unreadable@wan")
	if !reflect.DeepEqual(items[0].Facts["files"], []string{"x.crt"}) || items[0].Facts["directory_unreadable"] != false {
		t.Fatalf("%+v", items[0])
	}
}

func TestNearestCertificate(t *testing.T) {
	e := newEnv(t)
	e.certs.list["wan-pki"] = []ports.Certificate{{File: "ca.crt", DaysLeft: 355}, {File: "x.crt", Error: "broken"}, {File: "gateway.crt", DaysLeft: 21}, {File: "authz.crt", DaysLeft: 21}}
	e.keeper.put("wan", metrics{now: t0}.String())
	pools := e.svc.Report(context.Background()).Pools
	if n := pools[0].NearestCertificate; n == nil || n.File != "gateway.crt" || n.DaysLeft != 21 {
		t.Fatalf("%+v", n)
	}
	e2 := newEnv(t)
	e2.keeper.put("wan", metrics{now: t0}.String())
	if n := e2.svc.Report(context.Background()).Pools[0].NearestCertificate; n != nil {
		t.Fatalf("a pool without certificates has no nearest one: %+v", n)
	}
}

// ---- 限流服务 ----

func ingressEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t, domain.Pool{Name: "ingress", Kind: domain.KindIngress, KeeperMetricsURL: "http://k", Limiter: &domain.LimiterTarget{AdminURL: "https://x", ServerName: "l"}})
	e.keeper.put("ingress", metrics{now: t0}.String())
	return e
}

func TestLimiterItems(t *testing.T) {
	good := `{"version":"v1","buckets":3,"last_load_error":null,"rules":[{"id":"a"}]}`
	e := ingressEnv(t)
	// 连不上。
	items := e.at(0)
	wantKinds(t, items, "limiter_unreachable@ingress")
	if items[0].Severity != application.SeverityAction {
		t.Fatalf("%+v", items[0])
	}
	// 读额度文件失败、沿用旧表。
	e.limiter.limits["ingress"] = `{"version":"v1","buckets":3,"last_load_error":{"at":"2026-12-09T11:00:00Z","error":"x"},"rules":[]}`
	e.limiter.blocks["ingress"] = `{"blocks":[]}`
	items = e.at(10 * time.Second)
	wantKinds(t, items, "limiter_limits_load_failed@ingress")
	if items[0].Severity != application.SeverityWatch || items[0].Facts["at"] != "2026-12-09T11:00:00Z" || items[0].Facts["limits_version"] != "v1" {
		t.Fatalf("%+v", items[0])
	}
	// 封了超过 7 天的，带个数。
	old := t0.Add(-8 * 24 * time.Hour).Format(time.RFC3339Nano)
	recent := t0.Add(-time.Hour).Format(time.RFC3339Nano)
	e.limiter.limits["ingress"] = good
	e.limiter.blocks["ingress"] = fmt.Sprintf(`{"blocks":[{"at":%q,"expired":false},{"at":%q,"expired":false},{"at":%q,"expired":false},{"at":%q,"expired":true}]}`, old, old, recent, old)
	items = e.at(20 * time.Second)
	wantKinds(t, items, "blocks_stale@ingress")
	if items[0].Severity != application.SeverityWatch || items[0].Facts["count"] != 2 || items[0].Facts["older_than_days"] != 7 || items[0].Facts["active_blocks"] != 3 {
		t.Fatalf("%+v", items[0])
	}
	// 都好了。
	e.limiter.blocks["ingress"] = `{"blocks":[]}`
	wantKinds(t, e.at(30*time.Second))
}

// ---- 一个池一种情况一项；排序 ----

func TestOrderIsActionFirstThenPoolThenKind(t *testing.T) {
	pools := []domain.Pool{
		{Name: "zeta", Kind: domain.KindEgress, KeeperMetricsURL: "http://k", PKIDir: "zeta-pki"},
		{Name: "alpha", Kind: domain.KindEgress, KeeperMetricsURL: "http://k", PKIDir: "alpha-pki"},
		{Name: "mid", Kind: domain.KindEgress, KeeperMetricsURL: "http://k", PKIDir: "mid-pki"},
	}
	e := newEnv(t, pools...)
	for _, p := range pools {
		e.keeper.put(p.Name, metrics{now: t0}.String())
	}
	e.certs.list["zeta-pki"] = []ports.Certificate{{File: "a.crt", DaysLeft: 3}}   // 要处理
	e.certs.list["alpha-pki"] = []ports.Certificate{{File: "a.crt", DaysLeft: 20}} // 要留意
	e.certs.list["mid-pki"] = []ports.Certificate{{File: "a.crt", DaysLeft: 2}}    // 要处理
	e.keeper.put("mid", metrics{now: t0, tended: map[string]bool{"j": false}, unfollowed: 1}.String())
	wantKinds(t, e.at(0),
		"certificate_expiring@mid", "tended_service_down@mid", "certificate_expiring@zeta", // 要处理：池名、再种类名
		"certificate_expiring@alpha", "upstream_unfollowed@mid") // 要留意
}

func TestEveryPoolKindIsOnceAndKindsMatchTheList(t *testing.T) {
	seen := map[application.Kind]bool{}
	for _, k := range application.AllKinds {
		if seen[k] {
			t.Fatalf("%s listed twice", k)
		}
		seen[k] = true
	}
	if len(seen) != 16 {
		t.Fatalf("%d kinds", len(seen))
	}
}

// 一个池，同时发生多种事：每种一项，且不重复。
func TestSeveralThingsAtOnceEachOnce(t *testing.T) {
	e := newEnv(t)
	e.certs.list["wan-pki"] = []ports.Certificate{{File: "a.crt", DaysLeft: 3}, {File: "b.crt", DaysLeft: 4}}
	e.feed("wan", 0, func(m *metrics) { m.condition = "down"; m.failed = true })
	items := e.feed("wan", 15*time.Second, func(m *metrics) { m.condition = "down"; m.failed = true })
	counts := map[application.Kind]int{}
	for _, i := range items {
		counts[i.Kind]++
	}
	for k, n := range counts {
		if n != 1 {
			t.Errorf("%s appears %d times", k, n)
		}
	}
	if counts[application.KindPoolNotWhole] != 1 || counts[application.KindKeeperLookFailing] != 1 || counts[application.KindCertExpiring] != 1 {
		t.Fatalf("%v", kinds(items))
	}
}

// ---- 样本 ----

func TestSamplesAreBoundedAndRefreshedPagesDoNotMultiplyThem(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 50; i++ { // 同一秒里刷新五十次
		e.feed("wan", time.Duration(i)*50*time.Millisecond, nil)
	}
	e.feed("wan", 2*time.Hour, nil)
	// 两个小时前的样本已经丢掉了：此时看守读不到，只有一个样本，是下限。
	e.keeper.drop("wan")
	items := e.at(2*time.Hour + 20*time.Second)
	wantKinds(t, items) // 刚掉线 20 秒：还在等 1 分钟
	items = e.at(2*time.Hour + 90*time.Second)
	wantKinds(t, items, "keeper_down@wan")
	if items[0].SinceIsLowerBound {
		t.Fatalf("the start was seen: %+v", items[0])
	}
}

func TestSampleKeepersFillsTheHistoryWithoutAViewer(t *testing.T) {
	e := newEnv(t)
	e.keeper.drop("wan")
	for _, d := range []time.Duration{0, 15 * time.Second, 30 * time.Second, 45 * time.Second, 60 * time.Second} {
		e.clock.set(t0.Add(d))
		e.svc.SampleKeepers(context.Background())
	}
	// 一直读不到、样本从 t0 起：到了 60 秒，来看的人看到「持续了」，起点是下限。
	items := e.at(61 * time.Second)
	wantKinds(t, items, "keeper_down@wan")
	if !items[0].SinceIsLowerBound || items[0].Since != t0.Format(time.RFC3339) {
		t.Fatalf("%+v", items[0])
	}
}
