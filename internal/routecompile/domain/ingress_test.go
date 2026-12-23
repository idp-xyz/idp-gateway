package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestCompileIngressExample(t *testing.T) {
	spec := loadIngressExample(t)
	art, err := CompileIngress(spec)
	if err != nil {
		t.Fatal(err)
	}
	if art.RouteCount != 9 {
		t.Fatalf("routes %d", art.RouteCount)
	}
	text := string(art.GatewayYAML)
	names := []string{
		"public-shipments-get-get", "public-shipments-get-head",
		"public-shipment-item-get", "public-shipment-item-head",
		"orders-collection",
		"orders-collection-slash",
		"orders-item-get", "orders-item-put",
		"orders-item-items",
	}
	last := -1
	for _, name := range names {
		at := strings.Index(text, "name: '"+name+"'")
		if at < 0 || at < last {
			t.Fatalf("route %s missing or out of input order\n%s", name, text)
		}
		last = at
	}
	// 九条业务路由，加上回读路由。回读不计入 RouteCount。
	if strings.Count(text, "- name: ") != 10 {
		t.Fatalf("route name count\n%s", text)
	}
	if backAt := strings.Index(text, "name: 'read-back'"); backAt < last {
		t.Fatalf("read-back route is not after the business routes\n%s", text)
	}
	for _, needle := range []string{
		"exact: '/config_dump'",
		"exact: '/api/runtime'",
		"requestTimeout: '2s'",
		"host: '" + spec.Pool.AdminAddr + "'",
		"gateways:\n  - 'read-back'",
		"api.cargopai.example",
		"orders.cargopai.example",
		"https://issuer.example/ingress",
		"example-ingress",
		"example-orders",
		"shipment-api.example:443",
		"orders-api.example:443",
		"backendTLS:",
		"method: 'GET'",
		"method: 'HEAD'",
		"method: 'POST'",
		"method: 'PUT'",
		"mode: 'readOnly'",
		"tenant_ref: 'jwt.tenant_id'",
	} {
		if !strings.Contains(text, needle) {
			t.Fatalf("missing %s\n%s", needle, text)
		}
	}
	lower := strings.ToLower(text)
	// 示例带 pool.limiter，所以 extAuthz 在；出站的凭证相关字样仍然不许出现。没有 limiter 时的输出见
	// TestIngressWithoutLimiterEmitsNoExtAuthz。
	for _, banned := range []string{"hc-owedeveloper", "credential_binding", "x-provider-account", "includeResponseHeaders"} {
		if strings.Contains(lower, banned) {
			t.Fatalf("yaml contains %s\n%s", banned, text)
		}
	}
	for _, banned := range []string{"prefix:", "pathPrefix"} {
		if strings.Contains(text, banned) {
			t.Fatalf("%s leaked\n%s", banned, text)
		}
	}
	// request.path 原先不许出现（路径靠匹配，不靠表达式）；现在只许出现在访问日志的 http.path 一处，和回读的那两个读不记的 filter 里
	// （filter 那一行单独检查，见 TestReadBackFilter）。
	var withoutFilter []string
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "filter: ") {
			withoutFilter = append(withoutFilter, line)
		}
	}
	if only := strings.Join(withoutFilter, "\n"); strings.Count(only, "request.path") != 1 || !strings.Contains(only, "http.path: 'request.path'") {
		t.Fatalf("request.path is used outside the access log's http.path\n%s", text)
	}
	var policy struct {
		Version              string `json:"version"`
		DefaultDecision      string `json:"default_decision"`
		RegisteredOperations []any  `json:"registered_operations"`
		Notes                string `json:"notes"`
	}
	if err := json.Unmarshal(art.PolicyJSON, &policy); err != nil {
		t.Fatal(err)
	}
	if policy.Version != "ingress" || policy.DefaultDecision != "DENY" || policy.RegisteredOperations == nil || len(policy.RegisteredOperations) != 0 {
		t.Fatalf("policy %+v", policy)
	}
	if policy.Notes != spec.Pool.Notes {
		t.Fatalf("notes %q", policy.Notes)
	}
	rawPolicy := string(art.PolicyJSON)
	for _, banned := range []string{"provider_id", "credential_binding_ref", "accounts_by_tenant"} {
		if strings.Contains(rawPolicy, banned) {
			t.Fatalf("policy contains %s\n%s", banned, rawPolicy)
		}
	}
	validateLockedGateway(t, art.GatewayYAML)
}

func TestCompileIngressIsDeterministic(t *testing.T) {
	first, err := CompileIngress(loadIngressExample(t))
	if err != nil {
		t.Fatal(err)
	}
	second, err := CompileIngress(loadIngressExample(t))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first.GatewayYAML, second.GatewayYAML) || !bytes.Equal(first.PolicyJSON, second.PolicyJSON) {
		t.Fatal("same input produced different output")
	}
}

// routeBlock 取名为 name 的那条路由，到下一条路由名为止。
func routeBlock(t *testing.T, text, name string) string {
	t.Helper()
	start := strings.Index(text, "- name: '"+name+"'")
	if start < 0 {
		t.Fatalf("route %s not found\n%s", name, text)
	}
	rest := text[start+2:]
	if end := strings.Index(rest, "\n- name: "); end >= 0 {
		return rest[:end]
	}
	return rest
}

func compileIngressText(t *testing.T, change func(*IngressSpec)) string {
	t.Helper()
	spec := loadIngressExample(t)
	if change != nil {
		change(&spec)
	}
	art, err := CompileIngress(spec)
	if err != nil {
		t.Fatal(err)
	}
	return string(art.GatewayYAML)
}

func TestIngressListenerHasNoJWTAuth(t *testing.T) {
	text := compileIngressText(t, nil)
	gateways := text[strings.Index(text, "\ngateways:"):strings.Index(text, "\nroutes:")]
	if strings.Contains(gateways, "jwtAuth") {
		t.Fatalf("listener carries jwtAuth\n%s", gateways)
	}
}

