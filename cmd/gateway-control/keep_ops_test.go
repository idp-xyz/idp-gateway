package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/gatewayconfig/adapters/history"
	"go.idp.xyz/idp-gateway/internal/gatewayconfig/domain"
	"go.idp.xyz/idp-gateway/internal/platform/workloadtls/tlstest"
)

// 看守给运维控制台的只读口：谁连得上、读到什么、别的路径、不影响看守干活、参数的组合。
// 安全相关的几条（谁能连这个口）照 cmd/gateway-authz/ops_test.go 的做法。

const (
	opsConsoleID = "spiffe://idp.xyz/ops-console"
	opsServer    = "keeper-ops.gateway.idp.test"
)

// seedSnapshots 用真的编译器对仓库里的承运商规格编出几份真实的快照：
// A 是原样（4 条路由）；B 去掉 whoami、超时改成 5s；C 改了 parcels-get 的路径、后端和超时。
func seedSnapshots(t *testing.T) (a, b, c []byte) {
	t.Helper()
	root := repoRoot(t)
	raw, err := os.ReadFile(filepath.Join(root, "deploy/providers/wanbexpress/compile-spec.json"))
	if err != nil {
		t.Fatal(err)
	}
	variant := func(change func(spec map[string]any)) []byte {
		var spec map[string]any
		if err := json.Unmarshal(raw, &spec); err != nil {
			t.Fatal(err)
		}
		change(spec)
		out, err := json.Marshal(spec)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "spec.json")
		if err := os.WriteFile(path, out, 0o600); err != nil {
			t.Fatal(err)
		}
		return compiledYAML(t, path)
	}
	a = variant(func(map[string]any) {})
	b = variant(func(spec map[string]any) {
		spec["routes"] = spec["routes"].([]any)[1:]
		spec["provider"].(map[string]any)["route_timeout"] = "5s"
	})
	c = variant(func(spec map[string]any) {
		for _, route := range spec["routes"].([]any) {
			if route := route.(map[string]any); route["route_id"] == "wanbexpress-parcels-get" {
				route["logical_path"] = "/providers/wanbexpress/v1/parcels/lookup"
			}
		}
		spec["provider"].(map[string]any)["route_timeout"] = "7s"
		spec["provider"].(map[string]any)["upstream_host"] = "api-sbx2.wanbexpress.com"
		spec["provider"].(map[string]any)["plain_http_sandbox_host"] = "api-sbx2.wanbexpress.com"
	})
	return a, b, c
}

// seedHistory 用真的历史适配器写四条发布：1 A 生效；2 B 生效（有备注）；3 C 没有生效；4 回滚到 1，生效。
func seedHistory(t *testing.T, dir, pool string) {
	t.Helper()
	a, b, c := seedSnapshots(t)
	h, err := history.New(dir, pool)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	steps := []struct {
		content []byte
		command string
		note    string
		rolled  uint64
		outcome domain.ReleaseState
	}{
		{a, "publish", "", 0, domain.StateActive},
		{b, "publish", "drop whoami; longer timeouts", 0, domain.StateActive},
		{c, "publish", "gateway-fabric", 0, domain.StateFailed},
		{a, "rollback", "back to 1", 1, domain.StateActive},
	}
	for i, s := range steps {
		snapshot, err := domain.NewSnapshot(s.content)
		if err != nil {
			t.Fatal(err)
		}
		at = at.Add(time.Hour)
		number, err := h.Begin(context.Background(), domain.ReleaseStart{
			Snapshot: snapshot, Expected: "expected", Command: s.command, Note: s.note, RolledBackTo: s.rolled, At: at,
			By: domain.Initiator{Workload: "spiffe://idp.test/gateway-control/publisher", Account: "keeper (uid 1000)"},
		})
		if err != nil || number != uint64(i+1) {
			t.Fatalf("begin %d: %d %v", i+1, number, err)
		}
		step := domain.ReleaseStep{State: s.outcome, At: at.Add(time.Minute)}
		if s.outcome == domain.StateFailed {
			step.Reason = "the gateway did not take it"
		}
		if err := h.Advance(context.Background(), number, step); err != nil {
			t.Fatal(err)
		}
	}
}

