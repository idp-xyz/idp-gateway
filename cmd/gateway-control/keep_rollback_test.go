package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/gatewayconfig/adapters/directory"
	"go.idp.xyz/idp-gateway/internal/gatewayconfig/domain"
	"go.idp.xyz/idp-gateway/internal/gatewayconfig/ports"
	"go.idp.xyz/idp-gateway/internal/platform/workloadtls/tlstest"
)

// 看守的回滚写路径（POST /v1/ops/rollback，ADR-0032 工作包 6）：用的是现有回滚测试的那一套假 docker、假池，
// 历史是真的历史适配器写出来的目录。每一条拒绝都有一个用例，而且都断言「池没有被碰过」：配置文件、池的记录、历史日志、
// 存下的快照、docker 的命令、网关的重启次数都和请求之前一样。

const rollbackBy = "console-user-sub-1"

// rollbackRig 是一个带操作员口、回滚开关打开的看守，池里已经发布过两份：1 是 two，2 是 three()，现在在用的是 2。
type rollbackRig struct {
	*historyHarness
	k     *keeping
	addr  string
	peers map[string]tlstest.Leaf
	opsCA *tlstest.CA

	// 历史的写可以在测试中途让它失败（failWrites）。看守在自己的 goroutine 里读 harness.wrap，所以包装在看守起来之前就装好，
	// 之后只改这里（加锁），不再碰 harness.wrap。
	failMu     sync.Mutex
	writes     int
	failOn     map[int]bool
	failedFrom int
}

// controllable 是包在真的历史外面的、写到第 N 次就失败的那一层。
type controllable struct {
	ports.History
	rig *rollbackRig
}

func (r *rollbackRig) writeFails() bool {
	r.failMu.Lock()
	defer r.failMu.Unlock()
	if r.failOn == nil && r.failedFrom == 0 {
		return false
	}
	r.writes++
	return (r.failedFrom > 0 && r.writes >= r.failedFrom) || r.failOn[r.writes]
}

func (c controllable) Begin(ctx context.Context, start domain.ReleaseStart) (uint64, error) {
	if c.rig.writeFails() {
		return 0, errors.New("history: no space left on device")
	}
	return c.History.Begin(ctx, start)
}

func (c controllable) Advance(ctx context.Context, number uint64, step domain.ReleaseStep) error {
	if c.rig.writeFails() {
		return errors.New("history: no space left on device")
	}
	return c.History.Advance(ctx, number, step)
}

// failWrites：从现在起数历史的写（Begin、Advance），第 only 里的各次、和第 from 次起的都失败。
func (r *rollbackRig) failWrites(from int, only ...int) {
	r.failMu.Lock()
	defer r.failMu.Unlock()
	r.writes, r.failedFrom, r.failOn = 0, from, map[int]bool{}
	for _, n := range only {
		r.failOn[n] = true
	}
}

func (r *rollbackRig) opsFlags(allow bool, extra ...string) []string {
	server := r.ca.Issue("keeper-ops-server", nil, opsServer)
	flags := []string{"--ops-listen", r.addr, "--ops-client-ca", r.opsCA.File(), "--ops-identity", opsConsoleID,
		"--ops-tls-cert", server.CertFile, "--ops-tls-key", server.KeyFile,
		"--history-dir", r.dir, "--pool", "main",
		"--image", image, "--staging-publish", r.stageAddr, "--staging-container-port", "8443",
		"--staging-tls-dir", r.tlsDir, "--staging-work-dir", r.workDir, "--staging-name", "idp-gateway-test-scratch",
		"--staging-timeout", "10s",
		// 看守自己的对账放到一小时以后：这里要的是确定的，互斥另有用例（占着池的锁）。
		"--reconcile-interval", "1h"}
	if allow {
		flags = append(flags, "--ops-allow-rollback")
	}
	return append(flags, extra...)
}

func startRollbackKeeper(t *testing.T, allow bool, docker func(*historyHarness) dockerRunner) *rollbackRig {
	t.Helper()
	return startRollbackKeeperWith(t, allow, two, docker)
}

