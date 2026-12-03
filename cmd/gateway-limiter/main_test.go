package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/platform/workloadtls/tlstest"
)

const (
	gatewayID  = "spiffe://idp.test/ingress/agentgateway"
	consoleID  = "spiffe://idp.xyz/ops-console"
	otherID    = "spiffe://idp.test/apps/parcel-service"
	serverName = "limiter.ingress.test"
)

// 起始值的形状：每个后端的每个调用方每秒 10 个、突发 20；每个后端合计每秒 100 个。
// 测试里把数字换小，免得等时钟。
const limitsJSON = `{"version":"v1","rules":[
  {"id":"per-caller","key_dimensions":["backend","subject"],"max_requests":3,"window_seconds":3600},
  {"id":"per-backend","key_dimensions":["backend"],"max_requests":5,"window_seconds":3600}
]}`

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type harness struct {
	t      *testing.T
	ca     *tlstest.CA
	server tlstest.Leaf
	peers  map[string]tlstest.Leaf
	limits string
	blocks string
	// changes 是改动记录；adminURL 是管理接口的监听。
	changes  string
	logs     *lockedBuffer
	url      string
	adminURL string
	// extra 追加在必需参数之后。
	extra []string
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	ca := tlstest.NewCA(t, "workload CA")
	rogue := tlstest.NewCA(t, "a CA outside the trust domain")
	h := &harness{
		t: t, ca: ca, logs: &lockedBuffer{},
		server: ca.Issue("server", []string{"spiffe://idp.test/ingress/limiter"}, serverName),
		peers: map[string]tlstest.Leaf{
			"gateway":       ca.Issue("gateway", []string{gatewayID}),
			"console":       ca.Issue("console", []string{consoleID}),
			"other":         ca.Issue("other", []string{otherID}),
			"anonymous":     ca.Issue("anonymous", nil),
			"two-names":     ca.Issue("two-names", []string{otherID, gatewayID}),
			"rogue-gateway": rogue.Issue("gateway", []string{gatewayID}),
		},
	}
	dir := t.TempDir()
	h.limits, h.blocks, h.changes = filepath.Join(dir, "limits.json"), filepath.Join(dir, "blocks.json"), filepath.Join(dir, "changes.jsonl")
	if err := os.WriteFile(h.limits, []byte(limitsJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.blocks, []byte(`{"entries":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return h
}

func (h *harness) args(listen string) []string {
	return append([]string{"--listen", listen, "--tls-cert", h.server.CertFile, "--tls-key", h.server.KeyFile,
		"--client-ca", h.ca.File(), "--gateway-identity", gatewayID, "--admin-listen", "127.0.0.1:0", "--admin-identity", consoleID,
		"--blocks", h.blocks, "--changes-log", h.changes, "--limits", h.limits}, h.extra...)
}

func (h *harness) start() *harness {
	h.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	addr, done := make(chan [2]net.Addr, 1), make(chan error, 1)
	go func() {
		done <- run(ctx, h.args("127.0.0.1:0"), h.logs, func(g, a net.Addr) { addr <- [2]net.Addr{g, a} })
	}()
	select {
	case a := <-addr:
		h.url, h.adminURL = "https://"+a[0].String(), "https://"+a[1].String()
	case err := <-done:
		cancel()
		h.t.Fatalf("服务没有启动：%v", err)
	case <-time.After(10 * time.Second):
		cancel()
		h.t.Fatal("服务没有在 10 秒内启动")
	}
	stop := sync.OnceValue(func() error { cancel(); return <-done })
	h.t.Cleanup(func() { _ = stop() })
	return h
}

type answer struct {
	status int
	header http.Header
	body   string
}

func (a answer) json(t *testing.T) map[string]any {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal([]byte(a.body), &decoded); err != nil {
		t.Fatalf("响应不是 JSON：%q", a.body)
	}
	return decoded
}

// ask 以 peer 的身份、用 method 调 path，带上 headers。peer 为空表示不出示客户端证书。
func (h *harness) ask(peer, method, path string, headers [][2]string) (answer, error) {
	h.t.Helper()
	return h.askAt(h.url, peer, method, path, headers, nil)
}

func (h *harness) askAt(base, peer, method, path string, headers [][2]string, body []byte) (answer, error) {
	h.t.Helper()
	var leaf *tlstest.Leaf
	if peer != "" {
		l, ok := h.peers[peer]
		if !ok {
			h.t.Fatalf("没有名为 %q 的证书", peer)
		}
		leaf = &l
	}
	transport := &http.Transport{TLSClientConfig: tlstest.ClientConfig(h.ca, serverName, leaf)}
	defer transport.CloseIdleConnections()
	request, err := http.NewRequest(method, base+path, bytes.NewReader(body))
	if err != nil {
		h.t.Fatal(err)
	}
	for _, kv := range headers {
		request.Header.Add(kv[0], kv[1])
	}
	response, err := (&http.Client{Transport: transport, Timeout: 5 * time.Second}).Do(request)
	if err != nil {
		return answer{}, err
	}
	defer response.Body.Close()
	raw, _ := io.ReadAll(response.Body)
	return answer{status: response.StatusCode, header: response.Header, body: string(raw)}, nil
}

func (h *harness) limit(subject string, extra ...[2]string) answer {
	h.t.Helper()
	headers := [][2]string{{"X-Idp-Backend", "shipment"}, {"X-Idp-Route-Id", "shipment-get"}, {"X-Idp-Verified-Tenant", "tenant-blue"}}
	if subject != "" {
		headers = append(headers, [2]string{"X-Idp-Verified-Subject", subject})
	}
	a, err := h.ask("gateway", http.MethodGet, "/v1/limit", append(headers, extra...))
	if err != nil {
		h.t.Fatal(err)
	}
	return a
}

// logLines 把日志里「ingress limit」那几行解成对象。
func (h *harness) logLines() []map[string]any {
	var out []map[string]any
	for _, line := range strings.Split(h.logs.String(), "\n") {
		if !strings.Contains(line, `"msg":"ingress limit`) {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			h.t.Fatalf("日志不是 JSON：%q", line)
		}
		out = append(out, m)
	}
	return out
}

func TestWithinAndOverTheLimits(t *testing.T) {
	h := newHarness(t).start()
	for i := 1; i <= 3; i++ {
		a := h.limit("client-a")
		body := a.json(t)
		if a.status != http.StatusOK || body["result"] != "ALLOW" || a.header.Get("X-Idp-Decision-Id") == "" || body["decision_id"] != a.header.Get("X-Idp-Decision-Id") {
			t.Fatalf("第 %d 次：%d %s %v", i, a.status, a.body, a.header)
		}
	}
	limited := h.limit("client-a")
	body := limited.json(t)
	retry, err := strconv.Atoi(limited.header.Get("Retry-After"))
	if limited.status != http.StatusTooManyRequests || err != nil || retry < 1 {
		t.Fatalf("429：%d retry=%q body=%s", limited.status, limited.header.Get("Retry-After"), limited.body)
	}
	if body["result"] != "DENY" || body["reason_code"] != "RATE_LIMITED" || limited.header.Get("X-Idp-Reason") != "RATE_LIMITED" ||
		limited.header.Get("X-Idp-Decision-Id") == "" || limited.header.Get("Content-Type") != "application/json" {
		t.Fatalf("429 的正文或头：%v %v", body, limited.header)
	}
	// 另一个调用方不受影响（它的桶是自己的），后端合计还剩 2 个。
	if a := h.limit("client-b"); a.status != http.StatusOK {
		t.Fatalf("client-b 被 client-a 拖累：%d %s", a.status, a.body)
	}
	if a := h.limit("client-c"); a.status != http.StatusOK {
		t.Fatalf("client-c：%d %s", a.status, a.body)
	}
	// 后端合计 5 个用完：client-d 自己没用过，也被总量拒绝。
	total := h.limit("client-d")
	if total.status != http.StatusTooManyRequests || total.json(t)["reason_code"] != "RATE_LIMITED" {
		t.Fatalf("总量：%d %s", total.status, total.body)
	}
	lines := h.logLines()
	last := lines[len(lines)-1]
	if last["refused_by"] != "per-backend" || last["subject"] != "client-d" || last["backend"] != "shipment" ||
		last["route_id"] != "shipment-get" || last["tenant"] != "tenant-blue" || last["reason"] != "RATE_LIMITED" || last["result"] != "DENY" {
		t.Fatalf("日志行：%v", last)
	}
}

func TestSubjectlessRequestsAreRefusedAndChargeNothing(t *testing.T) {
	h := newHarness(t).start()
	missingBackend := [][2]string{{"X-Idp-Verified-Subject", "client-a"}, {"X-Idp-Route-Id", "shipment-get"}}
	missingRoute := [][2]string{{"X-Idp-Verified-Subject", "client-a"}, {"X-Idp-Backend", "shipment"}}
	cases := map[string]answer{
		"没有主体头": h.limit(""),
		"空主体":   h.limit("", [2]string{"X-Idp-Verified-Subject", ""}),
		"主体形状错": h.limit("not a subject"),
		"主体重复":  h.limit("client-a", [2]string{"X-Idp-Verified-Subject", "client-b"}),
		"后端形状错": h.limit("client-a", [2]string{"X-Idp-Backend", "Other"}),
	}
	for name, headers := range map[string][][2]string{"没有后端头": missingBackend, "没有路由头": missingRoute} {
		a, err := h.ask("gateway", http.MethodGet, "/v1/limit", headers)
		if err != nil {
			t.Fatal(err)
		}
		cases[name] = a
	}
	for name, a := range cases {
		if a.status != http.StatusForbidden || a.json(t)["reason_code"] != "UNAUTHENTICATED" || a.header.Get("X-Idp-Decision-Id") == "" || a.header.Get("Retry-After") != "" {
			t.Errorf("%s：%d %s", name, a.status, a.body)
		}
	}
	// 一个都没扣：client-a 仍有完整的 3 个。
	for i := 1; i <= 3; i++ {
		if a := h.limit("client-a"); a.status != http.StatusOK {
			t.Fatalf("第 %d 次：%d %s", i, a.status, a.body)
		}
	}
	for _, line := range h.logLines() {
		if line["reason"] == "UNAUTHENTICATED" && line["refused_by"] != nil {
			t.Fatalf("UNAUTHENTICATED 不该带 refused_by：%v", line)
		}
	}
}

func TestOnlyTheGatewayIdentityIsServed(t *testing.T) {
	h := newHarness(t).start()
	headers := [][2]string{{"X-Idp-Verified-Subject", "client-a"}, {"X-Idp-Backend", "shipment"}, {"X-Idp-Route-Id", "shipment-get"}}
	for _, peer := range []string{"other", "anonymous"} {
		a, err := h.ask(peer, http.MethodGet, "/v1/limit", headers)
		if err != nil || a.status != http.StatusUnauthorized || a.json(t)["reason_code"] != "GATEWAY_WORKLOAD_UNAUTHENTICATED" {
			t.Errorf("%s：%v %d %s", peer, err, a.status, a.body)
		}
	}
	// 没有客户端证书、或证书不是信任域签的：握手就失败。
	for _, peer := range []string{"", "rogue-gateway"} {
		if a, err := h.ask(peer, http.MethodGet, "/v1/limit", headers); err == nil {
			t.Errorf("%q：握手竟然成功了：%d", peer, a.status)
		}
	}
	// 一个证书带两个身份，其中一个是网关的：PeerIdentity 不挑，认不出就按没有身份处理。
	if a, err := h.ask("two-names", http.MethodGet, "/v1/limit", headers); err != nil || a.status != http.StatusUnauthorized {
		t.Errorf("two-names：%v %d", err, a.status)
	}
	// 被拒绝的调用方没有扣额度。
	for i := 1; i <= 3; i++ {
		if a := h.limit("client-a"); a.status != http.StatusOK {
			t.Fatalf("第 %d 次：%d %s", i, a.status, a.body)
		}
	}
}

func TestOtherPathsAndMethods(t *testing.T) {
	h := newHarness(t).start()
	if a, err := h.ask("gateway", http.MethodGet, "/healthz", nil); err != nil || a.status != http.StatusOK {
		t.Fatalf("healthz：%v %d", err, a.status)
	}
	for _, path := range []string{"/", "/v1/limit/", "/v1/extauthz/check", "/v1/limit/x", "/metrics", "/admin/log"} {
		if a, err := h.ask("gateway", http.MethodGet, path, nil); err != nil || a.status != http.StatusNotFound {
			t.Errorf("%s：%v %d", path, err, a.status)
		}
	}
	// 网关用原请求的方法调这条路径，所以各种方法都要答。
	// 每个方法用自己的后端，免得撞上后端合计。
	for i, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch, http.MethodHead} {
		a, err := h.ask("gateway", method, "/v1/limit", [][2]string{{"X-Idp-Verified-Subject", "client-a"},
			{"X-Idp-Backend", "backend" + strconv.Itoa(i)}, {"X-Idp-Route-Id", "shipment-get"}})
		if err != nil || a.status != http.StatusOK {
			t.Errorf("%s：%v %d", method, err, a.status)
		}
	}
}