type opsKeeper struct {
	*harness
	k       *keeping
	opsCA   *tlstest.CA
	addr    string
	history string
	peers   map[string]tlstest.Leaf
}

// startOpsKeeper 起一个带操作员口的看守。withHistory 为假时不给 --history-dir。
func startOpsKeeper(t *testing.T, withHistory bool) *opsKeeper {
	t.Helper()
	h := newHarness(t)
	h.compose()
	opsCA := tlstest.NewCA(t, "ops console client CA")
	server := h.ca.Issue("keeper-ops-server", nil, opsServer)
	o := &opsKeeper{harness: h, opsCA: opsCA, addr: freeAddress(t), peers: map[string]tlstest.Leaf{
		"ops":       opsCA.Issue("ops", []string{opsConsoleID}),
		"ops-other": opsCA.Issue("ops-other", []string{"spiffe://idp.xyz/someone-else"}),
		// 同一个身份，由池的 CA 签：操作员口不信池的 CA。
		"ops-from-pool": h.ca.Issue("ops-from-pool", []string{opsConsoleID}),
		"publisher":     h.publisher,
	}}
	extra := []string{"--ops-listen", o.addr, "--ops-client-ca", opsCA.File(), "--ops-identity", opsConsoleID,
		"--ops-tls-cert", server.CertFile, "--ops-tls-key", server.KeyFile}
	if withHistory {
		o.history = t.TempDir()
		seedHistory(t, o.history, "main")
		extra = append(extra, "--history-dir", o.history, "--pool", "main")
	}
	o.k = h.keep(extra...)
	return o
}

type opsAnswer struct {
	status int
	body   string
}

func (o *opsKeeper) get(peer, path string) (opsAnswer, error) {
	return o.do(peer, http.MethodGet, path)
}