// startRollbackKeeperWith 的第一份发布（回滚的目标）可以是别的内容。
func startRollbackKeeperWith(t *testing.T, allow bool, first string, docker func(*historyHarness) dockerRunner) *rollbackRig {
	t.Helper()
	h := newHistoryHarness(t)
	h.pool.fragile = false // 第一份可以是读到之后回读口就不再回答的那种；先不让它发作
	if r := h.publishH(first); r.code != exitActive {
		t.Fatalf("发布第一份：%d %s%s", r.code, r.stdout, r.stderr)
	}
	if r := h.publishH(three()); r.code != exitActive {
		t.Fatalf("发布 three：%d %s%s", r.code, r.stdout, r.stderr)
	}
	h.pool.fragile = true
	h.compose()
	opsCA := tlstest.NewCA(t, "ops console client CA")
	rig := &rollbackRig{historyHarness: h, addr: freeAddress(t), opsCA: opsCA, peers: map[string]tlstest.Leaf{
		"ops":           opsCA.Issue("ops", []string{opsConsoleID}),
		"ops-other":     opsCA.Issue("ops-other", []string{"spiffe://idp.xyz/someone-else"}),
		"ops-from-pool": h.ca.Issue("ops-from-pool", []string{opsConsoleID}),
		"publisher":     h.publisher,
	}}
	h.wrap = func(real ports.History) ports.History { return controllable{History: real, rig: rig} }
	if docker == nil {
		rig.k = h.keep(rig.opsFlags(allow)...)
	} else {
		rig.k = h.keepOver(docker(h), rig.opsFlags(allow)...)
	}
	return rig
}

type rollbackAnswer struct {
	status int
	header http.Header
	raw    string
	body   map[string]any
}

