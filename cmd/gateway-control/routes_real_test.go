package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"go.idp.xyz/idp-gateway/internal/gatewayconfig/domain"
)

// 读路由对着仓库里真实的快照核对：手写的承运商配置（出站），和编译器对仓库里的规格写出的入口、AI、出站配置。
// 读路由的代码在 internal/gatewayconfig/domain，这里是接线层，可以同时认识两边。

func compiledYAML(t *testing.T, spec string) []byte {
	t.Helper()
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"compile", "--spec", spec,
		"--output-gateway", filepath.Join(dir, "gateway.yaml"), "--output-policy", filepath.Join(dir, "policy.json")}, &stdout, &stderr, nil)
	if code != exitActive {
		t.Fatalf("compile %s: %d %s %s", spec, code, stdout.String(), stderr.String())
	}
	raw, err := os.ReadFile(filepath.Join(dir, "gateway.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func routeNamed(t *testing.T, routes []domain.SnapshotRoute, name string) domain.SnapshotRoute {
	t.Helper()
	for _, route := range routes {
		if route.Name == name {
			return route
		}
	}
	t.Fatalf("no route %q in %+v", name, routes)
	return domain.SnapshotRoute{}
}

func TestReadRoutesOfTheHandWrittenCarrierConfigs(t *testing.T) {
	root := repoRoot(t)
	for _, carrier := range []string{"wanbexpress", "sfintl"} {
		raw, err := os.ReadFile(filepath.Join(root, "deploy", "providers", carrier, "agentgateway.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		routes, err := domain.ReadRoutes(raw)
		if err != nil {
			t.Fatalf("%s: %v", carrier, err)
		}
		if len(routes) != 4 {
			t.Fatalf("%s: %d routes (the read-back route is not one of them): %+v", carrier, len(routes), routes)
		}
		for _, route := range routes {
			if route.Name == "" || route.Method == "" || route.PathMatch != domain.PathPrefix || route.Path == "" || route.Backend == "" || route.Timeout == "" {
				t.Errorf("%s: a field is missing on %+v", carrier, route)
			}
		}
	}
	raw, _ := os.ReadFile(filepath.Join(root, "deploy", "providers", "wanbexpress", "agentgateway.yaml"))
	routes, _ := domain.ReadRoutes(raw)
	whoami := routeNamed(t, routes, "wanbexpress-whoami-get")
	if whoami.Method != "GET" || whoami.Path != "/providers/wanbexpress/v1/whoami" || whoami.Backend != "api-sbx.wanbexpress.com:80" || whoami.Timeout != "9s" {
		t.Errorf("whoami: %+v", whoami)
	}
}

func TestReadRoutesOfCompiledEgressIngressAndAI(t *testing.T) {
	root := repoRoot(t)
	egress, err := domain.ReadRoutes(compiledYAML(t, filepath.Join(root, "deploy/providers/wanbexpress/compile-spec.json")))
	if err != nil || len(egress) != 4 {
		t.Fatalf("egress: %v %+v", err, egress)
	}
	handWritten, _ := os.ReadFile(filepath.Join(root, "deploy", "providers", "wanbexpress", "agentgateway.yaml"))
	want, _ := domain.ReadRoutes(handWritten)
	if d := domain.DiffRoutes(want, egress); len(d.Added)+len(d.Removed)+len(d.Changed) != 0 {
		t.Errorf("the compiled egress config reads differently from the hand-written golden: %+v", d)
	}

	ingress, err := domain.ReadRoutes(compiledYAML(t, filepath.Join(root, "contracts/gateway/ingress-compile-spec.example.json")))
	if err != nil || len(ingress) != 9 {
		t.Fatalf("ingress: %v %d %+v", err, len(ingress), ingress)
	}
	templated, exact := 0, 0
	for _, route := range ingress {
		switch route.PathMatch {
		case domain.PathTemplate:
			templated++
		case domain.PathExact:
			exact++
		default:
			t.Errorf("ingress route read as %q: %+v (the template regex must read back)", route.PathMatch, route)
		}
		if route.Method == "" || route.Backend == "" || route.Timeout == "" {
			t.Errorf("ingress route with a missing field: %+v", route)
		}
	}
	if templated == 0 || exact == 0 {
		t.Errorf("the example has both exact and templated paths: %d templated, %d exact", templated, exact)
	}
	shipment := routeNamed(t, ingress, "public-shipments-get-get")
	if shipment.Method != "GET" {
		t.Errorf("%+v", shipment)
	}

	// 接口权限（ADR-0045）按编号加方法记：两种方法两条路由，名字不同，编号要相同
	if head := routeNamed(t, ingress, "public-shipments-get-head"); shipment.RouteID != "public-shipments-get" || head.RouteID != shipment.RouteID {
		t.Errorf("the route id of an ingress route is what the gateway tells the limiter: %+v %+v", shipment, head)
	}
	for _, route := range append(egress, ingress...) {
		if (route.RouteID == "") != (route.App == "") {
			t.Errorf("a route id without an application, or the other way round: %+v", route)
		}
	}
	if shipment.App != "shipment" {
		t.Errorf("the application of an ingress route is its backend's key: %+v", shipment)
	}
	raw := compiledYAML(t, filepath.Join(root, "contracts/gateway/ingress-compile-spec.example.json"))
	_, apps, err := domain.ReadRoutesAndApps(raw)
	if err != nil || len(apps) != 2 {
		t.Fatalf("ingress applications: %v %+v", err, apps)
	}
	// 接入客户的页面照着这几样写给客户看的话，所以拿真的编译输出核对，不拿手写的样子。
	if a := apps[1]; a.App != "shipment" || a.Hostname != "api.cargopai.example" || a.Issuer != "https://issuer.example/ingress" ||
		len(a.Audiences) != 1 || a.Audiences[0] != "example-ingress" || a.JSONErrors {
		t.Errorf("%+v", a)
	}
	// 转给应用的请求头：默认三个，加上规格里列的；调用方的令牌转不转（authorization）不在这里说。
	got := map[string]string{}
	for _, a := range apps {
		got[a.App] = strings.Join(a.ForwardedHeaders, " ")
	}
	for app, want := range forwardedInTheExample(t) {
		if got[app] != want {
			t.Errorf("%s forwards %q, want %q", app, got[app], want)
		}
	}
	for _, route := range egress {
		if route.App != "" {
			t.Errorf("an egress route has no application: %+v", route)
		}
	}

	// AI 的 LLM 配置没有 routes（它是 llm 模型表，不是路由）：读得通，没有路由，照实空着。
	if routes, err := domain.ReadRoutes(compiledYAML(t, filepath.Join(root, "contracts/gateway/ai-compile-spec.example.json"))); err != nil || len(routes) != 0 {
		t.Errorf("the LLM example: %v %+v", err, routes)
	}
	for _, name := range []string{"ai-compile-spec.mcp.example.json", "ai-compile-spec.a2a.example.json"} {
		routes, err := domain.ReadRoutes(compiledYAML(t, filepath.Join(root, "contracts/gateway", name)))
		if err != nil || len(routes) == 0 {
			t.Errorf("%s: %v %+v", name, err, routes)
			continue
		}
		for _, route := range routes {
			if route.Name == "" || route.Method == "" || route.Path == "" || route.Backend == "" {
				t.Errorf("%s: a field is missing on %+v", name, route)
			}
		}
	}
}

func forwardedInTheExample(t *testing.T) map[string]string {
	raw, err := os.ReadFile(filepath.Join(repoRoot(t), "contracts/gateway/ingress-compile-spec.example.json"))
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Backends []struct {
			Key     string   `json:"key"`
			Headers []string `json:"forward_request_headers"`
		} `json:"backends"`
	}
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	out, listed := map[string]string{}, false
	for _, b := range spec.Backends {
		names := append([]string{"accept", "content-type", "traceparent"}, b.Headers...)
		sort.Strings(names)
		out[b.Key] = strings.Join(names, " ")
		listed = listed || len(b.Headers) > 0
	}
	if len(out) != 2 || !listed {
		t.Fatalf("the example no longer has two applications, one with its own headers: %v", out)
	}
	return out
}

// ADR-0038 的开关在快照里认得出来：页面据此决定给客户哪一张错误表。
func TestReadAppsSeesTheJSONErrors(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(repoRoot(t), "contracts/gateway/ingress-compile-spec.example.json"))
	if err != nil {
		t.Fatal(err)
	}
	var spec map[string]any
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	spec["pool"].(map[string]any)["caller_errors"] = "JSON"
	raw, _ = json.Marshal(spec)
	path := filepath.Join(t.TempDir(), "spec.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	_, apps, err := domain.ReadRoutesAndApps(compiledYAML(t, path))
	if err != nil || len(apps) != 2 || !apps[0].JSONErrors || !apps[1].JSONErrors {
		t.Fatalf("%v %+v", err, apps)
	}
}
