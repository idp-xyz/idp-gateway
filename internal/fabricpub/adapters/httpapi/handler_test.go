package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/fabricpub/application"
	"go.idp.xyz/idp-gateway/internal/fabricpub/domain"
	"go.idp.xyz/idp-gateway/internal/platform/workloadtls/tlstest"
)

const fabricID = "spiffe://idp.test/fabric/publisher"

func TestHandlerRejectsForeignIdentity(t *testing.T) {
	api := &fakeAPI{}
	h := mustHandler(t, api)
	ca := tlstest.NewCA(t, "ca")
	other := ca.Issue("other", []string{"spiffe://idp.test/someone-else"})
	rec := request(http.MethodPost, PathSubmit, `{"no":"body-was-read"}`)
	rec.TLS = tlstest.PeerState(other)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, rec)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status %d body %s", rr.Code, rr.Body.String())
	}
	if api.submits != 0 || strings.Contains(rr.Body.String(), "body-was-read") {
		t.Fatal("错误身份不该读正文或改状态")
	}
}

func TestDuplicateHostAndOversize(t *testing.T) {
	api := &fakeAPI{submit: application.SubmitResult{IntentID: "gwi-example-001", ReleaseRef: "rel", State: domain.StateDraft}}
	h := mustHandler(t, api)
	rec := authed(t, http.MethodPost, PathSubmit, `{}`)
	rec.Header["Host"] = []string{"one.example", "two.example"}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, rec)
	if rr.Code != http.StatusBadRequest || api.submits != 0 {
		t.Fatalf("重复 Host：%d submits %d", rr.Code, api.submits)
	}

	marker := strings.Repeat("Z", 32)
	body := strings.Repeat("A", maxBody) + marker
	rec = authed(t, http.MethodPost, PathSubmit, body)
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, rec)
	if rr.Code != http.StatusUnprocessableEntity || strings.Contains(rr.Body.String(), marker) || api.submits != 0 {
		t.Fatalf("超限 %d %s submits %d", rr.Code, rr.Body.String(), api.submits)
	}
}

