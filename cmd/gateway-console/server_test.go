package main

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/opsconsole/domain/tokentest"
	"go.idp.xyz/idp-gateway/internal/platform/audit"
)

const (
	testOrigin   = "https://gw.example"
	testIssuer   = "https://gk.example"
	testAudience = "idp-ops-console"
)

// rig 是一个按真实装配（build）接起来的控制台，数据都在临时目录里。
type rig struct {
	handler http.Handler
	issuer  *tokentest.Issuer
	dir     string
	opts    options
}

func newRig(t *testing.T, pools string, mutate func(*options)) *rig {
	t.Helper()
	dir := t.TempDir()
	r := &rig{issuer: tokentest.New("k1"), dir: dir}
	must := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	r.opts = options{
		listen: defaultListen, basePath: "/ops", publicOrigin: testOrigin, timeout: 2 * time.Second,
		jwksFile: must("jwks.json", string(r.issuer.JWKS())), issuer: testIssuer, audience: testAudience,
		rolesFile:    must("roles.json", `{"operators":["owner"],"viewers":["viewer"]}`),
		poolsFile:    must("pools.json", strings.ReplaceAll(pools, "$DIR", dir)),
		consoleAudit: filepath.Join(dir, "console-audit.jsonl"),
	}
	if mutate != nil {
		mutate(&r.opts)
	}
	handler, err := build(r.opts, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	r.handler = handler
	return r
}

func (r *rig) token(sub string) string {
	return r.issuer.Sign(map[string]any{"iss": testIssuer, "aud": []string{testAudience}, "sub": sub, "exp": time.Now().Add(time.Hour).Unix()})
}

func (r *rig) do(method, path, token, body string) *httptest.ResponseRecorder {
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	request := httptest.NewRequest(method, path, reader)
	request.Host = "127.0.0.1"
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	if method == http.MethodPost {
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Origin", testOrigin)
	}
	response := httptest.NewRecorder()
	r.handler.ServeHTTP(response, request)
	return response
}

const egressPool = `[{"name":"wan","kind":"egress","log_root":"$DIR"}]`

func TestListenMustBeLoopback(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:19100", "[::1]:19100"} {
		if err := validateListen(addr); err != nil {
			t.Fatalf("%s: %v", addr, err)
		}
	}
	for _, addr := range []string{"0.0.0.0:19100", "10.1.2.3:19100", "localhost:19100", ":19100", "127.0.0.1", ""} {
		if err := validateListen(addr); err == nil {
			t.Fatalf("%s was accepted", addr)
		}
	}
	if code := run([]string{"--listen", "0.0.0.0:9"}, io.Discard, io.Discard); code != exitUsage {
		t.Fatalf("code %d", code)
	}
}