func TestIngressRouteJWTAuthFollowsTheBackend(t *testing.T) {
	text := compileIngressText(t, nil)
	strip := routeBlock(t, text, "public-shipments-get-get")
	preserve := routeBlock(t, text, "orders-item-get")
	for _, c := range []struct {
		block, audience, other string
		preserve               bool
	}{
		{strip, "example-ingress", "example-orders", false},
		{preserve, "example-orders", "example-ingress", true},
	} {
		for _, needle := range []string{"jwtAuth:", "mode: 'strict'", "issuer: 'https://issuer.example/ingress'", "- '" + c.audience + "'", "file: 'tls/jwks.json'"} {
			if !strings.Contains(c.block, needle) {
				t.Fatalf("missing %s\n%s", needle, c.block)
			}
		}
		if strings.Contains(c.block, c.other) {
			t.Fatalf("audience %s leaked into the other backend's route\n%s", c.other, c.block)
		}
		if got := strings.Contains(c.block, "preserveToken: true"); got != c.preserve {
			t.Fatalf("preserveToken present=%v want %v\n%s", got, c.preserve, c.block)
		}
	}
	// STRIP 是缺省：不写 caller_token 也不出现 preserveToken，写了 STRIP 同样。
	if strings.Contains(text, "preserveToken: false") {
		t.Fatalf("preserveToken must be omitted, not false\n%s", text)
	}
	omitted := compileIngressText(t, func(s *IngressSpec) { s.Backends[0].CallerToken = "" })
	if omitted != compileIngressText(t, nil) {
		t.Fatal("an absent caller_token does not compile like STRIP")
	}
}

func TestIngressEverySubjectRuleAndIdentityHeaders(t *testing.T) {
	text := compileIngressText(t, nil)
	rule := `allow: 'jwt.sub.matches("^[A-Za-z0-9][A-Za-z0-9._~-]{0,127}$")'`
	if strings.Count(text, "- name: ")-1 != strings.Count(text, rule) {
		t.Fatalf("not every business route carries the subject rule\n%s", text)
	}
	if strings.Count(text, "  - allow: ") != 2+strings.Count(text, rule) {
		t.Fatalf("an unexpected authorization rule exists\n%s", text)
	}
	for _, name := range []string{"public-shipments-get-head", "orders-collection", "orders-item-items"} {
		block := routeBlock(t, text, name)
		for _, needle := range []string{
			rule,
			"x-idp-verified-subject: 'jwt.sub'",
			"x-idp-verified-tenant: 'jwt.tenant_id'",
		} {
			if !strings.Contains(block, needle) {
				t.Fatalf("%s missing %s\n%s", name, needle, block)
			}
		}
		// set 在 replace 之后：调用方的同名头先被白名单去掉，再由网关写入。
		if strings.Index(block, "replace:") > strings.Index(block, "set:") {
			t.Fatalf("set comes before replace\n%s", block)
		}
	}
}

func TestIngressForwardAllowList(t *testing.T) {
	const defaults = `["accept", "content-type", "traceparent"]`
	cases := []struct {
		name   string
		change func(*IngressSpec)
		route  string
		want   string
	}{
		{"strip", nil, "public-shipments-get-get", defaults},
		{"preserve with an extra header", nil, "orders-collection",
			`["accept", "authorization", "content-type", "idempotency-key", "traceparent"]`},
		{"preserve alone", func(s *IngressSpec) { s.Backends[1].ForwardRequestHeaders = nil }, "orders-collection",
			`["accept", "authorization", "content-type", "traceparent"]`},
		{"strip with extras, listed out of order", func(s *IngressSpec) {
			s.Backends[0].ForwardRequestHeaders = []string{"x-request-source", "if-match", "etag-hint"}
		}, "public-shipments-get-get",
			`["accept", "content-type", "etag-hint", "if-match", "traceparent", "x-request-source"]`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			block := routeBlock(t, compileIngressText(t, c.change), c.route)
			want := "replace: 'request.headers.filterKeys(k, k in " + c.want + ")'"
			if !strings.Contains(block, want) {
				t.Fatalf("want %s\n%s", want, block)
			}
		})
	}
	// 没有 PRESERVE 时 authorization 不会出现在任何名单里。
	if strings.Contains(routeBlock(t, compileIngressText(t, nil), "public-shipments-get-get"), `"authorization"`) {
		t.Fatal("authorization is forwarded without PRESERVE")
	}
}

func TestIngressTwoBackendsSeparatedByHostname(t *testing.T) {
	text := compileIngressText(t, nil)
	for name, host := range map[string]string{
		"public-shipments-get-get": "api.cargopai.example",
		"orders-collection":        "orders.cargopai.example",
	} {
		block := routeBlock(t, text, name)
		if !strings.Contains(block, "hostnames:\n  - '"+host+"'") {
			t.Fatalf("%s is not on %s\n%s", name, host, block)
		}
	}
	if strings.Contains(routeBlock(t, text, "orders-collection"), "shipment-api.example") ||
		strings.Contains(routeBlock(t, text, "public-shipments-get-get"), "orders-api.example") {
		t.Fatal("a route reaches the other backend's upstream")
	}
	// 每个后端自己的超时与上游。
	if !strings.Contains(routeBlock(t, text, "orders-collection"), "requestTimeout: '15s'") ||
		!strings.Contains(routeBlock(t, text, "public-shipments-get-get"), "requestTimeout: '9s'") {
		t.Fatal("route timeout does not follow the backend")
	}
}

func TestIngressPathMatchKinds(t *testing.T) {
	text := compileIngressText(t, nil)
	exact := routeBlock(t, text, "public-shipments-get-get")
	if !strings.Contains(exact, "exact: '/v1/shipments'") || strings.Contains(exact, "regex:") {
		t.Fatalf("a path without a template must be exact\n%s", exact)
	}
	templated := routeBlock(t, text, "orders-item-get")
	want := `regex: '^/v1/orders/[A-Za-z0-9_~-][A-Za-z0-9._~-]{0,127}$'`
	if !strings.Contains(templated, want) || strings.Contains(templated, "exact:") {
		t.Fatalf("want %s\n%s", want, templated)
	}
	// 重叠的一对：更深的那条路径也是锚定的整段。
	deeper := routeBlock(t, text, "orders-item-items")
	if !strings.Contains(deeper, `regex: '^/v1/orders/[A-Za-z0-9_~-][A-Za-z0-9._~-]{0,127}/items$'`) {
		t.Fatalf("deeper template route\n%s", deeper)
	}
}