func (o *opsKeeper) do(peer, method, path string) (opsAnswer, error) {
	var leaf *tlstest.Leaf
	if peer != "" {
		l, ok := o.peers[peer]
		if !ok {
			o.t.Fatalf("no certificate named %q", peer)
		}
		leaf = &l
	}
	var config *tls.Config = tlstest.ClientConfig(o.ca, opsServer, leaf)
	transport := &http.Transport{TLSClientConfig: config}
	defer transport.CloseIdleConnections()
	request, err := http.NewRequest(method, "https://"+o.addr+path, nil)
	if err != nil {
		o.t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		response, err := (&http.Client{Transport: transport, Timeout: 5 * time.Second}).Do(request)
		if err == nil {
			defer response.Body.Close()
			raw, _ := io.ReadAll(response.Body)
			return opsAnswer{status: response.StatusCode, body: string(raw)}, nil
		}
		// 看守刚起来，口还没开：连不上和被拒绝的区别在握手，这里只重试"拒绝连接"。
		if !strings.Contains(err.Error(), "connection refused") || time.Now().After(deadline) {
			return opsAnswer{}, err
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (o *opsKeeper) must(peer, path string) opsAnswer {
	o.t.Helper()
	a, err := o.get(peer, path)
	if err != nil {
		o.t.Fatalf("GET %s as %q: %v", path, peer, err)
	}
	return a
}

func (a opsAnswer) json(t *testing.T) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(a.body), &out); err != nil {
		t.Fatalf("not JSON: %q", a.body)
	}
	return out
}

func TestKeeperOpsPortListsReleasesRoutesAndDifferences(t *testing.T) {
	o := startOpsKeeper(t, true)

	list := o.must("ops", "/v1/ops/releases")
	body := list.json(t)
	releases, _ := body["releases"].([]any)
	if list.status != 200 || body["pool"] != "main" || len(releases) != 4 || body["current"] != float64(4) || body["truncated"] != false || body["rollback_enabled"] != false {
		t.Fatalf("list: %d %s", list.status, list.body)
	}
	newest := releases[0].(map[string]any)
	if newest["number"] != float64(4) || newest["command"] != "rollback" || newest["rolled_back_to"] != float64(1) || newest["current"] != true ||
		newest["state"] != "ACTIVE" || newest["has_note"] != true || newest["note"] != "back to 1" || newest["initiator_account"] != "keeper (uid 1000)" ||
		len(newest["snapshot"].(string)) != 12 || len(newest["snapshot_id"].(string)) != 64 || newest["finished_at"] == "" {
		t.Fatalf("newest: %v", newest)
	}
	for _, release := range releases {
		row := release.(map[string]any)
		switch row["number"] {
		case float64(1), float64(2):
			if row["state"] != "SUPERSEDED" || row["recorded_state"] != "ACTIVE" || row["current"] != false {
				t.Errorf("a replaced release: %v", row)
			}
		case float64(3):
			if row["state"] != "FAILED" || row["reason"] != "the gateway did not take it" || row["note"] != "gateway-fabric" {
				t.Errorf("the one that did not take effect: %v", row)
			}
		}
	}
	if releases[3].(map[string]any)["number"] != float64(1) {
		t.Errorf("the order is not newest first: %s", list.body)
	}
	if limited := o.must("ops", "/v1/ops/releases?limit=2").json(t); len(limited["releases"].([]any)) != 2 || limited["truncated"] != true || limited["total"] != float64(4) {
		t.Errorf("limit 2: %v", limited)
	}
	for _, bad := range []string{"limit=0", "limit=201", "limit=x"} {
		if a := o.must("ops", "/v1/ops/releases?"+bad); a.status != http.StatusBadRequest {
			t.Errorf("%s: %d", bad, a.status)
		}
	}

	routes := o.must("ops", "/v1/ops/releases/2/routes")
	rows := routes.json(t)["routes"].([]any)
	if routes.status != 200 || len(rows) != 3 {
		t.Fatalf("routes of 2: %d %s", routes.status, routes.body)
	}
	first := rows[0].(map[string]any)
	if first["name"] != "wanbexpress-parcels-create" || first["method"] != "POST" || first["path"] != "/providers/wanbexpress/v1/parcels" ||
		first["path_match"] != "prefix" || first["backend"] != "api-sbx.wanbexpress.com:80" || first["timeout"] != "5s" {
		t.Errorf("a route: %v", first)
	}
	if a := o.must("ops", "/v1/ops/releases/9/routes"); a.status != http.StatusNotFound || a.json(t)["error"] != "release_not_found" {
		t.Errorf("no such release: %d %s", a.status, a.body)
	}

	// 默认与它前一条生效的比：2 对 1（去掉 whoami、三条超时变了）；3（没生效）对 2；4 对 2（3 没有生效过，不算）。
	diff := o.must("ops", "/v1/ops/releases/2/diff").json(t)
	d := diff["diff"].(map[string]any)
	if diff["against"] != float64(1) || diff["against_default"] != true || len(d["removed"].([]any)) != 1 || len(d["added"].([]any)) != 0 || len(d["changed"].([]any)) != 3 {
		t.Fatalf("diff 2: %v", diff)
	}
	if change := d["changed"].([]any)[0].(map[string]any); change["fields"].([]any)[0] != "timeout" || len(change["fields"].([]any)) != 1 {
		t.Errorf("changed fields: %v", change)
	}
	if first := o.must("ops", "/v1/ops/releases/1/diff").json(t); first["against"] != nil || first["diff"] != nil {
		t.Errorf("the first release has nothing to compare with: %v", first)
	}
	third := o.must("ops", "/v1/ops/releases/3/diff").json(t)
	if third["against"] != float64(2) {
		t.Errorf("3 against: %v", third["against"])
	}
	changed := third["diff"].(map[string]any)["changed"].([]any)
	fields := map[string]string{}
	for _, c := range changed {
		row := c.(map[string]any)
		var names []string
		for _, f := range row["fields"].([]any) {
			names = append(names, f.(string))
		}
		fields[row["name"].(string)] = strings.Join(names, ",")
	}
	if fields["wanbexpress-parcels-get"] != "path,backend,timeout" || fields["wanbexpress-parcels-create"] != "backend,timeout" {
		t.Errorf("which fields changed: %v", fields)
	}
	if fourth := o.must("ops", "/v1/ops/releases/4/diff").json(t); fourth["against"] != float64(2) || len(fourth["diff"].(map[string]any)["added"].([]any)) != 1 {
		t.Errorf("4 against 2: %v", fourth)
	}
	if explicit := o.must("ops", "/v1/ops/releases/4/diff?against=1").json(t); explicit["against"] != float64(1) || explicit["against_default"] != false ||
		len(explicit["diff"].(map[string]any)["changed"].([]any)) != 0 {
		t.Errorf("4 against 1 are the same snapshot: %v", explicit)
	}
	for _, bad := range []string{"against=4", "against=0", "against=x"} {
		if a := o.must("ops", "/v1/ops/releases/4/diff?"+bad); a.status != http.StatusBadRequest {
			t.Errorf("%s: %d", bad, a.status)
		}
	}
	if a := o.must("ops", "/v1/ops/releases/4/diff?against=9"); a.status != http.StatusNotFound {
		t.Errorf("against a release that does not exist: %d", a.status)
	}

	// 看守照常干活：口开着，写出的每一行还是 tended 那种 JSON，退出码 0。
	if code := o.k.stop(); code != exitActive {
		t.Fatalf("exit %d: %s", code, o.k.stderr.String())
	}
}

// 谁连得上这个口：只有运维控制台客户端 CA 签的、身份是给定那一个的证书。
func TestKeeperOpsPortTrustsOnlyTheOpsCAAndOnlyTheOpsIdentity(t *testing.T) {
	o := startOpsKeeper(t, true)
	paths := []string{"/v1/ops/releases", "/v1/ops/releases/1/routes", "/v1/ops/releases/2/diff"}
	for _, path := range paths {
		if a := o.must("ops", path); a.status != http.StatusOK {
			t.Fatalf("the console identity at %s: %d %s", path, a.status, a.body)
		}
		// 操作员 CA 签的别的身份：握手过了，应用层 401，什么也没给。
		if a := o.must("ops-other", path); a.status != http.StatusUnauthorized || strings.Contains(a.body, "wanbexpress") || strings.Contains(a.body, "snapshot") {
			t.Errorf("another identity from the ops CA at %s: %d %s", path, a.status, a.body)
		}
		// 池的 CA 签的同名身份、发布器、没有证书：操作员口不信池的 CA，没有 HTTP 交换。
		for _, peer := range []string{"ops-from-pool", "publisher", ""} {
			if a, err := o.get(peer, path); err == nil {
				t.Errorf("certificate %q got an HTTP answer at %s: %d %s", peer, path, a.status, a.body)
			}
		}
	}
	// 别的路径 404，哪怕证书是对的；写方法不收。
	for _, path := range []string{"/", "/metrics", "/healthz", "/v1/ops/releases/0/routes", "/v1/ops/releases/01/routes", "/v1/ops/releases/1", "/v1/ops/releases/1/rollback", "/v1/ops/releases/x/diff", "/v1/ops/releases/1/routes/x", "/v1/rollback"} {
		if a := o.must("ops", path); a.status != http.StatusNotFound {
			t.Errorf("%s: %d %s", path, a.status, a.body)
		}
	}
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		a, err := o.do("ops", method, "/v1/ops/releases")
		if err != nil || a.status != http.StatusMethodNotAllowed {
			t.Errorf("%s: %d %v", method, a.status, err)
		}
	}
	// 池的 CA 签的证书，主监听那一路：keep 没有别的监听可连，这里只核对没有读口被打开：什么都没写进历史。
	list, err := history.New(o.history, "main")
	if err != nil {
		t.Fatal(err)
	}
	if releases, err := list.List(context.Background()); err != nil || len(releases) != 4 {
		t.Errorf("the history changed: %d %v", len(releases), err)
	}
}

