package domain

import (
	"strings"
	"testing"
	"time"
)

// 共用规则：每个（后端、主体）2 个，窗口很长，所以用一个多一个就 429。
func sharedPerCaller() Rule {
	return Rule{ID: "per-caller", KeyDimensions: []string{"backend", "subject"}, MaxRequests: 2, WindowSeconds: 3600}
}

func override(id string, match Match, max int, replaces ...string) Rule {
	return Rule{ID: id, KeyDimensions: []string{"subject", "backend"}, MaxRequests: max, WindowSeconds: 3600, Match: match, Replaces: replaces}
}

func TestValidateReplaces(t *testing.T) {
	vip := Match{Tenant: "tenant-vip", Backend: "shipment"}
	tests := []struct {
		name  string
		rules []Rule
		says  string // 空表示合法
	}{
		{"合法：同一组维度，顺序不论", []Rule{sharedPerCaller(), override("vip", vip, 10, "per-caller")}, ""},
		{"没有 match 的取代", []Rule{sharedPerCaller(), override("vip", Match{}, 10, "per-caller")}, "needs a match"},
		{"取代的规则不存在", []Rule{sharedPerCaller(), override("vip", vip, 10, "nope")}, "does not exist"},
		{"取代自己", []Rule{sharedPerCaller(), override("vip", vip, 10, "vip")}, "itself"},
		{"被取代的有 match（不是共用规则）", []Rule{
			Rule{ID: "scoped", KeyDimensions: []string{"backend", "subject"}, MaxRequests: 2, WindowSeconds: 60, Match: Match{Tenant: "x"}},
			override("vip", vip, 10, "scoped")}, "only a shared rule"},
		{"链：A 取代共用规则，B 想取代 A", []Rule{sharedPerCaller(), override("vip", vip, 10, "per-caller"),
			override("vip2", Match{Tenant: "t2"}, 20, "vip")}, "only a shared rule"},
		{"维度不同", []Rule{sharedPerCaller(),
			Rule{ID: "vip", KeyDimensions: []string{"backend"}, MaxRequests: 99, WindowSeconds: 3600, Match: vip, Replaces: []string{"per-caller"}}},
			"key_dimensions differ"},
		{"同一条里写两次", []Rule{sharedPerCaller(), override("vip", vip, 10, "per-caller", "per-caller")}, "twice"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateRules(tt.rules)
			switch {
			case tt.says == "" && err != nil:
				t.Fatal(err)
			case tt.says != "" && (err == nil || !strings.Contains(err.Error(), tt.says)):
				t.Fatalf("要含 %q：%v", tt.says, err)
			}
		})
	}
}

// replaces 的语义：被取代者对「取代者管得到」的请求不再查、不再扣；别的请求照旧。
func TestReplacesGivesOneCustomerMore(t *testing.T) {
	table := mustTable(t, sharedPerCaller(), override("vip", Match{Tenant: "tenant-vip", Backend: "shipment"}, 5, "per-caller"))
	vipReq := func(sub string) Request {
		return Request{Backend: "shipment", Subject: sub, Tenant: "tenant-vip", Route: "shipment-get"}
	}
	other := func(sub string) Request {
		return Request{Backend: "shipment", Subject: sub, Tenant: "tenant-blue", Route: "shipment-get"}
	}
	count := func(r Request) int {
		n := 0
		for ; n < 20 && table.Allow(blockT0, r).Allowed; n++ {
		}
		return n
	}
	if got := count(vipReq("client-v")); got != 5 {
		t.Errorf("vip 在 shipment 上得到 %d 个，要 5（共用的只有 2）", got)
	}
	if got := count(other("client-o")); got != 2 {
		t.Errorf("别的租户得到 %d 个，要 2（不变）", got)
	}
	// vip 在别的后端上不在取代者的管辖里，共用规则照旧。
	billing := vipReq("client-w")
	billing.Backend = "billing"
	if got := count(billing); got != 2 {
		t.Errorf("vip 在 billing 上得到 %d 个，要 2", got)
	}
}

// 键维度相同的约束带来的性质：键里要租户而请求没有租户时，取代者和被取代者一起不适用，
// 不会出现「共用规则被让位、取代者却管不到」两边都不查的空档。
func TestReplacerAndReplacedAreAppliedTogetherOrNotAtAll(t *testing.T) {
	replacer := Rule{ID: "vip", KeyDimensions: []string{"backend", "subject", "tenant"}, MaxRequests: 5, WindowSeconds: 3600,
		Match: Match{Subject: "client-v"}, Replaces: []string{"per-caller"}}
	shared := Rule{ID: "per-caller", KeyDimensions: []string{"backend", "subject", "tenant"}, MaxRequests: 2, WindowSeconds: 3600}
	table := mustTable(t, shared, replacer)
	noTenant := Request{Backend: "shipment", Subject: "client-v", Route: "shipment-get"}
	// 键里要租户、请求没有：两条规则都管不到，请求放行（既有语义），不是被谁取代。
	for i := 0; i < 10; i++ {
		if !table.Allow(blockT0, noTenant).Allowed {
			t.Fatal("没有租户的请求被带租户维度的规则拦了")
		}
	}
	withTenant := Request{Backend: "shipment", Subject: "client-v", Tenant: "t", Route: "shipment-get"}
	n := 0
	for ; n < 20 && table.Allow(blockT0, withTenant).Allowed; n++ {
	}
	if n != 5 {
		t.Fatalf("取代者管得到时得到 %d 个，要 5", n)
	}
}

func TestReplacesDoesNotChargeTheReplacedRule(t *testing.T) {
	table := mustTable(t, sharedPerCaller(), override("vip", Match{Tenant: "tenant-vip"}, 5, "per-caller"))
	vip := Request{Backend: "shipment", Subject: "client-v", Tenant: "tenant-vip", Route: "shipment-get"}
	for i := 0; i < 5; i++ {
		table.Allow(blockT0, vip)
	}
	// 同一个主体换成非 vip 的租户：共用规则的桶没有被 vip 的请求动过，仍是满的 2 个。
	plain := vip
	plain.Tenant = "tenant-blue"
	for i := 0; i < 2; i++ {
		if !table.Allow(blockT0, plain).Allowed {
			t.Fatalf("共用规则的桶被被取代期间的请求扣过：第 %d 个", i+1)
		}
	}
	if table.Allow(blockT0.Add(time.Millisecond), plain).Allowed {
		t.Fatal("共用规则没有限住")
	}
}
