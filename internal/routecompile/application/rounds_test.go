package application

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"go.idp.xyz/idp-gateway/internal/routecompile/domain"
	"go.idp.xyz/idp-gateway/internal/routecompile/ports"
)

// recordingValidator 记下每一轮拿到的配置；refuseOn 是第几次调用（从 1 数）要拒绝，0 表示都过。
type recordingValidator struct {
	calls    [][]byte
	refuseOn int
	message  string
}

func (r *recordingValidator) Validate(_ context.Context, yaml []byte, _, _ string) error {
	r.calls = append(r.calls, yaml)
	if r.refuseOn != 0 && len(r.calls) == r.refuseOn {
		return fmt.Errorf("%w: %s", ports.ErrRefused, r.message)
	}
	return nil
}

func ingressSpecWith(t *testing.T, n int) domain.IngressSpec {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "gateway", "ingress-compile-spec.example.json"))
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
	data, err = json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := domain.ParseIngressSpec(data)
	if err != nil {
		t.Fatal(err)
	}
	return spec
}

func egressSpecWith(n int) domain.CompileSpec {
	spec := sampleSpec()
	base := spec.Routes[0]
	spec.Routes = nil
	for i := 0; i < n; i++ {
		r := base
		r.IntentID = fmt.Sprintf("gwi-wanbexpress-scale-%03d", i)
		r.RouteID = fmt.Sprintf("wanbexpress-scale-%03d", i)
		r.OperationID = fmt.Sprintf("scale%03d.get", i)
		r.LogicalPath = fmt.Sprintf("/providers/wanbexpress/v1/scale%03d", i)
		spec.Routes = append(spec.Routes, r)
	}
	return spec
}

// dropExtAuthz 是和实现无关的参照：按行删掉指定路由里的 extAuthz 块（缩进 4 格的 `extAuthz:` 到下一个缩进不超过 4 格的行为止）。
func dropExtAuthz(t *testing.T, full string, dropRoutes map[string]bool) string {
	t.Helper()
	lines := strings.SplitAfter(full, "\n")
	var out []string
	route := ""
	skipping := false
	for _, line := range lines {
		trim := strings.TrimLeft(line, " ")
		indent := len(line) - len(trim)
		if strings.HasPrefix(line, "- name: '") {
			route = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(line), "- name: '"), "'")
		}
		if skipping {
			if strings.TrimSpace(line) == "" || indent > 4 {
				continue
			}
			skipping = false
		}
		if indent == 4 && strings.HasPrefix(trim, "extAuthz:") && dropRoutes[route] {
			skipping = true
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "")
}

var extAuthzKey = regexp.MustCompile(`(?m)^    extAuthz:$`)

type rounder func(t *testing.T, v ports.Validator, gatewayPath, policyPath string) (Result, error)

func rounders(t *testing.T, n int) map[string]rounder {
	return map[string]rounder{
		"ingress": func(t *testing.T, v ports.Validator, g, p string) (Result, error) {
			return (Compiler{Validator: v}).CompileIngress(context.Background(), ingressSpecWith(t, n), g, p, "", "")
		},
		"egress": func(t *testing.T, v ports.Validator, g, p string) (Result, error) {
			return (Compiler{Validator: v}).Compile(context.Background(), egressSpecWith(n), g, p, "", "")
		},
	}
}

func TestSmallTableIsOneRunWithTheWrittenBytes(t *testing.T) {
	for name, run := range rounders(t, MaxExtAuthzPerRun) {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			v := &recordingValidator{}
			res, err := run(t, v, filepath.Join(dir, "g.yaml"), filepath.Join(dir, "p.json"))
			if err != nil {
				t.Fatal(err)
			}
			if len(v.calls) != 1 || res.NativeRounds != 1 || !res.NativeValidated {
				t.Fatalf("calls %d rounds %d validated %v", len(v.calls), res.NativeRounds, res.NativeValidated)
			}
			written, _ := os.ReadFile(filepath.Join(dir, "g.yaml"))
			if string(v.calls[0]) != string(written) || string(written) != string(res.Artifacts.GatewayYAML) {
				t.Fatal("the single run did not get exactly the written bytes")
			}
			if got := len(extAuthzKey.FindAll(v.calls[0], -1)); got != MaxExtAuthzPerRun {
				t.Fatalf("%d extAuthz blocks", got)
			}
		})
	}
}