func (r *rollbackRig) request(peer, method, path, contentType string, body []byte) (rollbackAnswer, error) {
	var leaf *tlstest.Leaf
	if peer != "" {
		l, ok := r.peers[peer]
		if !ok {
			r.t.Fatalf("no certificate named %q", peer)
		}
		leaf = &l
	}
	var config *tls.Config = tlstest.ClientConfig(r.ca, opsServer, leaf)
	transport := &http.Transport{TLSClientConfig: config}
	defer transport.CloseIdleConnections()
	req, err := http.NewRequest(method, "https://"+r.addr+path, bytes.NewReader(body))
	if err != nil {
		r.t.Fatal(err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		response, err := (&http.Client{Transport: transport, Timeout: 30 * time.Second}).Do(req.Clone(context.Background()))
		if err == nil {
			defer response.Body.Close()
			raw, _ := io.ReadAll(response.Body)
			answer := rollbackAnswer{status: response.StatusCode, header: response.Header, raw: string(raw)}
			_ = json.Unmarshal(raw, &answer.body)
			return answer, nil
		}
		if !strings.Contains(err.Error(), "connection refused") || time.Now().After(deadline) {
			return rollbackAnswer{}, err
		}
		time.Sleep(20 * time.Millisecond)
		req, _ = http.NewRequest(method, "https://"+r.addr+path, bytes.NewReader(body))
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
	}
}

func rollbackBody(to, expect uint64, reason string) []byte {
	raw, _ := json.Marshal(map[string]any{"to": to, "expect_current": expect, "reason": reason, "by": rollbackBy})
	return raw
}

// post 以操作员身份发一个回滚请求。
func (r *rollbackRig) post(body []byte) rollbackAnswer {
	r.t.Helper()
	a, err := r.request("ops", http.MethodPost, "/v1/ops/rollback", "application/json", body)
	if err != nil {
		r.t.Fatal(err)
	}
	return a
}

// poolState 是「池有没有被碰过」的依据。
type poolState struct {
	file, record, log string
	snapshots         []string
	commands          int
	restarts          int
}

func (r *rollbackRig) state() poolState {
	r.t.Helper()
	record, _ := os.ReadFile(filepath.Join(r.poolDir, recordFile))
	var names []string
	entries, _ := os.ReadDir(filepath.Join(r.dir, "snapshots"))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	// 看守自己隔几十毫秒就要问一次 docker，命令总数没有意义：数的是起临时容器（离线加载）的次数。
	commands := r.docker.count("run")
	r.pool.mu.Lock()
	restarts := r.pool.restarts
	r.pool.mu.Unlock()
	return poolState{file: r.inPlace(), record: string(record), log: r.log(), snapshots: names, commands: commands, restarts: restarts}
}

// untouched 断言池和历史和请求之前一样。early 为真时还要求没有起过离线加载的临时容器（挡在加载之前的拒绝）。
func (r *rollbackRig) untouched(before poolState, what string, early ...bool) {
	r.t.Helper()
	after := r.state()
	switch {
	case after.file != before.file:
		r.t.Errorf("%s：配置文件变了", what)
	case after.record != before.record:
		r.t.Errorf("%s：池的记录变了", what)
	case after.log != before.log:
		r.t.Errorf("%s：历史日志变了", what)
	case strings.Join(after.snapshots, ",") != strings.Join(before.snapshots, ","):
		r.t.Errorf("%s：存下的快照变了", what)
	case after.restarts != before.restarts:
		r.t.Errorf("%s：网关重启过", what)
	case len(early) > 0 && early[0] && after.commands != before.commands:
		r.t.Errorf("%s：起过离线加载的临时容器", what)
	}
}

func TestRollbackPortRollsBackThroughTheFullPath(t *testing.T) {
	r := startRollbackKeeper(t, true, nil)
	before := r.log()
	a := r.post(rollbackBody(1, 2, "the new routes broke checkout"))
	if a.status != 200 || a.body["result"] != "done" || a.body["outcome"] != "ACTIVE" || a.body["release"] != float64(3) || a.body["rolled_back_to"] != float64(1) ||
		a.body["snapshot_id"] != id(two) || a.body["previous_snapshot_id"] != id(three()) || a.body["history_complete"] != true || a.body["observed_digest"] == "" {
		t.Fatalf("%d %s", a.status, a.raw)
	}
	if r.inPlace() != two {
		t.Fatalf("池里是 %q", r.inPlace())
	}
	if !strings.HasPrefix(r.log(), before) {
		t.Fatal("回滚改了历史里已有的行")
	}
	// 历史里这一条：命令 rollback、回到 1、备注标明来自运维控制台并带着操作者和理由、各步齐全。
	_, detail := r.release(3)
	d := detail.Release
	if d.Command != "rollback" || d.RolledBackTo != 1 || d.Snapshot != id(two) || stepNames(d) != "STAGED APPLYING(replace-file) OBSERVING ACTIVE" ||
		d.Note != "ops-console ("+rollbackBy+"): the new routes broke checkout" || !strings.Contains(d.Initiator.Workload, "gateway-control/publisher") {
		t.Fatalf("%+v %s", d, stepNames(d))
	}
	// 读路径看到的也是它：现在在用的是 3。
	list, err := r.request("ops", http.MethodGet, "/v1/ops/releases", "", nil)
	if err != nil || list.body["current"] != float64(3) || list.body["rollback_enabled"] != true {
		t.Fatalf("%v %s", err, list.raw)
	}
	// 再回滚一次到 2（three）：expect_current 是 3。
	again := r.post(rollbackBody(2, 3, "forward again"))
	if again.status != 200 || again.body["release"] != float64(4) || r.inPlace() != three() {
		t.Fatalf("%d %s", again.status, again.raw)
	}
}

func TestRollbackPortOnlyTheConsoleIdentityMayCallIt(t *testing.T) {
	r := startRollbackKeeper(t, true, nil)
	before := r.state()
	body := rollbackBody(1, 2, "should not run")
	// 别的身份（同一个 CA 签的）：401。
	a, err := r.request("ops-other", http.MethodPost, "/v1/ops/rollback", "application/json", body)
	if err != nil || a.status != http.StatusUnauthorized || a.body["error"] != "unauthorized" {
		t.Fatalf("另一个身份：%v %d %s", err, a.status, a.raw)
	}
	// 池的 CA 签的、身份相同的证书；发布器自己的证书；没有证书：握手就过不了。
	for _, peer := range []string{"ops-from-pool", "publisher", ""} {
		if a, err := r.request(peer, http.MethodPost, "/v1/ops/rollback", "application/json", body); err == nil {
			t.Errorf("%q 握手过了：%d %s", peer, a.status, a.raw)
		}
	}
	r.untouched(before, "身份不对", true)
	if r.inPlace() != three() {
		t.Fatal("池被改了")
	}
	// 身份对的，同一个请求，做得成：上面的拒绝是因为身份，不是请求本身。
	if a := r.post(body); a.status != 200 {
		t.Fatalf("%d %s", a.status, a.raw)
	}
}

func TestRollbackPortIsClosedWithoutTheSwitch(t *testing.T) {
	r := startRollbackKeeper(t, false, nil)
	before := r.state()
	a := r.post(rollbackBody(1, 2, "switch is off"))
	if a.status != http.StatusNotFound || a.body["error"] != "rollback_disabled" || a.body["result"] != "rejected" {
		t.Fatalf("%d %s", a.status, a.raw)
	}
	// 别的方法也一样是 404（路径对没开的看守就是不存在），身份不对仍是 401，不泄露开关。
	if a, err := r.request("ops", http.MethodGet, "/v1/ops/rollback", "", nil); err != nil || a.status != http.StatusNotFound {
		t.Errorf("GET：%v %d", err, a.status)
	}
	if a, err := r.request("ops-other", http.MethodPost, "/v1/ops/rollback", "application/json", rollbackBody(1, 2, "x")); err != nil || a.status != http.StatusUnauthorized {
		t.Errorf("另一个身份：%v %d", err, a.status)
	}
	// 读路径照常。
	if list := r.mustGet("/v1/ops/releases"); list.status != 200 || list.body["current"] != float64(2) || list.body["rollback_enabled"] != false {
		t.Errorf("读路径：%d %s", list.status, list.raw)
	}
	r.untouched(before, "开关没开", true)
}

func (r *rollbackRig) mustGet(path string) rollbackAnswer {
	r.t.Helper()
	a, err := r.request("ops", http.MethodGet, path, "", nil)
	if err != nil {
		r.t.Fatal(err)
	}
	return a
}

func TestRollbackPortAcceptsOnlyPostAndNothingElseChanged(t *testing.T) {
	r := startRollbackKeeper(t, true, nil)
	before := r.state()
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete, http.MethodPatch, http.MethodHead} {
		a, err := r.request("ops", method, "/v1/ops/rollback", "application/json", rollbackBody(1, 2, "wrong method"))
		if err != nil || a.status != http.StatusMethodNotAllowed || a.header.Get("Allow") != "POST" {
			t.Errorf("%s：%v %d %v", method, err, a.status, a.header)
		}
	}
	// 读路径上的 POST 仍是 405；别的路径是 404；回滚路径的子路径、带斜杠的也是 404。
	for path, want := range map[string]int{
		"/v1/ops/releases": 405, "/v1/ops/releases/1/routes": 405, "/v1/ops/releases/1/diff": 405,
		"/v1/ops/rollback/": 404, "/v1/ops/rollback/1": 404, "/v1/ops/release": 404, "/v1/ops/rollbacks": 404, "/": 404,
	} {
		if a, err := r.request("ops", http.MethodPost, path, "application/json", rollbackBody(1, 2, "x")); err != nil || a.status != want {
			t.Errorf("POST %s：%v %d，应是 %d", path, err, a.status, want)
		}
	}
	r.untouched(before, "方法不对", true)
}

