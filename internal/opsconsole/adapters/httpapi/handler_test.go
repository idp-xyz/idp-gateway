package httpapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/opsconsole/adapters/files"
	"go.idp.xyz/idp-gateway/internal/opsconsole/adapters/httpapi"
	"go.idp.xyz/idp-gateway/internal/opsconsole/application"
	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
	"go.idp.xyz/idp-gateway/internal/opsconsole/domain/tokentest"
	"go.idp.xyz/idp-gateway/internal/opsconsole/ports"
)

const (
	origin   = "https://gw.example"
	issuer   = "https://gk.example"
	audience = "idp-ops-console"
)

var fixedNow = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

type fixedClock struct{}

func (fixedClock) Now() time.Time { return fixedNow }

// fakeLimiter 数调用：「没有下游调用」靠它证明。
type fakeLimiter struct {
	mu     sync.Mutex
	calls  []string
	bodies []string
	reply  func(method, path string) (ports.Reply, error)
}

func (f *fakeLimiter) Call(_ context.Context, pool, method, path string, body []byte) (ports.Reply, error) {
	f.mu.Lock()
	f.calls = append(f.calls, method+" "+pool+" "+path)
	f.bodies = append(f.bodies, string(body))
	f.mu.Unlock()
	if f.reply != nil {
		return f.reply(method, path)
	}
	return ports.Reply{Status: 200, Body: []byte(`{"ok":true}`)}, nil
}

func (f *fakeLimiter) count() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.calls) }

type fakeRevoker struct{ calls []string }

func (f *fakeRevoker) rec(s string) (ports.Reply, error) {
	f.calls = append(f.calls, s)
	return ports.Reply{Status: 200, Body: []byte(`{"outcome":"REVOKED","http_status":200}`)}, nil
}
func (f *fakeRevoker) List(_ context.Context, pool string) (ports.Reply, error) {
	return f.rec("list " + pool)
}
func (f *fakeRevoker) ListBans(_ context.Context, pool string) (ports.Reply, error) {
	return f.rec("list-bans " + pool)
}
func (f *fakeRevoker) Revoke(_ context.Context, pool, a, r string) (ports.Reply, error) {
	return f.rec("revoke " + pool + " " + a)
}
func (f *fakeRevoker) Restore(_ context.Context, pool, a string) (ports.Reply, error) {
	return f.rec("restore " + pool + " " + a)
}
func (f *fakeRevoker) Ban(_ context.Context, pool, o, r string) (ports.Reply, error) {
	return f.rec("ban " + pool + " " + o)
}
func (f *fakeRevoker) Unban(_ context.Context, pool, o string) (ports.Reply, error) {
	return f.rec("unban " + pool + " " + o)
}

type fakeKeeper struct{ text map[string]string }

func (f fakeKeeper) Metrics(_ context.Context, p domain.Pool) ([]byte, error) {
	t, ok := f.text[p.Name]
	if !ok {
		return nil, errors.New("keeper metrics are not reachable")
	}
	return []byte(t), nil
}

type fakeCerts struct{}

// certDaysLeft 是替身证书还剩几天；试一种不同的情形的测试改它，用完改回来。
var certDaysLeft = 29

func (fakeCerts) Certificates(dir string, _ time.Time) ([]ports.Certificate, error) {
	return []ports.Certificate{{File: "gateway.crt", Subject: "gw", NotAfter: "2027-01-01T00:00:00Z", DaysLeft: certDaysLeft}}, nil
}

type fakeLogs struct {
	mu    sync.Mutex
	calls []domain.LogQuery
	next  *domain.PageResume // 不空时每次都说「还有更早的」
}

func (f *fakeLogs) Search(_ context.Context, _ domain.Pool, q domain.LogQuery) (domain.RequestResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, q)
	f.mu.Unlock()
	return domain.RequestResult{Next: f.next}, nil
}

type fixture struct {
	handler  http.Handler
	issuer   *tokentest.Issuer
	limiter  *fakeLimiter
	revoker  *fakeRevoker
	logs     *fakeLogs
	service  *application.Service
	dir      string
	rolesTxt string
	auditTxt string
}

const rolesJSON = `{"operators":["owner"],"viewers":["viewer"]}`

func newFixture(t *testing.T, keeper map[string]string) *fixture {
	t.Helper()
	return newFixtureWith(t, keeper, nil)
}

func newFixtureWith(t *testing.T, keeper map[string]string, stats ports.Stats) *fixture {
	t.Helper()
	dir := t.TempDir()
	f := &fixture{issuer: tokentest.New("k1"), limiter: &fakeLimiter{}, revoker: &fakeRevoker{}, logs: &fakeLogs{}, dir: dir}
	f.rolesTxt = filepath.Join(dir, "roles.json")
	write(t, f.rolesTxt, rolesJSON)
	jwks := filepath.Join(dir, "jwks.json")
	write(t, jwks, string(f.issuer.JWKS()))
	f.auditTxt = filepath.Join(dir, "console-audit.jsonl")
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	keys, err := files.OpenKeys(jwks, log)
	if err != nil {
		t.Fatal(err)
	}
	roles, err := files.OpenRoles(f.rolesTxt, log)
	if err != nil {
		t.Fatal(err)
	}
	journal, err := files.OpenJournal(f.auditTxt)
	if err != nil {
		t.Fatal(err)
	}
	pools := []domain.Pool{
		{Name: "ingress", Kind: domain.KindIngress, KeeperMetricsURL: "http://127.0.0.1:1/metrics", PKIDir: dir, LogRoot: dir, TestBackends: []string{"standin"},
			Limiter: &domain.LimiterTarget{AdminURL: "https://x", ServerName: "l"}},
		{Name: "wan", Kind: domain.KindEgress, KeeperMetricsURL: "http://127.0.0.1:1/metrics", LogRoot: dir},
	}
	service := application.New(application.Config{
		Verifier: domain.Verifier{Issuer: issuer, Audience: audience}, Pools: pools, Keys: keys, Roles: roles,
		Keeper: fakeKeeper{keeper}, Certs: fakeCerts{}, Logs: f.logs, Limiter: f.limiter, Revoker: f.revoker,
		Journal: journal, Clock: fixedClock{}, Log: log, Stats: stats,
	})
	f.service = service
	f.handler = httpapi.New(httpapi.Options{Service: service, PublicOrigin: origin, Log: log})
	return f
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) token(sub string) string {
	return f.issuer.Sign(map[string]any{"iss": issuer, "aud": []string{audience}, "sub": sub, "exp": fixedNow.Add(10 * time.Minute).Unix()})
}

type req struct {
	method, path, body string
	token              string
	origin             *string
	contentType        string
	headers            map[string]string
}

func (f *fixture) do(r req) *httptest.ResponseRecorder {
	var body io.Reader
	if r.body != "" {
		body = strings.NewReader(r.body)
	}
	if r.method == "" {
		r.method = http.MethodGet
	}
	request := httptest.NewRequest(r.method, r.path, body)
	if r.token != "" {
		request.Header.Set("Authorization", "Bearer "+r.token)
	}
	if r.origin != nil {
		request.Header.Set("Origin", *r.origin)
	}
	if r.method == http.MethodPost {
		ct := r.contentType
		if ct == "" {
			ct = "application/json"
		}
		request.Header.Set("Content-Type", ct)
	}
	for k, v := range r.headers {
		request.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, request)
	return w
}

func str(s string) *string { return &s }

