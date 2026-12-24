package application_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"go.idp.xyz/idp-gateway/internal/opsconsole/application"
	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
	"go.idp.xyz/idp-gateway/internal/opsconsole/ports"
)

type fakeHelper struct {
	asked  []map[string]any
	answer string
	err    error
}

func (f *fakeHelper) Ask(ctx context.Context, raw []byte) ([]byte, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var asked map[string]any
	_ = json.Unmarshal(raw, &asked)
	f.asked = append(f.asked, asked)
	return []byte(f.answer), f.err
}

type appsReader struct{}

func (appsReader) Get(_ context.Context, _, path string) (ports.Reply, error) {
	body := `{"current":7,"releases":[]}`
	if strings.HasSuffix(path, "/7/routes") {
		body = `{"apps":[{"app":"orders","audiences":["orders-api"]},{"app":"shop","audiences":["shop-api","orders-api"]}]}`
	}
	return ports.Reply{Status: 200, Body: []byte(body)}, nil
}

type brokenJournal struct{ recordingJournal }

func (*brokenJournal) Append(domain.AuditRecord) error { return errors.New("disk full") }

const made = `{"result":"created","tenant_id":"t-1","tenant_name":"One","client_id":"c-1","client_secret":"the-secret","audiences":["orders-api"]}`

func onboardingWith(helper *fakeHelper, journal ports.Journal) *application.Onboarding {
	pools := []domain.Pool{
		{Name: "in", Kind: domain.KindIngress, KeeperOps: &domain.OpsTarget{Address: "127.0.0.1:1", ServerName: "k"}},
		{Name: "out", Kind: domain.KindEgress},
		{Name: "blind", Kind: domain.KindIngress},
	}
	return application.NewOnboarding(pools, application.NewPoolDetail(pools, appsReader{}, appsReader{}), helper, journal, &clock{now: t0}, nil)
}

var (
	operator = application.Principal{Sub: "op", Role: domain.RoleOperator}
	goodAsk  = application.NewClient{Pool: "in", Tenant: "t-1", Name: "Shop One", Apps: []string{"orders", "shop"}, Reason: "new customer"}
)

func TestOnboardingRefusesBeforeAskingAnything(t *testing.T) {
	with := func(change func(*application.NewClient)) application.NewClient {
		r := goodAsk
		change(&r)
		return r
	}
	for name, c := range map[string]struct {
		who  application.Principal
		req  application.NewClient
		want error
	}{
		"a viewer":            {application.Principal{Sub: "v", Role: domain.RoleViewer}, goodAsk, application.ErrForbidden},
		"no reason":           {operator, with(func(r *application.NewClient) { r.Reason = "" }), application.ErrBadRequest},
		"no name":             {operator, with(func(r *application.NewClient) { r.Name = "" }), application.ErrBadRequest},
		"a name with a break": {operator, with(func(r *application.NewClient) { r.Name = "a\nb" }), application.ErrBadRequest},
		"a padded name":       {operator, with(func(r *application.NewClient) { r.Name = " a" }), application.ErrBadRequest},
		"no company":          {operator, with(func(r *application.NewClient) { r.Tenant = "" }), application.ErrBadRequest},
		"two companies":       {operator, with(func(r *application.NewClient) { r.NewTenant = "x" }), application.ErrBadRequest},
		"no application":      {operator, with(func(r *application.NewClient) { r.Apps = nil }), application.ErrBadRequest},
		"a wrong application": {operator, with(func(r *application.NewClient) { r.Apps = []string{"orders", "console"} }), application.ErrBadRequest},
		"an egress pool":      {operator, with(func(r *application.NewClient) { r.Pool = "out" }), application.ErrBadRequest},
		"an unreadable pool":  {operator, with(func(r *application.NewClient) { r.Pool = "blind" }), application.ErrBadRequest},
		"an unknown pool":     {operator, with(func(r *application.NewClient) { r.Pool = "nope" }), application.ErrUnknownPool},
	} {
		helper, journal := &fakeHelper{answer: made}, &recordingJournal{}
		if _, err := onboardingWith(helper, journal).Create(context.Background(), c.who, c.req); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
		if len(helper.asked) != 0 || len(journal.appended) != 0 {
			t.Errorf("%s: asked %d times, wrote %d audit rows", name, len(helper.asked), len(journal.appended))
		}
	}
	if _, err := onboardingWith(&fakeHelper{}, &recordingJournal{}).Choices(context.Background(), application.Principal{Sub: "v", Role: domain.RoleViewer}); !errors.Is(err, application.ErrForbidden) {
		t.Errorf("a viewer listed the companies: %v", err)
	}
}

