package domain

import (
	"encoding/json"
	"math"
	"os"
	"testing"
)

// 契约里的 21 条例子（contracts/console/request-rules.json）对共享的分类代码成立：控制台的请求查询与 logd 的计数用的是它。
func TestTheSharedRulesHoldForTheSharedClassifier(t *testing.T) {
	raw, err := os.ReadFile("../../../contracts/console/request-rules.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Rows []struct {
			Name      string  `json:"name"`
			Gateway   *Entry  `json:"gateway"`
			Decisions []Entry `json:"decisions"`
			Class     string  `json:"class"`
			Forwarded string  `json:"forwarded"`
		} `json:"rows"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil || len(doc.Rows) != 21 {
		t.Fatalf("%v: %d cases", err, len(doc.Rows))
	}
	for _, c := range doc.Rows {
		req := Request{Gateway: c.Gateway, Decisions: c.Decisions}
		if got := ClassOf(req); got != c.Class {
			t.Errorf("%s: class %s, want %s", c.Name, got, c.Class)
		}
		if got := ForwardedOf(req); got != c.Forwarded {
			t.Errorf("%s: forwarded %s, want %s", c.Name, got, c.Forwarded)
		}
		// 数进计数里的类别与分类一致：五类之和就是总数，类别落在对的格子里
		var a Agg
		a.Add(req)
		if a.N != 1 || a.Classes[ClassIndex(c.Class)] != 1 {
			t.Errorf("%s: counted as %+v", c.Name, a.Classes)
		}
	}
}

// 档位的边界：每个上界属于它自己那一档，上界加一属于下一档；没有耗时按 0 算，落进第 0 档。
func TestHistogramBucketBoundaries(t *testing.T) {
	cases := []struct {
		ms   int64
		want int
	}{{0, 0}, {1, 0}, {2, 1}, {3, 2}, {5, 2}, {6, 3}, {10, 3}, {11, 4}, {20, 4}, {21, 5}, {50, 5}, {51, 6}, {100, 6}, {101, 7}, {200, 7}, {201, 8},
		{500, 8}, {501, 9}, {1000, 9}, {1001, 10}, {2000, 10}, {2001, 11}, {5000, 11}, {5001, 12}, {10000, 12}, {10001, 13}, {1 << 40, 13}}
	for _, c := range cases {
		if got := HistBucket(c.ms); got != c.want {
			t.Errorf("%d ms: bucket %d, want %d", c.ms, got, c.want)
		}
	}
	if HistBuckets != 14 || len(HistEdgesMS) != 13 {
		t.Fatalf("%d buckets for %d edges", HistBuckets, len(HistEdgesMS))
	}
}

func TestQuantilesAreInterpolatedInsideTheBucket(t *testing.T) {
	h := make([]int64, HistBuckets)
	if _, _, ok := Quantile(h, 0.5); ok {
		t.Fatal("an empty histogram has no quantile")
	}
	// 100 个请求都在 (50, 100] 毫秒：P50 在档的中间，P95 靠近上界
	h[HistBucket(80)] = 100
	p50, capped, _ := Quantile(h, 0.5)
	p95, _, _ := Quantile(h, 0.95)
	if capped || math.Abs(p50-75) > 0.01 || math.Abs(p95-97.5) > 0.01 {
		t.Errorf("p50 %v p95 %v", p50, p95)
	}
	// 90 个很快（<=1 毫秒）、10 个 3 秒：P50 在第 0 档里，P95 在 (2000, 5000] 里
	h = make([]int64, HistBuckets)
	h[0], h[HistBucket(3000)] = 90, 10
	p50, _, _ = Quantile(h, 0.5)
	p95, _, _ = Quantile(h, 0.95)
	if p50 > 1 || p95 < 2000 || p95 > 5000 {
		t.Errorf("p50 %v p95 %v", p50, p95)
	}
	// 超过 10 秒的：P95 只知道不小于 10000
	h = make([]int64, HistBuckets)
	h[HistBuckets-1] = 10
	if v, capped, _ := Quantile(h, 0.95); !capped || v != 10000 {
		t.Errorf("above the last edge: %v capped=%v", v, capped)
	}
}

func TestOneRequestIsCountedOnceEverywhere(t *testing.T) {
	gw := &Entry{Source: SourceGateway, Status: 502, DurationMS: 0, DecisionID: "d"}
	dec := Entry{Source: SourceLimiter, Result: "ALLOW", Reason: "WITHIN_LIMITS", DecisionID: "d", Backend: "orders", Subject: "s"}
	req := Request{Gateway: gw, Decisions: []Entry{dec}}
	var a Agg
	a.Add(req)
	if a.N != 1 || a.Gateway5xx != 1 || a.Classes[ClassIndex(ClassUpstreamError)] != 1 || a.Forwarded() != 1 || a.Hist[0] != 1 {
		t.Errorf("%+v", a)
	}
	if BackendOf(req) != "orders" {
		t.Error("backend")
	}
	deny := Request{Decisions: []Entry{{Source: SourceLimiter, Result: "DENY", Reason: "RATE_LIMITED", DecisionID: "x"}}}
	var b Agg
	b.Add(deny)
	if b.Reasons["RATE_LIMITED"] != 1 || b.Denied() != 1 || b.Forwarded() != 0 {
		t.Errorf("%+v", b)
	}
	// 没有判定行的 401：原因是 NO_DECISION
	var c Agg
	c.Add(Request{Gateway: &Entry{Source: SourceGateway, Status: 401}})
	if c.Reasons[ReasonNoDecision] != 1 || c.Classes[ClassIndex(ClassUnauthenticated)] != 1 {
		t.Errorf("%+v", c)
	}
	if id, subject := CallerOf(Request{Decisions: []Entry{{Source: SourceAuthz, Account: "acct", Subject: "svc"}}}); id != "acct" || subject != "svc" {
		t.Errorf("egress caller %q %q", id, subject)
	}
	if id, _ := CallerOf(req); id != "s" {
		t.Errorf("ingress caller %q", id)
	}
}

// 路由写成发布里的名字：网关行的算数（去掉静态配置的名字空间），没有网关行才看判定行；都没有就是没匹配到。
func TestRouteOfIsTheNameInTheRelease(t *testing.T) {
	dec := Entry{Source: SourceLimiter, Route: "orders"}
	for _, c := range []struct {
		req  Request
		want string
	}{
		{Request{Gateway: &Entry{Route: "default/orders-get"}, Decisions: []Entry{dec}}, "orders-get"},
		{Request{Gateway: &Entry{Route: "team/orders-get"}}, "team/orders-get"},
		{Request{Decisions: []Entry{dec}}, "orders"},
		{Request{Gateway: &Entry{Status: 404}}, ""},
	} {
		if got := RouteOf(c.req); got != c.want {
			t.Errorf("%+v: %q, want %q", c.req, got, c.want)
		}
	}
}

func TestCapRoutesKeepsTheBusiestAndTheUnmatched(t *testing.T) {
	all := map[string]*RouteAgg{}
	for name, n := range map[string]int{"a": 1, "b": 3, "c": 2, "d": 2, "": 1} {
		for range n {
			AddRoute(all, Request{Gateway: &Entry{Route: name, Status: 200, DurationMS: 7}})
		}
	}
	kept, other, merged := CapRoutes(all, 2)
	if len(kept) != 3 || kept[0].Route != "b" || kept[1].Route != "c" || kept[2].Route != "" || merged != 2 || other == nil || other.N != 3 {
		t.Fatalf("kept %+v other %+v merged %d", kept, other, merged)
	}
	if kept, other, merged = CapRoutes(all, 4); len(kept) != 5 || other != nil || merged != 0 {
		t.Fatalf("kept %+v other %+v merged %d", kept, other, merged)
	}
}
