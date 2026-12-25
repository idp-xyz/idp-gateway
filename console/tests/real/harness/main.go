// Command harness 是控制台「对着真的进程」那一组浏览器测试的架子（ADR-0032 工作包 1 的「做出来了」）。
//
// 它现场构建并启动：真的 gateway-console（带 --ui console/dist）、gateway-limiter（带管理口）、gateway-logd、gateway-authz（带操作员口）；
// 证书、JWKS、令牌、名单文件、池清单、限额文件、出站登记表都现做在临时目录里；看守是一个只吐指标文本的替身（keeper.go：
// 文本由看守自己的导出器写出）；前面一个往每个请求里加令牌头的小代理（浏览器打开的是 --public-origin 那个来源）。
// 不用 docker，不访问外部域名；结束（SIGTERM、SIGINT）时停掉所有子进程并删掉临时目录。
//
//	harness --repo <仓库根> --public-port 19300 --control-port 19301
//
// 控制口（只在回环）：GET /ready、GET /info、GET /file?name=…、POST /keeper、POST /traffic、POST /logs、POST /console/restart、POST /cert、POST /callers（写调用方名单文件）。
// 只给测试用；控制台本身看不到它。
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"go.idp.xyz/idp-gateway/internal/opsconsole/domain/tokentest"
)

const (
	issuer   = "https://gk.example"
	audience = "idp-ops-console"
	// 角色名单：两个人。
	operatorSub = "op-alice"
	viewerSub   = "viewer-bob"
	envLabel    = "真进程·开发机"
)

type harness struct {
	repo, root  string
	ports       *portPool
	publicPort  int
	controlPort int
	public      string // http://127.0.0.1:<port>

	bins    map[string]string
	ca, ops *ca

	issuerKey *tokentest.Issuer
	tokens    map[string]string

	limiter, authz, logd, console *proc
	consoleAddr                   string
	limiterAddr, limiterAdmin     string
	authzAddr, authzOps           string
	logdAddr                      string
	otlpAddr, otlpToken           string // gateway-logd 的 OTLP 接收口（回环）与池共用的令牌（ADR-0033 工作包 4）
	keeperAddr                    string

	keepers map[string]*keeperPool
	syslog  *syslogSender
	caller  *caller

	mu          sync.Mutex
	consoleArgs []string

	// gateway-logd 可以被测试停掉、杀掉、再起：logdStopping 为真时它退出不算意外。
	logRoot      string
	logdArgs     []string
	logdStopping bool
	fatal        chan error
	// 池页的只读口：看守的操作员口与 gateway-fabric（opsports.go）
	opsp *opsPorts
}

func main() {
	repo := flag.String("repo", "", "仓库根")
	publicPort := flag.Int("public-port", 19300, "浏览器打开的来源的端口")
	controlPort := flag.Int("control-port", 19301, "控制口的端口")
	flag.Parse()
	if *repo == "" {
		fmt.Fprintln(os.Stderr, "harness: --repo is required")
		os.Exit(2)
	}
	h := &harness{repo: *repo, publicPort: *publicPort, controlPort: *controlPort, keepers: map[string]*keeperPool{}, fatal: make(chan error, 1)}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	code := 0
	if err := h.run(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "harness:", err)
		code = 1
	}
	h.cleanup()
	os.Exit(code)
}

func (h *harness) cleanup() {
	h.mu.Lock()
	h.logdStopping = true
	logd := h.logd
	h.mu.Unlock()
	for _, p := range []*proc{h.console, h.limiter, h.authz, logd} {
		p.stop()
	}
	h.opsp.stop()
	if h.root != "" {
		_ = os.RemoveAll(h.root)
	}
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}

func (h *harness) write(rel string, body []byte, mode os.FileMode) string {
	path := filepath.Join(h.root, rel)
	must(os.MkdirAll(filepath.Dir(path), 0o755))
	must(os.WriteFile(path, body, mode))
	return path
}

