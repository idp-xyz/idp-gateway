package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const emptyGrants = `{"version":"0","entries":[]}`

// withGrants 给服务一份接口权限文件（ADR-0045）。
func (h *harness) withGrants(content string) string {
	h.t.Helper()
	path := filepath.Join(filepath.Dir(h.blocks), "grants.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		h.t.Fatal(err)
	}
	h.extra = append(h.extra, "--grants", path)
	return path
}

func (h *harness) setGrant(payload obj) answer {
	return h.admin("console", http.MethodPost, "/v1/ops/grants/set", payload)
}

// call 是网关的一次询问：方法是调用方原来的方法。
func (h *harness) call(method, subject, tenant, backend, route string) answer {
	h.t.Helper()
	headers := [][2]string{{"X-Idp-Verified-Subject", subject}, {"X-Idp-Backend", backend}, {"X-Idp-Route-Id", route}}
	if tenant != "" {
		headers = append(headers, [2]string{"X-Idp-Verified-Tenant", tenant})
	}
	a, err := h.ask("gateway", method, "/v1/limit", headers)
	if err != nil {
		h.t.Fatal(err)
	}
	return a
}

func TestGrantsAreOffWithoutTheFile(t *testing.T) {
	h := newHarness(t).start()
	if a := h.call("DELETE", "client-a", "tenant-blue", "shipment", "shipment-get"); a.status != http.StatusOK {
		t.Fatalf("%d %s", a.status, a.body)
	}
	for _, a := range []answer{
		h.admin("console", http.MethodGet, "/v1/ops/grants", nil),
		h.setGrant(obj{"kind": "default", "backend": "shipment", "routes": obj{}, "expected_version": "0", "by": "op-1", "reason": "r"}),
		h.admin("console", http.MethodPost, "/v1/ops/grants/remove", obj{"kind": "default", "backend": "shipment", "expected_version": "0", "by": "op-1", "reason": "r"}),
	} {
		if a.status != http.StatusNotFound || a.json(t)["error"] != "grants_not_configured" {
			t.Errorf("%d %s", a.status, a.body)
		}
	}
}

