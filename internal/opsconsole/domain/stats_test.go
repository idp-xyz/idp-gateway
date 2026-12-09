package domain

import (
	"math"
	"testing"
	"time"
)

var statsEdges = []int64{1, 2, 5, 10, 20, 50, 100, 200, 500, 1000, 2000, 5000, 10000}
var s0 = time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)

func cell(m time.Time, settled bool, listened int64, bs ...BackendCell) MinuteCell {
	return MinuteCell{Minute: m, ListenedMS: listened, Settled: settled, Backends: bs}
}

func back(name string, n, ok, blocked, e5 int64, hist map[int]int64) BackendCell {
	b := BackendCell{Backend: name, NoBackend: name == "", N: n, E5xx: e5, Reasons: map[string]int64{}}
	b.Classes[0], b.Classes[1] = ok, blocked
	b.Classes[4] = n - ok - blocked
	if blocked > 0 {
		b.Reasons["RATE_LIMITED"] = blocked
	}
	if len(hist) > 0 {
		b.Hist = make([]int64, len(statsEdges)+1)
		for i, v := range hist {
			b.Hist[i] = v
		}
	}
	return b
}

func TestStatsQueryBoundRoundsOutAndChecksTheRange(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 30, 0, time.UTC)
	q, err := StatsQuery{}.Bound(now)
	if err != nil || q.Since != time.Date(2026, 12, 10, 11, 0, 0, 0, time.UTC) || q.Until != time.Date(2026, 12, 10, 12, 1, 0, 0, time.UTC) || q.Callers != 10 {
		t.Fatalf("%+v %v", q, err)
	}
	// 自定义：since 向下、until 向上取整
	q, err = StatsQuery{Since: time.Date(2026, 12, 10, 8, 0, 59, 0, time.UTC), Until: time.Date(2026, 12, 10, 9, 0, 1, 0, time.UTC)}.Bound(now)
	if err != nil || q.Since != time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC) || q.Until != time.Date(2026, 12, 10, 9, 1, 0, 0, time.UTC) {
		t.Fatalf("%+v %v", q, err)
	}
	// 整分钟的范围不变
	q, _ = StatsQuery{Since: time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC), Until: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)}.Bound(now)
	if q.Until != time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC) {
		t.Fatalf("%+v", q)
	}
	for _, bad := range []StatsQuery{{Since: now, Until: now.Add(-time.Hour)}, {Since: now.Add(-8 * 24 * time.Hour)}, {Callers: 51}} {
		if _, err := bad.Bound(now); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
	// 与请求页同样的七天上限：恰好七天可以
	if _, err := (StatsQuery{Since: now.Add(-7 * 24 * time.Hour)}).Bound(now); err != nil {
		t.Errorf("seven days: %v", err)
	}
}

func TestSeriesGranularityKeepsThePointsUnderTheLimit(t *testing.T) {
	for span, want := range map[time.Duration]int{15 * time.Minute: 60, time.Hour: 60, 2 * time.Hour: 60, 3 * time.Hour: 120, 24 * time.Hour: 900, 7 * 24 * time.Hour: 7200} {
		if g := granularityFor(span); g != want {
			t.Errorf("%v: %d s, want %d", span, g, want)
		}
		if n := int(math.Ceil(span.Seconds() / float64(granularityFor(span)))); n > MaxSeriesPoints {
			t.Errorf("%v: %d points", span, n)
		}
	}
}