func TestIngressRegexForMixedPathAndItsYAMLRoundTrip(t *testing.T) {
	text := compileIngressText(t, func(s *IngressSpec) {
		s.Routes[0].LogicalPath = "/v1/ship.ments/{id}/items"
	})
	const line = `regex: '^/v1/ship\.ments/[A-Za-z0-9_~-][A-Za-z0-9._~-]{0,127}/items$'`
	if !strings.Contains(routeBlock(t, text, "public-shipments-get-get"), line) {
		t.Fatalf("want %s\n%s", line, routeBlock(t, text, "public-shipments-get-get"))
	}
	// 配置里的标量是单引号串：反斜杠与花括号照原样，只有单引号要成对。把那一行按 YAML 的规则读回来，
	// 必须正好是 ingressPathMatch 给出的表达式，并且按它的意图匹配。
	_, expr := ingressPathMatch("/v1/ship.ments/{id}/items")
	scalar := strings.TrimSuffix(strings.TrimPrefix(line, "regex: '"), "'")
	if got := strings.ReplaceAll(scalar, "''", "'"); got != expr {
		t.Fatalf("emitted scalar %q reads back as %q, want %q", scalar, got, expr)
	}
	re := regexp.MustCompile(expr)
	for path, want := range map[string]bool{
		"/v1/ship.ments/abc/items":                              true,
		"/v1/ship.ments/a.b-c_d~e/items":                        true,
		"/v1/shipXments/abc/items":                              false,
		"/v1/ship.ments/../items":                               false,
		"/v1/ship.ments/.hidden/items":                          false,
		"/v1/ship.ments/a%2Fb/items":                            false,
		"/v1/ship.ments/abc/items/more":                         false,
		"/v1/ship.ments/a/b/items":                              false,
		"/v1/ship.ments//items":                                 false,
		"/x/v1/ship.ments/abc/items":                            false,
		"/v1/ship.ments/" + strings.Repeat("a", 129) + "/items": false,
		"/v1/ship.ments/" + strings.Repeat("a", 128) + "/items": true,
	} {
		if re.MatchString(path) != want {
			t.Fatalf("%q matches=%v want %v against %s", path, !want, want, expr)
		}
	}
}

func TestIngressTrailingSlash(t *testing.T) {
	text := compileIngressText(t, nil)
	// 不含模板：精确匹配，末尾的 / 原样在里面。
	slash := routeBlock(t, text, "orders-collection-slash")
	if !strings.Contains(slash, "exact: '/v1/orders/'") || strings.Contains(slash, "regex:") {
		t.Fatalf("exact path with a trailing slash\n%s", slash)
	}
	// 含模板：表达式在 $ 之前以 / 结尾。
	const want = `regex: '^/v1/orders/[A-Za-z0-9_~-][A-Za-z0-9._~-]{0,127}/$'`
	withTemplate := compileIngressText(t, func(s *IngressSpec) { s.Routes[3].LogicalPath = "/v1/orders/{id}/" })
	if !strings.Contains(routeBlock(t, withTemplate, "orders-collection-slash"), want) {
		t.Fatalf("want %s\n%s", want, routeBlock(t, withTemplate, "orders-collection-slash"))
	}
	_, expr := ingressPathMatch("/v1/orders/{id}/")
	re := regexp.MustCompile(expr)
	for path, ok := range map[string]bool{"/v1/orders/abc/": true, "/v1/orders/abc": false, "/v1/orders//": false, "/v1/orders/abc//": false, "/v1/orders/../": false} {
		if re.MatchString(path) != ok {
			t.Fatalf("%q matches=%v want %v against %s", path, !ok, ok, expr)
		}
	}
	// 带与不带是两个形状：同一个方法可以各登记一条，匹配不到同一个请求路径。
	// 示例里 orders-item 已经登记了不带斜杠的 /v1/orders/{order_id}（GET、PUT）。
	both := compileIngressText(t, func(s *IngressSpec) {
		s.Routes[3].LogicalPath = "/v1/orders/{id}/"
	})
	_, noSlash := ingressPathMatch("/v1/orders/{order_id}")
	if !strings.Contains(routeBlock(t, both, "orders-item-get"), "regex: '"+noSlash+"'") || strings.Contains(noSlash, "/$") {
		t.Fatalf("no-slash expression %s", noSlash)
	}
	shapeA, _ := ingressPathShape("/v1/orders/{id}/")
	shapeB, _ := ingressPathShape("/v1/orders/{id}")
	if shapeA != "/v1/orders/{}/" || shapeB != "/v1/orders/{}" {
		t.Fatalf("shapes %q %q", shapeA, shapeB)
	}
	// 同一个形状（带斜杠）重复仍然拒绝。
	spec := loadIngressExample(t)
	spec.Routes = append(spec.Routes, spec.Routes[3])
	last := &spec.Routes[len(spec.Routes)-1]
	last.IntentID, last.RouteID = "gwi-orders-011", "orders-collection-slash-2"
	if _, err := CompileIngress(spec); !refusalHas(err, "DUPLICATE_METHOD_SHAPE") {
		t.Fatalf("same trailing-slash shape was not refused: %v", err)
	}
}