// writes 是每一个写路径，带一个合格的正文（含理由）。
var writes = []struct{ name, path, body string }{
	{"block add", "/v1/blocks", `{"pool":"ingress","kind":"subject","value":"caller-1","reason":"abuse"}`},
	{"block remove", "/v1/blocks/remove", `{"pool":"ingress","id":"b1","reason":"ok again"}`},
	{"upsert", "/v1/limits/upsert_rule", `{"pool":"ingress","rule":{"id":"r1"},"expected_version":"v1","reason":"raise"}`},
	{"remove rule", "/v1/limits/remove_rule", `{"pool":"ingress","id":"r1","expected_version":"v1","reason":"drop"}`},
	{"revoke", "/v1/revocations", `{"pool":"wan","account_id":"acct","revoked":true,"reason":"leak"}`},
	{"restore", "/v1/revocations", `{"pool":"wan","account_id":"acct","revoked":false,"reason":"fixed"}`},
	{"ban", "/v1/operation-bans", `{"pool":"wan","operation_id":"op","banned":true,"reason":"incident"}`},
	{"set grant", "/v1/grants/set", `{"pool":"ingress","kind":"tenant","value":"acme","backend":"shop","routes":{"shop-items":["GET"]},"expected_version":"3","reason":"read only"}`},
	{"remove grant", "/v1/grants/remove", `{"pool":"ingress","kind":"default","backend":"shop","expected_version":"3","reason":"open again"}`},
	{"unban", "/v1/operation-bans", `{"pool":"wan","operation_id":"op","banned":false,"reason":"over"}`},
}

func (f *fixture) downstream() int { return f.limiter.count() + len(f.revoker.calls) }

func TestEveryRequestNeedsAValidToken(t *testing.T) {
	f := newFixture(t, nil)
	other := tokentest.New("k1")
	good := map[string]any{"iss": issuer, "aud": []string{audience}, "sub": "owner", "exp": fixedNow.Add(time.Hour).Unix()}
	with := func(k string, v any) map[string]any {
		c := map[string]any{}
		for key, val := range good {
			c[key] = val
		}
		c[k] = v
		return c
	}
	tokens := map[string]string{
		"none":           "",
		"expired":        f.issuer.Sign(with("exp", fixedNow.Add(-time.Hour).Unix())),
		"wrong audience": f.issuer.Sign(with("aud", []string{"idp-egress-gateway"})),
		"other issuer":   f.issuer.Sign(with("iss", "https://evil.example")),
		"bad signature":  other.Sign(good),
		"garbage":        "not-a-jwt",
	}
	paths := []string{"/v1/me", "/v1/overview", "/v1/requests?pool=ingress", "/v1/blocks", "/v1/limits", "/v1/changes", "/v1/audit", "/v1/revocations", "/v1/nope"}
	for name, token := range tokens {
		for _, p := range paths {
			if got := f.do(req{path: p, token: token}); got.Code != 401 {
				t.Errorf("%s %s: %d", name, p, got.Code)
			}
		}
		for _, w := range writes {
			if got := f.do(req{method: "POST", path: w.path, body: w.body, token: token, origin: str(origin)}); got.Code != 401 {
				t.Errorf("%s %s: %d", name, w.name, got.Code)
			}
		}
	}
	if f.downstream() != 0 {
		t.Fatalf("downstream calls: %d", f.downstream())
	}
}

func TestIdentityHeadersAreNotTrusted(t *testing.T) {
	f := newFixture(t, nil)
	forged := map[string]string{"X-Forwarded-User": "owner", "X-Auth-Request-User": "owner", "X-Forwarded-Email": "owner", "X-Auth-Request-Preferred-Username": "owner"}
	if got := f.do(req{path: "/v1/me", headers: forged}); got.Code != 401 {
		t.Fatalf("forged headers, no token: %d", got.Code)
	}
	got := f.do(req{path: "/v1/me", token: f.token("viewer"), headers: forged})
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"sub":"viewer"`) || !strings.Contains(got.Body.String(), `"role":"viewer"`) {
		t.Fatalf("%d %s", got.Code, got.Body)
	}
	// 以 viewer 的令牌加伪造的 owner 头写：仍是 viewer，被拒。
	if got := f.do(req{method: "POST", path: "/v1/blocks", token: f.token("viewer"), origin: str(origin), headers: forged, body: writes[0].body}); got.Code != 403 {
		t.Fatalf("%d", got.Code)
	}
	if f.downstream() != 0 {
		t.Fatal("downstream called")
	}
}

func TestTokenHeaderChoice(t *testing.T) {
	f := newFixture(t, nil)
	// oauth2-proxy：Authorization 是 ID 令牌（受众不对），访问令牌在 X-Forwarded-Access-Token。
	idToken := f.issuer.Sign(map[string]any{"iss": issuer, "aud": []string{"proxy-client"}, "sub": "owner", "exp": fixedNow.Add(time.Hour).Unix()})
	got := f.do(req{path: "/v1/me", token: idToken, headers: map[string]string{"X-Forwarded-Access-Token": f.token("owner")}})
	if got.Code != 200 {
		t.Fatalf("%d %s", got.Code, got.Body)
	}
	if got := f.do(req{path: "/v1/me", headers: map[string]string{"X-Forwarded-Access-Token": f.token("owner")}}); got.Code != 200 {
		t.Fatalf("forwarded only: %d", got.Code)
	}
}

func TestMeCarriesTheEnvironmentLabelOnlyWhenOneWasGiven(t *testing.T) {
	f := newFixture(t, nil)
	got := f.do(req{path: "/v1/me", token: f.token("viewer")})
	if got.Code != 200 || strings.Contains(got.Body.String(), "environment") {
		t.Fatalf("without a label: %d %s", got.Code, got.Body)
	}
	labelled := httpapi.New(httpapi.Options{Service: f.service, PublicOrigin: origin, EnvironmentLabel: "沙箱环境"})
	rec := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/v1/me", nil)
	r.Header.Set("Authorization", "Bearer "+f.token("viewer"))
	labelled.ServeHTTP(rec, r)
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != 200 ||
		body["sub"] != "viewer" || body["role"] != "viewer" || body["environment"] != "沙箱环境" || len(body) != 3 {
		t.Fatalf("with a label: %d %s", rec.Code, rec.Body)
	}
	// 给了几个地址才有 site；一个也没给，应答与没有这个功能时一字不差（上面核对过只有三项）。
	sited := httpapi.New(httpapi.Options{Service: f.service, PublicOrigin: origin, Site: httpapi.Site{APIBase: "https://api.example"}})
	rec = httptest.NewRecorder()
	r = httptest.NewRequest("GET", "/v1/me", nil)
	r.Header.Set("Authorization", "Bearer "+f.token("viewer"))
	sited.ServeHTTP(rec, r)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"site":{"api_base":"https://api.example"}`) {
		t.Fatalf("with an address: %d %s", rec.Code, rec.Body)
	}
	// 不在名单上的 403 不带标识；带的是这个人自己的 sub（见 TestForbiddenForUnlistedSubjectCarriesTheirOwnSub）。
	rec = httptest.NewRecorder()
	r = httptest.NewRequest("GET", "/v1/me", nil)
	r.Header.Set("Authorization", "Bearer "+f.token("stranger"))
	labelled.ServeHTTP(rec, r)
	if rec.Code != 403 || strings.Contains(rec.Body.String(), "沙箱") {
		t.Fatalf("403 body: %d %s", rec.Code, rec.Body)
	}
}