func TestLogLinesCarryOnlyTheDecisionFields(t *testing.T) {
	h := newHarness(t).start()
	h.limit("client-a", [2]string{"Authorization", "Bearer secret-token-value"}, [2]string{"X-Other", "leak-me"})
	h.limit("")
	h.limit("client-a", [2]string{"X-Idp-Backend", "Bad Backend"})
	if strings.Contains(h.logs.String(), "secret-token-value") || strings.Contains(h.logs.String(), "leak-me") || strings.Contains(h.logs.String(), "Bad Backend") {
		t.Fatalf("日志里有不该有的值：%s", h.logs)
	}
	allowed := map[string]bool{"time": true, "level": true, "msg": true, "decision_id": true, "status": true, "result": true,
		"reason": true, "refused_by": true, "backend": true, "route_id": true, "subject": true, "tenant": true}
	lines := h.logLines()
	if len(lines) != 3 {
		t.Fatalf("日志行数 %d：%s", len(lines), h.logs)
	}
	for _, line := range lines {
		for key := range line {
			if !allowed[key] {
				t.Errorf("日志里多出字段 %q：%v", key, line)
			}
		}
	}
}

func TestLimitsFileIsReplacedWhileRunning(t *testing.T) {
	h := newHarness(t).start()
	for i := 1; i <= 3; i++ {
		h.limit("client-a")
	}
	if a := h.limit("client-a"); a.status != http.StatusTooManyRequests {
		t.Fatalf("%d", a.status)
	}
	swap := func(content string) {
		tmp := h.limits + ".new"
		if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, h.limits); err != nil {
			t.Fatal(err)
		}
	}
	// 坏文件：沿用上一份，client-a 仍被限，日志里有错误。
	swap(`{"version":"v2","rules":[{"id":"x"}]}`)
	if a := h.limit("client-a"); a.status != http.StatusTooManyRequests {
		t.Fatalf("坏文件之后：%d", a.status)
	}
	if !strings.Contains(h.logs.String(), "did not load") {
		t.Fatalf("没有记错误：%s", h.logs)
	}
	// 好文件：新额度生效。
	swap(`{"version":"v3","rules":[{"id":"per-caller","key_dimensions":["backend","subject"],"max_requests":10,"window_seconds":3600}]}`)
	if a := h.limit("client-a"); a.status != http.StatusOK {
		t.Fatalf("换好文件之后：%d %s", a.status, a.body)
	}
}

func TestRefusesToStart(t *testing.T) {
	h := newHarness(t)
	dir := t.TempDir()
	write := func(name, content string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for name, path := range map[string]string{
		"文件不存在":   filepath.Join(dir, "missing.json"),
		"不是 JSON": write("bad.json", `{`),
		"不认识的字段":  write("unknown.json", `{"version":"v1","rules":[],"notes":"x"}`),
	} {
		args := h.args("127.0.0.1:0")
		args[len(args)-1] = path
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := run(ctx, args, io.Discard, nil)
		cancel()
		if err == nil || !strings.Contains(err.Error(), "limits") {
			t.Errorf("%s：%v", name, err)
		}
	}
	// 缺任何一个必需参数都不启动，--limits 与 mTLS 的三个参数都是。
	full := h.args("127.0.0.1:0")
	for i := 0; i < len(full); i += 2 {
		args := append(append([]string(nil), full[:i]...), full[i+2:]...)
		err := run(context.Background(), args, io.Discard, nil)
		if err == nil || !strings.Contains(err.Error(), full[i]) {
			t.Errorf("缺 %s：%v", full[i], err)
		}
	}
}