// 历史目录没给或打不开：这几个读口照实答"读不到"（503 history_unavailable），看守照常干活。
func TestKeeperOpsPortSaysSoWhenTheHistoryCannotBeRead(t *testing.T) {
	for name, setup := range map[string]func(*testing.T) *opsKeeper{
		"没给历史目录": func(t *testing.T) *opsKeeper { return startOpsKeeper(t, false) },
		"历史目录没了": func(t *testing.T) *opsKeeper {
			o := startOpsKeeper(t, true)
			if err := os.RemoveAll(o.history); err != nil {
				t.Fatal(err)
			}
			return o
		},
		"历史坏了": func(t *testing.T) *opsKeeper {
			o := startOpsKeeper(t, true)
			if err := os.WriteFile(filepath.Join(o.history, history.LogName), []byte("not json\n{\"x\":1}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return o
		},
	} {
		t.Run(name, func(t *testing.T) {
			o := setup(t)
			for _, path := range []string{"/v1/ops/releases", "/v1/ops/releases/1/routes", "/v1/ops/releases/1/diff"} {
				a := o.must("ops", path)
				if a.status != http.StatusServiceUnavailable || a.json(t)["error"] != "history_unavailable" || strings.Contains(a.body, "/") {
					t.Errorf("%s: %d %s", path, a.status, a.body)
				}
			}
			// 别人照样 401，不泄露历史为什么读不到。
			if a := o.must("ops-other", "/v1/ops/releases"); a.status != http.StatusUnauthorized || strings.Contains(a.body, "history") {
				t.Errorf("another identity: %d %s", a.status, a.body)
			}
		})
	}
}

// 口开着，看守的本职照旧：死了的网关被起回来。
func TestKeeperStillTendsThePoolWithTheOpsPortOpen(t *testing.T) {
	o := startOpsKeeper(t, true)
	project := o.docker.project
	project.kill("agentgateway")
	o.k.next("the gateway brought back", func(line tended) bool { return line.Action == "start" })
	if !project.running("agentgateway") {
		t.Fatal("the dead gateway was not started again")
	}
	if a := o.must("ops", "/v1/ops/releases"); a.status != http.StatusOK {
		t.Fatalf("%d", a.status)
	}
}

func TestKeeperOpsFlagsGoTogether(t *testing.T) {
	h := newHarness(t)
	ops := tlstest.NewCA(t, "ops")
	server := h.ca.Issue("srv", nil, opsServer)
	all := []string{"--ops-listen", "127.0.0.1:1", "--ops-client-ca", ops.File(), "--ops-identity", opsConsoleID, "--ops-tls-cert", server.CertFile, "--ops-tls-key", server.KeyFile}
	without := func(name string) []string {
		var out []string
		for i := 0; i < len(all); i += 2 {
			if all[i] != name {
				out = append(out, all[i], all[i+1])
			}
		}
		return out
	}
	for _, name := range []string{"--ops-listen", "--ops-client-ca", "--ops-identity", "--ops-tls-cert", "--ops-tls-key"} {
		_, err := parse("keep", append(h.keepArgs()[1:], without(name)...), io.Discard)
		if err == nil || !strings.Contains(err.Error(), "go together") {
			t.Errorf("without %s: %v", name, err)
		}
	}
	if _, err := parse("keep", append(h.keepArgs()[1:], all...), io.Discard); err != nil {
		t.Errorf("all five: %v", err)
	}
	// 一个也不给、或者都给空值：与没有这个口一样。
	if o, err := parse("keep", h.keepArgs()[1:], io.Discard); err != nil || o.ops.on() {
		t.Errorf("none: %v", err)
	}
	empty := []string{"--ops-listen=", "--ops-client-ca=", "--ops-identity=", "--ops-tls-cert=", "--ops-tls-key="}
	if o, err := parse("keep", append(h.keepArgs()[1:], empty...), io.Discard); err != nil || o.ops.on() {
		t.Errorf("empty values: %v", err)
	}
	bad := map[string][]string{
		"监听没有主机":     {"--ops-listen", ":9000"},
		"身份不是 URI":   {"--ops-identity", "ops-console"},
		"与指标口同一个地址":  {"--metrics-listen", "127.0.0.1:1"},
		"别的命令没有这个参数": nil,
	}
	for name, change := range bad {
		args := append(h.keepArgs()[1:], all...)
		if change != nil {
			args = append(args, change...)
		}
		command := "keep"
		if change == nil {
			command = "reconcile"
			args = append(h.reconcileArgs()[1:], all...)
		}
		_, err := parse(command, args, io.Discard)
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// 启动：服务端证书不在就不启动，什么也没做。
	h.compose()
	k := h.keep("--ops-listen", freeAddress(t), "--ops-client-ca", ops.File(), "--ops-identity", opsConsoleID,
		"--ops-tls-cert", filepath.Join(t.TempDir(), "nope.crt"), "--ops-tls-key", server.KeyFile)
	if code := k.end(); code != exitError || !strings.Contains(k.stderr.String(), "ops port") {
		t.Fatalf("exit %d: %s", code, k.stderr.String())
	}
}