// 不在名单上的 403 带 sub（令牌验过，这是他自己的主体）；别的 403 与 401 都不带。
func TestForbiddenForUnlistedSubjectCarriesTheirOwnSub(t *testing.T) {
	f := newFixture(t, nil)
	for _, path := range []string{"/v1/me", "/v1/overview", "/v1/blocks"} {
		got := f.do(req{path: path, token: f.token("stranger-sub-123")})
		var body map[string]string
		if got.Code != 403 || json.Unmarshal(got.Body.Bytes(), &body) != nil || body["error"] != "forbidden" || body["sub"] != "stranger-sub-123" || len(body) != 2 {
			t.Fatalf("%s: %d %s", path, got.Code, got.Body)
		}
	}
	// 没有令牌、令牌坏：401，没有 sub
	for _, tok := range []string{"", "not-a-jwt"} {
		got := f.do(req{path: "/v1/me", token: tok})
		if got.Code != 401 || strings.Contains(got.Body.String(), "sub") {
			t.Fatalf("token %q: %d %s", tok, got.Code, got.Body)
		}
	}
	// 在名单上的查看者调写口：403，不带 sub（那不是"不在名单上"）
	got := f.do(req{method: "POST", path: "/v1/blocks", token: f.token("viewer"), origin: str(origin), body: writes[0].body})
	if got.Code != 403 || strings.Contains(got.Body.String(), "sub") {
		t.Fatalf("viewer write: %d %s", got.Code, got.Body)
	}
	// Origin 不对的操作员写：403，不带 sub
	got = f.do(req{method: "POST", path: "/v1/blocks", token: f.token("owner"), origin: str("https://evil.example"), body: writes[0].body})
	if got.Code != 403 || strings.Contains(got.Body.String(), "sub") {
		t.Fatalf("bad origin: %d %s", got.Code, got.Body)
	}
}

func TestUnknownSubjectIsForbiddenEvenToRead(t *testing.T) {
	f := newFixture(t, nil)
	for _, p := range []string{"/v1/me", "/v1/overview", "/v1/requests?pool=ingress", "/v1/changes"} {
		if got := f.do(req{path: p, token: f.token("stranger")}); got.Code != 403 {
			t.Errorf("%s: %d", p, got.Code)
		}
	}
	if got := f.do(req{method: "POST", path: "/v1/blocks", body: writes[0].body, token: f.token("stranger"), origin: str(origin)}); got.Code != 403 {
		t.Fatalf("write: %d", got.Code)
	}
	if f.downstream() != 0 || len(f.logs.calls) != 0 {
		t.Fatal("something was called")
	}
}

func TestViewerCannotWriteAnywhere(t *testing.T) {
	f := newFixture(t, nil)
	for _, w := range writes {
		if got := f.do(req{method: "POST", path: w.path, body: w.body, token: f.token("viewer"), origin: str(origin)}); got.Code != 403 {
			t.Errorf("%s: %d", w.name, got.Code)
		}
	}
	if f.downstream() != 0 {
		t.Fatalf("downstream calls: %d", f.downstream())
	}
	if raw, _ := os.ReadFile(f.auditTxt); len(raw) != 0 {
		t.Fatalf("refused writes were audited: %s", raw)
	}
	// 查看者读得了。
	if got := f.do(req{path: "/v1/blocks", token: f.token("viewer")}); got.Code != 200 {
		t.Fatalf("viewer read: %d", got.Code)
	}
}

func TestReasonIsRequiredBeforeAnyDownstreamCall(t *testing.T) {
	f := newFixture(t, nil)
	for _, w := range writes {
		var body map[string]any
		_ = json.Unmarshal([]byte(w.body), &body)
		for name, reason := range map[string]any{"missing": nil, "empty": "", "blank": "   ", "too long": strings.Repeat("x", 513), "control": "a\x07b"} {
			b := map[string]any{}
			for k, v := range body {
				b[k] = v
			}
			if reason == nil {
				delete(b, "reason")
			} else {
				b["reason"] = reason
			}
			raw, _ := json.Marshal(b)
			if got := f.do(req{method: "POST", path: w.path, body: string(raw), token: f.token("owner"), origin: str(origin)}); got.Code != 400 {
				t.Errorf("%s/%s: %d %s", w.name, name, got.Code, got.Body)
			}
		}
	}
	if f.downstream() != 0 {
		t.Fatalf("downstream calls: %d", f.downstream())
	}
}

func TestWriteChecksOriginAndContentType(t *testing.T) {
	f := newFixture(t, nil)
	for name, o := range map[string]*string{"missing": nil, "other": str("https://evil.example"), "trailing slash": str(origin + "/"),
		"http": str("http://gw.example"), "suffix": str(origin + ".evil.example"), "null": str("null")} {
		for _, w := range writes {
			if got := f.do(req{method: "POST", path: w.path, body: w.body, token: f.token("owner"), origin: o}); got.Code != 403 {
				t.Errorf("origin %s %s: %d", name, w.name, got.Code)
			}
		}
	}
	for _, w := range writes {
		if got := f.do(req{method: "POST", path: w.path, body: w.body, token: f.token("owner"), origin: str(origin), contentType: "text/plain"}); got.Code != 415 {
			t.Errorf("content type %s: %d", w.name, got.Code)
		}
		if got := f.do(req{method: "POST", path: w.path, body: w.body[:len(w.body)-1] + `,"extra":1}`, token: f.token("owner"), origin: str(origin)}); got.Code != 400 {
			t.Errorf("unknown field %s: %d", w.name, got.Code)
		}
	}
	if f.downstream() != 0 {
		t.Fatalf("downstream calls: %d", f.downstream())
	}
	// 两个 Origin 头：不是恰好一个，拒绝。
	r := httptest.NewRequest("POST", "/v1/blocks", strings.NewReader(writes[0].body))
	r.Header["Origin"] = []string{origin, origin}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+f.token("owner"))
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	if w.Code != 403 || f.downstream() != 0 {
		t.Fatalf("two origins: %d", w.Code)
	}
}

func TestRolesFileIsReloadedAndABadFileKeepsTheLastGoodOne(t *testing.T) {
	f := newFixture(t, nil)
	if got := f.do(req{path: "/v1/me", token: f.token("newcomer")}); got.Code != 403 {
		t.Fatalf("before: %d", got.Code)
	}
	write(t, f.rolesTxt, `{"operators":["owner"],"viewers":["viewer","newcomer"]}`)
	if got := f.do(req{path: "/v1/me", token: f.token("newcomer")}); got.Code != 200 {
		t.Fatalf("after adding: %d", got.Code)
	}
	write(t, f.rolesTxt, `{"operators":[`) // 写到一半
	if got := f.do(req{path: "/v1/me", token: f.token("newcomer")}); got.Code != 200 {
		t.Fatalf("bad file must keep the previous list: %d", got.Code)
	}
	write(t, f.rolesTxt, `{"operators":["owner"],"viewers":[]}`)
	if got := f.do(req{path: "/v1/me", token: f.token("newcomer")}); got.Code != 403 {
		t.Fatalf("after removal: %d", got.Code)
	}
}

func TestRolesFileMustNotBeWritableByOthers(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "roles.json")
	write(t, path, rolesJSON)
	if err := os.Chmod(path, 0o666); err != nil {
		t.Fatal(err)
	}
	if _, err := files.OpenRoles(path, nil); err == nil {
		t.Fatal("a group- and world-writable roles file was accepted")
	}
}