func TestSeriesAndSummaryAddUpAndNoDataIsNullNotZero(t *testing.T) {
	now := s0.Add(30 * time.Minute)
	q := StatsQuery{Pool: "p", Since: s0, Until: s0.Add(10 * time.Minute), Callers: 10}
	pool := Pool{Name: "p", Kind: KindIngress, LogRoot: "/l"}
	ps := PoolStats{Pool: pool, Alive: AliveInfo{Present: true, At: now}, Minutes: []MinuteCell{
		cell(s0, true, 60000, back("a", 10, 6, 3, 1, map[int]int64{3: 4, 6: 2}), back("b", 5, 5, 0, 0, map[int]int64{2: 5})),
		cell(s0.Add(time.Minute), true, 60000),                                               // 听了，没有请求：0
		cell(s0.Add(2*time.Minute), true, 30000, back("a", 4, 4, 0, 0, map[int]int64{3: 4})), // 只听了半分钟
		// 3 到 5 分钟：没有格子（logd 没在听）
		cell(s0.Add(6*time.Minute), false, 60000, back("", 2, 0, 2, 0, nil)), // 还没定下来
	}}
	r := BuildStats(q, now, statsEdges, AliveStaleAfter, []PoolStats{ps})
	if r.GranularitySeconds != 60 || len(r.Series) != 10 {
		t.Fatalf("%d s, %d points", r.GranularitySeconds, len(r.Series))
	}
	// 总数 = 序列之和 = 五类之和 = 各后端之和
	var seriesSum, backendSum int64
	for _, p := range r.Series {
		if p.Requests != nil {
			seriesSum += *p.Requests
			if *p.OK+*p.Other != *p.Requests {
				t.Errorf("point %s: ok %d + other %d != %d", p.At, *p.OK, *p.Other, *p.Requests)
			}
		}
	}
	for _, b := range r.Backends {
		backendSum += b.Requests
	}
	c := r.Summary.Classes
	if *r.Summary.Requests != 21 || seriesSum != 21 || backendSum != 21 || c.OK+c.Blocked+c.UpstreamError+c.Unauthenticated+c.Other != 21 || c.OK != 15 || c.Blocked != 5 {
		t.Fatalf("summary %d series %d backends %d classes %+v", *r.Summary.Requests, seriesSum, backendSum, *c)
	}
	// 没有数据的点是 null，听了没请求的点是 0
	null := func(i int) bool { return r.Series[i].Requests == nil }
	if null(0) || null(1) || null(2) || !null(3) || !null(4) || !null(5) || null(6) || !null(7) {
		t.Fatalf("null pattern wrong: %v", r.Series)
	}
	if *r.Series[1].Requests != 0 {
		t.Errorf("a quiet minute is 0, got %d", *r.Series[1].Requests)
	}
	// 半分钟的那一点是 partial；后面还会变的那一点 settled 为假
	if !r.Series[2].Partial || r.Series[0].Partial || r.Series[6].Settled || !r.Series[0].Settled || !r.Summary.Changing {
		t.Errorf("flags: %+v %+v %+v", r.Series[0], r.Series[2], r.Series[6])
	}
	if r.Summary.Minutes != 10 || r.Summary.CoveredMinutes != 4 || r.Summary.PartialMinutes != 1 {
		t.Errorf("minutes %d covered %d partial %d", r.Summary.Minutes, r.Summary.CoveredMinutes, r.Summary.PartialMinutes)
	}
	// 被拦下的按原因
	if len(r.Summary.BlockedReasons) != 1 || r.Summary.BlockedReasons[0] != (ReasonCount{"RATE_LIMITED", 5}) {
		t.Errorf("reasons %+v", r.Summary.BlockedReasons)
	}
	// 5xx 比例 = 1/21；转发 = 直方图之和 = 11
	if math.Abs(*r.Summary.Gateway5xxRatio-1.0/21) > 1e-9 || *r.Summary.Forwarded != 15 {
		t.Errorf("5xx %v forwarded %d", *r.Summary.Gateway5xxRatio, *r.Summary.Forwarded)
	}
	// 后端：a 有 14 条、b 5 条、没有判定的 2 条；没有判定那一项的 backend 是 null
	if len(r.Backends) != 3 || *r.Backends[0].Backend != "a" || r.Backends[0].Requests != 14 || r.Backends[2].Backend != nil {
		t.Errorf("%+v", r.Backends)
	}
	if r.Backends[0].P95 == nil || r.Backends[2].P95 != nil {
		t.Errorf("p95: %+v", r.Backends)
	}
	if r.Collection.Alive != true || r.Pools[0].NoData || r.Pools[0].CoveredMinutes != 4 {
		t.Errorf("%+v %+v", r.Collection, r.Pools[0])
	}
}

func TestNothingAtAllIsNullEverywhere(t *testing.T) {
	now := s0.Add(time.Hour)
	q := StatsQuery{Since: s0, Until: s0.Add(time.Hour), Callers: 10}
	r := BuildStats(q, now, statsEdges, AliveStaleAfter, []PoolStats{{Pool: Pool{Name: "p", LogRoot: "/l"}, Alive: AliveInfo{}}})
	if r.Summary.Requests != nil || r.Summary.Classes != nil || r.Summary.Latency.P95 != nil || !r.Pools[0].NoData || r.Collection.Alive || r.Collection.AliveAt != nil {
		t.Fatalf("%+v", r)
	}
	for _, p := range r.Series {
		if p.Requests != nil || p.CoveredMinutes != 0 {
			t.Fatalf("point %+v", p)
		}
	}
	if len(r.Series) != 60 || len(r.Backends) != 0 {
		t.Fatalf("%d points", len(r.Series))
	}
}

