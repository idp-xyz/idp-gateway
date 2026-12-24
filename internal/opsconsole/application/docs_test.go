package application

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
	"go.idp.xyz/idp-gateway/internal/opsconsole/ports"
)

// docsWorld 是看守、限流服务和两个文件的替身。
type docsWorld struct {
	release, limits string
	keeperDown      bool
	calls           []string
	written         []string
	status          domain.DocsStatus
	has             bool
	statusErr       error
	writeErr        error
}

func (w *docsWorld) Get(_ context.Context, _, path string) (ports.Reply, error) {
	w.calls = append(w.calls, path)
	if w.keeperDown {
		return ports.Reply{}, errors.New("connection refused")
	}
	if strings.HasSuffix(path, "/routes") {
		return ports.Reply{Status: 200, Body: []byte(`{"pool":"ingress","release":` + strings.Split(path, "/")[4] + `,
			"apps":[{"app":"orders","audiences":["orders-api"],"json_errors":true},{"app":"standin","audiences":["s"],"json_errors":true}],
			"routes":[{"app":"orders","method":"GET","path":"/v1/orders","path_match":"exact","backend":"orders"},{"app":"standin","method":"GET","path":"/x","path_match":"exact","backend":"standin"},{"method":"GET","path":"/health","path_match":"exact","backend":"b"}]}`)}, nil
	}
	return ports.Reply{Status: 200, Body: []byte(`{"pool":"ingress","current":` + w.release + `,"releases":[]}`)}, nil
}

func (w *docsWorld) Call(context.Context, string, string, string, []byte) (ports.Reply, error) {
	return ports.Reply{Status: 200, Body: []byte(`{"version":3,"rules":[` + w.limits + `]}`)}, nil
}
func (w *docsWorld) WriteSource(raw []byte) error {
	if w.writeErr != nil {
		return w.writeErr
	}
	w.written = append(w.written, string(raw))
	return nil
}
func (w *docsWorld) Status() (domain.DocsStatus, bool, error) { return w.status, w.has, w.statusErr }

func docsPools() []domain.Pool {
	return []domain.Pool{
		{Name: "ingress", Kind: domain.KindIngress, KeeperOps: &domain.OpsTarget{Address: "127.0.0.1:1", ServerName: "k"}, TestBackends: []string{"standin"}},
		{Name: "plain", Kind: domain.KindIngress},
		{Name: "wan", Kind: domain.KindEgress, KeeperOps: &domain.OpsTarget{Address: "127.0.0.1:2", ServerName: "k"}},
	}
}

func newDocs(t *testing.T, w *docsWorld) *Docs {
	t.Helper()
	docs, err := NewDocs(docsPools(), "ingress", NewPoolDetail(docsPools(), w, nil), w, w)
	if err != nil {
		t.Fatal(err)
	}
	return docs
}

