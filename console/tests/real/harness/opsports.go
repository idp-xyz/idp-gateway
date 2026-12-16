package main

// 池页的只读口（ADR-0032 工作包 5 的后端）：控制台经看守的操作员口读发布历史，经 Fabric 适配器的状态口读 Fabric 状态。
//
// 真的看守要一整个 docker 池，不在这里起。做法：用看守那一段读历史的代码（internal/gatewayconfig/adapters/opsapi，
// 与 gateway-control keep --ops-listen 挂的是同一个处理器），在架子里按同样的方式（运维控制台客户端 CA、只认
// spiffe://idp.xyz/ops-console）起一个 TLS 口，后面是一份用真的历史适配器写出来的历史目录：快照是仓库里真实的配置
// （对仓库里的编译规格用真的编译器编出来的）。入口池一份，万邦池一份。
// Fabric 的状态口用真的 gateway-fabric 二进制（--ops-listen），离线加载用一个什么也不做的脚本，所以交给它的意图会走到 REJECTED：
// 这是一次「收到过」。
//
// 控制口加：POST /fabric/submit（以 Fabric 的身份往 gateway-fabric 的主口交一条意图）、POST /ops-port（停掉一个口）、
// POST /probe（以指定的身份直接连一个口，看被拒的是不是真的被拒）。

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	fdomain "go.idp.xyz/idp-gateway/internal/fabricpub/domain"
	"go.idp.xyz/idp-gateway/internal/gatewayconfig/adapters/history"
	"go.idp.xyz/idp-gateway/internal/gatewayconfig/adapters/opsapi"
	gdomain "go.idp.xyz/idp-gateway/internal/gatewayconfig/domain"
	gports "go.idp.xyz/idp-gateway/internal/gatewayconfig/ports"
	"go.idp.xyz/idp-gateway/internal/platform/workloadtls"
	rdomain "go.idp.xyz/idp-gateway/internal/routecompile/domain"
)

const (
	opsConsoleIdentity = "spiffe://idp.xyz/ops-console"
	fabricIdentity     = "spiffe://idp.test/fabric/publisher"
)

type opsPorts struct {
	h *harness

	mu      sync.Mutex
	keepers map[string]*http.Server // 池名 -> 看守的操作员口（进程内，处理器与看守的是同一个）
	addrs   map[string]string       // 口的名字 -> 地址：keeper-ingress、keeper-wanbexpress、fabric、fabric-main
	fabric  *proc

	probes     map[string]*tls.Config // 身份名 -> 客户端配置
	fabricCall *tls.Config            // Fabric 往主口交意图用
	intent     []byte
}

func (o *opsPorts) stop() {
	if o == nil {
		return
	}
	o.mu.Lock()
	for _, s := range o.keepers {
		_ = s.Close()
	}
	o.mu.Unlock()
	o.fabric.stop()
}