func TestRouteSets(t *testing.T) {
	api := &fakeAPI{ingress: true}
	h := mustHandler(t, api)
	leaf := tlstest.NewCA(t, "ca").Issue("fabric", []string{fabricID})
	const path = "/v1/route-sets/myapp"
	rr := call(t, h, leaf, http.MethodPost, path, `{"a":1}`)
	if rr.Code != http.StatusAccepted || decode(t, rr.Body.Bytes())["state"] != "DRAFT" || len(api.sets) != 1 || api.sets[0] != `myapp {"a":1}` {
		t.Fatal(rr.Code, rr.Body.String(), api.sets)
	}
	assertKeys(t, rr.Body.Bytes(), "backend_key", "release_ref", "state")
	if rr = call(t, h, leaf, http.MethodGet, path, ""); rr.Code != http.StatusMethodNotAllowed || rr.Header().Get("Allow") != http.MethodPost {
		t.Fatal(rr.Code, rr.Header())
	}
	api.statusErr = &application.CallError{Status: 422, Reason: "path_not_opened", ProblemCount: 7,
		Problems: []domain.Problem{{Reason: "path_not_opened", Path: "/x"}}}
	rr = call(t, h, leaf, http.MethodPost, path, `{}`)
	if rr.Code != http.StatusUnprocessableEntity || rr.Body.String() != `{"error":"invalid","reason":"path_not_opened","problems":[{"reason":"path_not_opened","path":"/x","method":""}],"problem_count":7}` {
		t.Fatal(rr.Code, rr.Body.String())
	}
	api.statusErr = &application.CallError{Status: 409, Reason: "publish_in_progress"}
	if rr = call(t, h, leaf, http.MethodPost, path, `{}`); rr.Code != http.StatusConflict || rr.Body.String() != `{"error":"conflict","reason":"publish_in_progress"}` {
		t.Fatal(rr.Code, rr.Body.String())
	}
	api.statusErr = nil
	seen := len(api.sets)
	rr = call(t, h, leaf, http.MethodPost, path, strings.Repeat("A", maxBody+1))
	if rr.Code != http.StatusUnprocessableEntity || decode(t, rr.Body.Bytes())["reason"] != "schema" || decode(t, rr.Body.Bytes())["problem_count"] != 1.0 || len(api.sets) != seen {
		t.Fatal(rr.Code, rr.Body.String())
	}

	if rr = call(t, h, leaf, http.MethodGet, path+"/status", ""); rr.Code != http.StatusNotFound {
		t.Fatal(rr.Code)
	}
	api.setView = &application.RouteSetView{BackendKey: "myapp", Generation: 4, Serving: application.RouteSetServing{Source: "HANDWRITTEN", RouteCount: 3}}
	rr = call(t, h, leaf, http.MethodGet, path+"/status", "")
	if rr.Code != http.StatusOK || rr.Body.String() != `{"backend_key":"myapp","generation":4,"serving":{"source":"HANDWRITTEN","release_ref":"","target_id":"","route_count":3},"latest":null}` {
		t.Fatal(rr.Code, rr.Body.String())
	}
	api.setView.Latest = &application.RouteSetLatest{State: domain.StateActive, ReceivedAt: time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)}
	rr = call(t, h, leaf, http.MethodGet, path+"/status", "")
	latest, _ := decode(t, rr.Body.Bytes())["latest"].(map[string]any)
	if len(latest) != 7 || latest["received_at"] != "2026-12-23T12:00:00Z" {
		t.Fatal(rr.Body.String())
	}
	if rr = call(t, h, leaf, http.MethodPost, path+"/status", "{}"); rr.Code != http.StatusMethodNotAllowed {
		t.Fatal(rr.Code)
	}
	for _, wrong := range []string{"/v1/route-sets", "/v1/route-sets/", "/v1/route-sets/a/b", "/v1/route-sets//status", "/v1/route-intents/gwi-example-001/withdrawal"} {
		if rr = call(t, h, leaf, http.MethodPost, wrong, `{}`); rr.Code != http.StatusNotFound {
			t.Errorf("%s: %d", wrong, rr.Code)
		}
	}
	// 出站池没有这两条路径。
	api.ingress = false
	for method, p := range map[string]string{http.MethodPost: path, http.MethodGet: path + "/status"} {
		if rr = call(t, h, leaf, method, p, `{}`); rr.Code != http.StatusNotFound || rr.Body.String() != `{"error":"not_found"}` {
			t.Errorf("%s: %d %s", p, rr.Code, rr.Body.String())
		}
	}
}