func (h *harness) run(ctx context.Context) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%v", r)
		}
	}()
	h.root, err = os.MkdirTemp("", "idp-console-real-")
	if err != nil {
		return err
	}
	h.ports = &portPool{next: 19300, hi: 19330, taken: map[int]bool{h.publicPort: true, h.controlPort: true}}
	h.public = fmt.Sprintf("http://127.0.0.1:%d", h.publicPort)

	// 构建（go 的构建缓存在，第二次很快）。
	h.bins = map[string]string{}
	binDir := filepath.Join(h.root, "bin")
	must(os.MkdirAll(binDir, 0o755))
	for _, pkg := range []string{"gateway-console", "gateway-limiter", "gateway-logd", "gateway-authz", "gateway-fabric"} {
		bin, err := goBuild(h.repo, binDir, "./cmd/"+pkg)
		if err != nil {
			return err
		}
		h.bins[pkg] = bin
	}
	uiDir := filepath.Join(h.repo, "console", "dist")
	if _, err := os.Stat(filepath.Join(uiDir, "index.html")); err != nil {
		return fmt.Errorf("console/dist is not built (npm run build): %w", err)
	}

	// 证书。两张 CA：池的 CA 签服务端证书与网关的客户端证书；运维控制台客户端 CA 签控制台那一张。
	const year = 24 * time.Hour * 365
	h.ca, h.ops = mintCA("pool-ca", 2*year), mintCA("ops-console-ca", 2*year)
	valid := 400 * 24 * time.Hour
	lim := func(rel string, server bool, name, identity string, a *ca) {
		c, k := a.leaf(name, server, identity, valid)
		h.write(rel+".crt", c, 0o644)
		h.write(rel+".key", k, 0o600)
	}
	h.write("pki/ingress/ca.crt", h.ca.pem, 0o644)
	h.write("pki/ingress/ops-ca.crt", h.ops.pem, 0o644)
	lim("pki/ingress/gateway-limiter", true, "limiter.test", "", h.ca)
	lim("pki/ingress/gateway", false, "gateway", "spiffe://idp.xyz/gateway", h.ca)
	h.write("pki/wanbexpress/ca.crt", h.ca.pem, 0o644)
	h.write("pki/wanbexpress/ops-ca.crt", h.ops.pem, 0o644)
	lim("pki/wanbexpress/gateway-authz", true, "authz.test", "", h.ca)
	lim("pki/wanbexpress/gateway", false, "gateway", "spiffe://idp.test/egress/agentgateway", h.ca)
	lim("console", false, "ops-console", "spiffe://idp.xyz/ops-console", h.ops)

	// 令牌：本地 JWKS，一个操作员一个查看者。
	h.issuerKey = tokentest.New("real-k1")
	h.write("jwks.json", h.issuerKey.JWKS(), 0o600)
	h.tokens = map[string]string{}
	for role, sub := range map[string]string{"operator": operatorSub, "viewer": viewerSub} {
		h.tokens[role] = h.issuerKey.Sign(map[string]any{"iss": issuer, "aud": []string{audience}, "sub": sub, "exp": time.Now().Add(8 * time.Hour).Unix()})
	}
	h.write("roles.json", []byte(fmt.Sprintf(`{"operators":[%q],"viewers":[%q],"names":{%q:"操作员甲","op-gone":"以前的同事"}}`, operatorSub, viewerSub, operatorSub)), 0o600)

	// 端口。
	pick := func(into *string, udp bool) error {
		var p int
		var err error
		if udp {
			p, err = h.ports.udp()
		} else {
			p, err = h.ports.tcp()
		}
		*into = fmt.Sprintf("127.0.0.1:%d", p)
		return err
	}
	for _, a := range []struct {
		into *string
		udp  bool
	}{{&h.consoleAddr, false}, {&h.limiterAddr, false}, {&h.limiterAdmin, false}, {&h.authzAddr, false}, {&h.authzOps, false}, {&h.logdAddr, true}, {&h.keeperAddr, false}} {
		if err := pick(a.into, a.udp); err != nil {
			return err
		}
	}

	// 日志收集程序。
	logRoot := filepath.Join(h.root, "logs")
	h.logRoot = logRoot
	// 计数的时间都缩短（存活标记每秒一次、每 2 秒落盘一轮、一分钟结束 2 秒后就定下来、每小时只留 8 个调用方），测试才等得起；
	// 线上的缺省是 5 秒、30 秒、6 分钟、200 个。
	otlpPort, err := h.ports.tcp()
	if err != nil {
		return err
	}
	h.otlpAddr, h.otlpToken = fmt.Sprintf("127.0.0.1:%d", otlpPort), "real-harness-otlp-token-0123456789"
	tokensFile := filepath.Join(h.root, "otlp-tokens")
	if err := os.WriteFile(tokensFile, []byte("ingress "+h.otlpToken+"\nwanbexpress "+h.otlpToken+"\n"), 0o400); err != nil {
		return err
	}
	h.logdArgs = []string{"serve", "--listen", h.logdAddr, "--otlp-listen", h.otlpAddr, "--otlp-tokens-file", tokensFile, "--dir", logRoot, "--pools", "ingress,wanbexpress", "--max-size", "64MiB", "--file-mode", "0600",
		"--alive-every", "1s", "--stats-every", "2s", "--settle-lag", "2s", "--max-callers", "8"}
	if err := h.startLogd(); err != nil {
		return err
	}
	if h.syslog, err = newSyslog(h.logdAddr); err != nil {
		return err
	}
	forward := func(tag string) func(string) {
		return func(line string) {
			if strings.HasPrefix(line, "{") && (strings.Contains(line, `"msg":"ingress limit`) || strings.Contains(line, `"msg":"egress authorization`)) {
				h.syslog.send(tag, line)
			}
		}
	}

	// 限流服务。
	h.write("limiter/limits.json", []byte(`{"version":"v1","rules":[
		{"id":"default-per-subject","key_dimensions":["subject"],"max_requests":600,"window_seconds":60,"burst":100},
		{"id":"per-backend-orders","key_dimensions":["backend"],"max_requests":5,"window_seconds":1,"burst":5,"match":{"backend":"orders"}}]}`), 0o644)
	h.write("limiter/blocks.json", []byte(`{"entries":[]}`), 0o600)
	h.write("limiter/grants.json", []byte(`{"version":"0","entries":[]}`), 0o600)
	h.write("limiter/changes.jsonl", nil, 0o600)
	pki := filepath.Join(h.root, "pki", "ingress")
	h.limiter, err = startProc("limiter", filepath.Join(h.root, "limiter.log"), forward("ingress.gateway-limiter"), h.bins["gateway-limiter"],
		"--listen", h.limiterAddr, "--admin-listen", h.limiterAdmin,
		"--tls-cert", filepath.Join(pki, "gateway-limiter.crt"), "--tls-key", filepath.Join(pki, "gateway-limiter.key"), "--client-ca", filepath.Join(pki, "ca.crt"),
		"--admin-client-ca", filepath.Join(pki, "ops-ca.crt"), "--gateway-identity", "spiffe://idp.xyz/gateway", "--admin-identity", "spiffe://idp.xyz/ops-console",
		"--limits", filepath.Join(h.root, "limiter", "limits.json"), "--blocks", filepath.Join(h.root, "limiter", "blocks.json"),
		"--grants", filepath.Join(h.root, "limiter", "grants.json"), "--changes-log", filepath.Join(h.root, "limiter", "changes.jsonl"))
	if err != nil {
		return err
	}
	if err := waitPort(h.limiter, h.limiterAdmin); err != nil {
		return err
	}

	// gateway-authz：两个操作、三个账户。
	h.write("authz/policy.json", []byte(`{"version":"p1","default_decision":"DENY","registered_operations":[
		{"route_id":"carrier-get","provider_id":"carrier","operation_id":"tracking.get","environment":"TEST","method":"GET","path_prefix":"/p/tracking",
		 "credential_binding_ref":"gatekeeper:carrier-test","allowed_tenants":["t1","t2"],"accounts_by_tenant":{"t1":["acct-1"],"t2":["acct-2"]},"allowed_service_ids":["svc"]},
		{"route_id":"carrier-cancel","provider_id":"carrier","operation_id":"order.cancel","environment":"TEST","method":"POST","path_prefix":"/p/cancel",
		 "credential_binding_ref":"gatekeeper:carrier-test","allowed_tenants":["t1","t2"],"accounts_by_tenant":{"t1":["acct-1"],"t2":["acct-2"]},"allowed_service_ids":["svc"]}]}`), 0o600)
	h.write("authz/credentials.json", []byte(`{"gatekeeper:carrier-test/acct-1":"s1","gatekeeper:carrier-test/acct-2":"s2"}`), 0o600)
	h.write("authz/revocations.json", []byte(`{"epoch":0,"revoked_accounts":{}}`), 0o600)
	h.write("authz/audit.jsonl", nil, 0o600)
	apki := filepath.Join(h.root, "pki", "wanbexpress")
	h.authz, err = startProc("authz", filepath.Join(h.root, "authz.log"), forward("wanbexpress.gateway-authz"), h.bins["gateway-authz"],
		"--listen", h.authzAddr, "--tls-cert", filepath.Join(apki, "gateway-authz.crt"), "--tls-key", filepath.Join(apki, "gateway-authz.key"),
		"--client-ca", filepath.Join(apki, "ca.crt"), "--policy", filepath.Join(h.root, "authz", "policy.json"), "--credentials", filepath.Join(h.root, "authz", "credentials.json"),
		"--gateway-identity", "spiffe://idp.test/egress/agentgateway", "--revocations", filepath.Join(h.root, "authz", "revocations.json"),
		"--ops-listen", h.authzOps, "--ops-client-ca", filepath.Join(apki, "ops-ca.crt"), "--ops-identity", "spiffe://idp.xyz/ops-console",
		"--audit-log", filepath.Join(h.root, "authz", "audit.jsonl"))
	if err != nil {
		return err
	}
	if err := waitPort(h.authz, h.authzOps); err != nil {
		return err
	}

	// 真的判定要用的客户端：网关的两张客户端证书。
	read := func(rel string) []byte {
		b, err := os.ReadFile(filepath.Join(h.root, rel))
		must(err)
		return b
	}
	lt, err := clientTLS(h.ca.pem, read("pki/ingress/gateway.crt"), read("pki/ingress/gateway.key"), "limiter.test")
	if err != nil {
		return err
	}
	at, err := clientTLS(h.ca.pem, read("pki/wanbexpress/gateway.crt"), read("pki/wanbexpress/gateway.key"), "authz.test")
	if err != nil {
		return err
	}
	h.caller = &caller{limiterAddr: h.limiterAddr, authzAddr: h.authzAddr, limiterTLS: lt, authzTLS: at}

	// 看守的替身（两个池各一个；出站池带照看的服务）。
	started := time.Now().Add(-2 * time.Hour)
	h.keepers["ingress"] = newKeeperPool("ingress", false, started)
	h.keepers["wanbexpress"] = newKeeperPool("wanbexpress", true, started)
	keeperLn, err := net.Listen("tcp", h.keeperAddr)
	if err != nil {
		return err
	}
	keeperSrv := &http.Server{Handler: keeperMux(h.keepers["ingress"], h.keepers["wanbexpress"]), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = keeperSrv.Serve(keeperLn) }()
	defer keeperSrv.Close()

	// 池清单。
	pools := fmt.Sprintf(`[
	  {"name":"ingress","kind":"ingress","keeper_metrics_url":"http://%[1]s/ingress/metrics","pki_dir":%[2]q,"log_root":%[3]q,
	   "test_backends":["ping"],
	   "limiter":{"admin_url":"https://%[4]s","server_name":"limiter.test","ca":%[5]q}},
	  {"name":"wanbexpress","kind":"egress","keeper_metrics_url":"http://%[1]s/wanbexpress/metrics","pki_dir":%[6]q,"log_root":%[3]q,
	   "authz":{"address":%[7]q,"server_name":"authz.test","ca":%[8]q}}]`,
		h.keeperAddr, filepath.Join(h.root, "pki", "ingress"), logRoot, h.limiterAdmin, filepath.Join(pki, "ca.crt"),
		filepath.Join(h.root, "pki", "wanbexpress"), h.authzOps, filepath.Join(apki, "ca.crt"))
	if pools, err = h.addOpsPorts(pools); err != nil {
		return err
	}
	h.write("pools.json", []byte(pools), 0o600)

	// 控制台。
	h.consoleArgs = []string{"--listen", h.consoleAddr, "--base-path", "/ops", "--ui", uiDir, "--public-origin", h.public,
		"--issuer", issuer, "--audience", audience, "--jwks-file", filepath.Join(h.root, "jwks.json"), "--roles-file", filepath.Join(h.root, "roles.json"),
		"--pools-file", filepath.Join(h.root, "pools.json"), "--console-audit", filepath.Join(h.root, "console-audit.jsonl"),
		"--audit-log", filepath.Join(h.root, "authz", "audit.jsonl"), "--environment-label", envLabel, "--log-stale-after", "10s",
		"--fabric-url", "https://fabric.idp.test/", "--docs-url", "https://api.idp.test/docs/",
		"--client-cert", filepath.Join(h.root, "console.crt"), "--client-key", filepath.Join(h.root, "console.key"),
		// 名单文件一开始不存在（读口说 unreadable）；测试经控制口 POST /callers 写它。
		"--callers-file", filepath.Join(h.root, "callers.json")}
	if err := h.startConsole(); err != nil {
		return err
	}

	// 代理与控制口。
	proxy := h.proxy()
	publicLn, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", h.publicPort))
	if err != nil {
		return err
	}
	publicSrv := &http.Server{Handler: proxy, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = publicSrv.Serve(publicLn) }()
	defer publicSrv.Close()
	controlLn, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", h.controlPort))
	if err != nil {
		return err
	}
	controlSrv := &http.Server{Handler: h.control(), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = controlSrv.Serve(controlLn) }()
	defer controlSrv.Close()

	fmt.Printf("harness: ready public=%s control=http://127.0.0.1:%d root=%s\n", h.public, h.controlPort, h.root)
	select {
	case <-ctx.Done():
	case <-h.limiter.exit:
		return fmt.Errorf("limiter died:\n%s", h.limiter.output())
	case <-h.authz.exit:
		return fmt.Errorf("authz died:\n%s", h.authz.output())
	case err := <-h.fatal:
		return err
	}
	return nil
}

