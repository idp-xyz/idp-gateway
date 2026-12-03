package application

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/ingresslimit/domain"
	"go.idp.xyz/idp-gateway/internal/ingresslimit/ports"
)

type fixedLimits struct{ table *domain.Table }

func (f fixedLimits) Current() *domain.Table { return f.table }

type fixedBlocks struct{ table *domain.BlockTable }

func (f fixedBlocks) Current() *domain.BlockTable { return f.table }

func service(t *testing.T, now *time.Time, rules ...domain.Rule) (*Service, *domain.Table) {
	t.Helper()
	table, err := domain.NewTable(rules)
	if err != nil {
		t.Fatal(err)
	}
	empty, _ := domain.NewBlockTable(nil)
	s := New(fixedLimits{table}, fixedBlocks{empty})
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

func blockedService(t *testing.T, now *time.Time, blocks []domain.Block, rules ...domain.Rule) (*Service, *domain.Table) {
	t.Helper()
	s, table := service(t, now, rules...)
	bt, err := domain.NewBlockTable(blocks)
	if err != nil {
		t.Fatal(err)
	}
	s.blocks = fixedBlocks{bt}
	return s, table
}

func TestBlockedCallerIsRefusedAndChargesNothing(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	rule := domain.Rule{ID: "per-caller", KeyDimensions: []string{"backend", "subject"}, MaxRequests: 1, WindowSeconds: 3600}
	blocks := []domain.Block{
		{ID: "blk-1", Kind: domain.BlockSubject, Value: "client-a", Reason: "r", By: "u", At: now.Add(-time.Hour)},
		{ID: "blk-2", Kind: domain.BlockTenant, Value: "tenant-red", Backend: "shipment", Reason: "r", By: "u", At: now.Add(-time.Hour),
			ExpiresAt: now.Add(time.Minute)},
	}
	s, table := blockedService(t, &now, blocks, rule)

	out := s.Decide(request("client-a"))
	if out.Allowed || out.Reason != ReasonCallerBlocked || out.BlockID != "blk-1" || out.DecisionID == "" || out.RefusedBy != "" || out.RetryAfterSeconds != 0 {
		t.Fatalf("%+v", out)
	}
	if table.Buckets() != 0 {
		t.Fatalf("被封的请求建了桶：%d", table.Buckets())
	}
	// 另一个调用方照常，并且它的额度是满的（被封的那个没有烧掉共用的东西）。
	if !s.Decide(request("client-b")).Allowed {
		t.Fatal("client-b 被拖累")
	}
	// 租户封禁带后端：命中，到期之后失效。
	red := domain.Request{Backend: "shipment", Subject: "client-c", Tenant: "tenant-red", Route: "shipment-get"}
	if out := s.Decide(red); out.Reason != ReasonCallerBlocked || out.BlockID != "blk-2" {
		t.Fatalf("%+v", out)
	}
	now = now.Add(time.Minute)
	if out := s.Decide(red); !out.Allowed {
		t.Fatalf("到期之后还在拦：%+v", out)
	}
	// 形状不对的请求先是 UNAUTHENTICATED，不进封禁表。
	if out := s.Decide(request("")); out.Reason != ReasonUnauthenticated || out.BlockID != "" {
		t.Fatalf("%+v", out)
	}
}

type recorder struct {
	calls []string
	logs  []ports.ChangeRecord
}

func (r *recorder) List() []domain.Block { return nil }
func (r *recorder) Add(b domain.Block) (domain.Block, error) {
	r.calls = append(r.calls, "add")
	return b, nil
}
func (r *recorder) Remove(id string) (domain.Block, error) {
	r.calls = append(r.calls, "remove")
	return domain.Block{ID: id}, nil
}

type limitsRecorder struct{ *recorder }

func (r limitsRecorder) View() ports.LimitsView { return ports.LimitsView{} }
func (r limitsRecorder) Remove(id, v string) (ports.LimitsChange, error) {
	r.calls = append(r.calls, "remove_rule")
	return ports.LimitsChange{Version: "console-1"}, nil
}
func (r limitsRecorder) Upsert(rule domain.Rule, v string) (ports.LimitsChange, error) {
	r.calls = append(r.calls, "upsert")
	return ports.LimitsChange{Version: "console-1", After: &rule}, nil
}
func (r *recorder) Append(rec ports.ChangeRecord) error   { r.logs = append(r.logs, rec); return nil }
func (r *recorder) Recent(int) ([]json.RawMessage, error) { return nil, nil }

func TestAdminRefusesWithoutReasonAndTouchesNothing(t *testing.T) {
	rec := &recorder{}
	a := NewAdmin(limitsRecorder{rec}, rec, rec)
	rule := domain.Rule{ID: "x", KeyDimensions: []string{"backend"}, MaxRequests: 1, WindowSeconds: 1}
	tests := map[string]func() error{
		"封禁没有理由": func() error {
			_, err := a.AddBlock(AddBlockInput{Kind: "subject", Value: "client-a", By: "u"})
			return err
		},
		"封禁没有操作者": func() error {
			_, err := a.AddBlock(AddBlockInput{Kind: "subject", Value: "client-a", Reason: "r"})
			return err
		},
		"封禁形状错": func() error {
			_, err := a.AddBlock(AddBlockInput{Kind: "subject", Value: "a b", By: "u", Reason: "r"})
			return err
		},
		"到期时间已过": func() error {
			_, err := a.AddBlock(AddBlockInput{Kind: "subject", Value: "a", By: "u", Reason: "r", ExpiresAt: time.Unix(1, 0)})
			return err
		},
		"解封没有理由":   func() error { _, err := a.RemoveBlock("blk-1", "u", ""); return err },
		"改规则没有理由":  func() error { _, err := a.UpsertRule(rule, "v1", "u", ""); return err },
		"改规则没有版本":  func() error { _, err := a.UpsertRule(rule, "", "u", "r"); return err },
		"删规则没有操作者": func() error { _, err := a.RemoveRule("x", "v1", "", "r"); return err },
	}
	for name, do := range tests {
		if err := do(); !errors.Is(err, ErrBadRequest) {
			t.Errorf("%s：%v", name, err)
		}
	}
	if len(rec.calls) != 0 || len(rec.logs) != 0 {
		t.Fatalf("请求不合格也碰了存储：%v %v", rec.calls, rec.logs)
	}
}

func TestAdminRecordsEveryChange(t *testing.T) {
	rec := &recorder{}
	a := NewAdmin(limitsRecorder{rec}, rec, rec)
	if _, err := a.AddBlock(AddBlockInput{Kind: "tenant", Value: "tenant-red", By: "op-1", Reason: "投诉"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.RemoveBlock("blk-1", "op-2", "误封"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.UpsertRule(domain.Rule{ID: "x", KeyDimensions: []string{"backend"}, MaxRequests: 1, WindowSeconds: 1}, "v1", "op-3", "调"); err != nil {
		t.Fatal(err)
	}
	ops := []string{}
	for _, l := range rec.logs {
		ops = append(ops, l.Operation+"/"+l.By+"/"+l.Reason)
	}
	want := "add_block/op-1/投诉,remove_block/op-2/误封,upsert_rule/op-3/调"
	if strings.Join(ops, ",") != want {
		t.Fatalf("%v", ops)
	}
}