func sha256File(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// compiled 用真的编译器把仓库里的编译规格编成网关配置，edit 先改一下规格。
func compiled(repo, rel string, edit func(map[string]any)) []byte {
	raw, err := os.ReadFile(filepath.Join(repo, rel))
	must(err)
	var spec map[string]any
	must(json.Unmarshal(raw, &spec))
	edit(spec)
	out, err := json.Marshal(spec)
	must(err)
	if rdomain.IngressDocument(out) {
		parsed, err := rdomain.ParseIngressSpec(out)
		must(err)
		art, err := rdomain.CompileIngress(parsed)
		must(err)
		return art.GatewayYAML
	}
	parsed, err := rdomain.ParseSpec(out)
	must(err)
	art, err := rdomain.Compile(parsed)
	must(err)
	return art.GatewayYAML
}

type seeded struct {
	content []byte
	command string
	note    string
	rolled  uint64
	outcome gdomain.ReleaseState
	reason  string
}

// seedHistory 用真的历史适配器写发布历史：一条发布一个快照，各自的步骤与时间。
// 返回最后一条生效的发布（编号、完整快照、生效时刻），看守的替身照它报告池里在跑的发布：真看守读的就是这份历史。
func seedHistory(dir, pool string, releases []seeded) gdomain.Release {
	var active gdomain.Release
	must(os.MkdirAll(dir, 0o700))
	h, err := history.New(dir, pool)
	must(err)
	at := time.Now().Add(-time.Duration(len(releases)+1) * 6 * time.Hour).UTC().Truncate(time.Second)
	for i, r := range releases {
		snapshot, err := gdomain.NewSnapshot(r.content)
		must(err)
		at = at.Add(6 * time.Hour)
		number, err := h.Begin(context.Background(), gdomain.ReleaseStart{
			Snapshot: snapshot, Expected: "expected-digest", Command: r.command, Note: r.note, RolledBackTo: r.rolled, At: at,
			By: gdomain.Initiator{Workload: "spiffe://idp.test/gateway-control/publisher", Account: "keeper (uid 1000)"},
		})
		must(err)
		if number != uint64(i+1) {
			panic(fmt.Sprintf("history gave number %d, want %d", number, i+1))
		}
		must(h.Advance(context.Background(), number, gdomain.ReleaseStep{State: gdomain.StateApplying, Name: gdomain.StepReplaceFile, At: at.Add(10 * time.Second)}))
		must(h.Advance(context.Background(), number, gdomain.ReleaseStep{State: r.outcome, Reason: r.reason, At: at.Add(time.Minute)}))
		if r.outcome == gdomain.StateActive {
			active = gdomain.Release{Number: number, Pool: pool, Snapshot: snapshot.ID(), Steps: []gdomain.ReleaseStep{{State: gdomain.StateActive, At: at.Add(time.Minute)}}}
		}
	}
	return active
}

// addOpsPorts 起两个看守的操作员口和 gateway-fabric，把它们写进池清单（keeper_ops、fabric_status），返回新的池清单。
func (h *harness) addOpsPorts(poolsJSON string) (string, error) {
	o := &opsPorts{h: h, keepers: map[string]*http.Server{}, addrs: map[string]string{}, probes: map[string]*tls.Config{}}
	h.opsp = o
	dir := filepath.Join(h.root, "opsports")
	must(os.MkdirAll(dir, 0o755))
	const valid = 400 * 24 * time.Hour

	// 证书：服务端证书由池的 CA 签；控制台的客户端证书是运维控制台客户端 CA 签的那一张（h.root/console.crt）。
	server := func(name string) (string, string) {
		c, k := h.ca.leaf(name, true, "", valid)
		return h.write("opsports/"+name+".crt", c, 0o644), h.write("opsports/"+name+".key", k, 0o600)
	}
	keeperCert, keeperKey := server("keeper.test")
	fabricCert, fabricKey := server("fabric.test")
	opsCAFile := h.write("opsports/ops-ca.crt", h.ops.pem, 0o644)
	poolCAFile := h.write("opsports/pool-ca.crt", h.ca.pem, 0o644)
	// 探测用的客户端：操作员 CA 签的控制台身份、操作员 CA 签的别的身份、池的 CA 签的同名身份、没有证书。
	probe := func(name string, signer *ca, identity string) {
		c, k := signer.leaf(name, false, identity, valid)
		cfg, err := clientTLS(h.ca.pem, c, k, "")
		must(err)
		o.probes[name] = cfg
	}
	probe("console", h.ops, opsConsoleIdentity)
	probe("other", h.ops, "spiffe://idp.xyz/someone-else")
	probe("pool-ca", h.ca, opsConsoleIdentity)

	// 看守的操作员口：每个池一个，处理器是看守挂的那一个。
	h.keepers["ingress"].release = seedHistory(filepath.Join(dir, "history-ingress"), "ingress", []seeded{
		{content: compiled(h.repo, "contracts/gateway/ingress-compile-spec.example.json", func(map[string]any) {}), command: "publish", outcome: gdomain.StateActive},
		{content: compiled(h.repo, "contracts/gateway/ingress-compile-spec.example.json", func(spec map[string]any) {
			routes := spec["routes"].([]any)
			spec["routes"] = routes[:len(routes)-1]
		}), command: "publish", note: "retire the items route", outcome: gdomain.StateActive},
	})
	const wanb = "deploy/providers/wanbexpress/compile-spec.json"
	h.keepers["wanbexpress"].release = seedHistory(filepath.Join(dir, "history-wanbexpress"), "wanbexpress", []seeded{
		{content: compiled(h.repo, wanb, func(map[string]any) {}), command: "publish", note: "gateway-fabric", outcome: gdomain.StateActive},
		{content: compiled(h.repo, wanb, func(spec map[string]any) {
			spec["routes"] = spec["routes"].([]any)[1:]
			spec["provider"].(map[string]any)["route_timeout"] = "5s"
		}), command: "publish", note: "gateway-fabric", outcome: gdomain.StateActive},
		{content: compiled(h.repo, wanb, func(spec map[string]any) {
			for _, r := range spec["routes"].([]any) {
				if r := r.(map[string]any); r["route_id"] == "wanbexpress-parcels-get" {
					r["logical_path"] = "/providers/wanbexpress/v1/parcels/lookup"
				}
			}
			spec["provider"].(map[string]any)["route_timeout"] = "7s"
		}), command: "publish", note: "gateway-fabric", outcome: gdomain.StateFailed, reason: "the gateway did not take it"},
		{content: compiled(h.repo, wanb, func(map[string]any) {}), command: "rollback", note: "back to 1", rolled: 1, outcome: gdomain.StateActive},
	})
	for _, pool := range []string{"ingress", "wanbexpress"} {
		addr, err := h.ports.tcp()
		if err != nil {
			return "", err
		}
		address := fmt.Sprintf("127.0.0.1:%d", addr)
		o.addrs["keeper-"+pool] = address
		if err := o.serveKeeper(pool, address, filepath.Join(dir, "history-"+pool), keeperCert, keeperKey, opsCAFile); err != nil {
			return "", err
		}
	}

	// gateway-fabric：真的二进制。
	mainPort, err := h.ports.tcp()
	if err != nil {
		return "", err
	}
	opsPort, err := h.ports.tcp()
	if err != nil {
		return "", err
	}
	o.addrs["fabric-main"], o.addrs["fabric"] = fmt.Sprintf("127.0.0.1:%d", mainPort), fmt.Sprintf("127.0.0.1:%d", opsPort)
	if err := o.startFabric(dir, fabricCert, fabricKey, opsCAFile, poolCAFile); err != nil {
		return "", err
	}

	var pools []map[string]any
	if err := json.Unmarshal([]byte(poolsJSON), &pools); err != nil {
		return "", err
	}
	target := func(address, name string) map[string]any {
		return map[string]any{"address": address, "server_name": name, "ca": poolCAFile}
	}
	for _, p := range pools {
		p["keeper_ops"] = target(o.addrs["keeper-"+p["name"].(string)], "keeper.test")
		if p["name"] == "wanbexpress" {
			p["fabric_status"] = target(o.addrs["fabric"], "fabric.test")
		}
	}
	out, err := json.Marshal(pools)
	return string(out), err
}

func (o *opsPorts) serveKeeper(pool, address, historyDir, cert, key, clientCA string) error {
	handler, err := opsapi.New(func() (gports.History, error) { return history.New(historyDir, pool) }, pool, opsConsoleIdentity)
	if err != nil {
		return err
	}
	// 回滚的写路径（rollback.go）：只有人发布的入口池打开，万邦池由 Fabric 发布，看守不开这个开关。
	if pool == "ingress" {
		roller, err := o.rollbackRoller(pool, historyDir)
		if err != nil {
			return err
		}
		handler.WithRollback(roller, 0, nil)
	}
	tlsConfig, err := workloadtls.ServerConfig(cert, key, clientCA)
	if err != nil {
		return err
	}
	server := &http.Server{Handler: handler, TLSConfig: tlsConfig, ReadHeaderTimeout: 5 * time.Second}
	ln, err := net.Listen("tcp", address)
	if err != nil {
		return err
	}
	go func() { _ = server.ServeTLS(ln, "", "") }()
	o.mu.Lock()
	o.keepers[pool] = server
	o.mu.Unlock()
	return nil
}

func (o *opsPorts) startFabric(dir, serverCert, serverKey, opsCAFile, poolCAFile string) error {
	h := o.h
	fabricCA := mintCA("fabric-ca", 2*24*time.Hour*365)
	fabricClientCert, fabricClientKey := fabricCA.leaf("caller", false, fabricIdentity, 400*24*time.Hour)
	var err error
	if o.fabricCall, err = clientTLS(h.ca.pem, fabricClientCert, fabricClientKey, "fabric.test"); err != nil {
		return err
	}
	fabricCAFile := h.write("opsports/fabric-ca.crt", fabricCA.pem, 0o644)
	publisherCert, publisherKey := h.ca.leaf("publisher", false, "spiffe://idp.test/gateway-control/publisher", 400*24*time.Hour)
	pubCert := h.write("opsports/publisher.crt", publisherCert, 0o644)
	pubKey := h.write("opsports/publisher.key", publisherKey, 0o600)
	for _, sub := range []string{"state", "config", "tls"} {
		must(os.MkdirAll(filepath.Join(dir, "fabric-"+sub), 0o700))
		must(os.Chmod(filepath.Join(dir, "fabric-"+sub), 0o700))
	}
	script := h.write("opsports/agentgateway", []byte("#!/bin/sh\nexit 0\n"), 0o755)
	sum, err := sha256File(script)
	if err != nil {
		return err
	}
	lock := h.write("opsports/lock.json", []byte(`{"sha256":{"test":"`+sum+`"}}`), 0o644)
	policy := h.write("opsports/policy.json", []byte(`{"version":"old"}`), 0o644)
	bindings := h.write("opsports/bindings.json", []byte(`{
	  "binding_id": "bind-wanbexpress", "provider_id": "wanbexpress", "environment": "TEST",
	  "auth_scheme": "API_KEY", "account_resolution": "GATEKEEPER_AUTHORIZED_ACCOUNT",
	  "gateway_workload_id": "spiffe://idp.test/egress/gateway",
	  "authorized_credential_ref": "gatekeeper:wanbexpress-test", "approval_ref": "APPROVAL-SANDBOX-001"
	}`), 0o644)
	spec := filepath.Join(h.repo, "deploy/providers/wanbexpress/compile-spec.json")
	baseRaw, err := os.ReadFile(spec)
	if err != nil {
		return err
	}
	base, err := fdomain.ParsePoolBase(baseRaw)
	if err != nil {
		return err
	}
	route := base.Routes[0]
	o.intent, err = json.Marshal(map[string]any{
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
		return err
	}
	o.fabric, err = startProc("fabric", filepath.Join(h.root, "fabric.log"), nil, h.bins["gateway-fabric"],
		"--listen", o.addrs["fabric-main"], "--tls-cert", serverCert, "--tls-key", serverKey, "--client-ca", fabricCAFile,
		"--fabric-identity", fabricIdentity,
		"--ops-listen", o.addrs["fabric"], "--ops-client-ca", opsCAFile, "--ops-identity", opsConsoleIdentity,
		"--target-id", "fabric-target:egress-test", "--pool-base", spec, "--bindings", bindings,
		"--state-dir", filepath.Join(dir, "fabric-state"), "--agentgateway", script, "--lock-file", lock,
		"--compile-tls-dir", filepath.Join(dir, "fabric-tls"), "--config-dir", filepath.Join(dir, "fabric-config"),
		"--read-back", "127.0.0.1:9", "--read-back-name", "gateway.idp.test",
		"--publisher-cert", pubCert, "--publisher-key", pubKey, "--publisher-ca", poolCAFile,
		"--authz-policy-file", policy, "--authz", "127.0.0.1:1", "--authz-name", "authz.idp.test",
		"--staging-binary", script, "--staging-lock-file", lock, "--staging-listen", "127.0.0.1:1")
	if err != nil {
		return err
	}
	return waitPort(o.fabric, o.addrs["fabric"])
}

// controls 把三个控制口挂上。
func (o *opsPorts) controls(mux *http.ServeMux, reply func(http.ResponseWriter, int, any), bad func(http.ResponseWriter, error), decode func(*http.Request, any) error) {
	mux.HandleFunc("/fabric/submit", func(w http.ResponseWriter, _ *http.Request) {
		client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil, TLSClientConfig: o.fabricCall, DisableKeepAlives: true}}
		resp, err := client.Post("https://"+o.addrs["fabric-main"]+"/v1/route-intents", "application/json", strings.NewReader(string(o.intent)))
		if err != nil {
			bad(w, err)
			return
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		reply(w, 200, map[string]any{"status": resp.StatusCode, "body": string(raw)})
	})
	mux.HandleFunc("/ops-port", func(w http.ResponseWriter, r *http.Request) {
		var b struct{ Name string }
		if err := decode(r, &b); err != nil {
			bad(w, err)
			return
		}
		switch {
		case strings.HasPrefix(b.Name, "keeper-"):
			o.mu.Lock()
			s := o.keepers[strings.TrimPrefix(b.Name, "keeper-")]
			o.mu.Unlock()
			if s == nil {
				bad(w, errors.New("no such port"))
				return
			}
			_ = s.Close()
		case b.Name == "fabric":
			o.fabric.stop()
		default:
			bad(w, errors.New("no such port"))
			return
		}
		reply(w, 200, map[string]string{"stopped": b.Name})
	})
	mux.HandleFunc("/probe", func(w http.ResponseWriter, r *http.Request) {
		var b struct{ Target, As, Path string }
		if err := decode(r, &b); err != nil {
			bad(w, err)
			return
		}
		addr, ok := o.addrs[b.Target]
		if !ok {
			bad(w, errors.New("no such port"))
			return
		}
		cfg := &tls.Config{}
		if b.As == "none" {
			cfg.RootCAs = o.probes["console"].RootCAs
		} else if c, ok := o.probes[b.As]; ok {
			cfg = c.Clone()
		} else {
			bad(w, errors.New("no such identity"))
			return
		}
		name := map[string]string{"keeper-ingress": "keeper.test", "keeper-wanbexpress": "keeper.test", "fabric": "fabric.test"}[b.Target]
		cfg.ServerName = name
		client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil, TLSClientConfig: cfg, DisableKeepAlives: true}}
		resp, err := client.Get("https://" + addr + b.Path)
		if err != nil {
			reply(w, 200, map[string]any{"error": "no http answer"})
			return
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		reply(w, 200, map[string]any{"status": resp.StatusCode, "body": string(raw)})
	})
}