// startLogd 起一个 gateway-logd（同一个目录、同一个 UDP 端口）。它没被叫停却退出了，整个架子就挂：测试不该在一个死了的 logd 上白等。
func (h *harness) startLogd() error {
	h.mu.Lock()
	h.logdStopping = false
	h.mu.Unlock()
	p, err := startProc("logd", filepath.Join(h.root, "logd.log"), nil, h.bins["gateway-logd"], h.logdArgs...)
	if err != nil {
		return err
	}
	h.mu.Lock()
	h.logd = p
	h.mu.Unlock()
	go func() {
		<-p.exit
		h.mu.Lock()
		expected := h.logdStopping
		h.mu.Unlock()
		if !expected {
			select {
			case h.fatal <- fmt.Errorf("logd died:\n%s", p.output()):
			default:
			}
		}
	}()
	return waitLine(p, "listening on")
}

// stopLogd 停掉 gateway-logd：term 是 SIGTERM（它记下最后一次心跳再退出），kill 是 SIGKILL（崩了：什么也没来得及记）。
func (h *harness) stopLogd(kill bool) {
	h.mu.Lock()
	h.logdStopping = true
	p := h.logd
	h.mu.Unlock()
	if p == nil || p.cmd.Process == nil {
		return
	}
	if kill {
		_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
		<-p.exit
		return
	}
	p.stop()
}