func TestRollbackPortRejectsBadRequestsBeforeTouchingAnything(t *testing.T) {
	r := startRollbackKeeper(t, true, nil)
	before := r.state()
	good := map[string]any{"to": 1, "expect_current": 2, "reason": "because", "by": rollbackBy}
	with := func(key string, value any) []byte {
		m := map[string]any{}
		for k, v := range good {
			m[k] = v
		}
		if value == nil {
			delete(m, key)
		} else {
			m[key] = value
		}
		raw, _ := json.Marshal(m)
		return raw
	}
	cases := map[string]struct {
		body []byte
		code string
	}{
		"不是 JSON":          {[]byte("not json"), "bad_request"},
		"空正文":              {nil, "bad_request"},
		"数组":               {[]byte("[]"), "bad_request"},
		"多余的字段":            {[]byte(`{"to":1,"expect_current":2,"reason":"r","by":"b","with_restart":true}`), "bad_request"},
		"后面还有数据":           {append(with("to", 1), []byte(`{"to":2}`)...), "bad_request"},
		"to 缺":             {with("to", nil), "bad_to"},
		"to 为 0":           {with("to", 0), "bad_to"},
		"to 为负":            {with("to", -1), "bad_request"},
		"to 是字符串":          {with("to", "1"), "bad_request"},
		"to 是小数":           {with("to", 1.5), "bad_request"},
		"expect_current 缺": {with("expect_current", nil), "bad_expect_current"},
		"expect_current 0": {with("expect_current", 0), "bad_expect_current"},
		"reason 缺":         {with("reason", nil), "bad_reason"},
		"reason 空":         {with("reason", ""), "bad_reason"},
		"reason 有换行":       {with("reason", "a\nb"), "bad_reason"},
		"reason 有制表符":      {with("reason", "a\tb"), "bad_reason"},
		"reason 有 NUL":     {with("reason", "a\x00b"), "bad_reason"},
		"reason 太长":        {with("reason", strings.Repeat("x", 513)), "bad_reason"},
		"by 缺":             {with("by", nil), "bad_by"},
		"by 空":             {with("by", ""), "bad_by"},
		"by 有换行":           {with("by", "a\nb"), "bad_by"},
		"by 太长":            {with("by", strings.Repeat("s", 129)), "bad_by"},
		"备注（谁加理由）太长":       {with("reason", strings.Repeat("x", 500)), "reason_too_long"},
		"正文超过上限":           {with("reason", strings.Repeat("x", 5000)), "bad_request"},
	}
	for name, c := range cases {
		a := r.post(c.body)
		if a.status != http.StatusBadRequest || a.body["result"] != "rejected" || a.body["error"] != c.code || a.body["pool_touched"] != false {
			t.Errorf("%s：%d %s，应是 400 %s", name, a.status, a.raw, c.code)
		}
	}
	// 内容类型不对。
	for _, contentType := range []string{"", "text/plain", "application/x-www-form-urlencoded"} {
		a, err := r.request("ops", http.MethodPost, "/v1/ops/rollback", contentType, rollbackBody(1, 2, "x"))
		if err != nil || a.status != http.StatusBadRequest || a.body["error"] != "bad_request" {
			t.Errorf("内容类型 %q：%v %d %s", contentType, err, a.status, a.raw)
		}
	}
	r.untouched(before, "请求不合格", true)
	// 刚好在上限上的理由是可以的：备注是 "ops-console (by): " 加理由，凑满 512 字节。
	reason := strings.Repeat("y", 512-len(rollbackNote(rollbackBy, "")))
	if a := r.post(rollbackBody(1, 2, reason)); a.status != 200 {
		t.Fatalf("长度刚好：%d %s", a.status, a.raw)
	}
}

