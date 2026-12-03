package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"go.idp.xyz/idp-gateway/internal/platform/workloadtls/tlstest"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// admin 以 peer 的身份调管理接口；payload 非 nil 时当 JSON 正文发。
func (h *harness) admin(peer, method, path string, payload any) answer {
	h.t.Helper()
	var body []byte
	headers := [][2]string{}
	if payload != nil {
		var err error
		if body, err = json.Marshal(payload); err != nil {
			h.t.Fatal(err)
		}
		headers = append(headers, [2]string{"Content-Type", "application/json"})
	}
	a, err := h.askAt(h.adminURL, peer, method, path, headers, body)
	if err != nil {
		h.t.Fatal(err)
	}
	return a
}

type obj = map[string]any

func (h *harness) block(payload obj) answer {
	return h.admin("console", http.MethodPost, "/v1/ops/blocks", payload)
}

func (h *harness) changeLines() []obj {
	raw, err := os.ReadFile(h.changes)
	if err != nil {
		h.t.Fatal(err)
	}
	var out []obj
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		var m obj
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			h.t.Fatalf("changes.jsonl 不是 JSON：%q", line)
		}
		out = append(out, m)
	}
	return out
}

func TestAdminOnlyTheConsoleIdentityIsServed(t *testing.T) {
	h := newHarness(t).start()
	for _, path := range []string{"/v1/ops/blocks", "/v1/ops/limits"} {
		if a := h.admin("console", http.MethodGet, path, nil); a.status != http.StatusOK {
			t.Fatalf("%s：%d %s", path, a.status, a.body)
		}
	}
	// 网关的身份、别的工作负载、没有 URI 的证书：握手成功，一律 401，并且什么也没改。
	for _, peer := range []string{"gateway", "other", "anonymous", "two-names"} {
		for _, call := range []struct {
			method, path string
			payload      any
		}{
			{http.MethodGet, "/v1/ops/blocks", nil},
			{http.MethodGet, "/v1/ops/limits", nil},
			{http.MethodPost, "/v1/ops/blocks", obj{"kind": "subject", "value": "client-a", "reason": "r", "by": "u"}},
		} {
			if a := h.admin(peer, call.method, call.path, call.payload); a.status != http.StatusUnauthorized {
				t.Errorf("%s %s %s：%d %s", peer, call.method, call.path, a.status, a.body)
			}
		}
	}
	// 没有证书、或不是信任域签的：握手失败。
	for _, peer := range []string{"", "rogue-gateway"} {
		if a, err := h.askAt(h.adminURL, peer, http.MethodGet, "/v1/ops/blocks", nil, nil); err == nil {
			t.Errorf("%q：握手竟然成功了：%d", peer, a.status)
		}
	}
	// 反过来：控制台的证书调不了网关那一路。
	if a := h.admin("console", http.MethodGet, "/v1/ops/blocks", nil); a.status != http.StatusOK {
		t.Fatal(a.status)
	}
	a, err := h.ask("console", http.MethodGet, "/v1/limit", [][2]string{{"X-Idp-Verified-Subject", "client-a"}, {"X-Idp-Backend", "shipment"}, {"X-Idp-Route-Id", "shipment-get"}})
	if err != nil || a.status != http.StatusUnauthorized {
		t.Fatalf("控制台的证书走到了判定口：%v %d", err, a.status)
	}
	// 管理路径不在网关那一路上。
	if a, err := h.ask("gateway", http.MethodGet, "/v1/ops/blocks", nil); err != nil || a.status != http.StatusNotFound {
		t.Fatalf("%v %d", err, a.status)
	}
	if lines := h.changeLines(); len(lines) != 0 {
		t.Fatalf("被拒的调用留下了改动记录：%v", lines)
	}
	if !strings.Contains(h.logs.String(), `"caller":"`+otherID+`"`) {
		t.Fatalf("没有记下被拒的身份：%s", h.logs)
	}
}

