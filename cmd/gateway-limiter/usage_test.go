package main

import (
	"fmt"
	"net/http"
	"sync"
	"testing"

	"go.idp.xyz/idp-gateway/internal/platform/workloadtls/tlstest"
)

const usagePath = "/v1/ops/limits/usage"

func (h *harness) usage(query string) obj {
	h.t.Helper()
	a := h.admin("console", http.MethodGet, usagePath+query, nil)
	if a.status != http.StatusOK {
		h.t.Fatalf("用量：%d %s", a.status, a.body)
	}
	return a.json(h.t)
}

func usageRule(t *testing.T, body obj, id string) obj {
	t.Helper()
	for _, r := range body["rules"].([]any) {
		if r.(obj)["rule_id"] == id {
			return r.(obj)
		}
	}
	t.Fatalf("没有规则 %s：%v", id, body)
	return nil
}

// 身份：与 /v1/ops/* 其余路径一样，只认控制台；网关、别的工作负载、没有 URI 的证书一律 401；
// 没有证书与不是信任域签的握手失败；写方法 405。
func TestUsageIdentityAndMethods(t *testing.T) {
	h := newHarness(t).start()
	if a := h.admin("console", http.MethodGet, usagePath, nil); a.status != http.StatusOK {
		t.Fatalf("控制台：%d %s", a.status, a.body)
	}
	for _, peer := range []string{"gateway", "other", "anonymous", "two-names"} {
		if a := h.admin(peer, http.MethodGet, usagePath, nil); a.status != http.StatusUnauthorized {
			t.Errorf("%s：%d", peer, a.status)
		}
	}
	for _, peer := range []string{"", "rogue-gateway"} {
		if a, err := h.askAt(h.adminURL, peer, http.MethodGet, usagePath, nil, nil); err == nil {
			t.Errorf("%q：握手竟然成功了：%d", peer, a.status)
		}
	}
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		a := h.admin("console", method, usagePath, obj{})
		if a.status != http.StatusMethodNotAllowed || a.header.Get("Allow") != http.MethodGet {
			t.Errorf("%s：%d Allow=%q", method, a.status, a.header.Get("Allow"))
		}
	}
	// 网关那一路上没有这个路径。
	if a, err := h.ask("gateway", http.MethodGet, usagePath, nil); err != nil || a.status != http.StatusNotFound {
		t.Errorf("网关一路：%v %d", err, a.status)
	}
	for _, bad := range []string{"?per_rule=0", "?per_rule=51", "?per_rule=x", "?per_rule=-1"} {
		if a := h.admin("console", http.MethodGet, usagePath+bad, nil); a.status != http.StatusBadRequest {
			t.Errorf("%s：%d", bad, a.status)
		}
	}
	if lines := h.changeLines(); len(lines) != 0 {
		t.Fatalf("读用量留下了改动记录：%v", lines)
	}
}

// 形状与数：client-a 打 2 次，client-b 打 1 次；最接近上限的是 client-a，剩余约 1（3600 秒窗口补得极慢）。
func TestUsageShapeAndNumbers(t *testing.T) {
	h := newHarness(t).start()
	for _, s := range []string{"client-a", "client-a", "client-b"} {
		if a := h.limit(s); a.status != http.StatusOK {
			t.Fatalf("%s：%d", s, a.status)
		}
	}
	body := h.usage("")
	if body["version"] != "v1" {
		t.Errorf("version：%v", body["version"])
	}
	caller := usageRule(t, body, "per-caller")
	if caller["buckets"] != float64(2) || caller["max_requests"] != float64(3) || caller["window_seconds"] != float64(3600) {
		t.Errorf("%v", caller)
	}
	near := caller["nearest"].([]any)
	if len(near) != 2 {
		t.Fatalf("%v", near)
	}
	first := near[0].(obj)
	key := first["key"].(obj)
	if key["subject"] != "client-a" || key["backend"] != "shipment" || len(key) != 2 {
		t.Errorf("键：%v", key)
	}
	// 容差：两次请求之间过了几十毫秒，补了 3/3600 × 0.05 ≈ 0.00004 个令牌；给 0.01。
	if rem := first["remaining"].(float64); rem < 1 || rem > 1.01 || first["capacity"] != float64(3) {
		t.Errorf("剩余：%v 容量：%v", first["remaining"], first["capacity"])
	}
	if s := first["seconds_to_full"].(float64); s < 2*1199 || s > 2*1200+1 {
		t.Errorf("补满：%v 秒（2 个令牌，每 1200 秒一个）", s)
	}
	if near[1].(obj)["key"].(obj)["subject"] != "client-b" {
		t.Errorf("第二个应是 client-b：%v", near[1])
	}
	backend := usageRule(t, body, "per-backend")
	if k := backend["nearest"].([]any)[0].(obj); len(k["key"].(obj)) != 1 || k["key"].(obj)["backend"] != "shipment" || k["capacity"] != float64(5) {
		t.Errorf("%v", k)
	}
	// per_rule 截断。
	if got := usageRule(t, h.usage("?per_rule=1"), "per-caller")["nearest"].([]any); len(got) != 1 {
		t.Errorf("per_rule=1：%d 个", len(got))
	}
}