func TestGrantsFromTheNextRequest(t *testing.T) {
	h := newHarness(t)
	path := h.withGrants(emptyGrants)
	if err := os.WriteFile(h.limits, []byte(`{"version":"v1","rules":[{"id":"per-backend","key_dimensions":["backend"],"max_requests":12,"window_seconds":3600}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	h.start()
	if a := h.call("POST", "client-a", "tenant-blue", "shipment", "shipment-get"); a.status != http.StatusOK {
		t.Fatalf("谁也没有限制时：%d %s", a.status, a.body)
	}
	set := h.setGrant(obj{"kind": "tenant", "value": "tenant-blue", "backend": "shipment", "expected_version": "0", "by": "op-1", "reason": "只查单",
		"routes": obj{"shipment-get": []string{"GET"}, "shipment-list": []string{"GET", "HEAD"}}})
	if set.status != http.StatusOK || set.json(t)["version"] != "1" {
		t.Fatalf("%d %s", set.status, set.body)
	}
	for i := range 14 { // 比额度（每小时 12 个）多：不扣额度，所以一直是 403，不会变成 429
		a := h.call("POST", "client-n", "tenant-blue", "shipment", "shipment-get")
		body := a.json(t)
		if a.status != http.StatusForbidden || a.header.Get("X-Idp-Reason") != "ROUTE_NOT_ALLOWED" || body["reason_code"] != "ROUTE_NOT_ALLOWED" || body["result"] != "DENY" ||
			a.header.Get("X-Idp-Decision-Id") == "" || a.header.Get("Retry-After") != "" {
			t.Fatalf("第 %d 个：%d %s %v", i, a.status, a.body, a.header)
		}
	}
	for _, c := range []struct {
		method, subject, tenant, backend, route string
		want                                    int
	}{
		{"GET", "client-n", "tenant-blue", "shipment", "shipment-get", 200},
		{"HEAD", "client-n", "tenant-blue", "shipment", "shipment-list", 200},
		{"GET", "client-n", "tenant-blue", "shipment", "shipment-other", 403},
		{"POST", "client-r", "tenant-red", "shipment", "shipment-get", 200},
		{"POST", "client-r", "", "shipment", "shipment-get", 200},
		{"POST", "client-n", "tenant-blue", "billing", "billing-pay", 200},
	} {
		if a := h.call(c.method, c.subject, c.tenant, c.backend, c.route); a.status != c.want {
			t.Errorf("%+v: %d %s", c, a.status, a.body)
		}
	}
	// 判定日志说是哪一种拦的，没有拦的不写
	refused, wrong := 0, 0
	for _, line := range h.logLines() {
		if line["reason"] == "ROUTE_NOT_ALLOWED" && line["grant"] == "tenant" && line["route_id"] != "" {
			refused++
		} else if line["grant"] != nil {
			wrong++
		}
	}
	if refused != 15 || wrong != 0 {
		t.Fatalf("判定日志：%d 行说了 grant，%d 行不该说\n%s", refused, wrong, h.logs)
	}

	// 版本对不上：409，什么也没改
	stale := h.setGrant(obj{"kind": "default", "backend": "shipment", "routes": obj{}, "expected_version": "0", "by": "op-2", "reason": "r"})
	if stale.status != http.StatusConflict || stale.json(t)["current_version"] != "1" {
		t.Fatalf("%d %s", stale.status, stale.body)
	}
	// 改这一项：改动记录写的是多了哪些、少了哪些
	again := h.setGrant(obj{"kind": "tenant", "value": "tenant-blue", "backend": "shipment", "expected_version": "1", "by": "op-2", "reason": "加下单",
		"routes": obj{"shipment-get": []string{"POST", "GET"}}})
	if again.status != http.StatusOK {
		t.Fatalf("%d %s", again.status, again.body)
	}
	if a := h.call("POST", "client-n", "tenant-blue", "shipment", "shipment-get"); a.status != http.StatusOK {
		t.Fatalf("开了还不行：%d %s", a.status, a.body)
	}
	lines := h.changeLines()
	last := lines[len(lines)-1]
	got, _ := json.Marshal([]any{last["operation"], last["by"], last["reason"], last["version"], last["before"], last["after"]})
	want := `["set_grant","op-2","加下单","2",{"backend":"shipment","kind":"tenant","routes":3,"value":"tenant-blue"},` +
		`{"added":{"shipment-get":["POST"]},"backend":"shipment","kind":"tenant","removed":{"shipment-list":["GET","HEAD"]},"routes":2,"value":"tenant-blue"}]`
	if string(got) != want {
		t.Fatalf("改动记录：\n%s\n要\n%s", got, want)
	}

	// 重启之后还在；文件是 0600
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Fatalf("权限 %v", info.Mode())
	}
	second := newHarness(t)
	second.withGrants(string(raw))
	second.start()
	if a := second.call("DELETE", "client-n", "tenant-blue", "shipment", "shipment-get"); a.status != http.StatusForbidden {
		t.Fatalf("重启之后：%d %s", a.status, a.body)
	}

	// 删掉：又和没设过一样，记录里留着原来开的是哪些
	gone := h.admin("console", http.MethodPost, "/v1/ops/grants/remove", obj{"kind": "tenant", "value": "tenant-blue", "backend": "shipment", "expected_version": "2", "by": "op-1", "reason": "r"})
	if gone.status != http.StatusOK || gone.json(t)["after"] != nil {
		t.Fatalf("%d %s", gone.status, gone.body)
	}
	if removed := gone.json(t)["before"].(obj)["removed"].(obj)["shipment-get"]; len(removed.([]any)) != 2 {
		t.Fatalf("%s", gone.body)
	}
	if a := h.call("DELETE", "client-n", "tenant-blue", "shipment", "shipment-other"); a.status == http.StatusForbidden {
		t.Fatalf("删掉之后还在拦：%s", a.body)
	}
	missing := h.admin("console", http.MethodPost, "/v1/ops/grants/remove", obj{"kind": "tenant", "value": "tenant-blue", "backend": "shipment", "expected_version": "3", "by": "op-1", "reason": "r"})
	if missing.status != http.StatusNotFound || missing.json(t)["error"] != "not_found" {
		t.Fatalf("%d %s", missing.status, missing.body)
	}
}

func TestGrantsAdminRefuses(t *testing.T) {
	h := newHarness(t)
	path := h.withGrants(emptyGrants)
	h.start()
	good := obj{"kind": "subject", "value": "client-a", "backend": "shipment", "routes": obj{"shipment-get": []string{"GET"}}, "expected_version": "0", "by": "op-1", "reason": "r"}
	with := func(key string, value any) obj {
		out := obj{}
		for k, v := range good {
			out[k] = v
		}
		if value == nil {
			delete(out, key)
		} else {
			out[key] = value
		}
		return out
	}
	for name, payload := range map[string]obj{
		"没有写接口":  with("routes", nil),
		"没有理由":   with("reason", nil),
		"没有操作者":  with("by", nil),
		"没有版本":   with("expected_version", nil),
		"没有应用":   with("backend", nil),
		"不认识的种类": with("kind", "everyone"),
		"方法写成小写": with("routes", obj{"shipment-get": []string{"get"}}),
		"接口没有方法": with("routes", obj{"shipment-get": []string{}}),
		"多了一个字段": with("note", "x"),
	} {
		if a := h.setGrant(payload); a.status != http.StatusBadRequest {
			t.Errorf("%s：%d %s", name, a.status, a.body)
		}
	}
	// 网关的证书碰不到管理接口
	if a := h.admin("gateway", http.MethodPost, "/v1/ops/grants/set", good); a.status != http.StatusUnauthorized {
		t.Errorf("网关的身份：%d %s", a.status, a.body)
	}
	for _, p := range []string{"/v1/ops/grants/set", "/v1/ops/grants/remove"} {
		if a := h.admin("console", http.MethodGet, p, nil); a.status != http.StatusMethodNotAllowed {
			t.Errorf("GET %s：%d", p, a.status)
		}
	}
	if raw, _ := os.ReadFile(path); string(raw) != emptyGrants {
		t.Errorf("文件被改了：%s", raw)
	}
	if len(h.changeLines()) != 0 {
		t.Errorf("没有改成却记了：%v", h.changeLines())
	}
	// 一千个接口的一项放得进去：比别的管理请求的上限大
	routes := obj{}
	for i := range 1000 {
		routes["shipment-a-rather-long-route-name-"+strings.Repeat("x", 20)+"-"+string(rune('a'+i%26))+string(rune('a'+i/26%26))+string(rune('a'+i/676))] = []string{"GET", "POST"}
	}
	if a := h.setGrant(with("routes", routes)); a.status != http.StatusOK {
		t.Errorf("一千个接口：%d %s", a.status, a.body)
	}
}

// 起不来的几种，和跑着的时候文件坏了：沿用上一份，并且说得出来。
func TestGrantsFileThatDoesNotLoad(t *testing.T) {
	for name, prepare := range map[string]func(path string) error{
		"没有文件":    os.Remove,
		"别人可读":    func(p string) error { return os.Chmod(p, 0o644) },
		"不是 JSON": func(p string) error { return os.WriteFile(p, []byte("{"), 0o600) },
		"没有 entries": func(p string) error {
			return os.WriteFile(p, []byte(`{"version":"1"}`), 0o600)
		},
		"漏写 routes": func(p string) error {
			return os.WriteFile(p, []byte(`{"version":"1","entries":[{"kind":"default","backend":"shipment","reason":"r","by":"u","at":"2026-12-25T00:00:00Z"}]}`), 0o600)
		},
	} {
		h := newHarness(t)
		path := h.withGrants(emptyGrants)
		if err := prepare(path); err != nil {
			t.Fatal(err)
		}
		if err := run(context.Background(), h.args("127.0.0.1:0"), io.Discard, nil); err == nil || !strings.Contains(err.Error(), "grants") {
			t.Errorf("%s：起来了，或者说的不是它：%v", name, err)
		}
	}

	h := newHarness(t)
	path := h.withGrants(`{"version":"7","entries":[{"kind":"default","backend":"shipment","routes":{},"reason":"r","by":"u","at":"2026-12-25T00:00:00Z"}]}`)
	h.start()
	if err := os.WriteFile(path, []byte("broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if a := h.call("GET", "client-a", "", "shipment", "shipment-get"); a.status != http.StatusForbidden {
		t.Fatalf("文件坏了就放开了：%d", a.status)
	}
	view := h.admin("console", http.MethodGet, "/v1/ops/grants", nil).json(t)
	if view["version"] != "7" || view["last_load_error"] == nil || len(view["entries"].([]any)) != 1 {
		t.Fatalf("%v", view)
	}
	// 坏文件上不改：不知道原来有什么
	if a := h.setGrant(obj{"kind": "default", "backend": "shipment", "routes": obj{}, "expected_version": "7", "by": "u", "reason": "r"}); a.status != http.StatusInternalServerError || a.json(t)["error"] != "state_file_unreadable" {
		t.Fatalf("%d %s", a.status, a.body)
	}
	// 换回好的：下一个请求就用
	if err := os.WriteFile(path, []byte(emptyGrants+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if a := h.call("GET", "client-a", "", "shipment", "shipment-get"); a.status != http.StatusOK {
		t.Fatalf("换回好的之后：%d %s", a.status, a.body)
	}
}

// 目录写不了：不改，也不说改了。
func TestGrantNotWrittenChangesNothing(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root 写得进只读目录")
	}
	h := newHarness(t)
	path := h.withGrants(emptyGrants)
	h.start()
	// 锁文件先建好，不然只读目录里连锁都占不到，走不到写文件那一步
	if err := os.WriteFile(path+".lock", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(path)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700)
	a := h.setGrant(obj{"kind": "default", "backend": "shipment", "routes": obj{}, "expected_version": "0", "by": "u", "reason": "r"})
	if a.status != http.StatusInternalServerError || a.json(t)["error"] != "not_written" {
		t.Fatalf("%d %s", a.status, a.body)
	}
	if a := h.call("GET", "client-a", "", "shipment", "shipment-get"); a.status != http.StatusOK {
		t.Fatalf("没写成却生效了：%d", a.status)
	}
}
