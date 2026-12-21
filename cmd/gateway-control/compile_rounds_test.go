package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.idp.xyz/idp-gateway/internal/routecompile/adapters/binaryvalidator"
	"go.idp.xyz/idp-gateway/internal/routecompile/application"
	"go.idp.xyz/idp-gateway/internal/routecompile/domain"
	"go.idp.xyz/idp-gateway/internal/routecompile/ports"
)

func pinnedBinary(t *testing.T) string {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(home, ".local", "opt", "agentgateway", "1.7.0", "agentgateway")
	if _, err := os.Stat(binary); err != nil {
		t.Skip("pinned agentgateway 1.7.0 is not installed")
	}
	return binary
}

// manyRoutesIngressSpec 是入口示例规格的一个后端加 n 条单方法路由，每条都带限流服务的 extAuthz。
func manyRoutesIngressSpec(t *testing.T, n int) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repoRoot(t), "contracts", "gateway", "ingress-compile-spec.example.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	base := doc["routes"].([]any)[0].(map[string]any)
	var routes []any
	for i := 0; i < n; i++ {
		r := map[string]any{}
		for k, v := range base {
			r[k] = v
		}
		r["intent_id"] = fmt.Sprintf("gwi-scale-%03d", i)
		r["route_id"] = fmt.Sprintf("scale-%03d", i)
		r["logical_path"] = fmt.Sprintf("/v1/scale%03d", i)
		r["allowed_methods"] = []any{"GET"}
		routes = append(routes, r)
	}
	doc["routes"] = routes
	var backends []any
	for _, b := range doc["backends"].([]any) {
		if b.(map[string]any)["key"] == base["backend"] {
			backends = append(backends, b)
		}
	}
	doc["backends"] = backends
	out, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// 1.7.0 的 --validate-only 在 43 条以上带 extAuthz 的路由时不返回；分轮之后 160 和 480 条都要过，
// 写出的文件与不校验时逐字节相同。
func TestCompileManyExtAuthzRoutesNative(t *testing.T) {
	binary := pinnedBinary(t)
	root := repoRoot(t)
	for _, n := range []int{160, 480} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			dir := t.TempDir()
			spec := filepath.Join(dir, "spec.json")
			if err := os.WriteFile(spec, manyRoutesIngressSpec(t, n), 0o644); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), []string{
				"compile", "--spec", spec,
				"--output-gateway", filepath.Join(dir, "g.yaml"), "--output-policy", filepath.Join(dir, "p.json"),
				"--agentgateway", binary, "--lock-file", filepath.Join(root, "deploy", "agentgateway", "agentgateway.lock.json"),
			}, &stdout, &stderr, nil)
			if code != exitActive {
				t.Fatalf("code %d out %s err %s", code, stdout.String(), stderr.String())
			}
			var line map[string]any
			if err := json.Unmarshal(stdout.Bytes(), &line); err != nil {
				t.Fatal(err)
			}
			wantRounds := float64((n + application.MaxExtAuthzPerRun - 1) / application.MaxExtAuthzPerRun)
			if line["native_validated"] != true || line["routes"] != float64(n) || line["native_rounds"] != wantRounds {
				t.Fatalf("line %#v", line)
			}
			plain := t.TempDir()
			var out2, err2 bytes.Buffer
			if code := run(context.Background(), []string{
				"compile", "--spec", spec, "--output-gateway", filepath.Join(plain, "g.yaml"), "--output-policy", filepath.Join(plain, "p.json"),
			}, &out2, &err2, nil); code != exitActive {
				t.Fatalf("plain compile %d %s", code, err2.String())
			}
			for _, f := range []string{"g.yaml", "p.json"} {
				a, _ := os.ReadFile(filepath.Join(dir, f))
				b, _ := os.ReadFile(filepath.Join(plain, f))
				if len(a) == 0 || !bytes.Equal(a, b) {
					t.Fatalf("%s differs from the compile without validation", f)
				}
			}
		})
	}
}

// plantingValidator 在交给真二进制之前，把某条路由里的 extAuthz.failureMode 状态码改成 99999（二进制拒绝）。
// 这条路由的 extAuthz 在别的轮里被去掉了，所以只有保留它的那一轮会看到坏值。
type plantingValidator struct {
	inner binaryvalidator.Validator
	route string
	seen  int
}

func (p *plantingValidator) Validate(ctx context.Context, yaml []byte, tlsDir, jwksFile string) error {
	text := string(yaml)
	start := strings.Index(text, "- name: '"+p.route+"'")
	if start < 0 {
		return errors.New("planting validator: route not found")
	}
	end := len(text)
	if i := strings.Index(text[start+2:], "\n- name: "); i >= 0 {
		end = start + 2 + i
	}
	block := text[start:end]
	if strings.Contains(block, "denyWithStatus: 503") {
		p.seen++
		block = strings.Replace(block, "denyWithStatus: 503", "denyWithStatus: 99999", 1)
	}
	return p.inner.Validate(ctx, []byte(text[:start]+block+text[end:]), tlsDir, jwksFile)
}

func TestNativeRoundsRefuseABadPolicyInALaterRound(t *testing.T) {
	binary := pinnedBinary(t)
	root := repoRoot(t)
	spec, err := domain.ParseIngressSpec(manyRoutesIngressSpec(t, 160))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	v := &plantingValidator{
		inner: binaryvalidator.Validator{Binary: binary, LockFile: filepath.Join(root, "deploy", "agentgateway", "agentgateway.lock.json")},
		route: "scale-100",
	}
	_, err = (application.Compiler{Validator: v}).CompileIngress(context.Background(), spec, filepath.Join(dir, "g.yaml"), filepath.Join(dir, "p.json"), "", "")
	var refused *domain.Refusal
	if !errors.As(err, &refused) || refused.Issues[0].Code != "NATIVE_VALIDATION_FAILED" {
		t.Fatalf("expected a native refusal, got %v", err)
	}
	reason := refused.Issues[0].Reason
	// 第 101 条路由在第 5 轮（第 97 到 120 条）；前 4 轮不带这条路由的 extAuthz，都过。
	for _, want := range []string{"round 5 of 7", "routes 97 to 120", "99999",
		"rounds of at most 24 extAuthz routes", "does not return when more than 42 routes carry extAuthz"} {
		if !strings.Contains(reason, want) {
			t.Fatalf("reason lacks %q: %s", want, reason)
		}
	}
	if v.seen != 1 {
		t.Fatalf("the planted value was in %d rounds, want 1", v.seen)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "g.yaml")); !os.IsNotExist(statErr) {
		t.Fatal("gateway file written after a refusal")
	}
}

var _ ports.Validator = (*plantingValidator)(nil)
