//go:build integration

package main

// 对着真的进程的集成测试：真的 gateway-limiter（管理口，控制台的客户端证书由测试 CA 签发）、
// 真的 gateway-logd（收 syslog 数据报）和真的 gateway-console 二进制。令牌是本地铸的 RS256 令牌加一份本地 JWKS：
// 本机的 Gatekeeper 栈要重建镜像、拉基础镜像，而且给控制台登记受众要改栈的配置，这里不碰。
//
//	go test -tags integration -run TestIntegration -v ./cmd/gateway-console/

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/opsconsole/domain/tokentest"
	"go.idp.xyz/idp-gateway/internal/platform/porttest"
)

type proc struct {
	cmd *exec.Cmd
	out *lockedBuffer
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *lockedBuffer) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

func startProc(t *testing.T, name string, args ...string) *proc {
	t.Helper()
	cmd := exec.Command(name, args...)
	out := &lockedBuffer{}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return &proc{cmd: cmd, out: out}
}

// freeTCP、freeUDP：留给子进程去绑的地址（internal/platform/porttest：临时端口范围之外、跨进程上锁）。
func freeTCP(t *testing.T) string { t.Helper(); return porttest.Address(t) }

func freeUDP(t *testing.T) string { t.Helper(); return porttest.UDPAddress(t) }

func waitFor(t *testing.T, what string, p *proc, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(25 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("%s: not ready; output:\n%s", what, p.out.String())
}

func goBuild(t *testing.T, dir, pkg string) string {
	t.Helper()
	bin := filepath.Join(dir, filepath.Base(pkg))
	cmd := exec.Command("go", "build", "-o", bin, pkg)
	cmd.Dir = "../.."
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build %s: %v\n%s", pkg, err, out)
	}
	return bin
}