// 底稿里上游、受众、名单、OTLP 令牌这些东西，一个都不出现在摘录的正文里。
func TestIngressTarget(t *testing.T) {
	raw, err := os.ReadFile("../../../../contracts/gateway/ingress-compile-spec.example.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	pool := doc["pool"].(map[string]any)
	pool["bodies_otlp"] = map[string]any{"host": "otlp.secret.test:4318", "path": "/otlp/pool/secret-otlp-token"}
	backend := doc["backends"].([]any)[1].(map[string]any)
	backend["fabric"] = map[string]any{"path_prefixes": []any{"/v1"}, "authz_profile": "secret-profile", "policy_bundle_ref": "policy:secret-bundle"}
	backend["audiences"] = []any{"secret-audience"}
	backend["upstream_host"], backend["upstream_sni"] = "upstream.secret.test", "sni.secret.test"
	backend["forward_request_headers"] = []any{"x-secret-header"}
	spec, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	base, err := domain.ParseIngressBase(spec)
	if err != nil {
		t.Fatal(err)
	}
	api := &fakeAPI{ingress: true, targetView: &application.IngressTargetView{Generation: 7, Target: base.Target()}}
	h := mustHandler(t, api)
	leaf := tlstest.NewCA(t, "ca").Issue("fabric", []string{fabricID})

	rr := call(t, h, leaf, http.MethodGet, PathIngressTarget, "")
	if rr.Code != http.StatusOK || rr.Header().Get("Cache-Control") != "no-store" {
		t.Fatal(rr.Code, rr.Header())
	}
	assertKeys(t, rr.Body.Bytes(), "generation", "target")
	body := rr.Body.String()
	if decode(t, rr.Body.Bytes())["generation"] != 7.0 || !strings.Contains(body, `"backend_key":"orders"`) || strings.Contains(body, `"shipment"`) {
		t.Fatal(body)
	}
	for _, private := range []string{"secret", "upstream", "sni", "audience", "otlp", "issuer", "publisher", "spiffe", "idempotency-key", "authz", "policy"} {
		if strings.Contains(body, private) {
			t.Errorf("摘录带出了 %q：%s", private, body)
		}
	}

	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodHead} {
		if rr = call(t, h, leaf, method, PathIngressTarget, ""); rr.Code != http.StatusMethodNotAllowed || rr.Header().Get("Allow") != http.MethodGet {
			t.Error(method, rr.Code, rr.Header())
		}
	}
	other := tlstest.NewCA(t, "ca").Issue("other", []string{"spiffe://idp.test/other"})
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		if rr = call(t, h, other, method, PathIngressTarget, ""); rr.Code != http.StatusUnauthorized || strings.Contains(rr.Body.String(), "target") {
			t.Error(method, rr.Code, rr.Body.String())
		}
	}
	// 出站池没有这条路径。
	api.ingress = false
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		if rr = call(t, h, leaf, method, PathIngressTarget, ""); rr.Code != http.StatusNotFound || rr.Body.String() != `{"error":"not_found"}` {
			t.Error(method, rr.Code, rr.Body.String())
		}
	}
}

func TestStatusCodes(t *testing.T) {
	api := &fakeAPI{}
	h := mustHandler(t, api)
	ca := tlstest.NewCA(t, "ca")
	leaf := ca.Issue("fabric", []string{fabricID})

	api.submit = application.SubmitResult{IntentID: "gwi-example-001", ReleaseRef: "fabric-release", State: domain.StateDraft}
	rr := call(t, h, leaf, http.MethodPost, PathSubmit, `{"ok":true}`)
	if rr.Code != http.StatusAccepted {
		t.Fatal(rr.Code, rr.Body.String())
	}
	assertKeys(t, rr.Body.Bytes(), "intent_id", "release_ref", "state")
	if got := decode(t, rr.Body.Bytes())["state"]; got != "DRAFT" {
		t.Fatal(got)
	}

	api.statusErr = &application.CallError{Status: 409, Reason: "generation_conflict"}
	rr = call(t, h, leaf, http.MethodPost, PathSubmit, `{}`)
	if rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), "generation_conflict") {
		t.Fatal(rr.Code, rr.Body.String())
	}
	api.statusErr = &application.CallError{Status: 422, Reason: "schema"}
	rr = call(t, h, leaf, http.MethodPost, PathSubmit, `{}`)
	if rr.Code != http.StatusUnprocessableEntity || strings.Contains(rr.Body.String(), "secret") {
		t.Fatal(rr.Code, rr.Body.String())
	}
	api.statusErr = nil

	rr = call(t, h, leaf, http.MethodGet, "/v1/route-intents/gwi-missing/status", "")
	if rr.Code != http.StatusNotFound || strings.Contains(rr.Body.String(), "gwi-missing") {
		t.Fatal(rr.Code, rr.Body.String())
	}

	states := []string{
		"DRAFT", "VALIDATED", "APPROVED", "STAGED", "APPLYING", "OBSERVING", "ACTIVE",
		"REJECTED", "CANCELED", "FAILED", "PARTIAL", "UNKNOWN", "SUPERSEDED",
		"WITHDRAW_REQUESTED", "REVOKING", "REVOKED",
	}
	for _, state := range states {
		api.view = application.StatusView{IntentID: "gwi-example-001", ReleaseRef: "rel", State: domain.ReleaseState(state)}
		api.found = true
		rr = call(t, h, leaf, http.MethodGet, "/v1/route-intents/gwi-example-001/status", "")
		if rr.Code != http.StatusOK {
			t.Fatal(state, rr.Code, rr.Body.String())
		}
		assertKeys(t, rr.Body.Bytes(), "intent_id", "release_ref", "desired_digest", "observed_digest", "state")
		got := decode(t, rr.Body.Bytes())
		if got["state"] != state || got["desired_digest"] != "" || got["observed_digest"] != "" {
			t.Fatalf("%s -> %v", state, got)
		}
	}
	api.view.DesiredDigest = "abc"
	api.view.ObservedDigest = "abc"
	api.view.State = domain.StateActive
	rr = call(t, h, leaf, http.MethodGet, "/v1/route-intents/gwi-example-001/status", "")
	got := decode(t, rr.Body.Bytes())
	if got["desired_digest"] != "abc" || got["observed_digest"] != "abc" || got["state"] != "ACTIVE" {
		t.Fatal(got)
	}
}