func TestFlagsAreValidated(t *testing.T) {
	base := []string{"--public-origin", testOrigin, "--jwks-file", "j", "--issuer", testIssuer, "--audience", testAudience,
		"--roles-file", "r", "--pools-file", "p", "--console-audit", "a"}
	if _, err := parse(base, io.Discard); err != nil {
		t.Fatal(err)
	}
	cases := map[string][]string{
		"no origin":             without(base, "--public-origin"),
		"origin with a path":    replace(base, "--public-origin", testOrigin+"/ops"),
		"origin trailing slash": replace(base, "--public-origin", testOrigin+"/"),
		"origin without scheme": replace(base, "--public-origin", "gw.example"),
		"no audience":           without(base, "--audience"),
		"base without slash":    append(append([]string{}, base...), "--base-path", "ops"),
		"base trailing slash":   append(append([]string{}, base...), "--base-path", "/ops/"),
		"base is root":          append(append([]string{}, base...), "--base-path", "/"),
		"half a client pair":    append(append([]string{}, base...), "--client-cert", "c"),
		"authz without name":    append(append([]string{}, base...), "--authz", "127.0.0.1:1"),
		"stray argument":        append(append([]string{}, base...), "extra"),
		"a plain http address":  append(append([]string{}, base...), "--api-base", "http://api.example"),
		"an address with query": append(append([]string{}, base...), "--fabric-url", "https://f.example/?a=1"),
		"half the docs flags":   append(append([]string{}, base...), "--docs-pool", "in", "--docs-source", "/s"),
		"a relative socket":     append(append([]string{}, base...), "--onboard-socket", "run/s"),
	}
	for name, args := range cases {
		if _, err := parse(args, io.Discard); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	all, err := parse(append(append([]string{}, base...), "--fabric-url", "https://f.example", "--docs-url", "https://api.example/docs/", "--api-base", "https://api.example",
		"--token-url", "https://gk.example/oauth2/token", "--docs-pool", "in", "--docs-source", "/s", "--docs-status", "/t", "--onboard-socket", "/run/s"), io.Discard)
	if err != nil || all.site.DocsURL != "https://api.example/docs/" || all.onboardSocket != "/run/s" {
		t.Errorf("the ADR-0044 flags: %v %+v", err, all.site)
	}
}

func TestEnvironmentLabelIsValidated(t *testing.T) {
	base := []string{"--public-origin", testOrigin, "--jwks-file", "j", "--issuer", testIssuer, "--audience", testAudience,
		"--roles-file", "r", "--pools-file", "p", "--console-audit", "a"}
	o, err := parse(base, io.Discard)
	if err != nil || o.envLabel != "" {
		t.Fatalf("no label: %q %v", o.envLabel, err)
	}
	for _, label := range []string{"sandbox", "沙箱环境", "沙箱环境 · gw", "prod-1 (eu)", "a/b:c_d.e", strings.Repeat("字", 32)} {
		o, err := parse(append(append([]string{}, base...), "--environment-label", label), io.Discard)
		if err != nil || o.envLabel != label {
			t.Errorf("%q: %q %v", label, o.envLabel, err)
		}
	}
	for name, label := range map[string]string{
		"too long":       strings.Repeat("字", 33),
		"angle bracket":  "<b>x</b>",
		"quote":          `a"b`,
		"ampersand":      "a&b",
		"newline":        "a\nb",
		"tab":            "a\tb",
		"control":        "a\x07b",
		"leading space":  " sandbox",
		"trailing space": "sandbox ",
		"emoji":          "sandbox 🚧",
		"only spaces":    "   ",
	} {
		if _, err := parse(append(append([]string{}, base...), "--environment-label", label), io.Discard); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func without(args []string, name string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		if args[i] == name {
			i++
			continue
		}
		out = append(out, args[i])
	}
	return out
}

func replace(args []string, name, value string) []string {
	out := without(args, name)
	return append(out, name, value)
}

func TestTwoHostHeadersAreRefusedBeforeTheHandler(t *testing.T) {
	var hits atomic.Int32
	r := newRig(t, egressPool, nil)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		hits.Add(1)
		r.handler.ServeHTTP(w, req)
	}))
	defer server.Close()
	conn, err := net.Dial("tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, err = io.WriteString(conn, "GET /ops/v1/me HTTP/1.1\r\nHost: 127.0.0.1\r\nHost: evil.example\r\nConnection: close\r\n\r\n")
	if err != nil {
		t.Fatal(err)
	}
	status, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(status, " 400 ") {
		t.Fatalf("status %q", status)
	}
	// 同样的两个 Host 头直接交给处理器（不经 net/http 的服务端）：控制台自己也拒绝。
	request := httptest.NewRequest(http.MethodGet, "/ops/v1/me", nil)
	request.Header["Host"] = []string{"127.0.0.1", "evil.example"}
	request.Header.Set("Authorization", "Bearer "+r.token("owner"))
	response := httptest.NewRecorder()
	r.handler.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("status %d", response.Code)
	}
}