func (f *fixture) auditLines(t *testing.T) []map[string]any {
	t.Helper()
	raw, _ := os.ReadFile(f.auditTxt)
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatal(err)
		}
		out = append(out, m)
	}
	return out
}

func TestWritesAreAuditedAndPassTheOperatorAsBy(t *testing.T) {
	f := newFixture(t, nil)
	f.limiter.reply = func(method, path string) (ports.Reply, error) {
		switch path {
		case "/v1/ops/blocks":
			return ports.Reply{Status: 200, Body: []byte(`{"block":{"id":"blk-9"},"in_effect":true,"persisted":true}`)}, nil
		case "/v1/ops/limits/upsert_rule":
			return ports.Reply{Status: 409, Body: []byte(`{"error":"version_conflict","current_version":"console-3"}`)}, nil
		case "/v1/ops/limits/remove_rule":
			return ports.Reply{Status: 422, Body: []byte(`{"error":"invalid_rules","detail":"limit rule \"r2\" replaces..."}`)}, nil
		}
		return ports.Reply{Status: 500, Body: []byte(`{"error":"not_written"}`)}, nil
	}
	call := func(i int) *httptest.ResponseRecorder {
		w := writes[i]
		return f.do(req{method: "POST", path: w.path, body: w.body, token: f.token("owner"), origin: str(origin)})
	}
	if got := call(0); got.Code != 200 || !strings.Contains(got.Body.String(), "blk-9") {
		t.Fatalf("add: %d %s", got.Code, got.Body)
	}
	if got := call(2); got.Code != 409 || !strings.Contains(got.Body.String(), "console-3") {
		t.Fatalf("409 must surface as 409: %d %s", got.Code, got.Body)
	}
	if got := call(3); got.Code != 422 || !strings.Contains(got.Body.String(), "invalid_rules") {
		t.Fatalf("422 must surface as 422: %d %s", got.Code, got.Body)
	}
	if got := call(1); got.Code != 502 || !strings.Contains(got.Body.String(), `"downstream_status":500`) {
		t.Fatalf("a downstream 500 is a 502: %d %s", got.Code, got.Body)
	}
	if got := call(4); got.Code != 200 { // 出站撤销，走 revoker
		t.Fatalf("revoke: %d %s", got.Code, got.Body)
	}
	f.limiter.reply = func(string, string) (ports.Reply, error) {
		return ports.Reply{}, errors.New("limiter admin API is not reachable")
	}
	if got := call(0); got.Code != 502 {
		t.Fatalf("unreachable: %d", got.Code)
	}
	lines := f.auditLines(t)
	if len(lines) != 6 {
		t.Fatalf("%d audit lines: %v", len(lines), lines)
	}
	want := []struct{ op, result, ref string }{
		{"block.add", "ok", "blk-9"}, {"limits.upsert_rule", "refused", "version_conflict"}, {"limits.remove_rule", "refused", "invalid_rules"},
		{"block.remove", "failed", "not_written"}, {"account.revoke", "ok", "REVOKED"}, {"block.add", "failed", ""},
	}
	for i, w := range want {
		l := lines[i]
		if l["operation"] != w.op || l["result"] != w.result || l["sub"] != "owner" || l["role"] != "operator" || l["reason"] == "" || l["time"] == "" {
			t.Errorf("line %d: %v", i, l)
		}
		if w.ref != "" && l["ref"] != w.ref {
			t.Errorf("line %d ref: %v", i, l)
		}
	}
	if lines[0]["pool"] != "ingress" || lines[0]["target"] != "subject:caller-1" || lines[0]["downstream_status"] != float64(200) {
		t.Errorf("line 0: %v", lines[0])
	}
	if lines[4]["pool"] != "wan" || lines[4]["target"] != "acct" {
		t.Errorf("revoke line: %v", lines[4])
	}
	// by 是令牌里的 sub，理由原样传下去；调用方没有地方塞 by。
	var sent map[string]string
	if err := json.Unmarshal([]byte(f.limiter.bodies[0]), &sent); err != nil || sent["by"] != "owner" || sent["reason"] != "abuse" {
		t.Fatalf("limiter body %q", f.limiter.bodies[0])
	}
	if got := f.do(req{method: "POST", path: "/v1/blocks", token: f.token("owner"), origin: str(origin), body: `{"kind":"subject","value":"x","reason":"r","by":"someone-else"}`}); got.Code != 400 {
		t.Fatalf("a body with by must be refused: %d", got.Code)
	}
	info, err := os.Stat(f.auditTxt)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("audit file mode %v %v", info, err)
	}
}

func TestOverview(t *testing.T) {
	healthy := "idp_gateway_pool_condition{condition=\"whole\"} 1\nidp_gateway_pool_reconcile_outcome{outcome=\"unchanged\"} 1\n" +
		"idp_gateway_pool_last_reconcile_timestamp_seconds 1796299000\nidp_gateway_keeper_last_look_timestamp_seconds 1796299190\n" +
		"idp_gateway_keeper_look_interval_seconds 10\nidp_gateway_keeper_last_look_failed 0\n"
	// 入口池有发布项；出站池的看守没有历史：指标里没有 release_info。
	f := newFixture(t, map[string]string{
		"ingress": healthy + "idp_gateway_pool_release_info{id=\"4\",snapshot=\"abc\",activated_at=\"2026-12-01T10:00:00Z\"} 1\n",
		"wan":     healthy,
	})
	f.limiter.reply = func(method, path string) (ports.Reply, error) {
		if path == "/v1/ops/limits" {
			return ports.Reply{Status: 200, Body: []byte(`{"version":"console-2","buckets":5,"last_load_error":null,"rules":[{"id":"a"},{"id":"b"}]}`)}, nil
		}
		old := fixedNow.Add(-8 * 24 * time.Hour).Format(time.RFC3339Nano)
		recent := fixedNow.Add(-time.Hour).Format(time.RFC3339Nano)
		return ports.Reply{Status: 200, Body: []byte(fmt.Sprintf(`{"blocks":[{"at":%q,"expired":false},{"at":%q,"expired":false},{"at":%q,"expired":true}]}`, old, recent, old))}, nil
	}
	got := f.do(req{path: "/v1/overview", token: f.token("viewer")})
	if got.Code != 200 {
		t.Fatalf("%d %s", got.Code, got.Body)
	}
	var body struct {
		Pools []struct {
			Name   string
			Keeper struct {
				Health  string
				Release *struct{ ID string }
			}
			Certificates []struct {
				File     string
				DaysLeft int `json:"days_left"`
			}
			Limiter *struct {
				Reachable      bool
				Rules          int
				ActiveBlocks   int `json:"active_blocks"`
				BlocksOver7Day int `json:"blocks_older_than_7_days"`
			}
		}
	}
	if err := json.Unmarshal(got.Body.Bytes(), &body); err != nil || len(body.Pools) != 2 {
		t.Fatalf("%v %s", err, got.Body)
	}
	in, wan := body.Pools[0], body.Pools[1]
	if in.Keeper.Health != "healthy" || in.Keeper.Release == nil || in.Keeper.Release.ID != "4" || len(in.Certificates) != 1 || in.Certificates[0].DaysLeft != 29 {
		t.Fatalf("ingress: %+v", in)
	}
	if in.Limiter == nil || !in.Limiter.Reachable || in.Limiter.Rules != 2 || in.Limiter.ActiveBlocks != 2 || in.Limiter.BlocksOver7Day != 1 {
		t.Fatalf("limiter summary: %+v", in.Limiter)
	}
	// 没有历史的池：发布是 null（未知），不是缺省的 0 或旧值；健康照样读得出。
	if wan.Keeper.Release != nil || wan.Keeper.Health != "healthy" || wan.Limiter != nil {
		t.Fatalf("history-less egress pool: %+v", wan)
	}
	if !strings.Contains(got.Body.String(), `"release":null`) {
		t.Fatalf("release must be an explicit null: %s", got.Body)
	}
	// 看守连不上：unreachable，不是 healthy 也不是沿用。
	f2 := newFixture(t, map[string]string{})
	if g := f2.do(req{path: "/v1/overview", token: f2.token("viewer")}); !strings.Contains(g.Body.String(), `"health":"unreachable"`) {
		t.Fatalf("%s", g.Body)
	}
}