func TestTheInterfaceListIsWrittenOnlyWhenSomethingChanged(t *testing.T) {
	everyone, theirs := `{"id":"all","key_dimensions":["subject"],"max_requests":100,"window_seconds":60}`, `{"id":"acme","match":{"subject":"acme-secret-id"},"key_dimensions":["subject"],"max_requests":9,"window_seconds":60}`
	w := &docsWorld{release: "7", limits: everyone + "," + theirs + `,{"id":"t","match":{"tenant":"acme-tenant"},"key_dimensions":["tenant"],"max_requests":9,"window_seconds":60}`}
	docs, ctx := newDocs(t, w), context.Background()
	for range 3 {
		if err := docs.Look(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if len(w.written) != 1 {
		t.Fatalf("written %d times", len(w.written))
	}
	var doc struct {
		V       int
		Pool    string
		Release uint64
		Apps    []struct{ App string }
		Routes  []struct{ App, Path string }
		Rules   []struct{ ID string }
	}
	if err := json.Unmarshal([]byte(w.written[0]), &doc); err != nil {
		t.Fatal(err)
	}
	// 只用来测试的后端、没有应用名的路由、只管某一个客户的限额都不写进去
	if doc.V != DocsSourceVersion || doc.Pool != "ingress" || doc.Release != 7 || len(doc.Apps) != 1 || len(doc.Routes) != 1 || len(doc.Rules) != 1 || strings.Contains(w.written[0], "acme") || strings.Contains(w.written[0], "standin") {
		t.Fatalf("%s", w.written[0])
	}
	routes := 0
	for _, c := range w.calls {
		if strings.HasSuffix(c, "/routes") {
			routes++
		}
	}
	if routes != 1 {
		t.Fatalf("the routes were read %d times for one release", routes)
	}

	w.release = "8"
	if err := docs.Look(ctx); err != nil || len(w.written) != 2 || !strings.Contains(w.written[1], `"release":8`) {
		t.Fatalf("a new release: %v %v", err, w.written)
	}
	w.limits = theirs // 对谁都一样的那条没了
	if err := docs.Look(ctx); err != nil || len(w.written) != 3 {
		t.Fatalf("new limits: %v %d", err, len(w.written))
	}
	w.release = "null"
	if err := docs.Look(ctx); err != nil || len(w.written) != 3 {
		t.Fatalf("no release in force: %v %d", err, len(w.written))
	}
}

func TestNothingIsWrittenWhenSomethingCannotBeReadAndAFailedWriteIsTriedAgain(t *testing.T) {
	w := &docsWorld{release: "7", keeperDown: true}
	docs := newDocs(t, w)
	if err := docs.Look(context.Background()); err == nil || len(w.written) != 0 {
		t.Fatalf("%v %v", err, w.written)
	}
	w.keeperDown, w.writeErr = false, errors.New("disk full")
	if err := docs.Look(context.Background()); err == nil {
		t.Fatal("a failed write was not reported")
	}
	w.writeErr = nil
	if err := docs.Look(context.Background()); err != nil || len(w.written) != 1 {
		t.Fatalf("%v %d", err, len(w.written))
	}
}

func TestDocsNeedsAnIngressPoolWhoseInterfacesCanBeRead(t *testing.T) {
	for _, name := range []string{"wan", "plain", "nowhere"} {
		if _, err := NewDocs(docsPools(), name, nil, nil, nil); err == nil {
			t.Errorf("%s was taken", name)
		}
	}
}

func TestDocsStaleIsSaidOnlyWhenItLasts(t *testing.T) {
	now := time.Date(2026, 12, 24, 6, 0, 0, 0, time.UTC)
	at := func(minutes int) string {
		return now.Add(-time.Duration(minutes) * time.Minute).Format(time.RFC3339)
	}
	for name, c := range map[string]struct {
		status  domain.DocsStatus
		missing bool
		err     error
		want    string
	}{
		"fine":             {status: domain.DocsStatus{State: "ok", CheckedAt: at(1), Release: 7}},
		"never written":    {missing: true},
		"just failed":      {status: domain.DocsStatus{State: "failed", CheckedAt: at(1), Since: at(5), Reason: "openapi_unreadable"}},
		"failing for long": {status: domain.DocsStatus{State: "failed", CheckedAt: at(1), Since: at(20), Reason: "openapi_unreadable", App: "orders", Release: 6}, want: "failed"},
		"not running":      {status: domain.DocsStatus{State: "ok", CheckedAt: at(30), Release: 7}, want: "stopped"},
		"unreadable":       {err: errors.New("x"), want: "unreadable"},
	} {
		w := &docsWorld{status: c.status, has: !c.missing, statusErr: c.err}
		s := New(Config{Pools: docsPools(), Docs: newDocs(t, w)})
		items := s.docsItems(now)
		if (len(items) == 1) != (c.want != "") {
			t.Errorf("%s: %+v", name, items)
			continue
		}
		if c.want == "" {
			continue
		}
		it := items[0]
		if it.Kind != KindDocsStale || it.Severity != SeverityWatch || it.Pool != "" || it.Facts["pool"] != "ingress" || it.Facts["problem"] != c.want {
			t.Errorf("%s: %+v", name, it)
		}
		if c.want == "failed" && (it.Since != at(20) || it.Facts["app"] != "orders" || it.Facts["release"] != uint64(6)) {
			t.Errorf("%s: %+v", name, it)
		}
	}
	if items := New(Config{Pools: docsPools()}).docsItems(now); items != nil {
		t.Fatalf("not configured: %+v", items)
	}
}

func TestDocsOfTellsThreeAnswersApart(t *testing.T) {
	w := &docsWorld{}
	s := New(Config{Pools: docsPools(), Docs: newDocs(t, w)})
	say := func(pool string) string {
		v, err := s.DocsOf(pool)
		if err != nil {
			return err.Error()
		}
		raw, _ := json.Marshal(v)
		return string(raw)
	}
	if got := say("ingress"); got != `{"pool":"ingress","configured":true,"status":null}` {
		t.Error(got)
	}
	w.has, w.status = true, domain.DocsStatus{State: "ok", CheckedAt: "2026-12-24T06:00:00Z", Release: 7, Operations: 3}
	if got := say("ingress"); got != `{"pool":"ingress","configured":true,"status":{"state":"ok","checked_at":"2026-12-24T06:00:00Z","release":7,"operations":3}}` {
		t.Error(got)
	}
	if got := say("wan"); got != `{"configured":false,"pool":"wan"}` {
		t.Error(got)
	}
	if _, err := s.DocsOf("nowhere"); !errors.Is(err, ErrUnknownPool) {
		t.Error(err)
	}
}