func TestServingUnderTheBasePath(t *testing.T) {
	r := newRig(t, egressPool, func(o *options) {
		ui := filepath.Join(filepath.Dir(o.poolsFile), "ui")
		if err := os.MkdirAll(filepath.Join(ui, "assets"), 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(ui, "index.html"), []byte("<!doctype html><h1>控制台</h1>"), 0o644)
		_ = os.WriteFile(filepath.Join(ui, "assets", "app.js"), []byte("console.log(1)"), 0o644)
		o.ui = ui
	})
	tok := r.token("viewer")
	if got := r.do("GET", "/ops/v1/me", tok, ""); got.Code != 200 {
		t.Fatalf("%d %s", got.Code, got.Body)
	}
	// 不带前缀的路径、别的前缀：404，不是 API 也不是页面。
	for _, p := range []string{"/v1/me", "/opsx/v1/me", "/ops-v1/me", "/", "/index.html"} {
		if got := r.do("GET", p, tok, ""); got.Code != 404 {
			t.Errorf("%s: %d", p, got.Code)
		}
	}
	if got := r.do("GET", "/ops", "", ""); got.Code != http.StatusPermanentRedirect || got.Header().Get("Location") != "/ops/" {
		t.Fatalf("%d %q", got.Code, got.Header().Get("Location"))
	}
	page := r.do("GET", "/ops/", "", "")
	if page.Code != 200 || !strings.Contains(page.Body.String(), "控制台") {
		t.Fatalf("page %d %s", page.Code, page.Body)
	}
	if !strings.Contains(page.Header().Get("Content-Security-Policy"), "default-src 'self'") || !strings.Contains(page.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Fatalf("csp %q", page.Header().Get("Content-Security-Policy"))
	}
	if script := r.do("GET", "/ops/assets/app.js", "", ""); script.Code != 200 || script.Header().Get("Content-Type") != "text/javascript; charset=utf-8" {
		t.Fatalf("script %d %q", script.Code, script.Header().Get("Content-Type"))
	}
	// 页面是公开的静态文件（登录由代理在前面挡），没有数据；API 在没有令牌时是 401。
	if got := r.do("GET", "/ops/v1/overview", "", ""); got.Code != 401 {
		t.Fatalf("%d", got.Code)
	}
	for _, p := range []string{"/ops/../secret.html", "/ops/note.txt", "/ops/.hidden.html"} {
		if got := r.do("GET", p, "", ""); got.Code != 404 {
			t.Errorf("%s: %d", p, got.Code)
		}
	}
	// 安全头：API 应答不缓存、不许加载任何东西、不许被嵌入；每一类应答都有 nosniff 与 X-Frame-Options。
	api := r.do("GET", "/ops/v1/me", tok, "")
	for header, want := range map[string]string{"Cache-Control": "no-store", "X-Content-Type-Options": "nosniff", "X-Frame-Options": "DENY",
		"Content-Security-Policy": "default-src 'none'; frame-ancestors 'none'", "Content-Type": "application/json"} {
		if api.Header().Get(header) != want {
			t.Errorf("api %s = %q", header, api.Header().Get(header))
		}
	}
	for _, response := range []*httptest.ResponseRecorder{r.do("GET", "/ops/v1/me", "", ""), r.do("GET", "/nothing", "", ""), page} {
		if response.Header().Get("X-Content-Type-Options") != "nosniff" || response.Header().Get("X-Frame-Options") != "DENY" {
			t.Errorf("headers missing on %d", response.Code)
		}
	}
	if post := r.do("POST", "/ops/index.html", "", "{}"); post.Code != http.StatusMethodNotAllowed {
		t.Fatalf("post to a page: %d", post.Code)
	}
}

func TestUIFlagRejectsAMissingDirectory(t *testing.T) {
	args := []string{"--public-origin", testOrigin, "--jwks-file", "j", "--issuer", testIssuer, "--audience", testAudience,
		"--roles-file", "r", "--pools-file", "p", "--console-audit", "a", "--ui", filepath.Join(t.TempDir(), "missing")}
	if code := run(args, io.Discard, io.Discard); code != exitUsage {
		t.Fatalf("code %d", code)
	}
}

