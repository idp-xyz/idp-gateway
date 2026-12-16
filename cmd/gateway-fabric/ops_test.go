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
	"strings"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/fabricpub/domain"
	"go.idp.xyz/idp-gateway/internal/platform/workloadtls/tlstest"
)

const (
	opsConsoleID = "spiffe://idp.xyz/ops-console"
	fabricCallID = "spiffe://idp.test/fabric/publisher"
)

// 运维口：另一个监听、另一张客户端 CA、另一个身份，只读一个路径。照 cmd/gateway-authz/ops_test.go 的做法。
// 起的是真的 run()：两个监听、真的状态目录，只有离线加载用的是一个什么也不做的脚本。

type fabricUnderTest struct {
	t          *testing.T
	ca, opsCA  *tlstest.CA
	main, ops  string
	body       []byte
	intentID   string
	peers      map[string]tlstest.Leaf
	stop       context.CancelFunc
	stateDir   string
	startError chan error
}

func bootFabric(t *testing.T, extra func(opsCA *tlstest.CA, ops string) []string) *fabricUnderTest {
	t.Helper()
	ca := tlstest.NewCA(t, "ca")
	opsCA := tlstest.NewCA(t, "ops console client CA")
	serverLeaf := ca.Issue("fabric", []string{"spiffe://idp.test/gateway-fabric"}, "fabric.idp.test")
	publisher := ca.Issue("publisher", []string{"spiffe://idp.test/gateway-control/publisher"})
	f := &fabricUnderTest{t: t, ca: ca, opsCA: opsCA, peers: map[string]tlstest.Leaf{
		"fabric":    ca.Issue("caller", []string{fabricCallID}),
		"ops":       opsCA.Issue("ops", []string{opsConsoleID}),
		"ops-other": opsCA.Issue("ops-other", []string{"spiffe://idp.xyz/someone-else"}),
		// 操作员身份由 Fabric 的 CA 签；Fabric 身份由操作员 CA 签：两边都不该过。
		"ops-from-fabric-ca": ca.Issue("ops-from-fabric-ca", []string{opsConsoleID}),
		"fabric-from-ops-ca": opsCA.Issue("fabric-from-ops-ca", []string{fabricCallID}),
	}}
	root := t.TempDir()
	f.stateDir = filepath.Join(root, "state")
	configDir, tlsDir := filepath.Join(root, "config"), filepath.Join(root, "tls")
	for _, dir := range []string{f.stateDir, configDir, tlsDir} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	script := filepath.Join(root, "agentgateway")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	sum, err := fileSHA256(script)
	if err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(root, "lock.json")
	if err := os.WriteFile(lock, []byte(`{"sha256":{"test":"`+sum+`"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "policy.json"), []byte(`{"version":"old"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	spec := "../../deploy/providers/wanbexpress/compile-spec.json"
	baseRaw, err := os.ReadFile(spec)
	if err != nil {
		t.Fatal(err)
	}
	base, err := domain.ParsePoolBase(baseRaw)
	if err != nil {
		t.Fatal(err)
	}
	bindingPath := filepath.Join(root, "bindings.json")
	if err := os.WriteFile(bindingPath, []byte(`{
	  "binding_id": "bind-wanbexpress", "provider_id": "wanbexpress", "environment": "TEST",
	  "auth_scheme": "API_KEY", "account_resolution": "GATEKEEPER_AUTHORIZED_ACCOUNT",
	  "gateway_workload_id": "spiffe://idp.test/egress/gateway",
	  "authorized_credential_ref": "gatekeeper:wanbexpress-test", "approval_ref": "APPROVAL-SANDBOX-001"
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	route := base.Routes[0]
	f.intentID = route.IntentID
	f.body, err = json.Marshal(map[string]any{
		"idempotency_key": "pub-wanbexpress-whoami-0001", "release_ref": "fabric-release:wanbexpress/0001", "target_id": "fabric-target:egress-test",
		"intent": map[string]any{
			"intent_id": route.IntentID, "gateway_pool": base.Pool.Name, "traffic_class": "EGRESS",
			"environment": base.Pool.Environment, "provider_id": base.Provider.ProviderID,
			"operation_id": route.OperationID, "logical_path": route.LogicalPath, "allowed_methods": []any{route.Method},
			"upstream_hostname": base.Provider.UpstreamHost, "upstream_port": base.Provider.UpstreamPort,
			"authz_profile": route.AuthzProfile, "approval_ref": route.ApprovalRef, "expected_generation": 0,
			"contract_ref": "consumer-api-wanbexpress-v1", "credential_binding_ref": base.Provider.CredentialBindingRef,
			"redirect_policy": "DENY", "upstream_tls": route.UpstreamTLS, "upstream_sni": base.Provider.UpstreamHost,
			"provider_account_strategy": "GATEKEEPER_DECISION_BINDING", "transport": "HTTP", "policy_bundle_ref": route.PolicyBundleRef,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	args := []string{
		"--listen", "127.0.0.1:0",
		"--tls-cert", serverLeaf.CertFile, "--tls-key", serverLeaf.KeyFile, "--client-ca", ca.File(), "--fabric-identity", fabricCallID,
		"--target-id", "fabric-target:egress-test", "--pool-base", spec, "--bindings", bindingPath,
		"--state-dir", f.stateDir, "--agentgateway", script, "--lock-file", lock, "--compile-tls-dir", tlsDir,
		"--config-dir", configDir, "--read-back", "127.0.0.1:9", "--read-back-name", "gateway.idp.test",
		"--publisher-cert", publisher.CertFile, "--publisher-key", publisher.KeyFile, "--publisher-ca", ca.File(),
		"--authz-policy-file", filepath.Join(root, "policy.json"), "--authz", "127.0.0.1:1", "--authz-name", "authz.idp.test",
		"--staging-binary", script, "--staging-lock-file", lock, "--staging-listen", "127.0.0.1:1",
	}
	// 运维口的地址要在启动参数里给，所以只能先挑一个空闲端口再让服务去绑：机器忙的时候别的进程会在中间拿走它（address already in use）。
	// 整个「挑、启动」重做几次，别的启动错误照旧当场失败。
	for attempt := 1; ; attempt++ {
		runArgs := args
		f.ops = ""
		if extra != nil {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			f.ops = listener.Addr().String()
			_ = listener.Close()
			runArgs = append(append([]string{}, args...), extra(opsCA, f.ops)...)
		}
		ctx, cancel := context.WithCancel(context.Background())
		addrCh := make(chan net.Addr, 1)
		startError := make(chan error, 1)
		go func() { startError <- run(ctx, runArgs, io.Discard, func(addr net.Addr) { addrCh <- addr }) }()
		select {
		case addr := <-addrCh:
			f.main, f.stop, f.startError = addr.String(), cancel, startError
			t.Cleanup(func() {
				cancel()
				select {
				case <-startError:
				case <-time.After(5 * time.Second):
					t.Error("the service did not stop")
				}
			})
			return f
		case err := <-startError:
			cancel()
			if extra != nil && attempt < 5 && strings.Contains(err.Error(), "address already in use") {
				continue
			}
			t.Fatalf("the service did not start (attempt %d): %v", attempt, err)
		case <-time.After(10 * time.Second):
			cancel()
			t.Fatal("the service did not start")
		}
	}
}

func (f *fabricUnderTest) call(addr, peer, method, path string, body []byte) (int, string, error) {
	var leaf *tlstest.Leaf
	if peer != "" {
		l, ok := f.peers[peer]
		if !ok {
			f.t.Fatalf("no certificate %q", peer)
		}
		leaf = &l
	}
	transport := &http.Transport{TLSClientConfig: tlstest.ClientConfig(f.ca, "fabric.idp.test", leaf)}
	defer transport.CloseIdleConnections()
	request, err := http.NewRequest(method, "https://"+addr+path, bytes.NewReader(body))
	if err != nil {
		f.t.Fatal(err)
	}
	response, err := (&http.Client{Transport: transport, Timeout: 10 * time.Second}).Do(request)
	if err != nil {
		return 0, "", err
	}
	defer response.Body.Close()
	raw, _ := io.ReadAll(response.Body)
	return response.StatusCode, string(raw), nil
}

func withOps(opsCA *tlstest.CA, ops string) []string {
	return []string{"--ops-listen", ops, "--ops-client-ca", opsCA.File(), "--ops-identity", opsConsoleID}
}

func TestFabricOpsPortReadsTheStatusAndNothingElse(t *testing.T) {
	f := bootFabric(t, withOps)
	// 没有收到过任何意图：照实说。
	status, body, err := f.call(f.ops, "ops", http.MethodGet, "/v1/ops/fabric-status", nil)
	var got map[string]any
	if err != nil || status != 200 || json.Unmarshal([]byte(body), &got) != nil || got["received"] != false || got["last_intent"] != nil ||
		got["target_id"] != "fabric-target:egress-test" || !strings.HasPrefix(got["pool"].(string), "egress-") {
		t.Fatalf("before anything was received: %d %s %v", status, body, err)
	}
	// Fabric 在主口交一条意图（这个套件里的离线加载什么都不做，意图会走到 REJECTED：它是收到过的）。
	if status, body, err := f.call(f.main, "fabric", http.MethodPost, "/v1/route-intents", f.body); err != nil || status != http.StatusAccepted {
		t.Fatalf("submit: %d %s %v", status, body, err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		_, body, _ = f.call(f.ops, "ops", http.MethodGet, "/v1/ops/fabric-status", nil)
		_ = json.Unmarshal([]byte(body), &got)
		if last, ok := got["last_intent"].(map[string]any); ok && last["terminal"] == true {
			if last["intent_id"] != f.intentID || last["state"] != "REJECTED" || last["release_ref"] != "fabric-release:wanbexpress/0001" {
				t.Fatalf("last intent: %s", body)
			}
			if _, err := time.Parse(time.RFC3339, last["received_at"].(string)); err != nil || got["received"] != true {
				t.Fatalf("received_at: %s", body)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the status never showed the intent: %s", body)
		}
		time.Sleep(20 * time.Millisecond)
	}
	// 别的路径 404；写方法 405。
	for _, path := range []string{"/v1/route-intents", "/v1/route-intents/" + f.intentID + "/status", "/", "/healthz"} {
		if status, body, err := f.call(f.ops, "ops", http.MethodGet, path, nil); err != nil || status != http.StatusNotFound {
			t.Errorf("%s on the ops port: %d %s %v", path, status, body, err)
		}
	}
	if status, _, err := f.call(f.ops, "ops", http.MethodPost, "/v1/ops/fabric-status", []byte("{}")); err != nil || status != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d %v", status, err)
	}
}

// 谁连得上这个口：只有运维控制台客户端 CA 签的、身份是给定那一个的证书。主口的身份检查一个字没动。
func TestFabricOpsPortTrustsOnlyTheOpsCAAndOnlyTheOpsIdentity(t *testing.T) {
	f := bootFabric(t, withOps)
	// 操作员 CA 签的别的身份：握手过了，应用层 401。
	// （Fabric 的身份由操作员 CA 签也一样：CA 对了、身份不对。）
	for _, peer := range []string{"ops-other", "fabric-from-ops-ca"} {
		if status, body, err := f.call(f.ops, peer, http.MethodGet, "/v1/ops/fabric-status", nil); err != nil || status != http.StatusUnauthorized || strings.Contains(body, "fabric-target") {
			t.Errorf("%s on the ops port: %d %s %v", peer, status, body, err)
		}
	}
	// Fabric 的身份（Fabric 的 CA 签的）、操作员身份由 Fabric 的 CA 签、没有证书：握手就不过，没有 HTTP 交换。
	for _, peer := range []string{"fabric", "ops-from-fabric-ca", ""} {
		if status, body, err := f.call(f.ops, peer, http.MethodGet, "/v1/ops/fabric-status", nil); err == nil {
			t.Errorf("certificate %q got an HTTP answer on the ops port: %d %s", peer, status, body)
		}
	}
	// 主口：操作员 CA 签的证书（不论身份）过不了握手；Fabric 的 CA 签的操作员身份是 401，状态路径在主口是 404。
	for _, peer := range []string{"ops", "ops-other", "fabric-from-ops-ca"} {
		if status, body, err := f.call(f.main, peer, http.MethodGet, "/v1/route-intents/x/status", nil); err == nil {
			t.Errorf("ops CA certificate %q got an HTTP answer on the main port: %d %s", peer, status, body)
		}
	}
	if status, _, err := f.call(f.main, "ops-from-fabric-ca", http.MethodGet, "/v1/route-intents/x/status", nil); err != nil || status != http.StatusUnauthorized {
		t.Errorf("the ops identity on the main port: %d %v", status, err)
	}
	if status, _, err := f.call(f.main, "fabric", http.MethodGet, "/v1/ops/fabric-status", nil); err != nil || status != http.StatusNotFound {
		t.Errorf("the status path on the main port: %d %v", status, err)
	}
	if status, _, err := f.call(f.main, "fabric", http.MethodGet, "/v1/route-intents/x/status", nil); err != nil || status != http.StatusNotFound {
		t.Errorf("Fabric on its own port (an unknown intent): %d %v", status, err)
	}
}

// 不给三个参数时没有这个口，主口一字不差。
func TestFabricWithoutOpsFlagsHasNoOpsPort(t *testing.T) {
	f := bootFabric(t, nil)
	if status, _, err := f.call(f.main, "fabric", http.MethodGet, "/v1/ops/fabric-status", nil); err != nil || status != http.StatusNotFound {
		t.Errorf("%d %v", status, err)
	}
}

func TestFabricOpsFlagsGoTogether(t *testing.T) {
	base := append(requiredArgs(t), "--staging-binary", "/bin/true", "--staging-lock-file", "lock.json")
	all := []string{"--ops-listen", "127.0.0.1:19999", "--ops-client-ca", "/x/ca.pem", "--ops-identity", opsConsoleID}
	if _, err := parse(append(append([]string{}, base...), all...), &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < len(all); i += 2 {
		var partial []string
		for j := 0; j < len(all); j += 2 {
			if j != i {
				partial = append(partial, all[j], all[j+1])
			}
		}
		if _, err := parse(append(append([]string{}, base...), partial...), &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "go together") {
			t.Errorf("without %s: %v", all[i], err)
		}
	}
	for name, change := range map[string][]string{
		"the Fabric identity":  {"--ops-identity", fabricCallID},
		"the main listen port": {"--ops-listen", "127.0.0.1:0"},
		"no host":              {"--ops-listen", ":9000"},
		"not a URI":            {"--ops-identity", "ops-console"},
	} {
		if _, err := parse(append(append(append([]string{}, base...), all...), change...), &bytes.Buffer{}); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if o, err := parse(append(append([]string{}, base...), "--ops-listen=", "--ops-client-ca=", "--ops-identity="), &bytes.Buffer{}); err != nil || o.ops.on() {
		t.Errorf("empty values: %v", err)
	}
}