// 一个池很久没有行不是「没有数据」：格子都在（听了，0 个请求），last_line_at 只是一条信息。
func TestAQuietPoolHasDataAndALastLineTime(t *testing.T) {
	now := s0.Add(time.Hour)
	last := s0.Add(-3 * 24 * time.Hour)
	ps := PoolStats{Pool: Pool{Name: "p", LogRoot: "/l"}, Alive: AliveInfo{Present: true, At: now}, LastLineAt: &last}
	for m := s0; m.Before(s0.Add(time.Hour)); m = m.Add(time.Minute) {
		ps.Minutes = append(ps.Minutes, cell(m, true, 60000))
	}
	r := BuildStats(StatsQuery{Since: s0, Until: s0.Add(time.Hour), Callers: 10}, now, statsEdges, AliveStaleAfter, []PoolStats{ps})
	if *r.Summary.Requests != 0 || r.Pools[0].NoData || *r.Pools[0].LastLineAt != "2026-12-07T10:00:00Z" || r.Summary.Latency.P95 != nil {
		t.Fatalf("%+v", r.Summary)
	}
	if *r.Series[10].Requests != 0 {
		t.Fatal("a listened minute with no requests must be 0")
	}
}

func TestCallersAddUpAcrossHoursAndPoolsAndOthersAreCounted(t *testing.T) {
	now := s0.Add(3 * time.Hour)
	h := func(hour time.Time, settled bool, merged int, other *CallerCell, cs ...CallerCell) HourCell {
		return HourCell{Hour: hour, Settled: settled, Callers: cs, Other: other, Merged: merged}
	}
	a := PoolStats{Pool: Pool{Name: "ingress", LogRoot: "/l"}, Hours: []HourCell{
		h(s0, true, 3, &CallerCell{N: 7, Denied: 1}, CallerCell{ID: "x", Subject: "x", N: 10, Denied: 2, E5xx: 1}, CallerCell{ID: "y", N: 4}),
		h(s0.Add(time.Hour), false, 0, nil, CallerCell{ID: "x", N: 5}, CallerCell{N: 20}),
	}}
	b := PoolStats{Pool: Pool{Name: "egress", LogRoot: "/l"}, Hours: []HourCell{h(s0, true, 0, nil, CallerCell{ID: "acct", Subject: "svc", N: 9})}}
	r := BuildStats(StatsQuery{Since: s0.Add(10 * time.Minute), Until: s0.Add(70 * time.Minute), Callers: 3}, now, statsEdges, AliveStaleAfter, []PoolStats{a, b})
	c := r.Callers
	if c.From != "2026-12-10T10:00:00Z" || c.To != "2026-12-10T12:00:00Z" || !c.Changing {
		t.Fatalf("%+v", c)
	}
	// 没有调用方（ID 为 null）的 20 条排第一；x 在两个小时里 10+5；egress 的 acct 9；y 只有 4，被 callers=3 略去
	if len(c.Items) != 3 || c.Items[0].ID != nil || c.Items[0].Requests != 20 || *c.Items[1].ID != "x" || c.Items[1].Requests != 15 || c.Items[1].Denied != 2 || c.Items[2].Pool != "egress" || !c.Truncated {
		t.Fatalf("%+v", c)
	}
	if c.Other == nil || c.Other.Requests != 7 || c.Other.MergedCallers != 3 || c.Other.Denied != 1 {
		t.Fatalf("other %+v", c.Other)
	}
}

func TestCollectionAliveTurnsOnTheMarkerAge(t *testing.T) {
	now := s0
	pools := func(at time.Time, present bool) []PoolStats {
		return []PoolStats{{Pool: Pool{Name: "p", LogRoot: "/l"}, Alive: AliveInfo{Present: present, At: at, Started: at.Add(-time.Hour)}}}
	}
	if c := collectionOf(now, AliveStaleAfter, pools(now.Add(-time.Minute), true)); !c.Alive || *c.AgeSeconds != 60 || c.StaleAfterSeconds != 120 {
		t.Errorf("%+v", c)
	}
	if c := collectionOf(now, AliveStaleAfter, pools(now.Add(-AliveStaleAfter-time.Second), true)); c.Alive || c.AliveAt == nil {
		t.Errorf("%+v", c)
	}
	if c := collectionOf(now, AliveStaleAfter, pools(time.Time{}, false)); c.Alive || c.AliveAt != nil {
		t.Errorf("%+v", c)
	}
}