func TestRootStaysAnAPIWhenUIIsOmitted(t *testing.T) {
	r := newRig(t, egressPool, nil)
	if got := r.do("GET", "/ops/", "", ""); got.Code != 404 {
		t.Fatalf("status %d", got.Code)
	}
}

func TestBuildRefusesAnUnusableSetup(t *testing.T) {
	// 池清单里有入口池，却没给限流服务管理口的客户端证书。
	ingress := `[{"name":"in","kind":"ingress","limiter":{"admin_url":"https://127.0.0.1:1","server_name":"l"}}]`
	dir := t.TempDir()
	pools := filepath.Join(dir, "pools.json")
	_ = os.WriteFile(pools, []byte(ingress), 0o600)
	jwks := filepath.Join(dir, "jwks.json")
	_ = os.WriteFile(jwks, tokentest.New("k").JWKS(), 0o600)
	roles := filepath.Join(dir, "roles.json")
	_ = os.WriteFile(roles, []byte(`{"operators":[],"viewers":[]}`), 0o600)
	o := options{timeout: time.Second, jwksFile: jwks, rolesFile: roles, poolsFile: pools, consoleAudit: filepath.Join(dir, "a.jsonl")}
	if _, err := build(o, slog.New(slog.NewTextHandler(io.Discard, nil))); err == nil || !strings.Contains(err.Error(), "--client-cert") {
		t.Fatalf("%v", err)
	}
	o.jwksFile = filepath.Join(dir, "missing.json")
	if _, err := build(o, nil); err == nil {
		t.Fatal("a missing JWKS file must stop the start")
	}
}

