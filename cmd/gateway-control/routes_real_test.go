package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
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
