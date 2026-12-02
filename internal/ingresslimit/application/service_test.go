package application

import (
	"strconv"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/ingresslimit/domain"
)

type fixedLimits struct{ table *domain.Table }

func (f fixedLimits) Current() *domain.Table { return f.table }

func service(t *testing.T, now *time.Time, rules ...domain.Rule) (*Service, *domain.Table) {
	t.Helper()
	table, err := domain.NewTable(rules)
	if err != nil {
		t.Fatal(err)
	}
	s := New(fixedLimits{table})
	s.now = func() time.Time { return *now }
	n := 0
	s.newID = func() string { n++; return "dec-" + strconv.Itoa(n) }
	return s, table
}

func request(subject string) domain.Request {
	return domain.Request{Backend: "shipment", Subject: subject, Tenant: "tenant-blue", Route: "shipment-get"}
}

func TestDecide(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	s, table := service(t, &now, domain.Rule{ID: "per-caller", KeyDimensions: []string{"backend", "subject"}, MaxRequests: 1, WindowSeconds: 3600})

	first := s.Decide(request("client-a"))
	if !first.Allowed || first.Reason != ReasonAllowed || first.DecisionID != "dec-1" {
		t.Fatalf("%+v", first)
	}
	second := s.Decide(request("client-a"))
	if second.Allowed || second.Reason != ReasonRateLimited || second.RefusedBy != "per-caller" || second.RetryAfterSeconds < 1 {
		t.Fatalf("%+v", second)
	}
	if other := s.Decide(request("client-b")); !other.Allowed {
		t.Fatalf("另一个调用方被拖累：%+v", other)
	}

	// 没有主体、或形状不对的请求：UNAUTHENTICATED，且一个桶也没建。
	before := table.Buckets()
	for name, bad := range map[string]domain.Request{
		"没有主体":  request(""),
		"主体形状错": request("a b"),
		"没有后端":  {Subject: "client-z", Route: "shipment-get"},
		"没有路由":  {Subject: "client-z", Backend: "shipment"},
	} {
		out := s.Decide(bad)
		if out.Allowed || out.Reason != ReasonUnauthenticated || out.DecisionID == "" || out.RefusedBy != "" {
			t.Errorf("%s: %+v", name, out)
		}
	}
	if table.Buckets() != before {
		t.Fatalf("UNAUTHENTICATED 的请求建了桶：%d -> %d", before, table.Buckets())
	}
	// 被拒的请求没有扣额度：client-z 随后仍有满的额度。
	if !s.Decide(request("client-z")).Allowed {
		t.Fatal("client-z 被拒")
	}
}