func TestAuditReadHidesSecretDetailsAndLooseFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.jsonl")
	sink, err := audit.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	err = sink.Write(audit.Record{
		Timestamp: time.Now().UTC().Format(time.RFC3339Nano),
		Service:   "idp-gateway-authz",
		EventType: "egress_decision",
		TraceID:   "trace-1",
		Outcome:   "ALLOW",
		Detail:    map[string]string{"api_key": "super-secret", "carrier_status": "200"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}
	r := newRig(t, egressPool, func(o *options) { o.auditLog = path })
	tok := r.token("viewer")
	response := r.do("GET", "/ops/v1/audit?trace_id=trace-1", tok, "")
	if response.Code != http.StatusOK {
		t.Fatalf("status %d %s", response.Code, response.Body)
	}
	body := response.Body.String()
	if strings.Contains(body, "super-secret") || strings.Contains(body, "api_key") {
		t.Fatalf("secret survived: %s", body)
	}
	if !strings.Contains(body, "carrier_status") || !strings.Contains(body, "ALLOW") {
		t.Fatalf("body %s", body)
	}
	if other := r.do("GET", "/ops/v1/audit?outcome=DENY", tok, ""); other.Code != http.StatusOK || !strings.Contains(other.Body.String(), `"records":[]`) {
		t.Fatalf("filter %d %s", other.Code, other.Body)
	}
	if got := r.do("GET", "/ops/v1/audit", "", ""); got.Code != 401 {
		t.Fatalf("audit without a token: %d", got.Code)
	}
	loose := filepath.Join(dir, "loose.jsonl")
	if err := os.WriteFile(loose, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := newRig(t, egressPool, func(o *options) { o.auditLog = loose }); got != nil {
		g := got.do("GET", "/ops/v1/audit", got.token("viewer"), "")
		if g.Code != http.StatusForbidden || strings.Contains(g.Body.String(), loose) {
			t.Fatalf("loose %d %s", g.Code, g.Body)
		}
	}
	link := filepath.Join(dir, "link.jsonl")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	l := newRig(t, egressPool, func(o *options) { o.auditLog = link })
	if got := l.do("GET", "/ops/v1/audit", l.token("viewer"), ""); got.Code != http.StatusForbidden {
		t.Fatalf("symlink %d %s", got.Code, got.Body)
	}
	m := newRig(t, egressPool, func(o *options) { o.auditLog = filepath.Join(dir, "missing.jsonl") })
	if got := m.do("GET", "/ops/v1/audit", m.token("viewer"), ""); got.Code != http.StatusNotFound || strings.Contains(got.Body.String(), dir) {
		t.Fatalf("missing %d %s", got.Code, got.Body)
	}
	if got := newRig(t, egressPool, nil); got.do("GET", "/ops/v1/audit", got.token("viewer"), "").Code != http.StatusNotFound {
		t.Fatal("unset audit log must be 404")
	}
}

func TestRevokeUsesTheRevokerCertificateAndIsAudited(t *testing.T) {
	var hits atomic.Int32
	var sawBody, sawURI atomic.Value
	standin := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		hits.Add(1)
		body, _ := io.ReadAll(io.LimitReader(req.Body, 4096))
		sawBody.Store(string(body))
		if req.TLS != nil && len(req.TLS.PeerCertificates) == 1 && len(req.TLS.PeerCertificates[0].URIs) == 1 {
			sawURI.Store(req.TLS.PeerCertificates[0].URIs[0].String())
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"account_id":"acct-1","revoked":true,"changed":true,"revocation_epoch":4}`)
	})
	address, files := startRevoker(t, standin)
	pools := fmt.Sprintf(`[{"name":"wan","kind":"egress","log_root":"$DIR","authz":{"address":%q,"server_name":"authz.example"}}]`, address)
	r := newRig(t, pools, func(o *options) { o.cert, o.key, o.ca = files.cert, files.key, files.ca })
	owner := r.token("owner")
	if got := r.do("POST", "/ops/v1/revocations", owner, `{"account_id":"acct-1","revoked":true,"reason":"because","token":"nope"}`); got.Code != http.StatusBadRequest || hits.Load() != 0 {
		t.Fatalf("bad body %d hits %d %s", got.Code, hits.Load(), got.Body)
	}
	if got := r.do("POST", "/ops/v1/revocations", owner, `{"account_id":"acct-1","revoked":true}`); got.Code != http.StatusBadRequest || hits.Load() != 0 {
		t.Fatalf("no reason %d hits %d", got.Code, hits.Load())
	}
	ok := r.do("POST", "/ops/v1/revocations", owner, `{"account_id":"acct-1","revoked":true,"reason":"operator"}`)
	if ok.Code != http.StatusOK || hits.Load() != 1 {
		t.Fatalf("revoke %d hits %d %s", ok.Code, hits.Load(), ok.Body)
	}
	var report map[string]any
	if err := json.Unmarshal(ok.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report["outcome"] != "REVOKED" || report["account_id"] != "acct-1" {
		t.Fatalf("report %#v", report)
	}
	if sawBody.Load().(string) != `{"account_id":"acct-1","revoked":true,"reason":"operator"}` {
		t.Fatalf("upstream body %q", sawBody.Load())
	}
	if sawURI.Load().(string) != "spiffe://idp.test/console/revoker" {
		t.Fatalf("client uri %#v", sawURI.Load())
	}
	raw, _ := os.ReadFile(r.opts.consoleAudit)
	if !strings.Contains(string(raw), `"operation":"account.revoke"`) || !strings.Contains(string(raw), `"sub":"owner"`) || !strings.Contains(string(raw), `"ref":"REVOKED"`) {
		t.Fatalf("audit: %s", raw)
	}
	// 一个没有配置撤销者的出站池：404 原样透出，不当作成功。
	n := newRig(t, egressPool, nil)
	if got := n.do("POST", "/ops/v1/revocations", n.token("owner"), `{"account_id":"a","revoked":true,"reason":"r"}`); got.Code != http.StatusNotFound {
		t.Fatalf("%d %s", got.Code, got.Body)
	}
}

type pemFiles struct{ cert, key, ca string }

func startRevoker(t *testing.T, handler http.Handler) (string, pemFiles) {
	t.Helper()
	dir := t.TempDir()
	caKey, caCert, caPEM := mintCA(t)
	serverPEM, serverKey := mintLeaf(t, caKey, caCert, "authz.example", x509.ExtKeyUsageServerAuth, nil)
	identity, err := url.Parse("spiffe://idp.test/console/revoker")
	if err != nil {
		t.Fatal(err)
	}
	clientPEM, clientKey := mintLeaf(t, caKey, caCert, "revoker", x509.ExtKeyUsageClientAuth, identity)
	files := pemFiles{
		cert: filepath.Join(dir, "client.crt"),
		key:  filepath.Join(dir, "client.key"),
		ca:   filepath.Join(dir, "ca.crt"),
	}
	writeFile(t, files.cert, clientPEM)
	writeFile(t, files.key, clientKey)
	writeFile(t, files.ca, caPEM)
	certificate, err := tls.X509KeyPair(serverPEM, serverKey)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		t.Fatal("ca")
	}
	listener, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{certificate},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    pool,
	})
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	return listener.Addr().String(), files
}

func mintCA(t *testing.T) (*ecdsa.PrivateKey, *x509.Certificate, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: "console-ca"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return key, parsed, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func mintLeaf(t *testing.T, caKey *ecdsa.PrivateKey, caCert *x509.Certificate, name string, usage x509.ExtKeyUsage, identity *url.URL) (certPEM, keyPEM []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: name},
		NotBefore: caCert.NotBefore, NotAfter: caCert.NotAfter,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{usage},
	}
	if usage == x509.ExtKeyUsageServerAuth {
		template.DNSNames = []string{name}
	}
	if identity != nil {
		template.URIs = []*url.URL{identity}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, caCert, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
}

func writeFile(t *testing.T, path string, body []byte) {
	t.Helper()
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
}

// 不接代建程序，两个路径都没有、页面也不知道有这回事；接上了 /v1/me 才说有，看的人用不了。
func TestOnboardingExistsOnlyWhenTheSocketIsGiven(t *testing.T) {
	off := newRig(t, egressPool, nil)
	if got := off.do("GET", "/ops/v1/onboarding", off.token("owner"), ""); got.Code != http.StatusNotFound {
		t.Errorf("without the socket: %d", got.Code)
	}
	if got := off.do("POST", "/ops/v1/onboarding/clients", off.token("owner"), `{}`); got.Code != http.StatusNotFound {
		t.Errorf("without the socket: %d", got.Code)
	}
	if got := off.do("GET", "/ops/v1/me", off.token("owner"), ""); strings.Contains(got.Body.String(), "onboarding") {
		t.Errorf("without the socket: %s", got.Body)
	}
	on := newRig(t, egressPool, func(o *options) { o.onboardSocket = "/nonexistent/socket" })
	if got := on.do("GET", "/ops/v1/me", on.token("owner"), ""); !strings.Contains(got.Body.String(), `"onboarding":true`) {
		t.Errorf("with the socket: %s", got.Body)
	}
	for sub, want := range map[string]int{"viewer": http.StatusForbidden, "owner": http.StatusBadGateway} {
		if got := on.do("GET", "/ops/v1/onboarding", on.token(sub), ""); got.Code != want {
			t.Errorf("%s: %d %s", sub, got.Code, got.Body)
		}
	}
	if got := on.do("POST", "/ops/v1/onboarding/clients", on.token("viewer"), `{"pool":"wan","tenant":"t","name":"n","apps":["a"],"reason":"r"}`); got.Code != http.StatusForbidden {
		t.Errorf("a viewer: %d %s", got.Code, got.Body)
	}
}