func TestIngressRefusals(t *testing.T) {
	cases := []struct {
		name   string
		change func(*IngressSpec)
		code   string
	}{
		{"no backends", func(s *IngressSpec) { s.Backends = nil }, "NO_BACKENDS"},
		{"duplicate backend key", func(s *IngressSpec) { s.Backends[1].Key = "shipment" }, "DUPLICATE_BACKEND_KEY"},
		{"bad backend key", func(s *IngressSpec) { s.Backends[0].Key = "Shipment" }, "BACKEND_KEY"},
		{"duplicate hostname", func(s *IngressSpec) { s.Backends[1].Hostname = s.Backends[0].Hostname }, "DUPLICATE_HOSTNAME"},
		{"hostname is not DNS", func(s *IngressSpec) { s.Backends[0].Hostname = "not_dns" }, "HOSTNAME"},
		{"unused backend", func(s *IngressSpec) {
			s.Backends = append(s.Backends, IngressBackend{
				Key: "spare", BackendServiceRef: "service:cargopai/spare", Hostname: "spare.cargopai.example",
				Audiences: []string{"spare"}, UpstreamHost: "spare.example", UpstreamPort: 443,
				UpstreamTLS: TLSVerifyRequired, RouteTimeout: "5s", MaxRequestBody: "1m",
			})
		}, "UNUSED_BACKEND"},
		{"unknown backend", func(s *IngressSpec) { s.Routes[0].Backend = "nowhere" }, "UNKNOWN_BACKEND"},
		{"empty backend on a route", func(s *IngressSpec) { s.Routes[0].Backend = "" }, "UNKNOWN_BACKEND"},
		{"no audiences", func(s *IngressSpec) { s.Backends[0].Audiences = nil }, "JWT_AUDIENCE"},
		{"audience with whitespace", func(s *IngressSpec) { s.Backends[0].Audiences = []string{"a b"} }, "JWT_AUDIENCE"},
		{"empty audience", func(s *IngressSpec) { s.Backends[0].Audiences = []string{""} }, "JWT_AUDIENCE"},
		{"duplicate audience", func(s *IngressSpec) { s.Backends[0].Audiences = []string{"a", "a"} }, "DUPLICATE_AUDIENCE"},
		{"unknown caller_token", func(s *IngressSpec) { s.Backends[0].CallerToken = "KEEP" }, "CALLER_TOKEN"},
		{"header with upper case", func(s *IngressSpec) { s.Backends[0].ForwardRequestHeaders = []string{"If-Match"} }, "FORWARD_HEADER"},
		{"header duplicate", func(s *IngressSpec) { s.Backends[0].ForwardRequestHeaders = []string{"if-match", "if-match"} }, "DUPLICATE_FORWARD_HEADER"},
		{"header is a default", func(s *IngressSpec) { s.Backends[0].ForwardRequestHeaders = []string{"accept"} }, "FORWARD_HEADER_DEFAULT"},
		{"path: root only", func(s *IngressSpec) { s.Routes[0].LogicalPath = "/" }, "LOGICAL_PATH"},
		{"path: double trailing slash", func(s *IngressSpec) { s.Routes[0].LogicalPath = "/v1/x//" }, "LOGICAL_PATH"},
		{"path: double slash at the start", func(s *IngressSpec) { s.Routes[0].LogicalPath = "//v1/x" }, "LOGICAL_PATH"},
		{"path: slash after a template, doubled", func(s *IngressSpec) { s.Routes[0].LogicalPath = "/v1/{id}//" }, "LOGICAL_PATH"},
		{"path: empty segment", func(s *IngressSpec) { s.Routes[0].LogicalPath = "/v1//x" }, "LOGICAL_PATH"},
		{"path: dot dot", func(s *IngressSpec) { s.Routes[0].LogicalPath = "/v1/.." }, "LOGICAL_PATH"},
		{"path: leading dot", func(s *IngressSpec) { s.Routes[0].LogicalPath = "/v1/.hidden" }, "LOGICAL_PATH"},
		{"path: encoded slash", func(s *IngressSpec) { s.Routes[0].LogicalPath = "/v1/a%2Fb" }, "LOGICAL_PATH"},
		{"path: template with upper case", func(s *IngressSpec) { s.Routes[0].LogicalPath = "/v1/{Id}" }, "LOGICAL_PATH"},
		{"path: template inside a segment", func(s *IngressSpec) { s.Routes[0].LogicalPath = "/v1/a{id}" }, "LOGICAL_PATH"},
		{"path: unclosed template", func(s *IngressSpec) { s.Routes[0].LogicalPath = "/v1/{id" }, "LOGICAL_PATH"},
		{"path: no leading slash", func(s *IngressSpec) { s.Routes[0].LogicalPath = "v1/x" }, "LOGICAL_PATH"},
		{"path: duplicate template name", func(s *IngressSpec) { s.Routes[0].LogicalPath = "/v1/{id}/x/{id}" }, "DUPLICATE_TEMPLATE_NAME"},
		{"same shape, different template names", func(s *IngressSpec) {
			s.Routes = append(s.Routes, s.Routes[1])
			last := &s.Routes[len(s.Routes)-1]
			last.IntentID, last.RouteID, last.LogicalPath = "gwi-public-009", "public-shipment-other", "/v1/shipments/{id}"
		}, "DUPLICATE_METHOD_SHAPE"},
		{"same literal path and method", func(s *IngressSpec) {
			s.Routes = append(s.Routes, s.Routes[0])
			last := &s.Routes[len(s.Routes)-1]
			last.IntentID, last.RouteID = "gwi-public-009", "public-shipments-again"
		}, "DUPLICATE_METHOD_SHAPE"},
		{"upstream is an IP literal", func(s *IngressSpec) { s.Backends[0].UpstreamHost = "127.0.0.1" }, "UPSTREAM_HOST"},
		{"upstream tls", func(s *IngressSpec) { s.Backends[0].UpstreamTLS = "PLAIN" }, "UPSTREAM_TLS"},
		{"route timeout", func(s *IngressSpec) { s.Backends[0].RouteTimeout = "0s" }, "ROUTE_TIMEOUT"},
		{"max_request_body missing", func(s *IngressSpec) { s.Backends[1].MaxRequestBody = "" }, "MAX_REQUEST_BODY"},
		{"limiter host is not DNS", func(s *IngressSpec) { s.Pool.Limiter.Host = "limiter" }, "LIMITER_HOST"},
		{"limiter host is an IP literal", func(s *IngressSpec) { s.Pool.Limiter.Host = "127.0.0.1" }, "LIMITER_HOST"},
		{"limiter port 0", func(s *IngressSpec) { s.Pool.Limiter.Port = 0 }, "LIMITER_PORT"},
		{"limiter port too large", func(s *IngressSpec) { s.Pool.Limiter.Port = 65536 }, "LIMITER_PORT"},
		{"limiter tls_hostname is not DNS", func(s *IngressSpec) { s.Pool.Limiter.TLSHostname = "" }, "LIMITER_TLS_HOSTNAME"},
		{"limiter timeout over 2s", func(s *IngressSpec) { s.Pool.Limiter.Timeout = "3s" }, "LIMITER_TIMEOUT"},
		{"limiter timeout in milliseconds", func(s *IngressSpec) { s.Pool.Limiter.Timeout = "500ms" }, "LIMITER_TIMEOUT"},
		{"limiter timeout zero", func(s *IngressSpec) { s.Pool.Limiter.Timeout = "0s" }, "LIMITER_TIMEOUT"},
		{"limiter timeout empty", func(s *IngressSpec) { s.Pool.Limiter.Timeout = "" }, "LIMITER_TIMEOUT"},
		{"frontend_limits empty", func(s *IngressSpec) { s.Pool.FrontendLimits = &FrontendLimit{} }, "FRONTEND_LIMITS"},
		{"frontend_limits concurrent 0", func(s *IngressSpec) { zero := 0; s.Pool.FrontendLimits = &FrontendLimit{MaxConcurrentRequests: &zero} }, "FRONTEND_LIMITS"},
		{"frontend_limits connections too many", func(s *IngressSpec) {
			big := 1_000_001
			s.Pool.FrontendLimits = &FrontendLimit{MaxConnections: &big}
		}, "FRONTEND_LIMITS"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			spec := loadIngressExample(t)
			c.change(&spec)
			_, err := CompileIngress(spec)
			if !refusalHas(err, c.code) {
				t.Fatalf("want code %s, got %v", c.code, err)
			}
			var refused *Refusal
			if !errors.As(err, &refused) {
				t.Fatalf("not a Refusal: %v", err)
			}
			found := false
			for _, issue := range refused.Issues {
				found = found || issue.Code == c.code
			}
			if !found {
				t.Fatalf("no issue has code %s: %v", c.code, err)
			}
		})
	}
}