func TestRequestLookupBounds(t *testing.T) {
	f := newFixture(t, nil)
	tok := f.token("viewer")
	since := func(d time.Duration) string { return fixedNow.Add(-d).Format(time.RFC3339) }
	cases := map[string]int{
		"/v1/requests?pool=ingress":                                                            200,
		"/v1/requests?pool=ingress&limit=200":                                                  200,
		"/v1/requests?pool=ingress&limit=201":                                                  400,
		"/v1/requests?pool=ingress&limit=0x":                                                   400,
		"/v1/requests?pool=ingress&since=" + since(7*24*time.Hour):                             200,
		"/v1/requests?pool=ingress&since=" + since(8*24*time.Hour):                             400,
		"/v1/requests?pool=ingress&since=yesterday":                                            400,
		"/v1/requests?pool=ingress&since=" + since(time.Hour) + "&until=" + since(2*time.Hour): 400,
		"/v1/requests?pool=ingress&status=99":                                                  400,
		"/v1/requests?pool=nope":                                                               404,
		"/v1/requests":                                                                         400,
	}
	for path, want := range cases {
		before := len(f.logs.calls)
		got := f.do(req{path: path, token: tok})
		if got.Code != want {
			t.Errorf("%s: %d %s", path, got.Code, got.Body)
		}
		if want != 200 && len(f.logs.calls) != before {
			t.Errorf("%s: the log reader was called for a refused query", path)
		}
	}
	f.logs.calls = nil
	f.do(req{path: "/v1/requests?pool=ingress&subject=caller-1&backend=orders&status=429&decision_id=d1", token: tok})
	q := f.logs.calls[0]
	if q.Subject != "caller-1" || q.Backend != "orders" || q.Status != 429 || q.DecisionID != "d1" || q.Limit != domain.DefaultRequestRows ||
		q.Until != fixedNow || q.Since != fixedNow.Add(-domain.DefaultRequestRange) {
		t.Fatalf("%+v", q)
	}
	var out struct {
		Requests []any `json:"requests"`
		Missing  []any `json:"missing_days"`
	}
	got := f.do(req{path: "/v1/requests?pool=ingress", token: tok})
	if json.Unmarshal(got.Body.Bytes(), &out) != nil || out.Requests == nil || out.Missing == nil {
		t.Fatalf("empty result must have arrays, not null: %s", got.Body)
	}
}

func TestRequestLookupPagingClassAndSearchParameters(t *testing.T) {
	f := newFixture(t, nil)
	tok := f.token("viewer")
	f.logs.next = &domain.PageResume{Day: "2026-12-03", Off: 1234, Ts: "2026-12-03T11:00:00Z"}
	got := f.do(req{path: "/v1/requests?pool=ingress&page_size=7&class=blocked&q=%20caller-1%20", token: tok})
	if got.Code != 200 {
		t.Fatalf("%d %s", got.Code, got.Body)
	}
	q := f.logs.calls[len(f.logs.calls)-1]
	if q.Limit != 7 || q.Class != "blocked" || q.Q != "caller-1" {
		t.Fatalf("%+v", q)
	}
	var out struct {
		Truncated  bool   `json:"truncated"`
		NextCursor string `json:"next_cursor"`
		Scan       *bool  `json:"scan_limit_reached"`
	}
	if json.Unmarshal(got.Body.Bytes(), &out) != nil || out.NextCursor == "" || !out.Truncated || out.Scan == nil {
		t.Fatalf("%s", got.Body)
	}
	// 游标原样带回来：时间范围取游标里的，条件要一样。
	again := f.do(req{path: "/v1/requests?pool=ingress&page_size=7&class=blocked&q=caller-1&cursor=" + out.NextCursor, token: tok})
	if again.Code != 200 {
		t.Fatalf("%d %s", again.Code, again.Body)
	}
	if r := f.logs.calls[len(f.logs.calls)-1].Resume; r == nil || r.Day != "2026-12-03" || r.Off != 1234 {
		t.Fatalf("%+v", f.logs.calls[len(f.logs.calls)-1])
	}
	f.logs.next = nil
	calls := len(f.logs.calls)
	for path, want := range map[string]int{
		"/v1/requests?pool=ingress&page_size=201":                                              400,
		"/v1/requests?pool=ingress&page_size=x":                                                400,
		"/v1/requests?pool=ingress&class=fine":                                                 400,
		"/v1/requests?pool=ingress&q=" + strings.Repeat("a", 129):                              400,
		"/v1/requests?pool=ingress&cursor=garbage":                                             400,
		"/v1/requests?pool=ingress&class=ok&cursor=" + out.NextCursor:                          400, // 游标是为另一组条件做的
		"/v1/requests?pool=ingress&page_size=7&class=blocked&q=other&cursor=" + out.NextCursor: 400,
	} {
		if g := f.do(req{path: path, token: tok}); g.Code != want {
			t.Errorf("%s: %d %s", path, g.Code, g.Body)
		}
	}
	if len(f.logs.calls) != calls {
		t.Error("the log reader was called for a refused query")
	}
}

