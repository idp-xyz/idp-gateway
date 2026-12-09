package httpapi_test

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.idp.xyz/idp-gateway/internal/opsconsole/adapters/files"
	"go.idp.xyz/idp-gateway/internal/opsconsole/ports"
)

const callersJSON = `{"version":1,"generated_at":"2026-12-10T08:00:00Z","callers":[
 {"subject":"c-int-1","name":"Parcel app","tenant_name":"Idp Internal","kind":"internal"},
 {"subject":"c-ext-1","name":"Shop One","tenant_name":"Shop One Ltd","kind":"external"}]}`

func writeCallers(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
}

func decode(t *testing.T, body io.Reader) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.NewDecoder(body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestCallerNamesNotConfigured(t *testing.T) {
	f := newFixture(t, nil)
	got := f.do(req{path: "/v1/callers/names", token: f.token("viewer")})
	body := decode(t, got.Body)
	if got.Code != 200 || body["status"] != "not_configured" || body["count"] != float64(0) || body["generated_at"] != nil {
		t.Fatalf("%d %v", got.Code, body)
	}
	if list, ok := body["callers"].([]any); !ok || len(list) != 0 {
		t.Fatalf("callers must be an empty list: %v", body["callers"])
	}
}

func TestCallerNamesReloadsAndKeepsThePreviousOneWhenBroken(t *testing.T) {
	f := newFixture(t, nil)
	path := filepath.Join(f.dir, "callers.json")
	writeCallers(t, path, callersJSON)
	f.service.Callers = files.OpenCallers(path, slog.New(slog.NewTextHandler(io.Discard, nil)))

	read := func(sub string) (int, map[string]any) {
		got := f.do(req{path: "/v1/callers/names", token: f.token(sub)})
		return got.Code, decode(t, got.Body)
	}
	for _, sub := range []string{"viewer", "owner"} {
		code, body := read(sub)
		if code != 200 || body["status"] != "ok" || body["count"] != float64(2) || body["generated_at"] != "2026-12-10T08:00:00Z" || body["error"] != nil {
			t.Fatalf("%s: %d %v", sub, code, body)
		}
		first := body["callers"].([]any)[0].(map[string]any)
		if first["subject"] != "c-int-1" || first["name"] != "Parcel app" || first["tenant_name"] != "Idp Internal" || first["kind"] != "internal" {
			t.Fatalf("%v", first)
		}
	}
	if code, _ := read("stranger"); code != 403 {
		t.Fatalf("someone off the role list read the names: %d", code)
	}
	if got := f.do(req{method: "POST", path: "/v1/callers/names", token: f.token("owner"), origin: str(origin), body: "{}"}); got.Code != 405 {
		t.Fatalf("POST: %d", got.Code)
	}

	// 改它：读口跟着变。
	writeCallers(t, path, `{"version":1,"generated_at":"2026-12-10T09:30:00Z","callers":[{"subject":"c-ext-2","name":"Shop Two","tenant_name":"","kind":"external"}]}`)
	_, body := read("viewer")
	if body["status"] != "ok" || body["count"] != float64(1) || body["generated_at"] != "2026-12-10T09:30:00Z" {
		t.Fatalf("after the edit: %v", body)
	}
	loadedAt := body["loaded_at"]

	// 写坏它：沿用上一份，读口说读不成、用的是那一份。
	writeCallers(t, path, `{"version":1,"callers":[{"subject":"x"`)
	_, body = read("viewer")
	if body["status"] != "stale" || body["count"] != float64(1) || body["generated_at"] != "2026-12-10T09:30:00Z" ||
		body["loaded_at"] != loadedAt || body["error"] == nil || body["error_at"] == nil {
		t.Fatalf("broken file: %v", body)
	}
	if strings.Contains(body["error"].(string), f.dir) {
		t.Fatalf("the reason leaks a path: %v", body["error"])
	}
	// 合法 JSON 但不合规（重复主体）也一样。
	writeCallers(t, path, `{"version":1,"generated_at":"2026-12-10T10:00:00Z","callers":[
		{"subject":"d","name":"A","tenant_name":"T","kind":"internal"},{"subject":"d","name":"B","tenant_name":"T","kind":"internal"}]}`)
	if _, body = read("viewer"); body["status"] != "stale" || body["count"] != float64(1) {
		t.Fatalf("duplicate subject: %v", body)
	}
	// 修好：回到 ok，错误没了。
	writeCallers(t, path, callersJSON)
	if _, body = read("viewer"); body["status"] != "ok" || body["count"] != float64(2) || body["error"] != nil {
		t.Fatalf("repaired: %v", body)
	}
	// 文件没了：同样沿用。
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, body = read("viewer"); body["status"] != "stale" || body["count"] != float64(2) {
		t.Fatalf("removed: %v", body)
	}
}

func TestCallerNamesUnreadableAtStartIsNotFatalAndHasNoNames(t *testing.T) {
	f := newFixture(t, nil)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	path := filepath.Join(f.dir, "callers.json")
	f.service.Callers = files.OpenCallers(path, log) // 文件还不存在
	_, body := func() (int, map[string]any) {
		got := f.do(req{path: "/v1/callers/names", token: f.token("viewer")})
		return got.Code, decode(t, got.Body)
	}()
	if body["status"] != "unreadable" || body["count"] != float64(0) || body["loaded_at"] != nil || body["error"] == nil {
		t.Fatalf("%v", body)
	}
	if list, ok := body["callers"].([]any); !ok || len(list) != 0 {
		t.Fatalf("callers must be [], not null: %v", body["callers"])
	}
	writeCallers(t, path, callersJSON)
	got := f.do(req{path: "/v1/callers/names", token: f.token("viewer")})
	if body = decode(t, got.Body); body["status"] != "ok" || body["count"] != float64(2) {
		t.Fatalf("%v", body)
	}
}

func TestCallersFileMustNotBeWritableByOthers(t *testing.T) {
	f := newFixture(t, nil)
	path := filepath.Join(f.dir, "callers.json")
	writeCallers(t, path, callersJSON)
	if err := os.Chmod(path, 0o666); err != nil {
		t.Fatal(err)
	}
	list := files.OpenCallers(path, nil).Callers()
	if list.Status != "unreadable" || len(list.Callers) != 0 {
		t.Fatalf("%+v", list)
	}
}

func TestLimitsUsagePassesTheLimitersAnswerThrough(t *testing.T) {
	f := newFixture(t, nil)
	answer := `{"version":"v1","rules":[{"rule_id":"r","nearest":[]}]}`
	f.limiter.reply = func(method, path string) (ports.Reply, error) {
		return ports.Reply{Status: 200, Body: []byte(answer)}, nil
	}
	got := f.do(req{path: "/v1/limits/usage?pool=ingress&per_rule=3", token: f.token("viewer")})
	if got.Code != 200 || strings.TrimSpace(got.Body.String()) != answer {
		t.Fatalf("%d %s", got.Code, got.Body)
	}
	if last := f.limiter.calls[len(f.limiter.calls)-1]; last != "GET ingress /v1/ops/limits/usage?per_rule=3" {
		t.Fatalf("%q", last)
	}
	// 池可省（只有一个入口池）；per_rule 可省，不带给下游。
	if got = f.do(req{path: "/v1/limits/usage", token: f.token("owner")}); got.Code != 200 {
		t.Fatalf("%d", got.Code)
	}
	if last := f.limiter.calls[len(f.limiter.calls)-1]; last != "GET ingress /v1/ops/limits/usage" {
		t.Fatalf("%q", last)
	}
}

func TestLimitsUsageFailures(t *testing.T) {
	f := newFixture(t, nil)
	tok := f.token("viewer")
	// 出站池没有限流服务；不存在的池 404；形状不对 400；没有令牌 401；写方法 405。下游一次也没被调用。
	if got := f.do(req{path: "/v1/limits/usage?pool=wan", token: tok}); got.Code != 404 || !strings.Contains(got.Body.String(), `"no_limiter"`) {
		t.Fatalf("egress: %d %s", got.Code, got.Body)
	}
	if got := f.do(req{path: "/v1/limits/usage?pool=nope", token: tok}); got.Code != 404 {
		t.Fatalf("unknown: %d", got.Code)
	}
	for _, bad := range []string{"per_rule=0", "per_rule=51", "per_rule=x", "per_rule=-2"} {
		if got := f.do(req{path: "/v1/limits/usage?" + bad, token: tok}); got.Code != 400 {
			t.Errorf("%s: %d", bad, got.Code)
		}
	}
	if got := f.do(req{path: "/v1/limits/usage"}); got.Code != 401 {
		t.Fatalf("no token: %d", got.Code)
	}
	if got := f.do(req{method: "POST", path: "/v1/limits/usage", token: f.token("owner"), origin: str(origin), body: "{}"}); got.Code != 405 {
		t.Fatalf("POST: %d", got.Code)
	}
	if n := f.limiter.count(); n != 0 {
		t.Fatalf("%d downstream calls", n)
	}
	// 下游连不上：502 downstream_unreachable，与别的限流读口一样。
	f.limiter.reply = func(string, string) (ports.Reply, error) { return ports.Reply{}, errors.New("boom") }
	if got := f.do(req{path: "/v1/limits/usage", token: tok}); got.Code != 502 || !strings.Contains(got.Body.String(), "downstream_unreachable") {
		t.Fatalf("unreachable: %d %s", got.Code, got.Body)
	}
	// 下游答 500：也是 502 downstream_error，不把下游的 500 当成控制台自己的。
	f.limiter.reply = func(string, string) (ports.Reply, error) {
		return ports.Reply{Status: 500, Body: []byte(`{"error":"internal"}`)}, nil
	}
	if got := f.do(req{path: "/v1/limits/usage", token: tok}); got.Code != 502 || !strings.Contains(got.Body.String(), "downstream_error") {
		t.Fatalf("500: %d %s", got.Code, got.Body)
	}
}