func TestIngressRefusedForwardHeaderNames(t *testing.T) {
	for _, name := range []string{
		"authorization", "cookie", "set-cookie", "host", "connection", "keep-alive", "proxy-authenticate",
		"proxy-authorization", "proxy-connection", "te", "trailer", "transfer-encoding", "upgrade",
		"content-length", "forwarded", "x-forwarded-for", "x-forwarded-", "x-idp-verified-subject", "x-idp-x",
	} {
		spec := loadIngressExample(t)
		spec.Backends[0].ForwardRequestHeaders = []string{name}
		_, err := CompileIngress(spec)
		if !refusalHas(err, "FORWARD_HEADER_REFUSED") {
			t.Fatalf("%s was not refused: %v", name, err)
		}
	}
	for _, name := range []string{"idempotency-key", "if-match", "x-request-source", "x-forwarded", "x-idpx"} {
		spec := loadIngressExample(t)
		spec.Backends[0].ForwardRequestHeaders = []string{name}
		if _, err := CompileIngress(spec); err != nil {
			t.Fatalf("%s was refused: %v", name, err)
		}
	}
}

// 形状不同的重叠不检测：字面段对模板段、深浅不同，都编得过（ADR-0027 决定 2）。
func TestIngressDifferentShapesMayOverlap(t *testing.T) {
	text := compileIngressText(t, func(s *IngressSpec) {
		s.Routes = append(s.Routes, s.Routes[2])
		last := &s.Routes[len(s.Routes)-1]
		last.IntentID, last.RouteID, last.LogicalPath = "gwi-orders-009", "orders-new", "/v1/orders/new"
		last.AllowedMethods = []string{"GET"}
	})
	if !strings.Contains(routeBlock(t, text, "orders-new"), "exact: '/v1/orders/new'") {
		t.Fatalf("overlapping literal route was not compiled exact\n%s", text)
	}
}

func TestIngressSameShapeOnDifferentBackendsIsFine(t *testing.T) {
	compileIngressText(t, func(s *IngressSpec) {
		s.Routes = append(s.Routes, s.Routes[0])
		last := &s.Routes[len(s.Routes)-1]
		last.IntentID, last.RouteID, last.Backend = "gwi-orders-009", "orders-shipments", "orders"
	})
}

func TestParseIngressSpecRefusesOldFields(t *testing.T) {
	var doc map[string]any
	if err := json.Unmarshal(readBytes(t, filepath.Join(repoRoot(t), "contracts/gateway/ingress-compile-spec.example.json")), &doc); err != nil {
		t.Fatal(err)
	}
	pool := func() map[string]any { return doc["pool"].(map[string]any) }
	cases := []struct {
		name   string
		change func()
	}{
		{"pool public_hostname", func() { pool()["public_hostname"] = "api.cargopai.example" }},
		{"backend public_hostname", func() {
			backend := doc["backends"].([]any)[0].(map[string]any)
			backend["public_hostname"] = backend["hostname"]
			delete(backend, "hostname")
		}},
		{"pool jwt_audiences", func() { pool()["jwt_audiences"] = []any{"example-ingress"} }},
		{"single backend", func() { doc["backend"] = doc["backends"].([]any)[0] }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			saved, _ := json.Marshal(doc)
			defer func() { _ = json.Unmarshal(saved, &doc) }()
			c.change()
			data, err := json.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ParseIngressSpec(data); !refusalHas(err, "UNKNOWN_FIELD") {
				t.Fatalf("old field was not refused: %v", err)
			}
		})
	}
}

func TestCompileIngressRefusesIPLiteral(t *testing.T) {
	spec := loadIngressExample(t)
	spec.Backends[0].UpstreamHost = "127.0.0.1"
	_, err := CompileIngress(spec)
	if !refusalHas(err, "UPSTREAM_HOST") {
		t.Fatalf("ip literal upstream was not refused: %v", err)
	}
}

func TestParseSpecDoesNotDecodeIngress(t *testing.T) {
	root := repoRoot(t)
	ingress := readBytes(t, filepath.Join(root, "contracts/gateway/ingress-compile-spec.example.json"))
	egress := readBytes(t, filepath.Join(root, "deploy/providers/wanbexpress/compile-spec.json"))
	if !IngressDocument(ingress) {
		t.Fatal("example was not detected as ingress")
	}
	if IngressDocument(egress) {
		t.Fatal("egress spec was detected as ingress")
	}
	if _, err := ParseSpec(ingress); err == nil {
		t.Fatal("ParseSpec decoded an ingress document")
	}
	if _, err := ParseSpec(egress); err != nil {
		t.Fatal(err)
	}
	if _, err := ParseIngressSpec(ingress); err != nil {
		t.Fatal(err)
	}
}