func mustHandler(t *testing.T, api *fakeAPI) http.Handler {
	t.Helper()
	h, err := NewHandler(api, fabricID)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func authed(t *testing.T, method, path, body string) *http.Request {
	t.Helper()
	ca := tlstest.NewCA(t, "ca")
	leaf := ca.Issue("fabric", []string{fabricID})
	rec := request(method, path, body)
	rec.TLS = tlstest.PeerState(leaf)
	return rec
}

func call(t *testing.T, h http.Handler, leaf tlstest.Leaf, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := request(method, path, body)
	rec.TLS = tlstest.PeerState(leaf)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, rec)
	return rr
}

func request(method, path, body string) *http.Request {
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	rec := httptest.NewRequest(method, path, reader)
	rec.Host = "fabric.idp.test"
	return rec
}

func assertKeys(t *testing.T, raw []byte, keys ...string) {
	t.Helper()
	got := decode(t, raw)
	if len(got) != len(keys) {
		t.Fatalf("键 %v，想要 %v", got, keys)
	}
	for _, key := range keys {
		if _, ok := got[key]; !ok {
			t.Fatalf("缺少 %s，正文 %s", key, raw)
		}
	}
}

func decode(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err, string(raw))
	}
	return doc
}

type fakeAPI struct {
	submit    application.SubmitResult
	statusErr error
	view      application.StatusView
	found     bool
	submits   int
	ingress   bool
	sets      []string
	setView   *application.RouteSetView

	targetView *application.IngressTargetView
}

func (f *fakeAPI) Submit(context.Context, []byte) (application.SubmitResult, error) {
	f.submits++
	if f.statusErr != nil {
		return application.SubmitResult{}, f.statusErr
	}
	return f.submit, nil
}

func (f *fakeAPI) Ingress() bool { return f.ingress }

func (f *fakeAPI) SubmitRouteSet(_ context.Context, key string, body []byte) (application.RouteSetResult, error) {
	f.sets = append(f.sets, key+" "+string(body))
	if f.statusErr != nil {
		return application.RouteSetResult{}, f.statusErr
	}
	return application.RouteSetResult{BackendKey: key, ReleaseRef: "rel", State: domain.StateDraft}, nil
}

func (f *fakeAPI) RouteSetStatus(context.Context, string) (application.RouteSetView, bool, error) {
	if f.setView == nil {
		return application.RouteSetView{}, false, nil
	}
	return *f.setView, true, nil
}

func (f *fakeAPI) IngressTarget(context.Context) (application.IngressTargetView, bool, error) {
	if f.targetView == nil {
		return application.IngressTargetView{}, false, nil
	}
	return *f.targetView, true, nil
}

func (f *fakeAPI) Status(context.Context, string) (application.StatusView, bool, error) {
	return f.view, f.found, nil
}