func TestChangesNewestFirstAndBounded(t *testing.T) {
	f := newFixture(t, nil)
	// 限流服务的记录经管理接口读：新的在前，按 limit 要。控制台读不了 changes.jsonl，也不再读它。
	f.limiter.reply = func(method, path string) (ports.Reply, error) {
		if method != "GET" || !strings.HasPrefix(path, "/v1/ops/changes?limit=") {
			return ports.Reply{Status: 200, Body: []byte(`{"ok":true}`)}, nil
		}
		return ports.Reply{Status: 200, Body: []byte(`{"records":[{"time":"2026-12-03T11:00:00.5Z","operation":"upsert_rule","by":"owner"},` +
			`{"time":"2026-12-03T10:00:00Z","operation":"add_block","by":"owner"}]}`)}, nil
	}
	if got := f.do(req{method: "POST", path: "/v1/blocks", body: writes[0].body, token: f.token("owner"), origin: str(origin)}); got.Code != 200 {
		t.Fatalf("%d", got.Code)
	}
	// 控制台审计行的时间是 fixedNow（12:00），最新。
	got := f.do(req{path: "/v1/changes", token: f.token("viewer")})
	var out struct {
		Records []map[string]any
		Events  []map[string]any
		Total   int
		Until   time.Time
	}
	if err := json.Unmarshal(got.Body.Bytes(), &out); err != nil || len(out.Records) != 3 {
		t.Fatalf("%v %s", err, got.Body)
	}
	if out.Total != 3 || !out.Until.After(fixedNow) || strings.Contains(got.Body.String(), "cut_short") {
		t.Fatalf("total %d until %v: %s", out.Total, out.Until, got.Body)
	}
	if out.Records[0]["source"] != "console" || out.Records[1]["operation"] != "upsert_rule" || out.Records[2]["operation"] != "add_block" {
		t.Fatalf("order: %v", out.Records)
	}
	if out.Records[1]["pool"] != "ingress" || out.Records[1]["source"] != "limiter" {
		t.Fatalf("%v", out.Records[1])
	}
	if last := f.limiter.calls[len(f.limiter.calls)-1]; last != "GET ingress /v1/ops/changes?limit=200" {
		t.Fatalf("the limiter was asked %q", last)
	}
	got = f.do(req{path: "/v1/changes?limit=1", token: f.token("viewer")})
	_ = json.Unmarshal(got.Body.Bytes(), &out)
	if len(out.Records) != 1 {
		t.Fatalf("limit: %v", out.Records)
	}
	// 时间段与往后续读：从地址到应答
	got = f.do(req{path: "/v1/changes?since=2026-12-03T10:00:00Z&until=2026-12-03T11:00:00.5Z", token: f.token("viewer")})
	_ = json.Unmarshal(got.Body.Bytes(), &out)
	if out.Total != 1 || len(out.Records) != 1 || out.Events[0]["operation"] != "block.add" || out.Events[0]["time"] != "2026-12-03T10:00:00Z" {
		t.Fatalf("range: %s", got.Body)
	}
	got = f.do(req{path: "/v1/changes?limit=1&offset=1", token: f.token("viewer")})
	_ = json.Unmarshal(got.Body.Bytes(), &out)
	if out.Total != 3 || len(out.Events) != 1 || out.Events[0]["operation"] != "limits.upsert_rule" {
		t.Fatalf("offset: %s", got.Body)
	}
	for _, p := range []string{"/v1/changes?limit=501", "/v1/changes?limit=0", "/v1/changes?source=x", "/v1/changes?since=yesterday", "/v1/changes?until=1",
		"/v1/changes?offset=-1", "/v1/changes?offset=x", "/v1/changes?since=2026-12-03T11:00:00Z&until=2026-12-03T10:00:00Z"} {
		if got := f.do(req{path: p, token: f.token("viewer")}); got.Code != 400 {
			t.Errorf("%s: %d", p, got.Code)
		}
	}
	// 限流服务答不出来：别的来源照常给，这个池记入 unavailable，页面能说一句。
	f.limiter.reply = func(string, string) (ports.Reply, error) { return ports.Reply{}, errors.New("down") }
	got = f.do(req{path: "/v1/changes", token: f.token("viewer")})
	var degraded struct {
		Records     []map[string]any
		Unavailable []string
	}
	if err := json.Unmarshal(got.Body.Bytes(), &degraded); err != nil || got.Code != 200 || len(degraded.Records) == 0 ||
		len(degraded.Unavailable) != 1 || degraded.Unavailable[0] != "ingress" {
		t.Fatalf("%d %s", got.Code, got.Body)
	}
	// source=console 不问限流服务。
	before := f.limiter.count()
	f.do(req{path: "/v1/changes?source=console", token: f.token("viewer")})
	if f.limiter.count() != before {
		t.Fatal("source=console asked the limiter")
	}
}

// 接口权限（ADR-0045）：路由原样传给限流服务，by 是令牌里的 sub，审计写明是谁、哪个应用。
func TestGrantWritesPassTheRoutesAndAreAudited(t *testing.T) {
	f := newFixture(t, nil)
	f.limiter.reply = func(method, path string) (ports.Reply, error) {
		if path == "/v1/ops/grants/set" {
			return ports.Reply{Status: 200, Body: []byte(`{"version":"4","previous_version":"3","before":null,"after":{"kind":"tenant"}}`)}, nil
		}
		return ports.Reply{Status: 409, Body: []byte(`{"error":"version_conflict","current_version":"4"}`)}, nil
	}
	post := func(path, body string) *httptest.ResponseRecorder {
		return f.do(req{method: "POST", path: path, body: body, token: f.token("owner"), origin: str(origin)})
	}
	for _, w := range writes {
		if strings.HasPrefix(w.path, "/v1/grants") {
			if got, want := post(w.path, w.body).Code, map[string]int{"/v1/grants/set": 200, "/v1/grants/remove": 409}[w.path]; got != want {
				t.Fatalf("%s: %d", w.name, got)
			}
		}
	}
	var sent struct {
		Kind, Value, Backend, Reason, By string
		Routes                           map[string][]string
		ExpectedVersion                  string `json:"expected_version"`
	}
	if err := json.Unmarshal([]byte(f.limiter.bodies[0]), &sent); err != nil || sent.By != "owner" || sent.Kind != "tenant" || sent.Value != "acme" ||
		sent.Backend != "shop" || sent.ExpectedVersion != "3" || len(sent.Routes["shop-items"]) != 1 {
		t.Fatalf("limiter body %q %v", f.limiter.bodies[0], err)
	}
	lines := f.auditLines(t)
	if len(lines) != 2 || lines[0]["operation"] != "grant.set" || lines[0]["target"] != "tenant:acme@shop" || lines[0]["ref"] != "4" || lines[0]["result"] != "ok" ||
		lines[1]["operation"] != "grant.remove" || lines[1]["target"] != "default@shop" || lines[1]["result"] != "refused" {
		t.Fatalf("audit: %v", lines)
	}
	// 一项里接口多，正文比别的写请求大；再大就不收
	routes := func(n int) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, `,"shop-a-long-enough-route-name-%06d":["GET"]`, i)
		}
		return `{"pool":"ingress","kind":"default","backend":"shop","routes":{` + b.String()[1:] + `},"expected_version":"4","reason":"r"}`
	}
	if got := post("/v1/grants/set", routes(2000)); got.Code != 200 {
		t.Fatalf("2000 routes: %d", got.Code)
	}
	before := f.downstream()
	for name, body := range map[string]string{
		"too large":        routes(20000),
		"no routes":        `{"pool":"ingress","kind":"default","backend":"shop","expected_version":"4","reason":"r"}`,
		"no backend":       `{"pool":"ingress","kind":"default","routes":{},"expected_version":"4","reason":"r"}`,
		"a line break":     `{"pool":"ingress","kind":"subject","value":"a\nb","backend":"shop","routes":{},"expected_version":"4","reason":"r"}`,
		"by in the body":   `{"pool":"ingress","kind":"default","backend":"shop","routes":{},"expected_version":"4","reason":"r","by":"someone-else"}`,
		"an egress pool":   `{"pool":"wan","kind":"default","backend":"shop","routes":{},"expected_version":"4","reason":"r"}`,
		"a missing reason": `{"pool":"ingress","kind":"default","backend":"shop","routes":{},"expected_version":"4"}`,
	} {
		if got := post("/v1/grants/set", body); got.Code != 400 {
			t.Errorf("%s: %d %s", name, got.Code, got.Body)
		}
	}
	if f.downstream() != before {
		t.Fatal("a refused request reached the limiter")
	}
}