// rollbackNote 是写进历史的备注（opsapi.BuildNote 的样子，这里独立写一遍：它是对外的格式）。
func rollbackNote(by, reason string) string { return "ops-console (" + by + "): " + reason }

// publishOnceTheKeeperHasLetGo：这个看守每 20 毫秒占一下池看一眼（Hold 不排队，被占着就是 ErrBusy），测试自己的命令行发布与它撞上时
// 一次都没有开始（池和历史都没被碰），得到的是「another publication to this pool is in progress」。要等的是池的锁，不是时间：
// 撞上了就重来，直到发布真的开始过；别的结果（包括这个发布自己的失败）原样交回。
func (r *rollbackRig) publishOnceTheKeeperHasLetGo(content string) result {
	r.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		out := r.publishH(content)
		if !strings.Contains(out.stdout+out.stderr, "another publication to this pool is in progress") || time.Now().After(deadline) {
			return out
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestRollbackPortRefusesWhatCannotBeRolledBackToAndLeavesThePoolAlone(t *testing.T) {
	r := startRollbackKeeper(t, true, nil)
	// 一条没有到过 ACTIVE 的发布：3 是 FAILED（池里加载不了）。
	if failed := r.publishOnceTheKeeperHasLetGo(onlyOffline); failed.code != exitRestored {
		t.Fatalf("%d %s%s", failed.code, failed.stdout, failed.stderr)
	}
	// 现在在用的仍是 2。
	cases := []struct {
		name   string
		to     uint64
		expect uint64
		status int
		code   string
	}{
		{"没有到过 ACTIVE 的", 3, 2, 422, "never_active"},
		{"没有这个编号", 9, 2, 404, "release_not_found"},
		{"就是现在放着的", 2, 2, 422, "already_current"},
		{"确认时看到的不是现在在用的（更旧）", 1, 1, 409, "current_changed"},
		{"确认时看到的不是现在在用的（不存在的）", 1, 7, 409, "current_changed"},
	}
	for _, c := range cases {
		before := r.state()
		a := r.post(rollbackBody(c.to, c.expect, "refuse "+c.name))
		if a.status != c.status || a.body["result"] != "rejected" || a.body["error"] != c.code || a.body["pool_touched"] != false {
			t.Errorf("%s：%d %s，应是 %d %s", c.name, a.status, a.raw, c.status, c.code)
		}
		if c.code == "current_changed" && a.body["current"] != float64(2) {
			t.Errorf("%s：应说明现在在用的是 2：%s", c.name, a.raw)
		}
		r.untouched(before, c.name, true)
	}
}

func TestRollbackPortWithAnUnreadableHistoryTouchesNothing(t *testing.T) {
	r := startRollbackKeeper(t, true, nil)
	before := r.state()
	// 存下的快照被改了：摘要对不上。
	path := filepath.Join(r.dir, "snapshots", id(two)+".yaml")
	if err := os.WriteFile(path, []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	tamperedLog := before.log
	a := r.post(rollbackBody(1, 2, "digest does not match"))
	if a.status != http.StatusUnprocessableEntity || a.body["result"] != "rejected" || a.body["error"] != "not_done" || a.body["pool_touched"] != false ||
		!strings.Contains(a.raw, "does not match its digest") {
		t.Fatalf("%d %s", a.status, a.raw)
	}
	// 快照文件不见了。
	_ = os.Remove(path)
	a = r.post(rollbackBody(1, 2, "snapshot is gone"))
	if a.status != http.StatusUnprocessableEntity || a.body["error"] != "not_done" || a.body["pool_touched"] != false {
		t.Fatalf("%d %s", a.status, a.raw)
	}
	if r.inPlace() != three() || r.log() != tamperedLog || r.state().commands != before.commands {
		t.Fatal("池或历史被碰过")
	}
	// 历史日志写坏了：读不成就不动手。
	if err := os.WriteFile(filepath.Join(r.dir, "releases.log"), []byte("{not json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	a = r.post(rollbackBody(1, 2, "log is damaged"))
	if a.status != http.StatusUnprocessableEntity || a.body["pool_touched"] != false || r.inPlace() != three() || r.state().commands != before.commands {
		t.Fatalf("%d %s", a.status, a.raw)
	}
	// 响应里没有路径。
	if strings.Contains(a.raw, r.dir) || strings.Contains(a.raw, r.poolDir) {
		t.Errorf("应答里有路径：%s", a.raw)
	}
}

func TestRollbackPortToWhatNeedsARestartIsRefused(t *testing.T) {
	h := newHistoryHarness(t)
	h.publishH(two)          // 1：45 秒
	h.restartH(needsRestart) // 2：90 秒（重启过），现在在用
	h.compose()
	opsCA := tlstest.NewCA(t, "ops console client CA")
	r := &rollbackRig{historyHarness: h, addr: freeAddress(t), opsCA: opsCA, peers: map[string]tlstest.Leaf{"ops": opsCA.Issue("ops", []string{opsConsoleID})}}
	r.k = h.keep(r.opsFlags(true)...)
	before := r.state()
	a := r.post(rollbackBody(1, 2, "needs a restart"))
	if a.status != http.StatusUnprocessableEntity || a.body["error"] != "restart_required" || a.body["pool_touched"] != false || r.inPlace() != needsRestart {
		t.Fatalf("%d %s", a.status, a.raw)
	}
	if restart, _ := a.body["restart"].([]any); len(restart) != 1 {
		t.Errorf("应列出不同的启动设置：%s", a.raw)
	}
	r.untouched(before, "要重启的回滚")
}

func TestRollbackPortToASnapshotTheImageCannotLoadIsRefusedUntouched(t *testing.T) {
	var h *historyHarness
	r := startRollbackKeeper(t, true, func(hh *historyHarness) dockerRunner {
		h = hh
		return func(ctx context.Context, env []string, argv ...string) (string, error) {
			if argv[0] == "inspect" && strings.Contains(argv[2], ".State.Running") {
				if content, err := os.ReadFile(h.docker.file()); err == nil && string(content) == two {
					return "false 1\n", nil
				}
			}
			return h.docker.run(ctx, env, argv...)
		}
	})
	before := r.state()
	a := r.post(rollbackBody(1, 2, "image cannot load it"))
	// 离线加载不了：挡在动手之前。离线加载用的临时容器起过又收了，所以 docker 的命令数不比较，其余都比较。
	if a.status != http.StatusUnprocessableEntity || a.body["error"] != "refused" || a.body["pool_touched"] != false || !strings.Contains(a.raw, "notAFieldOfARoute") {
		t.Fatalf("%d %s", a.status, a.raw)
	}
	after := r.state()
	if after.file != before.file || after.record != before.record || after.log != before.log || after.restarts != before.restarts {
		t.Errorf("池被碰过：%+v -> %+v", before, after)
	}
}

func TestRollbackPortSaysSoWhenTheNewSnapshotDoesNotTakeEffectAndIsTakenBack(t *testing.T) {
	r := startRollbackKeeper(t, true, nil)
	// 池里的网关现在加载不了 two（离线的临时网关仍然可以）：换上去，没有生效，上一份放回去。
	r.pool.mu.Lock()
	r.pool.refuses = append(r.pool.refuses, `"two"]`)
	r.pool.mu.Unlock()
	a := r.post(rollbackBody(1, 2, "pool will not take it"))
	if a.status != http.StatusUnprocessableEntity || a.body["result"] != "rejected" || a.body["error"] != "not_effective" || a.body["pool_touched"] != true || a.body["release"] != float64(3) {
		t.Fatalf("%d %s", a.status, a.raw)
	}
	if r.inPlace() != three() {
		t.Fatalf("上一份没有放回去：%q", r.inPlace())
	}
	if _, detail := r.release(3); detail.Release.State != "FAILED" {
		t.Fatalf("历史里这一条是 %s", detail.Release.State)
	}
}

func TestRollbackPortSaysUnknownWhenItCannotTellWhatHappened(t *testing.T) {
	// 目标（1）是读到之后回读口就不再回答的那种内容：换上去之后确认不了，放回去也确认不了。
	r := startRollbackKeeperWith(t, true, silences, nil)
	r.timeout = "300ms"
	before := r.log()
	a := r.post(rollbackBody(1, 2, "pool goes quiet"))
	if a.status != http.StatusInternalServerError || a.body["result"] != "unknown" || a.body["outcome"] != "UNKNOWN" || a.body["release"] != float64(3) {
		t.Fatalf("%d %s", a.status, a.raw)
	}
	position, _ := a.body["history"].(map[string]any)
	if position["release"] != float64(3) || position["state"] != "UNKNOWN" {
		t.Errorf("应如实给出历史记到哪一步：%s", a.raw)
	}
	if strings.Contains(a.raw, r.dir) || strings.Contains(a.raw, r.poolDir) {
		t.Errorf("应答里有路径：%s", a.raw)
	}
	if r.log() == before {
		t.Error("历史里应有这一条")
	}
}

func TestRollbackPortSaysUnknownWhenTheHistoryFailsAfterItBegan(t *testing.T) {
	r := startRollbackKeeper(t, true, nil)
	// 回滚写历史：1 开一条，2 APPLYING（写不进去：这一步不做）。
	r.failWrites(0, 2)
	a := r.post(rollbackBody(1, 2, "history breaks"))
	if a.status != http.StatusInternalServerError || a.body["result"] != "unknown" || a.body["release"] != float64(3) {
		t.Fatalf("%d %s", a.status, a.raw)
	}
	position, _ := a.body["history"].(map[string]any)
	if position["state"] != "STAGED" {
		t.Errorf("历史停在 STAGED：%s", a.raw)
	}
	if r.inPlace() != three() {
		t.Error("APPLYING 没写成，不该换文件")
	}
}

func TestRollbackPortReportsAnActiveLineThatCouldNotBeWritten(t *testing.T) {
	r := startRollbackKeeper(t, true, nil)
	// 开、APPLYING、OBSERVING 都写成，ACTIVE 那一行写不进去：池已经在用目标，历史停在 OBSERVING。
	r.failWrites(0, 4)
	a := r.post(rollbackBody(1, 2, "last line fails"))
	if a.status != 200 || a.body["result"] != "done" || a.body["outcome"] != "ACTIVE_NOT_RECORDED" || a.body["history_complete"] != false || a.body["release"] != float64(3) ||
		a.body["snapshot_id"] != id(two) {
		t.Fatalf("%d %s", a.status, a.raw)
	}
	if r.inPlace() != two {
		t.Fatal("池里应是目标")
	}
}

func TestRollbackPortIsRefusedWhileAnotherPublicationHoldsThePool(t *testing.T) {
	short(t)
	r := startRollbackKeeper(t, true, nil)
	// 另一次发布（或看守自己的对账）占着池：用的就是它们用的那把锁。
	delivery, err := directory.New(r.poolDir, configFile)
	if err != nil {
		t.Fatal(err)
	}
	release, err := delivery.Hold(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	before := r.state()
	a := r.post(rollbackBody(1, 2, "pool is busy"))
	if a.status != http.StatusConflict || a.body["result"] != "rejected" || a.body["error"] != "busy" || a.body["pool_touched"] != false {
		t.Fatalf("%d %s", a.status, a.raw)
	}
	r.untouched(before, "池被占着", true)
	release()
	// 放开之后同一个请求做得成。
	if a := r.post(rollbackBody(1, 2, "pool is free")); a.status != 200 {
		t.Fatalf("%d %s", a.status, a.raw)
	}
}

// short 让「池被占着」的等待在测试里只有一眼，不然每个 busy 的用例要多等 3 秒。
func short(t *testing.T) {
	old := busyWait
	busyWait = 100 * time.Millisecond
	t.Cleanup(func() { busyWait = old })
}

func TestRollbackPortWithTwoRequestsAtOnceOnlyOneRuns(t *testing.T) {
	short(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	r := startRollbackKeeper(t, true, func(h *historyHarness) dockerRunner {
		return func(ctx context.Context, env []string, argv ...string) (string, error) {
			if argv[0] == "run" {
				// 第一个回滚的离线加载停在这里，直到测试放它走：这时它占着池。
				once.Do(func() { close(entered) })
				<-release
			}
			return h.docker.run(ctx, env, argv...)
		}
	})
	first := make(chan rollbackAnswer, 1)
	go func() { first <- r.post(rollbackBody(1, 2, "first")) }()
	select {
	case <-entered:
	case <-time.After(20 * time.Second):
		t.Fatal("第一个回滚没有开始")
	}
	before := r.log()
	second := r.post(rollbackBody(1, 2, "second"))
	if second.status != http.StatusConflict || second.body["error"] != "busy" || second.body["pool_touched"] != false || r.log() != before {
		t.Fatalf("第二个：%d %s", second.status, second.raw)
	}
	close(release)
	select {
	case a := <-first:
		if a.status != 200 || a.body["release"] != float64(3) {
			t.Fatalf("第一个：%d %s", a.status, a.raw)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("第一个回滚没有结束")
	}
	if r.inPlace() != two || strings.Count(r.log(), `"command":"rollback"`) != 1 {
		t.Fatalf("应只执行了一次：%q", r.inPlace())
	}
}

func TestRollbackPortStaleConfirmationIsCheckedInsideThePoolsLock(t *testing.T) {
	// expect_current 是在占着池之后核对的：两个确认过同一个「现在在用的」的操作员，先到的做成，后到的 409，
	// 即使后到的请求在先到的做完之后才拿到锁。
	r := startRollbackKeeper(t, true, nil)
	if a := r.post(rollbackBody(1, 2, "operator A")); a.status != 200 {
		t.Fatalf("%d %s", a.status, a.raw)
	}
	before := r.state()
	a := r.post(rollbackBody(2, 2, "operator B saw release 2"))
	if a.status != http.StatusConflict || a.body["error"] != "current_changed" || a.body["current"] != float64(3) {
		t.Fatalf("%d %s", a.status, a.raw)
	}
	r.untouched(before, "过期的确认", true)
}

func TestKeepRollbackFlagsAreCheckedTogether(t *testing.T) {
	h := newHarness(t)
	ca := tlstest.NewCA(t, "ops console client CA")
	server := h.ca.Issue("keeper-ops-server", nil, opsServer)
	ops := []string{"--ops-listen", "127.0.0.1:19999", "--ops-client-ca", ca.File(), "--ops-identity", opsConsoleID, "--ops-tls-cert", server.CertFile, "--ops-tls-key", server.KeyFile}
	staging := []string{"--image", image, "--staging-publish", h.stageAddr, "--staging-container-port", "8443",
		"--staging-tls-dir", h.tlsDir, "--staging-work-dir", h.workDir, "--staging-name", "scratch"}
	history := []string{"--history-dir", t.TempDir(), "--pool", "main"}
	join := func(parts ...[]string) []string {
		out := append([]string(nil), h.keepArgs()...)
		for _, p := range parts {
			out = append(out, p...)
		}
		return out
	}
	usage := func(name string, args []string, want string) {
		t.Helper()
		var stderr bytes.Buffer
		if code := run(context.Background(), args, io.Discard, &stderr, nil); code != exitUsage || !strings.Contains(stderr.String(), want) {
			t.Errorf("%s：退出码 %d，%q，应含 %q", name, code, stderr.String(), want)
		}
	}
	allow := []string{"--ops-allow-rollback"}
	usage("没有操作员口", join(history, staging, allow), "needs the operator port")
	usage("没有历史", join(ops, staging, allow, []string{"--pool", "main"}), "--history-dir")
	usage("没有离线加载的参数", join(ops, history, allow), "--image")
	usage("时限为 0", join(ops, history, staging, allow, []string{"--ops-rollback-timeout", "0s"}), "--ops-rollback-timeout")
	// 不开回滚时，回滚的参数给了也不算错（变量展开可能给空串），读口照常。
	var stderr bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	h.compose()
	go func() { done <- run(ctx, join(ops[:0:0], ops, history, staging), io.Discard, &stderr, h.docker.run) }()
	time.Sleep(300 * time.Millisecond)
	cancel()
	if code := <-done; code != exitActive {
		t.Errorf("不开回滚：退出码 %d %q", code, stderr.String())
	}
}

// 确认处要的「回滚后会增、删、改的路由」不用新读口：release 写目标，against 写现在在用的。方向在这里钉死：
// seedHistory 里现在在用的是 4（A：四条路由），2 是 B（去掉了 whoami，超时改成 5s）。回滚到 2 会删掉 whoami、改三条的超时，不会加。
func TestTheDifferenceBehindTheConfirmationIsTheTargetAgainstWhatIsInUse(t *testing.T) {
	o := startOpsKeeper(t, true)
	list := o.must("ops", "/v1/ops/releases").json(t)
	if list["current"] != float64(4) {
		t.Fatalf("现在在用的应是 4：%v", list["current"])
	}
	diff := o.must("ops", "/v1/ops/releases/2/diff?against=4").json(t)
	d := diff["diff"].(map[string]any)
	removed := d["removed"].([]any)
	if diff["against"] != float64(4) || len(removed) != 1 || removed[0].(map[string]any)["name"] != "wanbexpress-whoami-get" || len(d["added"].([]any)) != 0 || len(d["changed"].([]any)) != 3 {
		t.Fatalf("回滚到 2 会删掉 whoami、改三条：%v", diff)
	}
	// 反过来写（release 是在用的、against 是目标）说的是另一件事：从目标走到现在在用的。
	reversed := o.must("ops", "/v1/ops/releases/4/diff?against=2").json(t)["diff"].(map[string]any)
	if len(reversed["added"].([]any)) != 1 || len(reversed["removed"].([]any)) != 0 {
		t.Fatalf("反方向应是增加 whoami：%v", reversed)
	}
}