func TestLargeTableIsValidatedInRoundsAndWrittenWhole(t *testing.T) {
	const n = 3*MaxExtAuthzPerRun + 5
	for name, run := range rounders(t, n) {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			v := &recordingValidator{}
			res, err := run(t, v, filepath.Join(dir, "g.yaml"), filepath.Join(dir, "p.json"))
			if err != nil {
				t.Fatal(err)
			}
			if len(v.calls) != 4 || res.NativeRounds != 4 {
				t.Fatalf("calls %d rounds %d", len(v.calls), res.NativeRounds)
			}
			// 写出的是完整的一份，与不校验时逐字节相同。
			plain := t.TempDir()
			bare, err := rounders(t, n)[name](t, nil, filepath.Join(plain, "g.yaml"), filepath.Join(plain, "p.json"))
			if err != nil {
				t.Fatal(err)
			}
			written, _ := os.ReadFile(filepath.Join(dir, "g.yaml"))
			writtenBare, _ := os.ReadFile(filepath.Join(plain, "g.yaml"))
			if string(written) != string(writtenBare) || string(written) != string(bare.Artifacts.GatewayYAML) {
				t.Fatal("validation changed the written gateway file")
			}
			full := string(written)
			names := res.Artifacts.ExtAuthzRoutes
			if blocks := len(extAuthzKey.FindAllString(full, -1)); len(names) != n || blocks != n {
				t.Fatalf("%d names, %d extAuthz blocks in the full file", len(names), blocks)
			}
			seen := map[string]int{}
			for k, call := range v.calls {
				kept := map[string]bool{}
				for i := k * MaxExtAuthzPerRun; i < len(names) && i < (k+1)*MaxExtAuthzPerRun; i++ {
					kept[names[i]] = true
					seen[names[i]]++
				}
				drop := map[string]bool{}
				for _, nm := range names {
					if !kept[nm] {
						drop[nm] = true
					}
				}
				// 这一轮与完整配置的差别，恰好是不在这一轮的路由的 extAuthz 块，别的字节都相同。
				if want := dropExtAuthz(t, full, drop); string(call) != want {
					t.Fatalf("round %d differs from the full configuration by more than the removed extAuthz blocks", k+1)
				}
				if got := len(extAuthzKey.FindAll(call, -1)); got != len(kept) || got > MaxExtAuthzPerRun {
					t.Fatalf("round %d keeps %d extAuthz blocks, want %d", k+1, got, len(kept))
				}
			}
			for _, nm := range names {
				if seen[nm] != 1 {
					t.Fatalf("route %s is in %d rounds", nm, seen[nm])
				}
			}
		})
	}
}

func TestRefusalInALaterRoundNamesTheRoundAndWritesNothing(t *testing.T) {
	const n = 3*MaxExtAuthzPerRun + 5
	for name, run := range rounders(t, n) {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			v := &recordingValidator{refuseOn: 3, message: "routes[60].policies.extAuthz: bad thing"}
			_, err := run(t, v, filepath.Join(dir, "g.yaml"), filepath.Join(dir, "p.json"))
			var refused *domain.Refusal
			if !errors.As(err, &refused) || refused.Issues[0].Code != "NATIVE_VALIDATION_FAILED" {
				t.Fatal(err)
			}
			reason := refused.Issues[0].Reason
			for _, want := range []string{"round 3 of 4", "routes 49 to 72", "routes[60].policies.extAuthz: bad thing",
				"rounds of at most 24 extAuthz routes", "does not return when more than 42 routes carry extAuthz"} {
				if !strings.Contains(reason, want) {
					t.Fatalf("reason lacks %q: %s", want, reason)
				}
			}
			if MaxExtAuthzPerRun != 24 || PinnedExtAuthzLimit != 42 {
				t.Fatal("the wording above is written for 24 and 42")
			}
			if len(v.calls) != 3 {
				t.Fatalf("%d rounds ran after the refusal", len(v.calls))
			}
			for _, f := range []string{"g.yaml", "p.json"} {
				if _, statErr := os.Stat(filepath.Join(dir, f)); !os.IsNotExist(statErr) {
					t.Fatalf("%s was written", f)
				}
			}
		})
	}
}

func TestNoExtAuthzRoutesIsOneRun(t *testing.T) {
	spec := ingressSpecWith(t, 3*MaxExtAuthzPerRun)
	spec.Pool.Limiter = nil
	v := &recordingValidator{}
	res, err := (Compiler{Validator: v}).CompileIngress(context.Background(), spec, "", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(v.calls) != 1 || res.NativeRounds != 1 || len(res.Artifacts.ExtAuthzRoutes) != 0 {
		t.Fatalf("calls %d rounds %d extAuthz routes %d", len(v.calls), res.NativeRounds, len(res.Artifacts.ExtAuthzRoutes))
	}
}