func TestEgressPoolIsChosenOrRequired(t *testing.T) {
	f := newFixture(t, nil)
	// 只有一个出站池：pool 可省。
	body := `{"account_id":"acct","revoked":true,"reason":"leak"}`
	if got := f.do(req{method: "POST", path: "/v1/revocations", body: body, token: f.token("owner"), origin: str(origin)}); got.Code != 200 {
		t.Fatalf("%d %s", got.Code, got.Body)
	}
	if got := f.do(req{method: "POST", path: "/v1/revocations", body: `{"pool":"ingress","account_id":"a","revoked":true,"reason":"r"}`, token: f.token("owner"), origin: str(origin)}); got.Code != 400 {
		t.Fatalf("an ingress pool has no revoker: %d", got.Code)
	}
	if got := f.do(req{path: "/v1/revocations", token: f.token("viewer")}); got.Code != 200 {
		t.Fatalf("list: %d", got.Code)
	}
}

func TestMethodsAndUnknownPaths(t *testing.T) {
	f := newFixture(t, nil)
	tok := f.token("owner")
	if got := f.do(req{method: "DELETE", path: "/v1/operation-bans", token: tok}); got.Code != 405 || got.Header().Get("Allow") != "GET, POST" {
		t.Fatalf("%d %q", got.Code, got.Header().Get("Allow"))
	}
	// 封禁表任何已登录的角色都读得到（查看者也是），经出站池的操作员口。
	if got := f.do(req{path: "/v1/operation-bans", token: f.token("viewer")}); got.Code != 200 || f.revoker.calls[len(f.revoker.calls)-1] != "list-bans wan" {
		t.Fatalf("%d %v", got.Code, f.revoker.calls)
	}
	if got := f.do(req{method: "POST", path: "/v1/overview", token: tok, origin: str(origin), body: "{}"}); got.Code != 405 {
		t.Fatalf("%d", got.Code)
	}
	if got := f.do(req{method: "DELETE", path: "/v1/blocks", token: tok}); got.Code != 405 {
		t.Fatalf("%d", got.Code)
	}
	if got := f.do(req{path: "/v1/nope", token: tok}); got.Code != 404 {
		t.Fatalf("%d", got.Code)
	}
}

func TestOverviewCarriesTheAttentionListAndLeavesTheOtherFieldsAlone(t *testing.T) {
	healthy := "idp_gateway_pool_condition{condition=\"whole\"} 1\nidp_gateway_pool_reconcile_outcome{outcome=\"IN_SYNC\"} 1\n" +
		"idp_gateway_keeper_last_look_timestamp_seconds 1796299190\nidp_gateway_keeper_look_interval_seconds 10\nidp_gateway_keeper_last_look_failed 0\n"
	f := newFixture(t, map[string]string{"ingress": healthy, "wan": healthy}) // 两个看守的指标都在，最近一眼在 12-03 12:00 前 10 秒
	f.limiter.reply = func(method, path string) (ports.Reply, error) {
		if path == "/v1/ops/limits" {
			return ports.Reply{Status: 200, Body: []byte(`{"version":"v","buckets":1,"last_load_error":null,"rules":[]}`)}, nil
		}
		return ports.Reply{Status: 200, Body: []byte(`{"blocks":[]}`)}, nil
	}
	old := certDaysLeft
	defer func() { certDaysLeft = old }()
	certDaysLeft = 300
	got := f.do(req{path: "/v1/overview", token: f.token("viewer")})
	if !strings.Contains(got.Body.String(), `"attention":[]`) {
		t.Fatalf("nothing to handle must be an empty array: %s", got.Body)
	}
	// 一个池的证书不足 7 天、另一个池的看守连不上。
	certDaysLeft = 6
	f2 := newFixture(t, map[string]string{"ingress": healthy}) // wan 的看守没有指标：连不上
	f2.limiter.reply = f.limiter.reply
	got = f2.do(req{path: "/v1/overview", token: f2.token("owner")})
	var body struct {
		GeneratedAt string `json:"generated_at"`
		Pools       []struct {
			Name         string
			TestBackends []string `json:"test_backends"`
			Certificate  *struct {
				File     string
				DaysLeft int `json:"days_left"`
			} `json:"nearest_certificate"`
		}
		Attention []struct {
			Kind     string
			Pool     string
			Severity string
			Since    string
			Facts    map[string]any
		}
	}
	if err := json.Unmarshal(got.Body.Bytes(), &body); err != nil || body.GeneratedAt == "" || len(body.Pools) != 2 {
		t.Fatalf("%v %s", err, got.Body)
	}
	if len(body.Pools[0].TestBackends) != 1 || body.Pools[0].TestBackends[0] != "standin" || body.Pools[1].TestBackends != nil {
		t.Fatalf("test backends: %+v", body.Pools)
	}
	if c := body.Pools[0].Certificate; c == nil || c.File != "gateway.crt" || c.DaysLeft != 6 {
		t.Fatalf("nearest certificate: %+v", body.Pools[0])
	}
	var kinds []string
	for _, a := range body.Attention {
		kinds = append(kinds, a.Severity+" "+a.Kind+" "+a.Pool)
		if a.Facts == nil {
			t.Errorf("facts must be an object: %+v", a)
		}
	}
	want := []string{"action certificate_expiring ingress", "action keeper_down wan"} // 出站池 wan 在这份清单里没有 pki 目录
	if strings.Join(kinds, ",") != strings.Join(want, ",") {
		t.Fatalf("attention %v, want %v", kinds, want)
	}
	// 后端只给种类和事实，不给话：应答里没有中文。
	for _, r := range got.Body.String() {
		if r > 0x2e80 {
			t.Fatalf("the attention list must carry no prose: %s", got.Body)
		}
	}
}

func TestRolesListIsReadOnlyAndForEveryoneOnTheList(t *testing.T) {
	f := newFixture(t, nil)
	for _, sub := range []string{"owner", "viewer"} {
		got := f.do(req{path: "/v1/roles", token: f.token(sub)})
		if got.Code != 200 || got.Body.String() != `{"roles":[{"sub":"owner","role":"operator"},{"sub":"viewer","role":"viewer"}]}` {
			t.Fatalf("%s: %d %s", sub, got.Code, got.Body)
		}
		for _, secret := range []string{f.rolesTxt, f.dir, "operators", "viewers", ".json"} {
			if strings.Contains(got.Body.String(), secret) {
				t.Fatalf("the answer carries %q: %s", secret, got.Body)
			}
		}
	}
	// 不在名单上：403，读也不行。没有令牌：401。
	if got := f.do(req{path: "/v1/roles", token: f.token("stranger")}); got.Code != 403 {
		t.Fatalf("%d", got.Code)
	}
	if got := f.do(req{path: "/v1/roles"}); got.Code != 401 {
		t.Fatalf("%d", got.Code)
	}
	// 没有任何写：POST、DELETE 都是 405，名单文件没变。
	before, _ := os.ReadFile(f.rolesTxt)
	for _, method := range []string{"POST", "PUT", "DELETE", "PATCH"} {
		got := f.do(req{method: method, path: "/v1/roles", token: f.token("owner"), origin: str(origin), body: `{"operators":["x"],"viewers":[]}`})
		if got.Code != 405 || got.Header().Get("Allow") != "GET" {
			t.Errorf("%s: %d allow %q", method, got.Code, got.Header().Get("Allow"))
		}
	}
	if after, _ := os.ReadFile(f.rolesTxt); string(after) != string(before) {
		t.Fatal("the roles file changed")
	}
	// 名单改了，读到的跟着变。
	write(t, f.rolesTxt, `{"operators":["owner","second"],"viewers":[]}`)
	got := f.do(req{path: "/v1/roles", token: f.token("owner")})
	if got.Body.String() != `{"roles":[{"sub":"owner","role":"operator"},{"sub":"second","role":"operator"}]}` {
		t.Fatalf("%s", got.Body)
	}
	// 写了名字：在名单上的带着名字，不在的另列；写了名字的人还是进不来。
	write(t, f.rolesTxt, `{"operators":["owner"],"viewers":["viewer"],"names":{"owner":"甲","stranger":"以前的人"}}`)
	got = f.do(req{path: "/v1/roles", token: f.token("viewer")})
	if got.Body.String() != `{"roles":[{"sub":"owner","role":"operator","name":"甲"},{"sub":"viewer","role":"viewer"}],"former":[{"sub":"stranger","name":"以前的人"}]}` {
		t.Fatalf("%s", got.Body)
	}
	if got := f.do(req{path: "/v1/roles", token: f.token("stranger")}); got.Code != 403 {
		t.Fatalf("a name let somebody in: %d", got.Code)
	}
}