func (h *harness) startConsole() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	p, err := startProc("console", filepath.Join(h.root, "console.log"), nil, h.bins["gateway-console"], h.consoleArgs...)
	if err != nil {
		return err
	}
	h.console = p
	return waitLine(p, "listening on")
}

// 代理：像 oauth2-proxy 那样往每个发给控制台的请求里加访问令牌头。用哪个令牌由 cookie real_user 选（operator 缺省，viewer，
// none 表示不加，就是登录过期的样子）。登录代理自己的两个路径（oauth2/start、oauth2/sign_out）也在这里应付一下。
func (h *harness) proxy() http.Handler {
	target, _ := url.Parse("http://" + h.consoleAddr)
	rp := httputil.NewSingleHostReverseProxy(target)
	director := rp.Director
	rp.Director = func(r *http.Request) {
		who := "operator"
		if c, err := r.Cookie("real_user"); err == nil {
			who = c.Value
		}
		director(r)
		r.Header.Del("X-Forwarded-Access-Token")
		if tok, ok := h.tokens[who]; ok {
			r.Header.Set("X-Forwarded-Access-Token", tok)
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ops/oauth2/sign_out":
			http.Redirect(w, r, or(r.URL.Query().Get("rd"), "/"), http.StatusFound)
		case "/ops/oauth2/start":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, "<!doctype html><title>login</title><h1>login</h1>")
		default:
			rp.ServeHTTP(w, r)
		}
	})
}