func loadIngressExample(t *testing.T) IngressSpec {
	t.Helper()
	spec, err := ParseIngressSpec(readBytes(t, filepath.Join(repoRoot(t), "contracts/gateway/ingress-compile-spec.example.json")))
	if err != nil {
		t.Fatal(err)
	}
	return spec
}

func readBytes(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// 限流那一跳的形状与出站对 gateway-authz 的一样：失败即拒绝、钉名字的双向 TLS、超时、决定编号的映射。
func TestIngressLimiterOnEveryBusinessRoute(t *testing.T) {
	text := compileIngressText(t, nil)
	if got, want := strings.Count(text, "extAuthz:"), 9; got != want {
		t.Fatalf("extAuthz on %d routes, want %d (every business route, not the read-back route)\n%s", got, want, text)
	}
	if strings.Contains(routeBlock(t, text, "read-back"), "extAuthz") {
		t.Fatal("the read-back route asks the limiter")
	}
	block := routeBlock(t, text, "orders-item-put")
	for _, needle := range []string{
		"extAuthz:\n      host: 'limiter.ingress.test:8445'",
		"denyWithStatus: 503",
		"cert: 'tls/gateway.crt'",
		"key: 'tls/gateway.key'",
		"root: 'tls/ca.crt'",
		"hostname: 'limiter.ingress.test'",
		"requestTimeout: '1s'",
		`path: '"/v1/limit"'`,
		"x-idp-verified-subject: 'jwt.sub'",
		"x-idp-verified-tenant: 'jwt.tenant_id'",
		`x-idp-backend: '"orders"'`,
		`x-idp-route-id: '"orders-item"'`,
		`decision_id: 'response.headers["x-idp-decision-id"]'`,
	} {
		if !strings.Contains(block, needle) {
			t.Fatalf("missing %s\n%s", needle, block)
		}
	}
	// 路由 id 是规格里的 route_id，不是带方法后缀的路由名：同一条路由的几个方法共用一个路由维度。
	if !strings.Contains(routeBlock(t, text, "orders-item-get"), `x-idp-route-id: '"orders-item"'`) {
		t.Fatal("a multi-method route sends its emitted name instead of its route_id")
	}
	// 令牌不交给限流服务；也没有出站专用的东西。
	for _, banned := range []string{"authorization: ", "includeRequestHeaders", "includeResponseHeaders", "traceparent: "} {
		at := strings.Index(block, "extAuthz:")
		end := strings.Index(block[at:], "urlRewrite:")
		if strings.Contains(block[at:at+end], banned) {
			t.Fatalf("the limiter hop carries %q\n%s", banned, block)
		}
	}
	// 顺序：jwtAuth、主体规则、extAuthz、其余。
	order := []string{"jwtAuth:", "authorization:", "extAuthz:", "urlRewrite:"}
	last := -1
	for _, name := range order {
		at := strings.Index(block, name)
		if at < 0 || at < last {
			t.Fatalf("policy %s missing or out of order\n%s", name, block)
		}
		last = at
	}
}

func TestIngressWithoutLimiterEmitsNoExtAuthz(t *testing.T) {
	text := compileIngressText(t, func(s *IngressSpec) { s.Pool.Limiter, s.Pool.FrontendLimits = nil, nil })
	lower := strings.ToLower(text)
	for _, banned := range []string{"extauthz", "limit_decision_id", "decision_id", "backend_ref", "maxconcurrentrequests", "maxconnections"} {
		if strings.Contains(lower, banned) {
			t.Fatalf("a spec without limiter and frontend_limits emits %s\n%s", banned, text)
		}
	}
	for _, needle := range []string{"tenant_ref: 'jwt.tenant_id'", "subject_ref: 'jwt.sub'"} {
		if !strings.Contains(text, needle) {
			t.Fatalf("missing %s\n%s", needle, text)
		}
	}
}

// max_request_body 必填、没有默认值，上限 64m；编译器不把它写进网关配置（网关没有请求体上限），所以输出不随它变。
func TestIngressMaxRequestBody(t *testing.T) {
	for _, good := range []string{"1k", "512k", "999k", "1m", "4m", "10m", "64m"} {
		spec := loadIngressExample(t)
		spec.Backends[0].MaxRequestBody = good
		if _, err := CompileIngress(spec); err != nil {
			t.Errorf("%q refused: %v", good, err)
		}
	}
	for _, bad := range []string{"", "0", "0m", "0k", "1", "1g", "65m", "100m", "1000k", "1.5m", "1M", "1 m", " 1m", "-1m", "01m", "m", "1mb"} {
		spec := loadIngressExample(t)
		spec.Backends[0].MaxRequestBody = bad
		if _, err := CompileIngress(spec); !refusalHas(err, "MAX_REQUEST_BODY") {
			t.Errorf("%q was not refused with MAX_REQUEST_BODY: %v", bad, err)
		}
	}
	a := compileIngressText(t, func(s *IngressSpec) { s.Backends[0].MaxRequestBody = "1m" })
	b := compileIngressText(t, func(s *IngressSpec) { s.Backends[0].MaxRequestBody = "64m" })
	if a != b {
		t.Fatal("the gateway config changed with max_request_body: the compiler is not supposed to write it")
	}
}

// 字段缺在 JSON 里（不是空串）也拒绝：解码不给默认值。
func TestParseIngressSpecWithoutMaxRequestBodyIsRefused(t *testing.T) {
	var doc map[string]any
	if err := json.Unmarshal(readBytes(t, filepath.Join(repoRoot(t), "contracts/gateway/ingress-compile-spec.example.json")), &doc); err != nil {
		t.Fatal(err)
	}
	delete(doc["backends"].([]any)[0].(map[string]any), "max_request_body")
	data, _ := json.Marshal(doc)
	spec, err := ParseIngressSpec(data)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CompileIngress(spec); !refusalHas(err, "MAX_REQUEST_BODY") {
		t.Fatalf("a backend without max_request_body was not refused: %v", err)
	}
}

// 入口的访问日志去掉内置的 http.path（带完整查询串）、写回 request.path；出站与 AI 的日志不动，那一边由 cmd/gateway-control 的字节比对守着。
func TestIngressAccessLogHasPathWithoutQuery(t *testing.T) {
	text := compileIngressText(t, nil)
	for _, needle := range []string{"    remove:\n    - 'http.path'\n", "      http.path: 'request.path'\n"} {
		if !strings.Contains(text, needle) {
			t.Fatalf("missing %q\n%s", needle, text)
		}
	}
	for _, banned := range []string{"request.uri", "request.query"} {
		if strings.Contains(text, banned) {
			t.Fatalf("the access log would carry %s", banned)
		}
	}
}

func TestIngressAccessLogFields(t *testing.T) {
	with := compileIngressText(t, nil)
	without := compileIngressText(t, func(s *IngressSpec) { s.Pool.Limiter = nil })
	decision := `limit_decision_id: 'has(extauthz.decision_id) ? extauthz.decision_id : response.headers["x-idp-decision-id"]'`
	if !strings.Contains(with, decision) {
		t.Fatalf("the limit decision id is not in the access log\n%s", with)
	}
	if strings.Contains(without, "limit_decision_id") {
		t.Fatal("limit_decision_id without a limiter: the expression would read a header the backend can set")
	}
	// 与出站的 authz_decision_id 同一个表达式，不另写一份。
	if !strings.Contains(decision, fixedAuthzDecision) {
		t.Fatal("the ingress decision id expression differs from the egress one")
	}
	for _, text := range []string{with, without} {
		for _, needle := range []string{"tenant_ref: 'jwt.tenant_id'", "subject_ref: 'jwt.sub'"} {
			if !strings.Contains(text, needle) {
				t.Fatalf("missing %s\n%s", needle, text)
			}
		}
	}
}

// frontend_limits 与出站是同一个对象，由同一个发射器写（frontendLimitPairs），出站一侧的输出由 compile_test 与字节比对守着。
func TestIngressFrontendLimitsEmitLikeEgress(t *testing.T) {
	text := compileIngressText(t, nil)
	for _, needle := range []string{"  http:\n    maxConcurrentRequests: 500", "  tcp:\n    maxConnections: 2000"} {
		if !strings.Contains(text, needle) {
			t.Fatalf("missing %q\n%s", needle, text)
		}
	}
	only := 7
	one := compileIngressText(t, func(s *IngressSpec) { s.Pool.FrontendLimits = &FrontendLimit{MaxConcurrentRequests: &only} })
	if !strings.Contains(one, "maxConcurrentRequests: 7") || strings.Contains(one, "maxConnections") {
		t.Fatalf("one limit only\n%s", one)
	}
}

func TestParseIngressSpecRefusesUnknownLimiterFields(t *testing.T) {
	raw := string(readBytes(t, "../../../contracts/gateway/ingress-compile-spec.example.json"))
	for name, from := range map[string]string{
		"limiter":         `"timeout": "1s"`,
		"frontend_limits": `"max_connections": 2000`,
	} {
		changed := strings.Replace(raw, from, from+`, "unknown_field": 1`, 1)
		if changed == raw {
			t.Fatalf("%s: the example does not contain %s", name, from)
		}
		if _, err := ParseIngressSpec([]byte(changed)); !refusalHas(err, "UNKNOWN_FIELD") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// route_timeout：1s 到 300s（ADR-0034 决定 1）；front 与桥要等得比它久，所以有上界。
func TestIngressRouteTimeoutBounds(t *testing.T) {
	for _, good := range []string{"1s", "9s", "10s", "30s", "99s", "100s", "299s", "300s"} {
		spec := loadIngressExample(t)
		spec.Backends[0].RouteTimeout = good
		if _, err := CompileIngress(spec); err != nil {
			t.Errorf("%q refused: %v", good, err)
		}
	}
	for _, bad := range []string{"", "0s", "301s", "1000s", "99999s", "5", "5m", "1.5s", "05s", " 5s"} {
		spec := loadIngressExample(t)
		spec.Backends[0].RouteTimeout = bad
		if _, err := CompileIngress(spec); !refusalHas(err, "ROUTE_TIMEOUT") {
			t.Errorf("%q was not refused with ROUTE_TIMEOUT: %v", bad, err)
		}
	}
}

// response_location（ADR-0034 决定 2）：不写与 STRIP 的编译结果一个字节不差，也就是与改动之前一样；
// PREFIX_PATH 只让这个后端各路由的移除名单少一项 location，set-cookie 仍在，别的后端不动。
func TestIngressResponseLocation(t *testing.T) {
	plain := compileIngressText(t, nil)
	strip := compileIngressText(t, func(s *IngressSpec) { s.Backends[0].ResponseLocation = "STRIP" })
	if plain != strip {
		t.Fatal("an explicit STRIP changes the compiled file")
	}
	removeBoth := "    responseHeaderModifier:\n      remove:\n      - 'location'\n      - 'set-cookie'\n"
	removeCookie := "    responseHeaderModifier:\n      remove:\n      - 'set-cookie'\n"
	spec := loadIngressExample(t)
	perBackend := map[string]int{}
	for _, route := range spec.Routes {
		perBackend[route.Backend] += len(route.AllowedMethods)
	}
	if strings.Count(plain, removeBoth) != spec.countBusinessRoutes() || strings.Contains(plain, removeCookie) {
		t.Fatal("by default every business route removes location and set-cookie")
	}
	opted := compileIngressText(t, func(s *IngressSpec) { s.Backends[0].ResponseLocation = "PREFIX_PATH" })
	first := perBackend[spec.Backends[0].Key]
	if strings.Count(opted, removeCookie) != first || strings.Count(opted, removeBoth) != spec.countBusinessRoutes()-first {
		t.Fatalf("PREFIX_PATH must change exactly the %d routes of backend %s: cookie-only %d, both %d",
			first, spec.Backends[0].Key, strings.Count(opted, removeCookie), strings.Count(opted, removeBoth))
	}
	if strings.Count(opted, "'set-cookie'") != strings.Count(plain, "'set-cookie'") {
		t.Fatal("set-cookie must stay removed on every route, whatever response_location says")
	}
	for _, bad := range []string{"KEEP", "prefix_path", "PASS"} {
		spec := loadIngressExample(t)
		spec.Backends[0].ResponseLocation = bad
		if _, err := CompileIngress(spec); !refusalHas(err, "RESPONSE_LOCATION") {
			t.Errorf("%q was not refused with RESPONSE_LOCATION: %v", bad, err)
		}
	}
}

func (s IngressSpec) countBusinessRoutes() int {
	total := 0
	for _, route := range s.Routes {
		total += len(route.AllowedMethods)
	}
	return total
}

// ADR-0038：不写 caller_errors，编出来的与以前一字不差；写 JSON 只多两样：访问日志里的编号，和应用应答上的记号。
// 划给 API Fabric 的范围（ADR-0039）：不进配置；这份规格里属于它的路由也要在范围里；还没有路由时允许为空。
func TestIngressFabricScope(t *testing.T) {
	plain, err := CompileIngress(loadIngressExample(t))
	if err != nil {
		t.Fatal(err)
	}
	open := func(change func(*IngressSpec)) (string, error) {
		spec := loadIngressExample(t)
		spec.Backends[0].Fabric = &IngressFabric{PathPrefixes: []string{"/v1"}}
		if change != nil {
			change(&spec)
		}
		art, err := CompileIngress(spec)
		return string(art.GatewayYAML), err
	}
	if text, err := open(nil); err != nil || text != string(plain.GatewayYAML) {
		t.Fatalf("划了范围，编出来的配置变了：%v", err)
	}
	key := loadIngressExample(t).Backends[0].Key
	dropRoutes := func(spec *IngressSpec, all bool) {
		var kept []IngressRoute
		for _, route := range spec.Routes {
			if !all && route.Backend != key {
				kept = append(kept, route)
			}
		}
		spec.Routes = kept
	}
	if _, err := open(func(s *IngressSpec) { dropRoutes(s, false) }); err != nil {
		t.Fatalf("划给 Fabric 的后端还没有路由应当可以：%v", err)
	}
	text, err := open(func(s *IngressSpec) { dropRoutes(s, true); s.Backends = s.Backends[:1] })
	if err != nil || !strings.Contains(text, "read-back") || strings.Contains(text, "extAuthz") {
		t.Fatalf("一条业务路由都没有时只剩回读口：%v", err)
	}
	for name, c := range map[string]struct {
		code   string
		change func(*IngressSpec)
	}{
		"范围外的路径":   {"OUTSIDE_FABRIC_SCOPE", func(s *IngressSpec) { s.Backends[0].Fabric.PathPrefixes = []string{"/v1/ship"} }},
		"范围外的方法":   {"OUTSIDE_FABRIC_SCOPE", func(s *IngressSpec) { s.Backends[0].Fabric.Methods = []string{"DELETE"} }},
		"一个前缀也没有":  {"FABRIC_SCOPE", func(s *IngressSpec) { s.Backends[0].Fabric.PathPrefixes = nil }},
		"前缀带模板":    {"FABRIC_SCOPE", func(s *IngressSpec) { s.Backends[0].Fabric.PathPrefixes = []string{"/v1", "/v2/{x}"} }},
		"前缀重复":     {"FABRIC_SCOPE", func(s *IngressSpec) { s.Backends[0].Fabric.PathPrefixes = []string{"/v1", "/v1"} }},
		"不认得的方法":   {"FABRIC_SCOPE", func(s *IngressSpec) { s.Backends[0].Fabric.Methods = []string{"GET", "HEAD", "TRACE"} }},
		"没划范围又没路由": {"UNUSED_BACKEND", func(s *IngressSpec) { dropRoutes(s, false); s.Backends[0].Fabric = nil }},
	} {
		_, err := open(c.change)
		if err == nil || !strings.Contains(err.Error(), c.code) {
			t.Errorf("%s：想要 %s，得到 %v", name, c.code, err)
		}
	}
	// 模板段不能借前缀的壳：/{x} 匹配得到 /admin，所以不在 /v1 之内。
	scope := &IngressFabric{PathPrefixes: []string{"/v1/orders"}}
	for path, want := range map[string]bool{
		"/v1/orders": true, "/v1/orders/": true, "/v1/orders/{id}": true, "/v1/orders2": false, "/v1/{x}": false, "/{x}/orders": false, "/v1": false,
	} {
		if got := scope.covers(IngressRoute{LogicalPath: path, AllowedMethods: []string{"GET"}}); got != want {
			t.Errorf("%s 在 /v1/orders 之内：%v，想要 %v", path, got, want)
		}
	}
}

func TestIngressCallerErrors(t *testing.T) {
	plain := compileIngressText(t, nil)
	for _, needle := range []string{"x-idp-answered-by", "request_id", "x-request-id"} {
		if strings.Contains(plain, needle) {
			t.Fatalf("%s without caller_errors", needle)
		}
	}
	jsonErrors := compileIngressText(t, func(s *IngressSpec) { s.Pool.CallerErrors = "JSON" })
	logged := "      request_id: 'default(metadata.request_id, request.headers[\"x-request-id\"])'\n"
	kept := "          metadata:\n            request_id: 'request.headers[\"x-request-id\"]'\n"
	mark := "        response:\n          set:\n            x-idp-answered-by: '" + ingressAnsweredBy + "'\n"
	if strings.Count(jsonErrors, logged) != 1 {
		t.Fatalf("the access log must record the id once\n%s", jsonErrors)
	}
	if got, want := strings.Count(jsonErrors, mark), loadIngressExample(t).countBusinessRoutes(); got != want {
		t.Fatalf("%d routes mark the application's answers, want all %d", got, want)
	}
	// a served request has lost the header by the time its line is written: without this its line has no id
	if got, want := strings.Count(jsonErrors, kept), loadIngressExample(t).countBusinessRoutes(); got != want {
		t.Fatalf("%d routes keep the id for the access log, want all %d\n%s", got, want, jsonErrors)
	}
	if rest := strings.NewReplacer(logged, "", mark, "", kept, "").Replace(jsonErrors); rest != plain {
		t.Fatal("caller_errors changes something besides the log field, the id kept for it and the mark")
	}
	for _, bad := range []string{"json", "TEXT", "HTML"} {
		spec := loadIngressExample(t)
		spec.Pool.CallerErrors = bad
		if _, err := CompileIngress(spec); !refusalHas(err, "CALLER_ERRORS") {
			t.Errorf("%q was not refused with CALLER_ERRORS: %v", bad, err)
		}
	}
}