func TestAdminWritesNeedAReasonAndABy(t *testing.T) {
	h := newHarness(t).start()
	for name, payload := range map[string]obj{
		"没有理由":   {"kind": "subject", "value": "client-a", "by": "op-1"},
		"理由是空白":  {"kind": "subject", "value": "client-a", "by": "op-1", "reason": "  "},
		"没有操作者":  {"kind": "subject", "value": "client-a", "reason": "r"},
		"理由带换行":  {"kind": "subject", "value": "client-a", "by": "op-1", "reason": "a\nb"},
		"种类不认识":  {"kind": "ip", "value": "1.2.3.4", "by": "op-1", "reason": "r"},
		"主体形状错":  {"kind": "subject", "value": "a b", "by": "op-1", "reason": "r"},
		"不认识的字段": {"kind": "subject", "value": "client-a", "by": "op-1", "reason": "r", "x": 1},
		"到期已过":   {"kind": "subject", "value": "client-a", "by": "op-1", "reason": "r", "expires_at": "2020-01-01T00:00:00Z"},
		"到期不是时间": {"kind": "subject", "value": "client-a", "by": "op-1", "reason": "r", "expires_at": "soon"},
	} {
		if a := h.block(payload); a.status != http.StatusBadRequest {
			t.Errorf("%s：%d %s", name, a.status, a.body)
		}
	}
	if a := h.admin("console", http.MethodPost, "/v1/ops/blocks/remove", obj{"id": "blk-x", "by": "op-1"}); a.status != http.StatusBadRequest {
		t.Errorf("解封没有理由：%d %s", a.status, a.body)
	}
	rule := obj{"id": "r1", "key_dimensions": []string{"backend"}, "max_requests": 1, "window_seconds": 60}
	for name, payload := range map[string]obj{
		"改限额没有理由":  {"rule": rule, "expected_version": "v1", "by": "op-1"},
		"改限额没有操作者": {"rule": rule, "expected_version": "v1", "reason": "r"},
		"改限额没有版本":  {"rule": rule, "by": "op-1", "reason": "r"},
		"没有规则":     {"expected_version": "v1", "by": "op-1", "reason": "r"},
		"规则有不认识的字段": {"rule": obj{"id": "r1", "key_dimensions": []string{"backend"}, "max_requests": 1, "window_seconds": 60, "x": 1},
			"expected_version": "v1", "by": "op-1", "reason": "r"},
	} {
		if a := h.admin("console", http.MethodPost, "/v1/ops/limits/upsert_rule", payload); a.status != http.StatusBadRequest {
			t.Errorf("%s：%d %s", name, a.status, a.body)
		}
	}
	// 不是 JSON 的内容类型。
	a, err := h.askAt(h.adminURL, "console", http.MethodPost, "/v1/ops/blocks", [][2]string{{"Content-Type", "text/plain"}}, []byte(`{}`))
	if err != nil || a.status != http.StatusUnsupportedMediaType {
		t.Errorf("%v %d", err, a.status)
	}
	if lines := h.changeLines(); len(lines) != 0 {
		t.Fatalf("被拒的请求留下了改动记录：%v", lines)
	}
	if got := h.admin("console", http.MethodGet, "/v1/ops/blocks", nil).json(t)["blocks"].([]any); len(got) != 0 {
		t.Fatalf("被拒的请求加了封禁：%v", got)
	}
	if a := h.admin("console", http.MethodGet, "/v1/ops/limits", nil); a.json(t)["version"] != "v1" {
		t.Fatalf("被拒的请求改了限额：%s", a.body)
	}
}