func (h *harness) control() http.Handler {
	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	bad := func(w http.ResponseWriter, err error) {
		reply(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	}
	decode := func(r *http.Request, into any) error {
		return json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(into)
	}

	mux.HandleFunc("/ready", func(w http.ResponseWriter, _ *http.Request) { reply(w, 200, map[string]bool{"ready": true}) })
	mux.HandleFunc("/info", func(w http.ResponseWriter, _ *http.Request) {
		states := map[string]string{}
		for n, k := range h.keepers {
			states[n] = k.current()
		}
		reply(w, 200, map[string]any{"log_root": h.logRoot, "public": h.public, "environment_label": envLabel, "operator_sub": operatorSub, "viewer_sub": viewerSub,
			"tokens": h.tokens, "keeper_states": states, "keeper_state_names": keeperStates, "root": h.root})
	})
	files := map[string]string{"limits": "limiter/limits.json", "blocks": "limiter/blocks.json", "grants": "limiter/grants.json", "changes": "limiter/changes.jsonl",
		"console-audit": "console-audit.jsonl", "revocations": "authz/revocations.json", "authz-audit": "authz/audit.jsonl", "roles": "roles.json",
		"console-log": "console.log", "limiter-log": "limiter.log", "authz-log": "authz.log", "logd-log": "logd.log"}
	mux.HandleFunc("/file", func(w http.ResponseWriter, r *http.Request) {
		rel, ok := files[r.URL.Query().Get("name")]
		if !ok {
			bad(w, fmt.Errorf("unknown file"))
			return
		}
		raw, err := os.ReadFile(filepath.Join(h.root, rel))
		if err != nil {
			reply(w, 404, map[string]string{"error": err.Error()})
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write(raw)
	})
	mux.HandleFunc("/keeper", func(w http.ResponseWriter, r *http.Request) {
		var b struct{ Pool, State string }
		if err := decode(r, &b); err != nil {
			bad(w, err)
			return
		}
		k, ok := h.keepers[b.Pool]
		if !ok {
			bad(w, fmt.Errorf("unknown pool"))
			return
		}
		if err := k.set(b.State); err != nil {
			bad(w, err)
			return
		}
		reply(w, 200, map[string]string{"state": k.current()})
	})
	mux.HandleFunc("/traffic", func(w http.ResponseWriter, r *http.Request) {
		var calls []call
		if err := decode(r, &calls); err != nil {
			bad(w, err)
			return
		}
		var out []callResult
		for _, c := range calls {
			n := c.Count
			if n < 1 {
				n = 1
			}
			for i := 0; i < n; i++ {
				var res callResult
				var err error
				if c.Pool == "" || c.Pool == "ingress" {
					res, err = h.caller.ingress(h.syslog, c)
				} else {
					res, err = h.caller.egress(h.syslog, c)
				}
				if err != nil {
					bad(w, err)
					return
				}
				out = append(out, res)
			}
		}
		reply(w, 200, out)
	})
	// OTLP：把一批日志记录经 OTLP/HTTP（protobuf）送给真的 gateway-logd 的接收口，与网关的 OTLP 导出同一个形状。
	// 记录的属性是 字符串 或 整数（JSON 里的数）；形状照 internal/gatewaylogs/domain/otlp_test.go 的写入器。
	mux.HandleFunc("/otlp", func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			Pool    string
			Records []map[string]any
		}
		// 记录里有 2 MiB 的正文：这一个口的上限放到 64 MiB
		if err := json.NewDecoder(io.LimitReader(r.Body, 64<<20)).Decode(&b); err != nil {
			bad(w, err)
			return
		}
		body, err := otlpRequest(b.Records)
		if err != nil {
			bad(w, err)
			return
		}
		resp, err := http.Post("http://"+h.otlpAddr+"/otlp/"+b.Pool+"/"+h.otlpToken, "application/x-protobuf", strings.NewReader(string(body)))
		if err != nil {
			reply(w, 502, map[string]string{"error": err.Error()})
			return
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		reply(w, 200, map[string]any{"status": resp.StatusCode, "body": string(raw), "bytes": len(body)})
	})
	mux.HandleFunc("/logs", func(w http.ResponseWriter, r *http.Request) {
		var lines []struct{ Tag, Text string }
		if err := decode(r, &lines); err != nil {
			bad(w, err)
			return
		}
		for _, l := range lines {
			h.syslog.send(l.Tag, l.Text)
		}
		reply(w, 200, map[string]int{"sent": len(lines)})
	})
	// gateway-logd：停（term 或 kill）、起；列出、读、删日志目录里的文件（只在日志目录里；删只许计数文件）。
	mux.HandleFunc("/logd/stop", func(w http.ResponseWriter, r *http.Request) {
		var b struct{ Mode string }
		if err := decode(r, &b); err != nil {
			bad(w, err)
			return
		}
		h.stopLogd(b.Mode == "kill")
		reply(w, 200, map[string]bool{"stopped": true})
	})
	mux.HandleFunc("/logd/start", func(w http.ResponseWriter, _ *http.Request) {
		if err := h.startLogd(); err != nil {
			reply(w, 500, map[string]string{"error": err.Error()})
			return
		}
		reply(w, 200, map[string]bool{"started": true})
	})
	inLogs := func(rel string) (string, bool) {
		full := filepath.Join(h.logRoot, filepath.Clean("/"+rel))
		return full, strings.HasPrefix(full, h.logRoot+string(filepath.Separator))
	}
	mux.HandleFunc("/logfiles", func(w http.ResponseWriter, _ *http.Request) {
		type f struct {
			Path string `json:"path"`
			Size int64  `json:"size"`
		}
		var out []f
		_ = filepath.Walk(h.logRoot, func(p string, info os.FileInfo, err error) error {
			if err == nil && info.Mode().IsRegular() && !strings.HasPrefix(info.Name(), ".") {
				rel, _ := filepath.Rel(h.logRoot, p)
				out = append(out, f{rel, info.Size()})
			}
			return nil
		})
		reply(w, 200, map[string]any{"files": out})
	})
	mux.HandleFunc("/logfile", func(w http.ResponseWriter, r *http.Request) {
		full, ok := inLogs(r.URL.Query().Get("path"))
		if !ok {
			bad(w, fmt.Errorf("not a path under the log directory"))
			return
		}
		raw, err := os.ReadFile(full)
		if err != nil {
			reply(w, 404, map[string]string{"error": err.Error()})
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write(raw)
	})
	// 往日志目录里追加一段文字（ADR-0033 的测试：真的 gateway-logd 这一版还不写 <日>.bodies.jsonl，所以架子照契约自己写；
	// 元数据行也是追加到真的天文件里）。只许 .jsonl，路径在日志目录里。
	mux.HandleFunc("/logfile/append", func(w http.ResponseWriter, r *http.Request) {
		var b struct{ Path, Text string }
		if err := decode(r, &b); err != nil {
			bad(w, err)
			return
		}
		full, ok := inLogs(b.Path)
		if !ok || !strings.HasSuffix(full, ".jsonl") {
			bad(w, fmt.Errorf("only .jsonl files under the log directory"))
			return
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			bad(w, err)
			return
		}
		f, err := os.OpenFile(full, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			bad(w, err)
			return
		}
		defer f.Close()
		if _, err := f.WriteString(b.Text); err != nil {
			bad(w, err)
			return
		}
		reply(w, 200, map[string]bool{"appended": true})
	})
	// 计数文件删掉，或者写坏中间一行（gateway-logd 停着的时候做）。
	mux.HandleFunc("/logfile/damage", func(w http.ResponseWriter, r *http.Request) {
		var b struct{ Path, Mode string }
		if err := decode(r, &b); err != nil {
			bad(w, err)
			return
		}
		full, ok := inLogs(b.Path)
		if !ok || !strings.HasSuffix(full, ".stats.jsonl") {
			bad(w, fmt.Errorf("only stats files under the log directory"))
			return
		}
		switch b.Mode {
		case "delete":
			if err := os.Remove(full); err != nil {
				bad(w, err)
				return
			}
		case "garble":
			raw, err := os.ReadFile(full)
			if err != nil {
				bad(w, err)
				return
			}
			lines := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
			lines[len(lines)/2] = `{"n": broken`
			if err := os.WriteFile(full, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
				bad(w, err)
				return
			}
		default:
			bad(w, fmt.Errorf("mode is delete or garble"))
			return
		}
		reply(w, 200, map[string]bool{"damaged": true})
	})
	// 调用方名单文件（ADR-0032 工作包 4）：{"text":"…"} 照原样写进去（0640，原地写：测试要写坏它），{"remove":true} 删掉它。
	mux.HandleFunc("/callers", func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			Text   string
			Remove bool
		}
		if err := decode(r, &b); err != nil {
			bad(w, err)
			return
		}
		path := filepath.Join(h.root, "callers.json")
		if b.Remove {
			_ = os.Remove(path)
			reply(w, 200, map[string]bool{"removed": true})
			return
		}
		if err := os.WriteFile(path, []byte(b.Text), 0o640); err != nil {
			reply(w, 500, map[string]string{"error": err.Error()})
			return
		}
		_ = os.Chmod(path, 0o640)
		reply(w, 200, map[string]int{"bytes": len(b.Text)})
	})
	mux.HandleFunc("/console/restart", func(w http.ResponseWriter, _ *http.Request) {
		h.mu.Lock()
		old := h.console
		h.mu.Unlock()
		old.stop()
		if err := h.startConsole(); err != nil {
			reply(w, 500, map[string]string{"error": err.Error()})
			return
		}
		reply(w, 200, map[string]bool{"restarted": true})
	})
	h.opsp.controls(mux, reply, bad, decode)
	// 把入口池 pki 目录里的 gateway.crt 换成一张还剩 days 天的（0 表示换回 400 天的）：总览要看到证书到期的项时用。
	mux.HandleFunc("/cert", func(w http.ResponseWriter, r *http.Request) {
		var b struct{ Days int }
		if err := decode(r, &b); err != nil {
			bad(w, err)
			return
		}
		d := 400 * 24 * time.Hour
		if b.Days > 0 {
			d = time.Duration(b.Days)*24*time.Hour - time.Hour
		}
		c, _ := h.ca.leaf("gateway", false, "spiffe://idp.xyz/gateway", d)
		h.write("pki/ingress/gateway.crt", c, 0o644)
		reply(w, 200, map[string]int{"days": b.Days})
	})
	return mux
}