// 受众照在用的发布换，不由页面给；密钥在应答里过一次，审计里没有。浏览器断开了也做完、照实记。
func TestOnboardingCreatesAndTheAuditNeverHasTheSecret(t *testing.T) {
	helper, journal := &fakeHelper{answer: made}, &recordingJournal{}
	reply, err := onboardingWith(helper, journal).Create(context.Background(), operator, goodAsk)
	if err != nil || reply.Status != 200 {
		t.Fatalf("%v %d %s", err, reply.Status, reply.Body)
	}
	if got, _ := json.Marshal(helper.asked); string(got) != `[{"audiences":["orders-api","shop-api"],"name":"Shop One","op":"create","tenant":"t-1","v":1}]` {
		t.Errorf("asked %s", got)
	}
	var body map[string]any
	if json.Unmarshal(reply.Body, &body) != nil || body["client_id"] != "c-1" || body["client_secret"] != "the-secret" || body["listed"] != true {
		t.Errorf("answered %s", reply.Body)
	}
	if len(journal.appended) != 1 {
		t.Fatalf("%d audit rows", len(journal.appended))
	}
	row := journal.appended[0]
	if raw, _ := json.Marshal(row); strings.Contains(string(raw), "the-secret") || row.Operation != "client.create" || row.Target != "c-1" || row.Ref != "t-1" || row.Result != "ok" || row.Reason != "new customer" {
		t.Errorf("audit %+v", row)
	}
}

func TestOnboardingKeepsTheKindsOfFailureApart(t *testing.T) {
	for name, c := range map[string]struct {
		answer        string
		err           error
		status        int
		result, error string
	}{
		"refused":           {`{"result":"refused","error":"name_taken","detail":"d"}`, nil, 422, "refused", "name_taken"},
		"cleaned up":        {`{"result":"failed","error":"not_created","detail":"d"}`, nil, 502, "failed", "not_created"},
		"half made":         {`{"result":"failed","error":"maybe_created","detail":"d"}`, nil, 502, "failed", "maybe_created"},
		"no answer":         {"", errors.New("gone"), 502, "failed", "downstream_unreachable"},
		"nonsense":          {`[]`, nil, 502, "failed", "downstream_unreachable"},
		"created, no names": {`{"result":"created"}`, nil, 502, "failed", "maybe_created"},
	} {
		journal := &recordingJournal{}
		reply, err := onboardingWith(&fakeHelper{answer: c.answer, err: c.err}, journal).Create(context.Background(), operator, goodAsk)
		var body map[string]any
		_ = json.Unmarshal(reply.Body, &body)
		if err != nil || reply.Status != c.status || body["error"] != c.error {
			t.Errorf("%s: %v %d %s", name, err, reply.Status, reply.Body)
		}
		if len(journal.appended) != 1 || journal.appended[0].Result != c.result || journal.appended[0].Ref != c.error || journal.appended[0].Target != "Shop One" {
			t.Errorf("%s: audit %+v", name, journal.appended)
		}
	}
	// 审计写不成：账号已经建了，密钥只有这一次，仍然交出去，并照实说
	reply, err := onboardingWith(&fakeHelper{answer: made}, &brokenJournal{}).Create(context.Background(), operator, goodAsk)
	if err != nil || reply.Status != 200 || !reply.AuditFailed || !strings.Contains(string(reply.Body), "the-secret") || !strings.Contains(string(reply.Body), `"audit_written":false`) {
		t.Errorf("%v %d %s", err, reply.Status, reply.Body)
	}
}
