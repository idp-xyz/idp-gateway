package domain

import (
	"math"
	"slices"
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

// 四份（放行、被拦下、没匹配到路由、网关没答上来）加起来恰好是请求数；合计是各行之和。
func TestOutcomePartsAddUpOnEveryRowAndInTheSummary(t *testing.T) {
	ps := PoolStats{Pool: Pool{Name: "p", LogRoot: "/l"}, Minutes: []MinuteCell{cell(s0, true, 60000,
		// 有后端的：100 个里 5 个被限流、2 个令牌里没有调用方，其余都过了检查（后端自己答的 4xx、5xx 也是过了的）
		BackendCell{Backend: "a", N: 100, Classes: [5]int64{80, 5, 6, 2, 7}, E5xx: 6, Hist: []int64{0, 0, 93}},
		// 没有后端的：4 个令牌没过、4 个 404、2 个网关自己答的 503
		BackendCell{NoBackend: true, N: 10, Classes: [5]int64{0, 0, 0, 4, 6}, E5xx: 2},
	)}}
	r := BuildStats(StatsQuery{Since: s0, Until: s0.Add(time.Minute), Callers: 10}, s0.Add(time.Hour), statsEdges, AliveStaleAfter, []PoolStats{ps})
	if got, want := r.Backends[0].Outcome, (Outcome{Passed: 93, Denied: 7}); got != want {
		t.Errorf("a: %+v, want %+v", got, want)
	}
	if got, want := r.Backends[1].Outcome, (Outcome{Denied: 4, Unrouted: 4, Unchecked: 2}); got != want {
		t.Errorf("no backend: %+v, want %+v", got, want)
	}
	if got, want := *r.Summary.Outcome, (Outcome{Passed: 93, Denied: 11, Unrouted: 4, Unchecked: 2}); got != want {
		t.Errorf("summary: %+v, want %+v", got, want)
	}
	if c := r.Summary.Classes; r.Summary.Outcome.Denied != c.Blocked+c.Unauthenticated {
		t.Errorf("denied %d is not blocked %d + unauthenticated %d", r.Summary.Outcome.Denied, c.Blocked, c.Unauthenticated)
	}
}

func TestOutcomeNeverGoesNegativeAndAlwaysAddsUp(t *testing.T) {
	for _, noBackend := range []bool{false, true} {
		for i := int64(0); i < 4*4*4*4*4; i++ {
			c := [5]int64{i % 4, i / 4 % 4, i / 16 % 4, i / 64 % 4, i / 256 % 4}
			n := c[0] + c[1] + c[2] + c[3] + c[4]
			for e5 := c[2]; e5 <= c[1]+c[2]+c[4]; e5++ {
				for _, forwarded := range []int64{0, c[2], c[2] + c[4]} {
					o := outcomeOf(&acc{n: n, classes: c, e5xx: e5, hist: []int64{forwarded}}, noBackend)
					if o.Passed+o.Denied+o.Unrouted+o.Unchecked != n || min(o.Passed, o.Denied, o.Unrouted, o.Unchecked) < 0 {
						t.Fatalf("no backend %v, classes %v, 5xx %d, forwarded %d: %+v", noBackend, c, e5, forwarded, o)
					}
				}
			}
		}
	}
}

func TestSeriesPointsCarryTheLatencyOfTheirOwnMinutes(t *testing.T) {
	ps := PoolStats{Pool: Pool{Name: "p", LogRoot: "/l"}, Minutes: []MinuteCell{
		cell(s0, true, 60000, back("a", 4, 4, 0, 0, map[int]int64{3: 4})),
		cell(s0.Add(time.Minute), true, 60000, back("a", 2, 2, 0, 0, map[int]int64{13: 2})), // 超过最后一档
		cell(s0.Add(2*time.Minute), true, 60000, back("a", 2, 0, 2, 0, nil)),                // 全被拦下：没有转过去的，没有延迟
	}}
	r := BuildStats(StatsQuery{Since: s0, Until: s0.Add(4 * time.Minute), Callers: 10}, s0.Add(time.Hour), statsEdges, AliveStaleAfter, []PoolStats{ps})
	p := r.Series
	if *p[0].Forwarded != 4 || *p[0].P50 != 7.5 || *p[0].P95 != 9.8 || p[0].P95Capped {
		t.Errorf("first point: %+v", p[0])
	}
	if *p[1].P95 != 10000 || !p[1].P95Capped {
		t.Errorf("above the last edge: %+v", p[1])
	}
	if *p[2].Forwarded != 0 || p[2].P50 != nil || p[2].P95 != nil {
		t.Errorf("nothing forwarded has no latency: %+v", p[2])
	}
	if p[3].Forwarded != nil || p[3].P95 != nil {
		t.Errorf("no data is null: %+v", p[3])
	}
}

func TestCallerTrendTellsNoRequestsFromNoData(t *testing.T) {
	now := s0.Add(5 * time.Hour)
	ps := PoolStats{Pool: Pool{Name: "p", LogRoot: "/l"},
		Minutes: []MinuteCell{cell(s0, true, 60000), cell(s0.Add(time.Hour), true, 60000)}, // 第二个小时听着，没有请求
		Hours: []HourCell{
			{Hour: s0, Settled: true, Callers: []CallerCell{{ID: "x", N: 10, Denied: 2, E5xx: 1}, {ID: "y", N: 4}}},
			// 第三个小时没有格子；第四个小时 y 不在表里，而有并进「其它」的：它可能在里面
			{Hour: s0.Add(3 * time.Hour), Settled: true, Callers: []CallerCell{{ID: "x", N: 5}}, Other: &CallerCell{N: 3}, Merged: 2},
		}}
	q := StatsQuery{Since: s0, Until: s0.Add(4 * time.Hour), Callers: 10}
	if r := BuildStats(q, now, statsEdges, AliveStaleAfter, []PoolStats{ps}); r.Callers.TrendStepSeconds != nil || r.Callers.Items[0].Trend != nil {
		t.Fatalf("not asked for, yet given: %+v", r.Callers)
	}
	q.CallerTrend = true
	c := BuildStats(q, now, statsEdges, AliveStaleAfter, []PoolStats{ps}).Callers
	show := func(v []*int64) (out []int64) {
		for _, p := range v {
			if p == nil {
				out = append(out, -1)
			} else {
				out = append(out, *p)
			}
		}
		return out
	}
	same := func(got []*int64, want ...int64) {
		t.Helper()
		if g := show(got); !slices.Equal(g, want) {
			t.Errorf("got %v, want %v (-1 is null)", g, want)
		}
	}
	if *c.TrendStepSeconds != 3600 || *c.Items[0].ID != "x" || *c.Items[1].ID != "y" {
		t.Fatalf("%+v", c)
	}
	same(c.Items[0].Trend.Requests, 10, 0, -1, 5)
	same(c.Items[0].Trend.Denied, 2, 0, -1, 0)
	same(c.Items[0].Trend.Gateway5xx, 1, 0, -1, 0)
	same(c.Items[1].Trend.Requests, 4, 0, -1, -1)
}

func TestCallerTrendAddsUpAndStaysShortOverSevenDays(t *testing.T) {
	ps := PoolStats{Pool: Pool{Name: "p", LogRoot: "/l"}}
	from := s0.Add(-7 * 24 * time.Hour).Add(20 * time.Minute)
	for h := from.Truncate(time.Hour); h.Before(s0.Add(20 * time.Minute)); h = h.Add(time.Hour) {
		ps.Hours = append(ps.Hours, HourCell{Hour: h, Settled: true, Callers: []CallerCell{{ID: "x", N: 3, Denied: 1}, {N: 2}}})
	}
	c := BuildStats(StatsQuery{Since: from, Until: s0.Add(20 * time.Minute), Callers: 10, CallerTrend: true}, s0.Add(time.Hour), statsEdges, AliveStaleAfter, []PoolStats{ps}).Callers
	if *c.TrendStepSeconds != 3*3600 || len(c.Items) != 2 {
		t.Fatalf("%+v", c)
	}
	for _, row := range c.Items {
		var n, denied int64
		for i, v := range row.Trend.Requests {
			n += *v
			denied += *row.Trend.Denied[i]
		}
		if len(row.Trend.Requests) > MaxTrendPoints || n != row.Requests || denied != row.Denied {
			t.Errorf("%d points, %d of %d requests, %d of %d denied", len(row.Trend.Requests), n, row.Requests, denied, row.Denied)
		}
	}
}

func TestRoutesAddUpAndSayWhatIsNotKnown(t *testing.T) {
	now := s0.Add(5 * time.Hour)
	hist := func(bucket int, n int64) []int64 { h := make([]int64, len(statsEdges)+1); h[bucket] = n; return h }
	ps := PoolStats{Pool: Pool{Name: "p", LogRoot: "/l"},
		Minutes: []MinuteCell{cell(s0.Add(time.Hour), true, 60000)}, // 第二个小时听着，没有请求
		Hours: []HourCell{
			{Hour: s0, Settled: true, Routes: []RouteCell{
				{Route: "orders-get", Backend: "orders", N: 10, Classes: [5]int64{6, 1, 2, 1, 0}, E5xx: 2, Hist: hist(5, 8)},
				{Route: "", N: 4, Classes: [5]int64{0, 0, 0, 0, 4}}}},
			// 第三个小时是旧版本写的；第四个小时有并进「其它」的，后端也换了
			{Hour: s0.Add(2 * time.Hour), Settled: true, Callers: []CallerCell{{ID: "x", N: 9}}, RoutesUnknown: true},
			{Hour: s0.Add(3 * time.Hour), Routes: []RouteCell{{Route: "orders-get", Backend: "orders-v2", N: 5, Classes: [5]int64{5}, Hist: hist(5, 5)}},
				RoutesOther: &RouteCell{N: 3, Classes: [5]int64{1, 2}, E5xx: 0}, RoutesMerged: 2},
		}}
	q := StatsQuery{Since: s0, Until: s0.Add(4 * time.Hour), Callers: 10}
	if r := BuildStats(q, now, statsEdges, AliveStaleAfter, []PoolStats{ps}); r.Routes != nil {
		t.Fatalf("not asked for, yet given: %+v", r.Routes)
	}
	q.Routes = true
	b := BuildStats(q, now, statsEdges, AliveStaleAfter, []PoolStats{ps}).Routes
	if len(b.Items) != 2 || b.UnknownHours != 1 || !b.Changing || b.Truncated || b.TrendStepSeconds != 3600 {
		t.Fatalf("%+v", b)
	}
	o, none := b.Items[0], b.Items[1]
	if *o.Route != "orders-get" || *o.Backend != "orders-v2" || o.Requests != 15 || o.Forwarded != 13 || o.UpstreamErrors != 2 || o.Unauthenticated != 1 || o.Gateway5xx != 2 ||
		o.Outcome != (Outcome{Passed: 13, Denied: 2}) || o.P50 == nil || *o.P50 <= 20 || *o.P95 > 50 {
		t.Errorf("%+v", o)
	}
	if none.Route != nil || none.Backend != nil || none.Requests != 4 || none.Outcome != (Outcome{Unrouted: 4}) || none.P95 != nil {
		t.Errorf("%+v", none)
	}
	if b.Other == nil || *b.Other != (RoutesOther{Requests: 3, Denied: 2, MergedRoutes: 2}) {
		t.Errorf("%+v", b.Other)
	}
	show := func(v []*int64) (out []int64) {
		for _, p := range v {
			if p == nil {
				out = append(out, -1)
			} else {
				out = append(out, *p)
			}
		}
		return out
	}
	// -1 是不知道：旧版本写的那一小时；并进「其它」的那一小时里没有它
	if g := show(o.Trend.Requests); !slices.Equal(g, []int64{10, 0, -1, 5}) {
		t.Errorf("orders-get %v", g)
	}
	if g := show(o.Trend.Denied); !slices.Equal(g, []int64{2, 0, -1, 0}) {
		t.Errorf("orders-get denied %v", g)
	}
	if g := show(none.Trend.Requests); !slices.Equal(g, []int64{4, 0, -1, -1}) {
		t.Errorf("no route %v", g)
	}
}