func TestChangesEventsMergeAConsoleWriteWithTheLimitersRow(t *testing.T) {
	f := newFixture(t, nil)
	f.limiter.reply = func(method, path string) (ports.Reply, error) {
		switch {
		case method == "POST" && path == "/v1/ops/blocks":
			return ports.Reply{Status: 200, Body: []byte(`{"block":{"id":"blk-7"},"in_effect":true,"persisted":true}`)}, nil
		case method == "GET" && strings.HasPrefix(path, "/v1/ops/changes"):
			return ports.Reply{Status: 200, Body: []byte(fmt.Sprintf(`{"records":[{"time":%q,"operation":"add_block","by":"owner","reason":"abuse","before":null,`+
				`"after":{"id":"blk-7","kind":"subject","value":"caller-1"},"persisted":true}]}`, fixedNow.Add(-time.Second).Format(time.RFC3339Nano)))}, nil
		}
		return ports.Reply{Status: 200, Body: []byte(`{}`)}, nil
	}
	if got := f.do(req{method: "POST", path: "/v1/blocks", body: writes[0].body, token: f.token("owner"), origin: str(origin)}); got.Code != 200 {
		t.Fatalf("%d %s", got.Code, got.Body)
	}
	// 查看者调写口：403，没有审计行，所以也没有事件。
	if got := f.do(req{method: "POST", path: "/v1/blocks", body: writes[0].body, token: f.token("viewer"), origin: str(origin)}); got.Code != 403 {
		t.Fatalf("%d", got.Code)
	}
	got := f.do(req{path: "/v1/changes", token: f.token("viewer")})
	var out struct {
		Records []map[string]any
		Events  []struct {
			Sub        string
			Role       string
			Pool       string
			Operation  string
			Result     string
			ViaConsole bool `json:"via_console"`
			After      map[string]any
			Console    map[string]any `json:"console_record"`
			Limiter    map[string]any `json:"limiter_record"`
		}
	}
	if err := json.Unmarshal(got.Body.Bytes(), &out); err != nil || len(out.Records) != 2 || len(out.Events) != 1 {
		t.Fatalf("%v records %d events %d: %s", err, len(out.Records), len(out.Events), got.Body)
	}
	ev := out.Events[0]
	if ev.Sub != "owner" || ev.Role != "operator" || ev.Pool != "ingress" || ev.Operation != "block.add" || ev.Result != "ok" || !ev.ViaConsole ||
		ev.After["id"] != "blk-7" || ev.Console["ref"] != "blk-7" || ev.Limiter["operation"] != "add_block" {
		t.Fatalf("%+v", ev)
	}
}

// ---- GET /v1/stats ----

type fakeStats struct {
	mu    sync.Mutex
	reads []string
}

func (f *fakeStats) HistogramEdgesMS() []int64 {
	return []int64{1, 2, 5, 10, 20, 50, 100, 200, 500, 1000, 2000, 5000, 10000}
}
func (f *fakeStats) Alive(string) (domain.AliveInfo, error) {
	return domain.AliveInfo{Present: true, At: fixedNow}, nil
}
func (f *fakeStats) Read(_ context.Context, p domain.Pool, from, to time.Time) (domain.PoolStats, error) {
	f.mu.Lock()
	f.reads = append(f.reads, p.Name+" "+from.Format(time.RFC3339)+" "+to.Format(time.RFC3339))
	f.mu.Unlock()
	return domain.PoolStats{Pool: p, Alive: domain.AliveInfo{Present: true, At: fixedNow}}, nil
}

func TestStatsIsReadableByViewersAndBounded(t *testing.T) {
	stats := &fakeStats{}
	f := newFixtureWith(t, nil, stats)
	for _, sub := range []string{"viewer", "owner"} {
		got := f.do(req{path: "/v1/stats?pool=ingress", token: f.token(sub)})
		if got.Code != 200 {
			t.Fatalf("%s: %d %s", sub, got.Code, got.Body)
		}
	}
	var out map[string]any
	got := f.do(req{path: "/v1/stats", token: f.token("viewer")})
	if err := json.Unmarshal(got.Body.Bytes(), &out); err != nil || out["pool"] != nil || len(out["pools"].([]any)) != 2 || out["series"] == nil || out["backends"] == nil {
		t.Fatalf("%v %s", err, got.Body)
	}
	since := func(d time.Duration) string { return fixedNow.Add(-d).Format(time.RFC3339) }
	cases := map[string]int{
		"/v1/stats": 200,
		"/v1/stats?pool=ingress&since=" + since(7*24*time.Hour):                             200,
		"/v1/stats?pool=ingress&since=" + since(8*24*time.Hour):                             400,
		"/v1/stats?pool=ingress&since=yesterday":                                            400,
		"/v1/stats?pool=ingress&callers=51":                                                 400,
		"/v1/stats?pool=ingress&callers=abc":                                                400,
		"/v1/stats?pool=ingress&callers=50":                                                 200,
		"/v1/stats?pool=ingress&caller_trend=true":                                          200,
		"/v1/stats?pool=ingress&caller_trend=yes":                                           400,
		"/v1/stats?pool=ingress&routes=true":                                                200,
		"/v1/stats?pool=ingress&routes=1":                                                   400,
		"/v1/stats?pool=nope":                                                               404,
		"/v1/stats?pool=ingress&since=" + since(time.Hour) + "&until=" + since(2*time.Hour): 400,
	}
	for path, want := range cases {
		before := len(stats.reads)
		if got := f.do(req{path: path, token: f.token("viewer")}); got.Code != want {
			t.Errorf("%s: %d %s", path, got.Code, got.Body)
		} else if want != 200 && len(stats.reads) != before {
			t.Errorf("%s: files were read for a refused query", path)
		}
	}
	if got := f.do(req{path: "/v1/stats"}); got.Code != 401 {
		t.Errorf("no token: %d", got.Code)
	}
	if got := f.do(req{method: http.MethodPost, path: "/v1/stats", body: "{}", token: f.token("owner"), origin: str(origin)}); got.Code != 405 {
		t.Errorf("post: %d", got.Code)
	}
	// 没有配流量读口的控制台：404
	plain := newFixture(t, nil)
	if got := plain.do(req{path: "/v1/stats", token: plain.token("viewer")}); got.Code != 404 {
		t.Errorf("without a stats port: %d", got.Code)
	}
}
