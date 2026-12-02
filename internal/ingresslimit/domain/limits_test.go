package domain

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

var t0 = time.Unix(1_700_000_000, 0)

func mustTable(t *testing.T, rules ...Rule) *Table {
	t.Helper()
	table, err := NewTable(rules)
	if err != nil {
		t.Fatal(err)
	}
	return table
}

func req(subject string) Request {
	return Request{Backend: "shipment", Subject: subject, Tenant: "tenant-blue", Route: "shipment-get"}
}

func TestValidateRules(t *testing.T) {
	good := Rule{ID: "a", KeyDimensions: []string{"backend", "subject"}, MaxRequests: 10, WindowSeconds: 1}
	with := func(change func(*Rule)) Rule {
		r := good
		r.KeyDimensions = append([]string(nil), good.KeyDimensions...)
		change(&r)
		return r
	}
	cases := map[string]struct {
		rules []Rule
		says  string
	}{
		"好":          {[]Rule{good}, ""},
		"空列表":        {nil, ""},
		"四个维度":       {[]Rule{with(func(r *Rule) { r.KeyDimensions = []string{"backend", "subject", "tenant", "route"} })}, ""},
		"burst 在范围内": {[]Rule{with(func(r *Rule) { r.Burst = 10 })}, ""},
		"空 id":       {[]Rule{with(func(r *Rule) { r.ID = "" })}, "empty id"},
		"重复 id":      {[]Rule{good, good}, "duplicated"},
		"没有维度":       {[]Rule{with(func(r *Rule) { r.KeyDimensions = nil })}, "key_dimensions"},
		"不认识的维度":     {[]Rule{with(func(r *Rule) { r.KeyDimensions = []string{"backend", "provider_account"} })}, "unknown key dimension"},
		"重复的维度":      {[]Rule{with(func(r *Rule) { r.KeyDimensions = []string{"backend", "backend"} })}, "duplicated"},
		"上限为 0":      {[]Rule{with(func(r *Rule) { r.MaxRequests = 0 })}, "max_requests"},
		"窗口为 0":      {[]Rule{with(func(r *Rule) { r.WindowSeconds = 0 })}, "window_seconds"},
		"burst 超限":   {[]Rule{with(func(r *Rule) { r.Burst = 11 })}, "burst"},
	}
	for name, tc := range cases {
		err := ValidateRules(tc.rules)
		switch {
		case tc.says == "" && err != nil:
			t.Errorf("%s: %v", name, err)
		case tc.says != "" && (err == nil || !strings.Contains(err.Error(), tc.says)):
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestValidateRequest(t *testing.T) {
	ok := req("client-a")
	with := func(change func(*Request)) Request {
		r := ok
		change(&r)
		return r
	}
	cases := map[string]struct {
		req Request
		ok  bool
	}{
		"好":          {ok, true},
		"没有租户":       {with(func(r *Request) { r.Tenant = "" }), true},
		"主体缺失":       {with(func(r *Request) { r.Subject = "" }), false},
		"主体以点开头":     {with(func(r *Request) { r.Subject = ".x" }), false},
		"主体含空格":      {with(func(r *Request) { r.Subject = "a b" }), false},
		"主体含斜杠":      {with(func(r *Request) { r.Subject = "a/b" }), false},
		"主体 128 字符":  {with(func(r *Request) { r.Subject = "a" + strings.Repeat("b", 127) }), true},
		"主体 129 字符":  {with(func(r *Request) { r.Subject = "a" + strings.Repeat("b", 128) }), false},
		"后端缺失":       {with(func(r *Request) { r.Backend = "" }), false},
		"后端大写":       {with(func(r *Request) { r.Backend = "Shipment" }), false},
		"路由缺失":       {with(func(r *Request) { r.Route = "" }), false},
		"路由太短":       {with(func(r *Request) { r.Route = "ab" }), false},
		"租户含换行":      {with(func(r *Request) { r.Tenant = "a\nb" }), false},
		"租户太长":       {with(func(r *Request) { r.Tenant = strings.Repeat("t", 129) }), false},
		"租户含非 ASCII": {with(func(r *Request) { r.Tenant = "租户" }), false},
	}
	for name, tc := range cases {
		if err := ValidateRequest(tc.req); (err == nil) != tc.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestLoggableDropsMalformedValues(t *testing.T) {
	got := Request{Backend: "Bad Backend", Subject: "client-a", Tenant: "t\nx", Route: "shipment-get"}.Loggable()
	if got.Backend != "" || got.Tenant != "" || got.Subject != "client-a" || got.Route != "shipment-get" {
		t.Fatalf("%+v", got)
	}
}

func TestKeyDimensionsSeparateBuckets(t *testing.T) {
	cases := map[string]struct {
		dims []string
		a, b Request
		same bool // 两个请求是否共用一个桶
	}{
		"按后端合计":        {[]string{"backend"}, req("client-a"), req("client-b"), true},
		"按后端、主体各自":     {[]string{"backend", "subject"}, req("client-a"), req("client-b"), false},
		"按后端、主体：同主体共用": {[]string{"backend", "subject"}, req("client-a"), req("client-a"), true},
		"按路由分开": {[]string{"route"}, req("client-a"),
			Request{Backend: "shipment", Subject: "client-a", Tenant: "tenant-blue", Route: "shipment-put"}, false},
		"按租户合计": {[]string{"tenant"}, req("client-a"), req("client-b"), true},
		"不同后端分开": {[]string{"backend"}, req("client-a"),
			Request{Backend: "orders", Subject: "client-a", Tenant: "tenant-blue", Route: "orders-get"}, false},
	}
	for name, tc := range cases {
		table := mustTable(t, Rule{ID: "r", KeyDimensions: tc.dims, MaxRequests: 1, WindowSeconds: 3600})
		if !table.Allow(t0, tc.a).Allowed {
			t.Fatalf("%s: 第一次被拒", name)
		}
		if got := !table.Allow(t0, tc.b).Allowed; got != tc.same {
			t.Errorf("%s: 共用桶=%v，想要 %v", name, got, tc.same)
		}
	}
}

func TestMatchRestrictsTheRule(t *testing.T) {
	table := mustTable(t,
		Rule{ID: "vip", KeyDimensions: []string{"subject"}, MaxRequests: 1, WindowSeconds: 3600, Match: Match{Subject: "client-vip"}},
		Rule{ID: "orders-only", KeyDimensions: []string{"subject"}, MaxRequests: 1, WindowSeconds: 3600, Match: Match{Backend: "orders", Tenant: "tenant-blue"}})
	vip := req("client-vip")
	if !table.Allow(t0, vip).Allowed {
		t.Fatal("第一次被拒")
	}
	second := table.Allow(t0, vip)
	if second.Allowed || second.RefusedBy != "vip" {
		t.Fatalf("%+v", second)
	}
	// 别的主体不受 vip 规则管，shipment 后端也不受第二条管。
	for i := 0; i < 5; i++ {
		if !table.Allow(t0, req("client-other")).Allowed {
			t.Fatal("match 之外的请求被限了")
		}
	}
	orders := Request{Backend: "orders", Subject: "client-o", Tenant: "tenant-blue", Route: "orders-get"}
	if !table.Allow(t0, orders).Allowed || table.Allow(t0, orders).RefusedBy != "orders-only" {
		t.Fatal("后端和租户都对上的请求没有被第二条规则管")
	}
	wrongTenant := Request{Backend: "orders", Subject: "client-o", Tenant: "tenant-green", Route: "orders-get"}
	for i := 0; i < 3; i++ {
		if !table.Allow(t0, wrongTenant).Allowed {
			t.Fatal("租户对不上的请求被限了")
		}
	}
}

func TestTenantKeyedRuleSkipsRequestsWithoutTenant(t *testing.T) {
	table := mustTable(t, Rule{ID: "per-tenant", KeyDimensions: []string{"tenant"}, MaxRequests: 1, WindowSeconds: 3600})
	noTenant := req("client-a")
	noTenant.Tenant = ""
	for i := 0; i < 5; i++ {
		if !table.Allow(t0, noTenant).Allowed {
			t.Fatal("没有租户的请求被按租户的规则限了")
		}
	}
	if table.Buckets() != 0 {
		t.Fatalf("没有租户的请求建了 %d 个桶", table.Buckets())
	}
	if !table.Allow(t0, req("client-a")).Allowed || table.Allow(t0, req("client-b")).Allowed {
		t.Fatal("有租户的请求应共用一个租户桶")
	}
	// match.tenant 也一样：请求没有租户就对不上。
	matched := mustTable(t, Rule{ID: "m", KeyDimensions: []string{"backend"}, MaxRequests: 1, WindowSeconds: 3600, Match: Match{Tenant: "tenant-blue"}})
	for i := 0; i < 3; i++ {
		if !matched.Allow(t0, noTenant).Allowed {
			t.Fatal("没有租户的请求对上了 match.tenant")
		}
	}
}

func TestRefusingSecondRuleLeavesTheFirstUncharged(t *testing.T) {
	// 每个调用方一共 2 个、不回补；后端总量每秒回 1 个。
	table := mustTable(t,
		Rule{ID: "per-caller", KeyDimensions: []string{"backend", "subject"}, MaxRequests: 2, WindowSeconds: 86400},
		Rule{ID: "per-backend", KeyDimensions: []string{"backend"}, MaxRequests: 1, WindowSeconds: 1})
	if !table.Allow(t0, req("client-a")).Allowed {
		t.Fatal("client-a 被拒")
	}
	// 总量这一秒用完了：client-c 被总量拒绝，它自己的桶（2 个）不该被扣。
	refused := table.Allow(t0, req("client-c"))
	if refused.Allowed || refused.RefusedBy != "per-backend" || refused.RetryAfterSeconds != 1 {
		t.Fatalf("%+v", refused)
	}
	// 之后总量每秒回一个，client-c 应当恰好还能过 2 次，第 3 次才被它自己的规则拒绝。
	for i := 1; i <= 2; i++ {
		if !table.Allow(t0.Add(time.Duration(i)*time.Second), req("client-c")).Allowed {
			t.Fatalf("client-c 第 %d 次被拒：被总量拒绝的那一次扣了它自己的桶", i)
		}
	}
	last := table.Allow(t0.Add(3*time.Second), req("client-c"))
	if last.Allowed || last.RefusedBy != "per-caller" {
		t.Fatalf("%+v", last)
	}
}

func TestRefillWithInjectedClockAndBurst(t *testing.T) {
	// 每秒 10 个，容量 20（max 20、窗口 2 秒 = 每秒 10，burst 20）。
	table := mustTable(t, Rule{ID: "r", KeyDimensions: []string{"backend", "subject"}, MaxRequests: 20, WindowSeconds: 2, Burst: 20})
	r := req("client-a")
	for i := 0; i < 20; i++ {
		if !table.Allow(t0, r).Allowed {
			t.Fatalf("突发第 %d 次被拒", i+1)
		}
	}
	v := table.Allow(t0, r)
	if v.Allowed || v.RetryAfterSeconds != 1 {
		t.Fatalf("%+v", v)
	}
	// 半秒回 5 个。
	for i := 0; i < 5; i++ {
		if !table.Allow(t0.Add(500*time.Millisecond), r).Allowed {
			t.Fatalf("半秒后第 %d 次被拒", i+1)
		}
	}
	if table.Allow(t0.Add(500*time.Millisecond), r).Allowed {
		t.Fatal("半秒只回 5 个")
	}
}

func TestTableKeepsItsOwnCopyOfTheRules(t *testing.T) {
	dims := []string{"backend"}
	rules := []Rule{{ID: "r", KeyDimensions: dims, MaxRequests: 1, WindowSeconds: 3600}}
	table := mustTable(t, rules...)
	dims[0] = "subject"
	rules[0].MaxRequests = 100
	table.Allow(t0, req("client-a"))
	if table.Allow(t0, req("client-b")).Allowed {
		t.Fatal("改了调用方的切片，表跟着变了")
	}
}

func TestNoRulesAllowEverythingWithoutBuckets(t *testing.T) {
	table := mustTable(t)
	if !table.Allow(t0, req("client-a")).Allowed || table.Buckets() != 0 {
		t.Fatal("没有规则时应放行且不建桶")
	}
}

func TestKeyCapBoundsTheBuckets(t *testing.T) {
	table := mustTable(t, Rule{ID: "r", KeyDimensions: []string{"backend", "subject"}, MaxRequests: 1, WindowSeconds: 60})
	for i := 0; i < 9500; i++ {
		table.Allow(t0.Add(time.Duration(i)*time.Millisecond), req("client-"+strconv.Itoa(i)))
	}
	if n := table.Buckets(); n > 8193 {
		t.Fatalf("桶有 %d 只", n)
	}
}