func TestIntegration(t *testing.T) {
	dir := t.TempDir()
	bins := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bins, 0o755); err != nil {
		t.Fatal(err)
	}
	limiterBin := goBuild(t, bins, "./cmd/gateway-limiter")
	logdBin := goBuild(t, bins, "./cmd/gateway-logd")
	consoleBin := goBuild(t, bins, "./cmd/gateway-console")

	authzBin := goBuild(t, bins, "./cmd/gateway-authz")

	// 证书：池的 CA（签两个服务的服务端证书和网关的客户端证书），另一张「运维控制台客户端 CA」签控制台的客户端证书
	// （身份 spiffe://idp.xyz/ops-console）：两个服务的操作员口只信后一张。
	caKey, caCert, caPEM := mintCA(t)
	opsKey, opsCert, opsPEM := mintCA(t)
	pki := filepath.Join(dir, "pki")
	_ = os.MkdirAll(pki, 0o755)
	put := func(path string, body []byte, mode os.FileMode) {
		if err := os.WriteFile(path, body, mode); err != nil {
			t.Fatal(err)
		}
	}
	put(filepath.Join(pki, "ca.crt"), caPEM, 0o644)
	serverPEM, serverKey := mintLeaf(t, caKey, caCert, "limiter.test", x509.ExtKeyUsageServerAuth, nil)
	put(filepath.Join(pki, "limiter.crt"), serverPEM, 0o644)
	put(filepath.Join(pki, "limiter.key"), serverKey, 0o600)
	adminID, _ := url.Parse("spiffe://idp.xyz/ops-console")
	clientPEM, clientKey := mintLeaf(t, opsKey, opsCert, "ops-console", x509.ExtKeyUsageClientAuth, adminID)
	put(filepath.Join(dir, "console.crt"), clientPEM, 0o644)
	put(filepath.Join(dir, "console.key"), clientKey, 0o600)
	put(filepath.Join(pki, "ops-ca.crt"), opsPEM, 0o644)
	gatewayID, _ := url.Parse("spiffe://idp.test/egress/agentgateway")
	gwPEM, gwKey := mintLeaf(t, caKey, caCert, "gateway", x509.ExtKeyUsageClientAuth, gatewayID)
	put(filepath.Join(dir, "gateway.crt"), gwPEM, 0o644)
	put(filepath.Join(dir, "gateway.key"), gwKey, 0o600)
	ingressID, _ := url.Parse("spiffe://idp.xyz/gateway")
	inPEM, inKey := mintLeaf(t, caKey, caCert, "ingress-gateway", x509.ExtKeyUsageClientAuth, ingressID)
	put(filepath.Join(dir, "gateway-limiter-caller.crt"), inPEM, 0o644)
	put(filepath.Join(dir, "gateway-limiter-caller.key"), inKey, 0o600)

	// 限流服务。
	state := filepath.Join(dir, "limiter")
	_ = os.MkdirAll(state, 0o755)
	limits := filepath.Join(state, "limits.json")
	blocks := filepath.Join(state, "blocks.json")
	changes := filepath.Join(state, "changes.jsonl")
	put(limits, []byte(`{"version":"v1","rules":[{"id":"per-caller","key_dimensions":["backend","subject"],"max_requests":20,"window_seconds":2}]}`), 0o644)
	put(blocks, []byte(`{"entries":[]}`), 0o600)
	grants := filepath.Join(state, "grants.json")
	put(grants, []byte(`{"version":"0","entries":[]}`), 0o600)
	gwAddr, adminAddr := freeTCP(t), freeTCP(t)
	lim := startProc(t, limiterBin, "--listen", gwAddr, "--admin-listen", adminAddr,
		"--tls-cert", filepath.Join(pki, "limiter.crt"), "--tls-key", filepath.Join(pki, "limiter.key"), "--client-ca", filepath.Join(pki, "ca.crt"),
		"--admin-client-ca", filepath.Join(pki, "ops-ca.crt"), "--gateway-identity", "spiffe://idp.xyz/gateway", "--admin-identity", "spiffe://idp.xyz/ops-console",
		"--limits", limits, "--blocks", blocks, "--grants", grants, "--changes-log", changes)
	waitFor(t, "limiter", lim, func() bool {
		c, err := net.Dial("tcp", adminAddr)
		if err == nil {
			c.Close()
		}
		return err == nil
	})

	// 出站池的 gateway-authz：主监听只认池的 CA（网关），操作员口只认操作员 CA（控制台）。
	authzDir := filepath.Join(dir, "authz")
	_ = os.MkdirAll(authzDir, 0o755)
	authzServerPEM, authzServerKey := mintLeaf(t, caKey, caCert, "authz.test", x509.ExtKeyUsageServerAuth, nil)
	put(filepath.Join(pki, "authz.crt"), authzServerPEM, 0o644)
	put(filepath.Join(pki, "authz.key"), authzServerKey, 0o600)
	put(filepath.Join(authzDir, "policy.json"), []byte(`{"version":"p1","default_decision":"DENY","registered_operations":[{
		"route_id":"carrier-get","provider_id":"carrier","operation_id":"tracking.get","environment":"TEST","method":"GET","path_prefix":"/p/tracking",
		"credential_binding_ref":"gatekeeper:carrier-test","allowed_tenants":["t1"],"accounts_by_tenant":{"t1":["acct-1"]},"allowed_service_ids":["svc"]}]}`), 0o600)
	put(filepath.Join(authzDir, "credentials.json"), []byte(`{"gatekeeper:carrier-test/acct-1":"carrier-secret"}`), 0o600)
	put(filepath.Join(authzDir, "revocations.json"), []byte(`{"epoch":0,"revoked_accounts":{}}`), 0o600)
	authzAddr, authzOps := freeTCP(t), freeTCP(t)
	az := startProc(t, authzBin, "--listen", authzAddr, "--tls-cert", filepath.Join(pki, "authz.crt"), "--tls-key", filepath.Join(pki, "authz.key"),
		"--client-ca", filepath.Join(pki, "ca.crt"), "--policy", filepath.Join(authzDir, "policy.json"), "--credentials", filepath.Join(authzDir, "credentials.json"),
		"--gateway-identity", "spiffe://idp.test/egress/agentgateway", "--revocations", filepath.Join(authzDir, "revocations.json"),
		"--ops-listen", authzOps, "--ops-client-ca", filepath.Join(pki, "ops-ca.crt"), "--ops-identity", "spiffe://idp.xyz/ops-console")
	waitFor(t, "authz", az, func() bool {
		c, err := net.Dial("tcp", authzOps)
		if err == nil {
			c.Close()
		}
		return err == nil
	})
	// 网关问一次判定：与线上一样，出示池的 CA 签的网关证书，带可信上下文。
	gwCert, err := tls.LoadX509KeyPair(filepath.Join(dir, "gateway.crt"), filepath.Join(dir, "gateway.key"))
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(caCert)
	askAuthz := func() int {
		t.Helper()
		req, _ := http.NewRequest("GET", "https://"+authzAddr+"/v1/extauthz/check", nil)
		for k, v := range map[string]string{"x-idp-verified-subject": "svc", "x-idp-verified-tenant": "t1", "x-idp-verified-env": "TEST",
			"x-idp-route-id": "carrier-get", "x-idp-provider-id": "carrier", "x-idp-operation-id": "tracking.get", "x-idp-environment": "TEST",
			"x-idp-method": "GET", "x-idp-path": "/p/tracking/1"} {
			req.Header.Set(k, v)
		}
		resp, err := (&http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil,
			TLSClientConfig: &tls.Config{Certificates: []tls.Certificate{gwCert}, RootCAs: roots, ServerName: "authz.test"}}}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.StatusCode
	}

	// 日志收集程序。
	logRoot := filepath.Join(dir, "logs")
	udp := freeUDP(t)
	logd := startProc(t, logdBin, "serve", "--listen", udp, "--dir", logRoot, "--pools", "ingress", "--max-size", "1MiB")
	waitFor(t, "logd", logd, func() bool { return strings.Contains(logd.out.String(), "listening on") })

	// 看守的指标：一个替身，没有发布项（没有历史的池）。
	keeper := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		now := time.Now().Unix()
		fmt.Fprintf(w, "idp_gateway_pool_condition{condition=\"whole\"} 1\nidp_gateway_pool_reconcile_outcome{outcome=\"unchanged\"} 1\n"+
			"idp_gateway_pool_last_reconcile_timestamp_seconds %d\nidp_gateway_keeper_last_look_timestamp_seconds %d\n"+
			"idp_gateway_keeper_look_interval_seconds 10\nidp_gateway_keeper_last_look_failed 0\n", now, now)
	}))
	defer keeper.Close()

	// 控制台。
	issuer := tokentest.New("k1")
	put(filepath.Join(dir, "jwks.json"), issuer.JWKS(), 0o600)
	put(filepath.Join(dir, "roles.json"), []byte(`{"operators":["owner"],"viewers":["viewer"]}`), 0o600)
	pools := fmt.Sprintf(`[{"name":"ingress","kind":"ingress","keeper_metrics_url":%q,"pki_dir":%q,"log_root":%q,
		"limiter":{"admin_url":"https://%s","server_name":"limiter.test","ca":%q}},
		{"name":"wan","kind":"egress","keeper_metrics_url":%q,"pki_dir":%q,"log_root":%q,
		"authz":{"address":%q,"server_name":"authz.test","ca":%q}}]`,
		keeper.URL, pki, logRoot, adminAddr, filepath.Join(pki, "ca.crt"),
		keeper.URL, pki, logRoot, authzOps, filepath.Join(pki, "ca.crt"))
	put(filepath.Join(dir, "pools.json"), []byte(pools), 0o600)
	consoleAddr := freeTCP(t)
	const public = "https://gw.example"
	cons := startProc(t, consoleBin, "--listen", consoleAddr, "--public-origin", public, "--issuer", "https://gk.example", "--audience", "idp-ops-console",
		"--jwks-file", filepath.Join(dir, "jwks.json"), "--roles-file", filepath.Join(dir, "roles.json"), "--pools-file", filepath.Join(dir, "pools.json"),
		"--console-audit", filepath.Join(dir, "console-audit.jsonl"), "--client-cert", filepath.Join(dir, "console.crt"), "--client-key", filepath.Join(dir, "console.key"))
	waitFor(t, "console", cons, func() bool { return strings.Contains(cons.out.String(), "listening on") })

	token := func(sub string) string {
		return issuer.Sign(map[string]any{"iss": "https://gk.example", "aud": []string{"idp-ops-console"}, "sub": sub, "exp": time.Now().Add(time.Hour).Unix()})
	}
	api := func(method, path, tok, origin, body string) (int, map[string]any) {
		t.Helper()
		var rd io.Reader
		if body != "" {
			rd = strings.NewReader(body)
		}
		req, _ := http.NewRequest(method, "http://"+consoleAddr+"/ops"+path, rd)
		if tok != "" {
			req.Header.Set("X-Forwarded-Access-Token", tok)
		}
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/json")
			if origin != "" {
				req.Header.Set("Origin", origin)
			}
		}
		resp, err := (&http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil, TLSClientConfig: &tls.Config{}}}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		if m == nil {
			m = map[string]any{"raw": string(raw)}
		}
		return resp.StatusCode, m
	}
	changeCount := func() int {
		raw, _ := os.ReadFile(changes)
		return strings.Count(string(raw), "\n")
	}
	owner, viewer := token("owner"), token("viewer")

	if code, _ := api("GET", "/v1/overview", "", "", ""); code != 401 {
		t.Fatalf("no token: %d", code)
	}

	// 总览：限流服务连得上，没有发布项的池标成未知，证书到期天数读得出。
	code, ov := api("GET", "/v1/overview", viewer, "", "")
	if code != 200 {
		t.Fatalf("overview %d %v", code, ov)
	}
	pool := ov["pools"].([]any)[0].(map[string]any)
	if pool["name"] != "ingress" {
		t.Fatalf("pool order: %v", ov["pools"])
	}
	keeperStatus := pool["keeper"].(map[string]any)
	limSum := pool["limiter"].(map[string]any)
	certs := pool["certificates"].([]any)
	if keeperStatus["health"] != "healthy" || keeperStatus["release"] != nil || limSum["reachable"] != true || limSum["rules"] != float64(1) ||
		limSum["limits_version"] != "v1" || len(certs) < 2 || certs[0].(map[string]any)["days_left"].(float64) < 0 {
		t.Fatalf("overview: %v", pool)
	}

	// 请求查询：发几个 syslog 数据报给 logd，经控制台查出来，判定行合在网关行里。
	conn, err := net.Dial("udp", udp)
	if err != nil {
		t.Fatal(err)
	}
	send := func(tag, text string) {
		_, _ = conn.Write([]byte("<30>1 " + time.Now().Format(time.RFC3339) + " host " + tag + " 1 " + tag + " - " + text))
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	send("ingress.gateway-limiter", fmt.Sprintf(`{"time":%q,"level":"INFO","msg":"ingress limit","decision_id":"dec-1","status":429,"result":"DENY","reason":"RATE_LIMITED","backend":"orders","route_id":"r","subject":"alice","tenant":"t"}`, now))
	send("ingress.agentgateway", now+"\tinfo\trequest listener=l route=default/r-get http.method=GET http.status=429 http.path=\"/v1/items?marker=QMARK\" tenant_ref=\"t\" subject_ref=\"alice\" limit_decision_id=\"dec-1\"")
	send("ingress.agentgateway", now+"\tinfo\trequest listener=l route=default/r-get http.method=GET http.status=200 http.path=\"/v1/items\" tenant_ref=\"t\" subject_ref=\"bob\" limit_decision_id=\"dec-2\"")
	var reqs map[string]any
	waitFor(t, "requests visible", logd, func() bool {
		_, reqs = api("GET", "/v1/requests?pool=ingress&subject=alice", viewer, "", "")
		r, _ := reqs["requests"].([]any)
		if len(r) != 1 {
			return false
		}
		d, _ := r[0].(map[string]any)["decisions"].([]any)
		return len(d) == 1
	})
	row := reqs["requests"].([]any)[0].(map[string]any)
	gw := row["gateway"].(map[string]any)
	if gw["status"] != float64(429) || gw["path"] != "/v1/items" || row["decisions"].([]any)[0].(map[string]any)["reason"] != "RATE_LIMITED" {
		t.Fatalf("request row: %v", row)
	}
	if _, all := api("GET", "/v1/requests?pool=ingress", viewer, "", ""); len(all["requests"].([]any)) != 2 {
		t.Fatalf("all: %v", all)
	}
	if raw, _ := os.ReadFile(filepath.Join(logRoot, "ingress", time.Now().UTC().Format("2006-01-02")+".jsonl")); strings.Contains(string(raw), "QMARK") {
		t.Fatal("a query string reached the log file")
	}

	// 封禁：加、查、重复（409）、解。限流服务自己的封禁文件里是令牌里的 sub，不是请求里写的什么。
	before := changeCount()
	if code, got := api("POST", "/v1/blocks", viewer, public, `{"kind":"subject","value":"alice","reason":"abuse"}`); code != 403 {
		t.Fatalf("viewer block: %d %v", code, got)
	}
	if code, _ := api("POST", "/v1/blocks", owner, "https://evil.example", `{"kind":"subject","value":"alice","reason":"abuse"}`); code != 403 {
		t.Fatalf("bad origin: %d", code)
	}
	if code, _ := api("POST", "/v1/blocks", owner, public, `{"kind":"subject","value":"alice"}`); code != 400 {
		t.Fatalf("no reason: %d", code)
	}
	if changeCount() != before {
		t.Fatal("a refused request reached the limiter")
	}
	code, added := api("POST", "/v1/blocks", owner, public, `{"kind":"subject","value":"alice","reason":"abuse in ticket 12"}`)
	if code != 200 || added["in_effect"] != true {
		t.Fatalf("block: %d %v", code, added)
	}
	id := added["block"].(map[string]any)["id"].(string)
	if raw, _ := os.ReadFile(blocks); !strings.Contains(string(raw), `"value": "alice"`) && !strings.Contains(string(raw), `"value":"alice"`) || !strings.Contains(string(raw), `"by"`) || !strings.Contains(string(raw), "owner") {
		t.Fatalf("blocks.json: %s", raw)
	}
	if code, list := api("GET", "/v1/blocks", viewer, "", ""); code != 200 || len(list["blocks"].([]any)) != 1 {
		t.Fatalf("list: %d %v", code, list)
	}
	if code, _ := api("POST", "/v1/blocks", owner, public, `{"kind":"subject","value":"alice","reason":"again"}`); code != 409 {
		t.Fatalf("duplicate: %d", code)
	}
	if _, ov := api("GET", "/v1/overview", viewer, "", ""); ov["pools"].([]any)[0].(map[string]any)["limiter"].(map[string]any)["active_blocks"] != float64(1) {
		t.Fatalf("overview blocks: %v", ov)
	}
	if code, got := api("POST", "/v1/blocks/remove", owner, public, fmt.Sprintf(`{"id":%q,"reason":"resolved"}`, id)); code != 200 {
		t.Fatalf("unblock: %d %v", code, got)
	}
	if raw, _ := os.ReadFile(blocks); strings.Contains(string(raw), "alice") {
		t.Fatalf("blocks.json after unblock: %s", raw)
	}

	// 限额：upsert、旧版本 409、非法 422、remove。
	_, table := api("GET", "/v1/limits", viewer, "", "")
	version := table["version"].(string)
	rule := `{"id":"alice-orders","key_dimensions":["backend","subject"],"max_requests":50,"window_seconds":2,"match":{"subject":"alice","backend":"orders"}}`
	code, up := api("POST", "/v1/limits/upsert_rule", owner, public, fmt.Sprintf(`{"rule":%s,"expected_version":%q,"reason":"raise for alice"}`, rule, version))
	if code != 200 || up["previous_version"] != version {
		t.Fatalf("upsert: %d %v", code, up)
	}
	newVersion := up["version"].(string)
	if code, got := api("POST", "/v1/limits/upsert_rule", owner, public, fmt.Sprintf(`{"rule":%s,"expected_version":%q,"reason":"stale"}`, rule, version)); code != 409 || got["current_version"] != newVersion {
		t.Fatalf("stale version: %d %v", code, got)
	}
	bad := `{"id":"bad","key_dimensions":["backend"],"max_requests":1,"window_seconds":1,"replaces":["no-such-rule"],"match":{"subject":"x"}}`
	if code, got := api("POST", "/v1/limits/upsert_rule", owner, public, fmt.Sprintf(`{"rule":%s,"expected_version":%q,"reason":"invalid on purpose"}`, bad, newVersion)); code != 422 {
		t.Fatalf("invalid table: %d %v", code, got)
	}
	_, table = api("GET", "/v1/limits", viewer, "", "")
	if table["version"] != newVersion || len(table["rules"].([]any)) != 2 {
		t.Fatalf("table after refused change: %v", table)
	}
	if code, got := api("POST", "/v1/limits/remove_rule", owner, public, fmt.Sprintf(`{"id":"alice-orders","expected_version":%q,"reason":"back to default"}`, newVersion)); code != 200 {
		t.Fatalf("remove rule: %d %v", code, got)
	}
	_, table = api("GET", "/v1/limits", viewer, "", "")
	if len(table["rules"].([]any)) != 1 {
		t.Fatalf("rules after removal: %v", table["rules"])
	}

	// 改动记录：控制台的审计加限流服务的 changes.jsonl，新的在前，都有 owner。
	code, ch := api("GET", "/v1/changes?limit=100", viewer, "", "")
	records := ch["records"].([]any)
	if code != 200 || len(records) < 8 {
		t.Fatalf("changes: %d %v", code, ch)
	}
	sources := map[string]int{}
	for i, r := range records {
		m := r.(map[string]any)
		sources[m["source"].(string)]++
		if i > 0 && m["time"].(string) > records[i-1].(map[string]any)["time"].(string) {
			t.Fatalf("not newest first at %d", i)
		}
		if m["sub"] != "owner" && m["by"] != "owner" {
			t.Fatalf("record without the operator: %v", m)
		}
	}
	if sources["console"] != 7 || sources["limiter"] != 4 {
		t.Fatalf("sources %v: console audit has the 409/422 refusals too", sources)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "console-audit.jsonl"))
	if !strings.Contains(string(raw), `"result":"refused"`) || !strings.Contains(string(raw), `"ref":"version_conflict"`) {
		t.Fatalf("console audit: %s", raw)
	}

	// 限流服务的记录经它的管理接口读（池清单里没有改动记录文件的路径，控制台不读文件）；记录不缺、没有哪个池标成读不到。
	if code, ch := api("GET", "/v1/changes?source=limiter&limit=100", viewer, "", ""); code != 200 || len(ch["records"].([]any)) != 4 || ch["unavailable"] != nil {
		t.Fatalf("limiter changes through the API: %d %v", code, ch)
	}

	// 接口权限（ADR-0045）：设、改、删，下一个问到限流服务的请求就按它；修改记录把两边的行对成一条。
	limiterCert, err := tls.LoadX509KeyPair(filepath.Join(dir, "gateway-limiter-caller.crt"), filepath.Join(dir, "gateway-limiter-caller.key"))
	if err != nil {
		t.Fatal(err)
	}
	askLimiter := func(method, tenant, route string) string {
		t.Helper()
		req, _ := http.NewRequest(method, "https://"+gwAddr+"/v1/limit", nil)
		for k, v := range map[string]string{"X-Idp-Verified-Subject": "carol", "X-Idp-Verified-Tenant": tenant, "X-Idp-Backend": "orders", "X-Idp-Route-Id": route} {
			req.Header.Set(k, v)
		}
		resp, err := (&http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil,
			TLSClientConfig: &tls.Config{Certificates: []tls.Certificate{limiterCert}, RootCAs: roots, ServerName: "limiter.test"}}}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		return fmt.Sprint(resp.StatusCode, resp.Header.Get("X-Idp-Reason"))
	}
	if got := askLimiter("POST", "acme", "orders-list"); got != "200" {
		t.Fatalf("with nobody restricted: %s", got)
	}
	grant := func(version string) string {
		return fmt.Sprintf(`{"kind":"tenant","value":"acme","backend":"orders","routes":{"orders-list":["GET"]},"expected_version":%q,"reason":"reads only"}`, version)
	}
	if code, _ := api("POST", "/v1/grants/set", viewer, public, grant("0")); code != 403 {
		t.Fatalf("viewer grant: %d", code)
	}
	if code, got := api("POST", "/v1/grants/set", owner, public, grant("0")); code != 200 || got["version"] != "1" {
		t.Fatalf("set grant: %d %v", code, got)
	}
	for call, want := range map[[3]string]string{
		{"POST", "acme", "orders-list"}: "403 ROUTE_NOT_ALLOWED", {"GET", "acme", "orders-item"}: "403 ROUTE_NOT_ALLOWED",
		{"GET", "acme", "orders-list"}: "200", {"POST", "other", "orders-list"}: "200",
	} {
		if got := strings.TrimSpace(strings.Replace(askLimiter(call[0], call[1], call[2]), "403", "403 ", 1)); got != want {
			t.Errorf("%v: %q, want %q", call, got, want)
		}
	}
	if code, got := api("POST", "/v1/grants/set", owner, public, grant("0")); code != 409 || got["current_version"] != "1" {
		t.Fatalf("stale grant version: %d %v", code, got)
	}
	if code, got := api("GET", "/v1/grants", viewer, "", ""); code != 200 || got["version"] != "1" || len(got["entries"].([]any)) != 1 {
		t.Fatalf("grants: %d %v", code, got)
	}
	if code, got := api("POST", "/v1/grants/remove", owner, public, `{"kind":"tenant","value":"acme","backend":"orders","expected_version":"1","reason":"open again"}`); code != 200 {
		t.Fatalf("remove grant: %d %v", code, got)
	}
	if got := askLimiter("POST", "acme", "orders-list"); got != "200" {
		t.Fatalf("after the removal: %s", got)
	}
	_, ch = api("GET", "/v1/changes?limit=3", viewer, "", "")
	for i, want := range []struct{ op, result string }{{"grant.remove", "ok"}, {"grant.set", "refused"}, {"grant.set", "ok"}} {
		e := ch["events"].([]any)[i].(map[string]any)
		if e["operation"] != want.op || e["result"] != want.result || e["via_console"] != true || e["target"] != "tenant:acme@orders" ||
			(want.result == "ok") != (e["limiter_record"] != nil) {
			t.Errorf("event %d: %v", i, e)
		}
	}

	// 出站池：撤销、恢复、封禁、解封都经控制台到 gateway-authz 的操作员口，下一个请求就看得到。
	if got := askAuthz(); got != 200 {
		t.Fatalf("before any revocation: %d", got)
	}
	if code, got := api("POST", "/v1/revocations", viewer, public, `{"account_id":"acct-1","revoked":true,"reason":"leak"}`); code != 403 {
		t.Fatalf("viewer revoke: %d %v", code, got)
	}
	if code, got := api("POST", "/v1/revocations", owner, public, `{"account_id":"acct-1","revoked":true}`); code != 400 {
		t.Fatalf("revoke without a reason: %d %v", code, got)
	}
	if got := askAuthz(); got != 200 {
		t.Fatalf("refused writes changed the decision: %d", got)
	}
	code, rev := api("POST", "/v1/revocations", owner, public, `{"account_id":"acct-1","revoked":true,"reason":"key leaked, ticket 7"}`)
	if code != 200 || rev["outcome"] != "REVOKED" || rev["changed"] != true {
		t.Fatalf("revoke: %d %v", code, rev)
	}
	if got := askAuthz(); got != 403 {
		t.Fatalf("after revoke: %d", got)
	}
	code, table2 := api("GET", "/v1/revocations", viewer, "", "")
	rows, _ := table2["revoked_accounts"].([]any)
	if code != 200 || len(rows) != 1 || rows[0].(map[string]any)["revoked_by"] != "spiffe://idp.xyz/ops-console" || rows[0].(map[string]any)["reason"] != "key leaked, ticket 7" {
		t.Fatalf("revocation table: %d %v", code, table2)
	}
	if code, got := api("POST", "/v1/revocations", owner, public, `{"account_id":"acct-1","revoked":false,"reason":"rotated the key"}`); code != 200 || got["outcome"] != "LIFTED" {
		t.Fatalf("restore: %d %v", code, got)
	}
	if got := askAuthz(); got != 200 {
		t.Fatalf("after restore: %d", got)
	}
	if code, got := api("POST", "/v1/operation-bans", owner, public, `{"operation_id":"tracking.get","banned":true,"reason":"carrier incident"}`); code != 200 || got["outcome"] != "BANNED" {
		t.Fatalf("ban: %d %v", code, got)
	}
	if got := askAuthz(); got != 403 {
		t.Fatalf("after ban: %d", got)
	}
	code, bans := api("GET", "/v1/operation-bans", viewer, "", "")
	banned, _ := bans["banned_operations"].([]any)
	if code != 200 || len(banned) != 1 || banned[0].(map[string]any)["operation_id"] != "tracking.get" || banned[0].(map[string]any)["reason"] != "carrier incident" {
		t.Fatalf("ban list: %d %v", code, bans)
	}
	if code, got := api("POST", "/v1/operation-bans", owner, public, `{"operation_id":"tracking.get","banned":false,"reason":"carrier recovered"}`); code != 200 || got["outcome"] != "LIFTED" {
		t.Fatalf("unban: %d %v", code, got)
	}
	if got := askAuthz(); got != 200 {
		t.Fatalf("after unban: %d", got)
	}
	if code, bans := api("GET", "/v1/operation-bans", viewer, "", ""); code != 200 || len(bans["banned_operations"].([]any)) != 0 {
		t.Fatalf("ban list after unban: %d %v", code, bans)
	}
	// 控制台自己的审计也记了这四次出站的写（带操作者的 sub 与理由）。
	raw, _ = os.ReadFile(filepath.Join(dir, "console-audit.jsonl"))
	if !strings.Contains(string(raw), "key leaked, ticket 7") || !strings.Contains(string(raw), "carrier incident") {
		t.Fatalf("console audit lacks the egress writes: %s", raw)
	}
	_ = context.Background
}