// 读不改变任何桶：对同一串请求，一边在中间不停读用量，一边不读，每一次判定相同。
func TestUsageReadingDoesNotChangeVerdicts(t *testing.T) {
	run := func(read bool) []int {
		h := newHarness(t).start()
		var out []int
		for i := 0; i < 8; i++ {
			if read {
				h.usage("?per_rule=50")
			}
			out = append(out, h.limit("client-a").status, h.limit("client-b").status)
			if read {
				h.usage("")
			}
		}
		return out
	}
	with, without := run(true), run(false)
	for i := range with {
		if with[i] != without[i] {
			t.Fatalf("第 %d 次判定：读过 %d，没读 %d", i, with[i], without[i])
		}
	}
	// 3 次放行之后是 429（per-caller 的容量是 3）。
	if with[0] != 200 || with[6] != 429 {
		t.Errorf("判定序列：%v", with)
	}
}

// 读与真的判定并发：服务端不死锁，放行总数不因读而变（per-caller 容量 3，三个调用方各 3 次）。
func TestUsageConcurrentWithDecisions(t *testing.T) {
	h := newHarness(t).start()
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok := 0
	for w := 0; w < 3; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < 6; i++ {
				if h.limit(fmt.Sprintf("client-%d", w)).status == http.StatusOK {
					mu.Lock()
					ok++
					mu.Unlock()
				}
			}
		}(w)
	}
	for r := 0; r < 2; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 10; i++ {
				h.usage("")
			}
		}()
	}
	wg.Wait()
	// per-backend 的容量是 5：三个调用方合计只有 5 次放行。
	if ok != 5 {
		t.Errorf("放行 %d 次，应是 5（per-backend 容量）", ok)
	}
}

// 管理口只信运维控制台的 CA 时，用量读口也一样：池 CA 签的控制台身份握手失败，别的身份 401。
func TestUsageHonoursTheAdminClientCA(t *testing.T) {
	h := newHarness(t)
	opsCA := tlstest.NewCA(t, "ops console client CA")
	h.peers["ops-console"] = opsCA.Issue("ops-console", []string{consoleID})
	h.peers["ops-other"] = opsCA.Issue("ops-other", []string{otherID})
	h.extra = []string{"--admin-client-ca", opsCA.File()}
	h.start()
	if a := h.admin("ops-console", http.MethodGet, usagePath, nil); a.status != http.StatusOK {
		t.Errorf("操作员 CA 的控制台：%d", a.status)
	}
	if a := h.admin("ops-other", http.MethodGet, usagePath, nil); a.status != http.StatusUnauthorized {
		t.Errorf("操作员 CA 的别的身份：%d", a.status)
	}
	if a, err := h.askAt(h.adminURL, "console", http.MethodGet, usagePath, nil, nil); err == nil {
		t.Errorf("池 CA 签的控制台身份上了用量读口：%d", a.status)
	}
}