// 写应答返回之后的下一个请求就是 403，不是「很快」。
func TestBlockTakesEffectOnTheNextRequest(t *testing.T) {
	h := newHarness(t).start()
	for i := 0; i < 5; i++ {
		if a := h.limit("client-a"); a.status != http.StatusOK && a.status != http.StatusTooManyRequests {
			t.Fatal(a.status)
		}
	}
	// 另一个后端上封 client-b：不影响 shipment。
	a := h.block(obj{"kind": "subject", "value": "client-b", "backend": "billing", "by": "op-1", "reason": "r"})
	if a.status != http.StatusOK {
		t.Fatalf("%d %s", a.status, a.body)
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var late []int
	var mu sync.Mutex
	wg.Add(1)
	go func() { // 另一个调用方在整个过程里照常（429 也算照常，总量是 5，会用完）
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			if r := h.limit("client-z"); r.header.Get("X-Idp-Reason") == "CALLER_BLOCKED" {
				mu.Lock()
				late = append(late, r.status)
				mu.Unlock()
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	defer func() { close(stop); wg.Wait() }()

	written := h.block(obj{"kind": "subject", "value": "client-a", "by": "op-1", "reason": "滥用"})
	if written.status != http.StatusOK {
		t.Fatalf("%d %s", written.status, written.body)
	}
	for i := 0; i < 10; i++ {
		blocked := h.limit("client-a")
		body := blocked.json(t)
		if blocked.status != http.StatusForbidden || blocked.header.Get("X-Idp-Reason") != "CALLER_BLOCKED" || body["reason_code"] != "CALLER_BLOCKED" ||
			body["result"] != "DENY" || blocked.header.Get("X-Idp-Decision-Id") == "" || body["decision_id"] != blocked.header.Get("X-Idp-Decision-Id") ||
			blocked.header.Get("Retry-After") != "" {
			t.Fatalf("第 %d 个：%d %s %v", i, blocked.status, blocked.body, blocked.header)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(late) != 0 {
		t.Fatalf("没封的调用方被拦了：%v", late)
	}
	// 判定日志里有 block_id。
	found := false
	for _, line := range h.logLines() {
		if line["reason"] == "CALLER_BLOCKED" && line["block_id"] != nil && line["subject"] == "client-a" {
			found = true
		}
	}
	if !found {
		t.Fatalf("判定日志没有 block_id：%s", h.logs)
	}
}

func TestBlockScopes(t *testing.T) {
	h := newHarness(t).start()
	if a := h.block(obj{"kind": "tenant", "value": "tenant-red", "by": "op-1", "reason": "r"}); a.status != http.StatusOK {
		t.Fatal(a.body)
	}
	if a := h.block(obj{"kind": "subject", "value": "client-s", "backend": "billing", "by": "op-1", "reason": "r"}); a.status != http.StatusOK {
		t.Fatal(a.body)
	}
	in := func(subject, tenant, backend string) answer {
		headers := [][2]string{{"X-Idp-Verified-Subject", subject}, {"X-Idp-Backend", backend}, {"X-Idp-Route-Id", "shipment-get"}}
		if tenant != "" {
			headers = append(headers, [2]string{"X-Idp-Verified-Tenant", tenant})
		}
		a, err := h.ask("gateway", http.MethodGet, "/v1/limit", headers)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	blocked := func(a answer) bool { return a.header.Get("X-Idp-Reason") == "CALLER_BLOCKED" }
	if !blocked(in("anyone", "tenant-red", "shipment")) || !blocked(in("someone-else", "tenant-red", "billing")) {
		t.Fatal("租户封禁没有拦住它名下的调用方")
	}
	if blocked(in("anyone", "tenant-blue", "shipment")) || blocked(in("anyone", "", "shipment")) {
		t.Fatal("租户封禁拦了别人")
	}
	if !blocked(in("client-s", "tenant-blue", "billing")) {
		t.Fatal("带后端的主体封禁没拦住那个后端")
	}
	if blocked(in("client-s", "tenant-blue", "shipment")) || blocked(in("client-t", "tenant-blue", "billing")) {
		t.Fatal("带后端的主体封禁拦多了")
	}
}

func TestBlockedRequestsChargeNothingAndUnblockRestoresTheQuota(t *testing.T) {
	h := newHarness(t).start()
	a := h.block(obj{"kind": "subject", "value": "client-a", "by": "op-1", "reason": "r"})
	id := a.json(t)["block"].(obj)["id"].(string)
	for i := 0; i < 20; i++ {
		if r := h.limit("client-a"); r.status != http.StatusForbidden {
			t.Fatalf("%d", r.status)
		}
	}
	if r := h.admin("console", http.MethodPost, "/v1/ops/blocks/remove", obj{"id": id, "by": "op-2", "reason": "误封"}); r.status != http.StatusOK {
		t.Fatalf("%d %s", r.status, r.body)
	}
	// 解封之后额度是完整的 3 个（20 个被拒的请求一个也没扣）。
	for i := 1; i <= 3; i++ {
		if r := h.limit("client-a"); r.status != http.StatusOK {
			t.Fatalf("第 %d 个：%d %s", i, r.status, r.body)
		}
	}
	if r := h.limit("client-a"); r.status != http.StatusTooManyRequests {
		t.Fatalf("%d", r.status)
	}
	if r := h.admin("console", http.MethodPost, "/v1/ops/blocks/remove", obj{"id": id, "by": "op-2", "reason": "再删"}); r.status != http.StatusNotFound {
		t.Fatalf("删不存在的：%d", r.status)
	}
}

func TestDuplicateBlockAndExpiry(t *testing.T) {
	h := newHarness(t).start()
	ok := h.block(obj{"kind": "subject", "value": "client-a", "by": "op-1", "reason": "r"})
	dup := h.block(obj{"kind": "subject", "value": "client-a", "by": "op-1", "reason": "again"})
	if ok.status != http.StatusOK || dup.status != http.StatusConflict || dup.json(t)["error"] != "already_blocked" {
		t.Fatalf("%d %d %s", ok.status, dup.status, dup.body)
	}
	expires := time.Now().Add(1500 * time.Millisecond).UTC().Format(time.RFC3339Nano)
	if a := h.block(obj{"kind": "subject", "value": "client-e", "by": "op-1", "reason": "短期", "expires_at": expires}); a.status != http.StatusOK {
		t.Fatalf("%d %s", a.status, a.body)
	}
	if r := h.limit("client-e"); r.status != http.StatusForbidden {
		t.Fatalf("到期之前：%d", r.status)
	}
	time.Sleep(1700 * time.Millisecond)
	if r := h.limit("client-e"); r.status != http.StatusOK {
		t.Fatalf("到期之后还在拦：%d %s", r.status, r.body)
	}
	list := h.admin("console", http.MethodGet, "/v1/ops/blocks", nil).json(t)["blocks"].([]any)
	expired := 0
	for _, item := range list {
		if item.(obj)["expired"] == true {
			expired++
		}
	}
	if len(list) != 2 || expired != 1 {
		t.Fatalf("列表：%v", list)
	}
}

func TestRestartKeepsBlocksAndTheChangesLog(t *testing.T) {
	h := newHarness(t)
	h.start()
	if a := h.block(obj{"kind": "subject", "value": "client-a", "by": "op-1", "reason": "r"}); a.status != http.StatusOK {
		t.Fatal(a.body)
	}
	// 同一份文件再起一个实例（上一个在 Cleanup 里才停；两个实例共用同一份文件正是锁文件要应付的）。
	second := &harness{t: t, ca: h.ca, server: h.server, peers: h.peers, limits: h.limits, blocks: h.blocks, changes: h.changes, logs: &lockedBuffer{}}
	second.start()
	if a := second.limit("client-a"); a.status != http.StatusForbidden {
		t.Fatalf("重启之后封禁不在了：%d", a.status)
	}
}

func TestBlockFileUnreadableAtStartRefusesAndAtRunTimeKeepsThePrevious(t *testing.T) {
	h := newHarness(t)
	for name, content := range map[string]string{"坏 JSON": `{`, "没有 entries": `{}`} {
		if err := os.WriteFile(h.blocks, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := run(ctx, h.args("127.0.0.1:0"), io.Discard, nil)
		cancel()
		if err == nil || !strings.Contains(err.Error(), "blocks") {
			t.Errorf("%s：%v", name, err)
		}
	}
	if err := os.Remove(h.blocks); err != nil {
		t.Fatal(err)
	}
	if err := run(context.Background(), h.args("127.0.0.1:0"), io.Discard, nil); err == nil || !strings.Contains(err.Error(), "blocks") {
		t.Errorf("文件丢了：%v", err)
	}
	if err := os.WriteFile(h.blocks, []byte(`{"entries":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	h.start()
	if a := h.block(obj{"kind": "subject", "value": "client-a", "by": "op-1", "reason": "r"}); a.status != http.StatusOK {
		t.Fatal(a.body)
	}
	tmp := h.blocks + ".new"
	if err := os.WriteFile(tmp, []byte(`{`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, h.blocks); err != nil {
		t.Fatal(err)
	}
	if a := h.limit("client-a"); a.status != http.StatusForbidden {
		t.Fatalf("运行中文件读不成，没有沿用上一份：%d", a.status)
	}
}

func TestStartRefusesTheGatewayIdentityOnTheAdminPort(t *testing.T) {
	h := newHarness(t)
	args := h.args("127.0.0.1:0")
	for i, a := range args {
		if a == "--admin-identity" {
			args[i+1] = gatewayID
		}
	}
	if err := run(context.Background(), args, io.Discard, nil); err == nil || !strings.Contains(err.Error(), "admin-identity") {
		t.Fatalf("%v", err)
	}
}

func TestLimitsThroughTheAdminAPI(t *testing.T) {
	h := newHarness(t).start()
	read := h.admin("console", http.MethodGet, "/v1/ops/limits", nil).json(t)
	if read["version"] != "v1" || read["last_load_error"] != nil || len(read["rules"].([]any)) != 2 || read["read_at"] == "" {
		t.Fatalf("%v", read)
	}
	upsert := func(rule obj, version string) answer {
		return h.admin("console", http.MethodPost, "/v1/ops/limits/upsert_rule",
			obj{"rule": rule, "expected_version": version, "by": "op-1", "reason": "调限额"})
	}
	// 把 client-a 用掉，再换规则：新表的桶是满的。
	for i := 0; i < 3; i++ {
		h.limit("client-a")
	}
	if h.limit("client-a").status != http.StatusTooManyRequests {
		t.Fatal("起初就该被限")
	}
	a := upsert(obj{"id": "per-caller", "key_dimensions": []string{"backend", "subject"}, "max_requests": 50, "window_seconds": 3600}, "v1")
	body := a.json(t)
	if a.status != http.StatusOK || body["version"] != "console-1" || body["previous_version"] != "v1" || body["before"].(obj)["max_requests"] != float64(3) {
		t.Fatalf("%d %s", a.status, a.body)
	}
	// 写应答之后的第一个请求就用新规则。
	if r := h.limit("client-a"); r.status != http.StatusOK {
		t.Fatalf("新规则没有立刻生效：%d %s", r.status, r.body)
	}
	if stale := upsert(obj{"id": "x", "key_dimensions": []string{"backend"}, "max_requests": 1, "window_seconds": 1}, "v1"); stale.status != http.StatusConflict ||
		stale.json(t)["error"] != "version_conflict" || stale.json(t)["current_version"] != "console-1" {
		t.Fatalf("%d %s", stale.status, stale.body)
	}
	raw, _ := os.ReadFile(h.limits)
	invalid := upsert(obj{"id": "y", "key_dimensions": []string{"backend"}, "max_requests": 0, "window_seconds": 1}, "console-1")
	if invalid.status != http.StatusUnprocessableEntity || invalid.json(t)["error"] != "invalid_rules" {
		t.Fatalf("%d %s", invalid.status, invalid.body)
	}
	if after, _ := os.ReadFile(h.limits); !bytes.Equal(raw, after) {
		t.Fatal("非法的规则动了文件")
	}
	removed := h.admin("console", http.MethodPost, "/v1/ops/limits/remove_rule", obj{"id": "per-backend", "expected_version": "console-1", "by": "op-1", "reason": "不要了"})
	if removed.status != http.StatusOK || removed.json(t)["version"] != "console-2" || removed.json(t)["after"] != nil {
		t.Fatalf("%d %s", removed.status, removed.body)
	}
	if r := h.admin("console", http.MethodPost, "/v1/ops/limits/remove_rule", obj{"id": "per-backend", "expected_version": "console-2", "by": "op-1", "reason": "再删"}); r.status != http.StatusNotFound {
		t.Fatalf("%d", r.status)
	}
	// 文件里就是这个版本。
	if text, _ := os.ReadFile(h.limits); !strings.Contains(string(text), `"version": "console-2"`) {
		t.Fatalf("%s", text)
	}
}

// 两个并发的 upsert 带同一个 expected_version：一个 200，一个 409。
func TestConcurrentUpsertsOverHTTP(t *testing.T) {
	h := newHarness(t).start()
	var wg sync.WaitGroup
	status := make([]int, 2)
	for i := range status {
		wg.Add(1)
		go func() {
			defer wg.Done()
			status[i] = h.admin("console", http.MethodPost, "/v1/ops/limits/upsert_rule", obj{
				"rule":             obj{"id": fmt.Sprintf("r%d", i), "key_dimensions": []string{"backend"}, "max_requests": 5, "window_seconds": 60},
				"expected_version": "v1", "by": "op-1", "reason": "并发"}).status
		}()
	}
	wg.Wait()
	if !(status[0] == 200 && status[1] == 409 || status[0] == 409 && status[1] == 200) {
		t.Fatalf("两个并发请求的状态：%v", status)
	}
}

// replaces 端到端：一个客户在一个后端上比共用的多，其余不变。
func TestReplacesGivesOneCustomerMoreAndNobodyElse(t *testing.T) {
	h := newHarness(t).start()
	a := h.admin("console", http.MethodPost, "/v1/ops/limits/upsert_rule", obj{
		"rule": obj{"id": "vip-caller", "key_dimensions": []string{"subject", "backend"}, "max_requests": 8, "window_seconds": 3600,
			"match": obj{"tenant": "tenant-vip", "backend": "shipment"}, "replaces": []string{"per-caller"}},
		"expected_version": "v1", "by": "op-1", "reason": "大客户"})
	if a.status != http.StatusOK {
		t.Fatalf("%d %s", a.status, a.body)
	}
	// 总量 5 个/后端是另一条规则，换成大一点免得它挡住这个用例。
	if a := h.admin("console", http.MethodPost, "/v1/ops/limits/upsert_rule", obj{
		"rule":             obj{"id": "per-backend", "key_dimensions": []string{"backend"}, "max_requests": 1000, "window_seconds": 3600},
		"expected_version": "console-1", "by": "op-1", "reason": "放开总量"}); a.status != http.StatusOK {
		t.Fatalf("%d %s", a.status, a.body)
	}
	count := func(subject, tenant, backend string) int {
		n := 0
		for ; n < 20; n++ {
			headers := [][2]string{{"X-Idp-Verified-Subject", subject}, {"X-Idp-Backend", backend}, {"X-Idp-Route-Id", "shipment-get"}, {"X-Idp-Verified-Tenant", tenant}}
			r, err := h.ask("gateway", http.MethodGet, "/v1/limit", headers)
			if err != nil {
				t.Fatal(err)
			}
			if r.status != http.StatusOK {
				break
			}
		}
		return n
	}
	if got := count("vip-1", "tenant-vip", "shipment"); got != 8 {
		t.Errorf("大客户在 shipment 上得到 %d 个，要 8", got)
	}
	if got := count("plain-1", "tenant-blue", "shipment"); got != 3 {
		t.Errorf("别的客户得到 %d 个，要 3（共用的）", got)
	}
	if got := count("vip-2", "tenant-vip", "billing"); got != 3 {
		t.Errorf("大客户在别的后端上得到 %d 个，要 3", got)
	}
	// 被取代的共用规则删不掉，除非先删取代它的那条。
	if r := h.admin("console", http.MethodPost, "/v1/ops/limits/remove_rule", obj{"id": "per-caller", "expected_version": "console-2", "by": "op-1", "reason": "r"}); r.status != http.StatusUnprocessableEntity {
		t.Fatalf("%d %s", r.status, r.body)
	}
}

func TestEveryWriteIsAppendedToTheChangesLog(t *testing.T) {
	h := newHarness(t).start()
	added := h.block(obj{"kind": "tenant", "value": "tenant-red", "backend": "shipment", "by": "op-1", "reason": "投诉"}).json(t)["block"].(obj)
	h.admin("console", http.MethodPost, "/v1/ops/limits/upsert_rule", obj{
		"rule":             obj{"id": "extra", "key_dimensions": []string{"backend"}, "max_requests": 9, "window_seconds": 60},
		"expected_version": "v1", "by": "op-2", "reason": "加一条"})
	h.admin("console", http.MethodPost, "/v1/ops/blocks/remove", obj{"id": added["id"], "by": "op-3", "reason": "误封"})
	h.admin("console", http.MethodPost, "/v1/ops/limits/remove_rule", obj{"id": "extra", "expected_version": "console-1", "by": "op-4", "reason": "拿掉"})
	// 被拒的写不记。
	h.block(obj{"kind": "tenant", "value": "tenant-red", "by": "op-5"})
	h.admin("console", http.MethodPost, "/v1/ops/limits/upsert_rule", obj{"rule": obj{"id": "z"}, "expected_version": "v1", "by": "op-5", "reason": "r"})

	lines := h.changeLines()
	if len(lines) != 4 {
		t.Fatalf("%d 行：%v", len(lines), lines)
	}
	want := []struct{ op, by, reason string }{{"add_block", "op-1", "投诉"}, {"upsert_rule", "op-2", "加一条"}, {"remove_block", "op-3", "误封"}, {"remove_rule", "op-4", "拿掉"}}
	for i, w := range want {
		l := lines[i]
		if l["operation"] != w.op || l["by"] != w.by || l["reason"] != w.reason || l["time"] == "" || l["persisted"] != true {
			t.Errorf("第 %d 行：%v", i, l)
		}
	}
	if lines[0]["before"] != nil || lines[0]["after"].(obj)["value"] != "tenant-red" || lines[0]["after"].(obj)["backend"] != "shipment" {
		t.Errorf("add_block 的前后：%v", lines[0])
	}
	if lines[1]["before"] != nil || lines[1]["after"].(obj)["id"] != "extra" || lines[1]["version"] != "console-1" {
		t.Errorf("upsert_rule 的前后：%v", lines[1])
	}
	if lines[2]["before"].(obj)["id"] != added["id"] || lines[2]["after"] != nil {
		t.Errorf("remove_block 的前后：%v", lines[2])
	}
	if lines[3]["before"].(obj)["id"] != "extra" || lines[3]["after"] != nil || lines[3]["version"] != "console-2" {
		t.Errorf("remove_rule 的前后：%v", lines[3])
	}
	info, _ := os.Stat(h.changes)
	if info.Mode().Perm() != 0o600 {
		t.Errorf("changes.jsonl 的权限 %v", info.Mode().Perm())
	}
}

func TestCheckMode(t *testing.T) {
	h := newHarness(t)
	var out, errOut bytes.Buffer
	if code := check([]string{"--limits", h.limits}, &out, &errOut); code != 0 || !strings.Contains(out.String(), "version v1, 2 rules") {
		t.Fatalf("%d %s %s", code, out.String(), errOut.String())
	}
	bad := h.limits + ".bad"
	for name, content := range map[string]string{
		"坏 JSON": `{`, "越界": `{"version":"v","rules":[{"id":"a","key_dimensions":["backend"],"max_requests":0,"window_seconds":1}]}`,
		"不认识的字段": `{"version":"v","rules":[],"x":1}`,
	} {
		if err := os.WriteFile(bad, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		out.Reset()
		errOut.Reset()
		if code := check([]string{"--limits", bad}, &out, &errOut); code != 1 || errOut.Len() == 0 || out.Len() != 0 {
			t.Errorf("%s：%d %q %q", name, code, out.String(), errOut.String())
		}
	}
	if code := check([]string{"--limits", h.limits + ".none"}, &out, &errOut); code != 1 {
		t.Errorf("文件不存在：%d", code)
	}
	if code := check(nil, &out, &errOut); code != 2 {
		t.Errorf("没有 --limits：%d", code)
	}
	// 检查不监听、不写：没有锁文件、没有临时文件。
	entries, _ := os.ReadDir(strings.TrimSuffix(h.limits, "/limits.json"))
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".lock") || strings.HasSuffix(e.Name(), ".next") {
			t.Errorf("check 留下了 %s", e.Name())
		}
	}
}

// 管理口的客户端 CA 单独给（--admin-client-ca）：运维控制台的客户端 CA 几个池共同信它，只为控制台的身份。
// 它签的证书上不了网关那一路，网关一路的 CA 签的控制台身份也上不了管理口。
func TestAdminListenerTrustsOnlyTheAdminClientCA(t *testing.T) {
	h := newHarness(t)
	opsCA := tlstest.NewCA(t, "ops console client CA")
	h.peers["ops-console"] = opsCA.Issue("ops-console", []string{consoleID})
	h.peers["ops-other"] = opsCA.Issue("ops-other", []string{otherID})
	h.peers["ops-as-gateway"] = opsCA.Issue("ops-as-gateway", []string{gatewayID})
	h.extra = []string{"--admin-client-ca", opsCA.File()}
	h.start()

	if a := h.admin("ops-console", http.MethodGet, "/v1/ops/limits", nil); a.status != http.StatusOK {
		t.Fatalf("操作员 CA 签的控制台身份：%d %s", a.status, a.body)
	}
	if a := h.admin("ops-other", http.MethodGet, "/v1/ops/limits", nil); a.status != http.StatusUnauthorized {
		t.Errorf("操作员 CA 签的别的身份：%d", a.status)
	}
	// 池的 CA 签的控制台身份（装好的池以前就是这样）：管理口不再信池的 CA，没有 HTTP 交换。
	if a, err := h.askAt(h.adminURL, "console", http.MethodGet, "/v1/ops/limits", nil, nil); err == nil {
		t.Errorf("池 CA 签的控制台身份上了管理口：%d", a.status)
	}
	// 操作员 CA 的证书上不了网关一路，哪怕身份写的是网关。
	for _, peer := range []string{"ops-console", "ops-as-gateway"} {
		if a, err := h.askAt(h.url, peer, http.MethodGet, "/v1/limit", [][2]string{{"X-Idp-Verified-Subject", "client-a"}, {"X-Idp-Backend", "shipment"}, {"X-Idp-Route-Id", "shipment-get"}}, nil); err == nil {
			t.Errorf("操作员 CA 的 %s 上了网关一路：%d", peer, a.status)
		}
	}
	// 网关一路仍然只认池的 CA 签的网关。
	if a, err := h.ask("gateway", http.MethodGet, "/v1/limit", [][2]string{{"X-Idp-Verified-Subject", "client-a"}, {"X-Idp-Backend", "shipment"}, {"X-Idp-Route-Id", "shipment-get"}}); err != nil || a.status != http.StatusOK {
		t.Errorf("网关一路：%v %v", a.status, err)
	}
}

// GET /v1/ops/changes：改动记录经管理口读回，文件仍是 0600；新的在前，有界，limit 校验。
func TestAdminReadsBackTheChangeRecords(t *testing.T) {
	h := newHarness(t).start()
	empty := h.admin("console", http.MethodGet, "/v1/ops/changes", nil)
	if recs, ok := empty.json(t)["records"].([]any); empty.status != http.StatusOK || !ok || len(recs) != 0 {
		t.Fatalf("还没有改动：%d %s", empty.status, empty.body)
	}
	for i := 1; i <= 3; i++ {
		if a := h.block(obj{"kind": "subject", "value": fmt.Sprintf("caller-%d", i), "by": "op-1", "reason": fmt.Sprintf("原因 %d", i)}); a.status != http.StatusOK {
			t.Fatalf("加封禁 %d：%d %s", i, a.status, a.body)
		}
	}
	got := h.admin("console", http.MethodGet, "/v1/ops/changes?limit=2", nil)
	recs, _ := got.json(t)["records"].([]any)
	if got.status != http.StatusOK || len(recs) != 2 {
		t.Fatalf("limit=2：%d %s", got.status, got.body)
	}
	first := recs[0].(obj)
	if first["operation"] != "add_block" || first["by"] != "op-1" || first["reason"] != "原因 3" || recs[1].(obj)["reason"] != "原因 2" {
		t.Errorf("新的在前，每行是文件里的那一行：%v", recs)
	}
	if all := h.admin("console", http.MethodGet, "/v1/ops/changes", nil).json(t)["records"].([]any); len(all) != 3 {
		t.Errorf("缺省：%d 行", len(all))
	}
	for _, bad := range []string{"limit=0", "limit=201", "limit=x", "limit=-1"} {
		if a := h.admin("console", http.MethodGet, "/v1/ops/changes?"+bad, nil); a.status != http.StatusBadRequest {
			t.Errorf("%s：%d", bad, a.status)
		}
	}
	if a := h.admin("console", http.MethodPost, "/v1/ops/changes", obj{}); a.status != http.StatusMethodNotAllowed {
		t.Errorf("POST：%d", a.status)
	}
	if a := h.admin("other", http.MethodGet, "/v1/ops/changes", nil); a.status != http.StatusUnauthorized {
		t.Errorf("别的身份：%d", a.status)
	}
	info, err := os.Stat(h.changes)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("改动记录文件的权限：%v %v", info, err)
	}
}
