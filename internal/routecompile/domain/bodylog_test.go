package domain

import (
	"regexp"
	"strings"
	"testing"
)

func compiledAdd(t *testing.T, art CompiledArtifacts) map[string]string {
	t.Helper()
	text := string(art.GatewayYAML)
	start := strings.Index(text, "  accessLog:\n")
	if start < 0 {
		t.Fatal("no accessLog\n" + text)
	}
	block := text[start:]
	at := strings.Index(block, "    add:\n")
	if at < 0 {
		t.Fatal("no add\n" + block)
	}
	out := map[string]string{}
	for _, line := range strings.Split(block[at:], "\n")[1:] {
		if !strings.HasPrefix(line, "      ") {
			break
		}
		key, _, _ := strings.Cut(strings.TrimSpace(line), ":")
		out[key] = line
	}
	return out
}

var newFields = []string{"req_id", "req_h", "req_h_masked", "req_body", "req_body_size", "resp_h", "resp_h_masked", "resp_body", "resp_body_size"}

func TestEgressAccessLogRecordsBodiesByDefaultAndNotWhenSwitchedOff(t *testing.T) {
	art, err := Compile(wanbSpec())
	if err != nil {
		t.Fatal(err)
	}
	add := compiledAdd(t, art)
	for _, f := range newFields {
		if _, ok := add[f]; !ok {
			t.Errorf("missing %s", f)
		}
	}
	for _, kept := range []string{"authz_decision_id", "tenant_ref", "provider_reference_id", "provider_request_id"} {
		if _, ok := add[kept]; !ok {
			t.Errorf("lost %s", kept)
		}
	}
	// ADR-0029 removed these from the log; nothing here brings them back.
	text := string(art.GatewayYAML)
	for _, banned := range []string{"url.query", "request.uri", "http.path:"} {
		if strings.Contains(text, banned) {
			t.Errorf("%s is back", banned)
		}
	}
	off := false
	spec := wanbSpec()
	spec.Pool.RecordBodies = &off
	art, err = Compile(spec)
	if err != nil {
		t.Fatal(err)
	}
	add = compiledAdd(t, art)
	for _, f := range newFields {
		if _, ok := add[f]; ok {
			t.Errorf("%s written with record_bodies=false", f)
		}
	}
	if len(add) != 4 {
		t.Errorf("record_bodies=false must leave the four old fields only: %v", add)
	}
	for _, banned := range []string{"uuid()", "type(request.headers", "type(response.headers"} {
		if strings.Contains(string(art.GatewayYAML), banned) {
			t.Errorf("%s remains with record_bodies=false", banned)
		}
	}
}

func TestIngressAccessLogRecordsBodiesAndKeepsThePathRemoval(t *testing.T) {
	art := compileIngressExample(t)
	text := string(art.GatewayYAML)
	for _, f := range newFields {
		if !strings.Contains(text, "      "+f+": ") {
			t.Errorf("ingress lacks %s", f)
		}
	}
	if !strings.Contains(text, "remove:\n        - 'http.path'") && !strings.Contains(text, "- 'http.path'") {
		t.Errorf("http.path removal is gone")
	}
	if strings.Contains(strings.ToLower(text), "hc-owedeveloper") || strings.Contains(strings.ToLower(text), "sf-openapi") {
		t.Errorf("a carrier scheme in the ingress configuration")
	}
}

func compileIngressExample(t *testing.T) CompiledArtifacts {
	t.Helper()
	art, err := CompileIngress(loadIngressExample(t))
	if err != nil {
		t.Fatal(err)
	}
	return art
}

func TestIngressSwitchOff(t *testing.T) {
	spec := loadIngressExample(t)
	off := false
	spec.Pool.RecordBodies = &off
	art, err := CompileIngress(spec)
	if err != nil {
		t.Fatal(err)
	}
	text := string(art.GatewayYAML)
	for _, f := range newFields {
		if strings.Contains(text, "      "+f+": ") {
			t.Errorf("%s written with record_bodies=false", f)
		}
	}
}

func TestCredentialHeaderOfTheSpecJoinsTheList(t *testing.T) {
	spec := wanbSpec()
	spec.Provider.CredentialScheme = "Zed-Key "
	spec.Provider.CredentialHeader = "x-carrier-access" // 名字里没有 auth、token、key……：只有规格能让它进名单
	art, err := Compile(spec)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"req_h", "req_h_masked", "resp_h", "resp_h_masked"} {
		line := compiledAdd(t, art)[field]
		if !strings.Contains(line, "x-carrier-access") {
			t.Errorf("%s does not know the carrier's credential header", field)
		}
	}
	if !strings.Contains(compiledAdd(t, art)["req_h_masked"], `"Zed-Key"`) {
		t.Errorf("the carrier's scheme word is not in the whitelist")
	}
	b := bodyLoggingFor(spec.Provider, nil)
	if !b.IsCredentialHeader("x-carrier-access") || (BodyLogging{}).IsCredentialHeader("x-carrier-access") {
		t.Errorf("only a spec naming it makes x-carrier-access a credential header")
	}
	// 默认的 authorization 不算额外的。
	if h := bodyLoggingFor(wanbSpec().Provider, nil).CredentialHeaders; len(h) != 0 {
		t.Errorf("%v", h)
	}
}

func TestCredentialLikeNames(t *testing.T) {
	var b BodyLogging
	for _, name := range []string{"authorization", "Authorization", "proxy-authorization", "cookie", "set-cookie", "x-forwarded-access-token",
		"x-api-key", "x-auth-user", "x-token", "x-secret", "x-credentials", "x-password", "x-signature", "x-session-id", "x-foo-key"} {
		if !b.IsCredentialHeader(name) {
			t.Errorf("%s should be credential-like", name)
		}
	}
	for _, name := range []string{"idempotency-key", "content-type", "accept", "traceparent", "x-client-trace", "content-length", "content-encoding"} {
		if b.IsCredentialHeader(name) {
			t.Errorf("%s should not be", name)
		}
	}
}

// 表达式里的 Rust 正则用 \x{..}、\p{..}、类集合减法；Go 的 regexp 认前两种，不认减法，所以只对没有减法的做语法检查。
func TestExpressionRegexesCompileInGo(t *testing.T) {
	for _, re := range []string{tierNarrowRe, asciiRe, jwtRe, BodyLogging{CredentialHeaders: []string{"x-a"}}.CredentialNameRegexp()} {
		if _, err := regexp.Compile(re); err != nil {
			t.Errorf("%s: %v", re, err)
		}
	}
}

func TestExpressionsHaveNoNewlinesAndNoSingleQuoteTrouble(t *testing.T) {
	for name, expr := range BodyLogFields(BodyLogging{CredentialHeaders: []string{"x-carrier-access"}, ExtraSchemes: []string{"Zed-Key"}}) {
		if strings.ContainsAny(expr, "\n\r") {
			t.Errorf("%s has a newline", name)
		}
	}
}

// 一个方向最坏的头加正文占多少字节：每字段的上限乘以每字符最坏的字节数（量到的，见文件头）。
func TestWorstCaseBudgetFitsTheChannel(t *testing.T) {
	const channel = 16000
	perSide := BodyBytesMax + HeaderBytesMax
	if total := 2*perSide + 64 /*req_id、大小*/ + 200; /*字段名与引号*/ total+OtherFieldsBytesBudget > channel {
		t.Fatalf("two sides need %d bytes plus %d for the rest: over %d", total, OtherFieldsBytesBudget, channel)
	}
}

// ---- ADR-0033 工作包 4：OTLP 通道 ----

func otlpSpec() *BodiesOTLP {
	return &BodiesOTLP{Host: "172.17.0.1:4318", Path: "/otlp/egress-test/0123456789abcdefTOKEN"}
}

func TestOTLPModeWritesTheChannelTheMarkerAndWholeBodies(t *testing.T) {
	spec := wanbSpec()
	spec.Pool.BodiesOTLP = otlpSpec()
	art, err := Compile(spec)
	if err != nil {
		t.Fatal(err)
	}
	text := string(art.GatewayYAML)
	for _, want := range []string{"otlp:\n      host: '172.17.0.1:4318'\n      path: '/otlp/egress-test/0123456789abcdefTOKEN'\n      protocol: 'http'\n", "remove:\n    - 'url.query'\n", "log_via: '\"otlp\"'"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q\n%s", want, text)
		}
	}
	add := compiledAdd(t, art)
	if strings.Contains(add["req_body"], "substring") || !strings.Contains(add["req_body"], "string(request.body)") {
		t.Errorf("the body is not whole: %s", add["req_body"])
	}
	if strings.Contains(add["req_h"], `x20`) || strings.Contains(add["req_h_masked"], `x20`) {
		t.Errorf("the ASCII-only line filter belongs to the syslog channel")
	}
	if !strings.Contains(add["req_h_masked"], "65536") || strings.Contains(add["req_h_masked"], "1100") {
		t.Errorf("the OTLP header limit")
	}
	// 没有 OTLP 时一个字也不写：标记、通道、remove 都没有。
	plain, _ := Compile(wanbSpec())
	for _, banned := range []string{"otlp", "log_via", "url.query"} {
		if strings.Contains(string(plain.GatewayYAML), banned) {
			t.Errorf("%s in the syslog configuration", banned)
		}
	}
	// 凭证的缩短在两个通道上是同一份：同样的名单、同样的方案词。
	for _, field := range []string{"req_h_masked", "resp_h_masked"} {
		a, b := compiledAdd(t, plain)[field], add[field]
		for _, needle := range []string{`"Hc-OweDeveloper"`, `'.****'`, "[hidden, len ", "idempotency-key"} {
			if strings.Contains(a, needle) != strings.Contains(b, needle) {
				t.Errorf("%s: %q differs between the channels", field, needle)
			}
		}
	}
}

func TestEveryShortenedJWTEndsWithTheMarkerWhatEverItsSize(t *testing.T) {
	// 宿主机上的 Gatekeeper 令牌：头 96、载荷 481 以上，在 600 的上限里被截掉了 .****（2026-12-10）。现在每一项自己有头与载荷的上限，
	// 超过的写 ...，收尾的 .**** 在任何长度下都在，不靠整段的截断。
	for _, mode := range []*BodiesOTLP{nil, otlpSpec()} {
		b := BodyLogging{OTLP: mode}
		expr := b.MaskedHeadersExpr("request.headers")
		if strings.Count(expr, `".****"`) != 1 || !strings.Contains(expr, `+ "..." :`) {
			t.Errorf("the JWT rule: %s", expr)
		}
		hMax, pMax := b.jwtLimits()
		entry := len("authorization: Bearer ") + hMax + 3 + 1 + pMax + 3 + len(".****")
		if entry > b.maskedChars() {
			t.Errorf("one shortened JWT entry (%d) must fit its field (%d)", entry, b.maskedChars())
		}
	}
}

func TestOTLPSpecChecks(t *testing.T) {
	bad := []*BodiesOTLP{{Host: "", Path: otlpSpec().Path}, {Host: "172.17.0.1", Path: otlpSpec().Path}, {Host: "172.17.0.1:4318", Path: "/v1/logs"},
		{Host: "172.17.0.1:4318", Path: "/otlp/egress-test/short"}, {Host: "172.17.0.1:4318", Path: "/otlp/a b/0123456789abcdefTOKEN"}}
	for _, o := range bad {
		spec := wanbSpec()
		spec.Pool.BodiesOTLP = o
		if _, err := Compile(spec); err == nil {
			t.Errorf("%+v should be refused", o)
		}
	}
	off := false
	spec := wanbSpec()
	spec.Pool.RecordBodies, spec.Pool.BodiesOTLP = &off, otlpSpec()
	if _, err := Compile(spec); err == nil {
		t.Error("bodies_otlp with record_bodies false")
	}
}

func TestIngressOTLPKeepsThePathRemovalAndAddsTheQueryRemoval(t *testing.T) {
	spec := loadIngressExample(t)
	spec.Pool.BodiesOTLP = &BodiesOTLP{Host: "172.17.0.1:4318", Path: "/otlp/ingress/0123456789abcdefTOKEN"}
	art, err := CompileIngress(spec)
	if err != nil {
		t.Fatal(err)
	}
	text := string(art.GatewayYAML)
	if !strings.Contains(text, "remove:\n    - 'http.path'\n    - 'url.query'\n") || !strings.Contains(text, "otlp:\n      host: '172.17.0.1:4318'") || !strings.Contains(text, "log_via") {
		t.Errorf("%s", text)
	}
}

// 回读口上看守读配置的两个 GET 不进访问日志（也就不进 OTLP）：每个池每分钟一条的 /config_dump 整份配置不能成为一行访问日志的 resp_body
// （装机之后在宿主机上发现，ADR-0033 末尾那一节）。filter 只在池记头与正文时写；编译器是唯一的出处，两份手写的承运商配置与它逐项相等。
func TestReadBackFilter(t *testing.T) {
	want := `!(destination.port == 8443 && request.method == "GET" && (request.path == "/config_dump" || request.path == "/api/runtime") && response.code == 200)`
	if got := ReadBackFilter(8443); got != want {
		t.Fatalf("filter\n got %s\nwant %s", got, want)
	}
	line := "    filter: '" + want + "'\n"
	off := false
	compilers := map[string]func(record *bool, otlp *BodiesOTLP) CompiledArtifacts{
		"wanbexpress": func(record *bool, otlp *BodiesOTLP) CompiledArtifacts {
			spec := wanbSpec()
			spec.Pool.RecordBodies, spec.Pool.BodiesOTLP = record, otlp
			art, err := Compile(spec)
			if err != nil {
				t.Fatal(err)
			}
			return art
		},
		"sfintl": func(record *bool, otlp *BodiesOTLP) CompiledArtifacts {
			spec := sfSpec()
			spec.Pool.RecordBodies, spec.Pool.BodiesOTLP = record, otlp
			art, err := Compile(spec)
			if err != nil {
				t.Fatal(err)
			}
			return art
		},
		"ingress": func(record *bool, otlp *BodiesOTLP) CompiledArtifacts {
			spec := loadIngressExample(t)
			spec.Pool.RecordBodies, spec.Pool.BodiesOTLP = record, otlp
			art, err := CompileIngress(spec)
			if err != nil {
				t.Fatal(err)
			}
			return art
		},
	}
	for name, compile := range compilers {
		for _, otlp := range []*BodiesOTLP{nil, otlpSpec()} {
			text := string(compile(nil, otlp).GatewayYAML)
			if strings.Count(text, "    filter: ") != 1 || !strings.Contains(text, line) {
				t.Errorf("%s (otlp %v): the read-back filter is not written exactly once in the access log\n%s", name, otlp != nil, text)
			}
			// filter 在 add 之前，在 accessLog 里，不在别处
			at := strings.Index(text, "  accessLog:\n")
			if f, a := strings.Index(text, line), strings.Index(text[at:], "    add:\n")+at; at < 0 || f < at || f > a {
				t.Errorf("%s: the filter is not inside accessLog before add", name)
			}
			if otlp != nil {
				continue
			}
			if strings.Contains(string(compile(&off, nil).GatewayYAML), "filter:") {
				t.Errorf("%s: record_bodies false must leave the access log as it was (no filter)", name)
			}
		}
	}
}

// ---- ADR-0046：有的路径不留正文 ----

func TestIngressUnrecordedBodyPaths(t *testing.T) {
	plain := compileIngressText(t, nil)
	if strings.Contains(plain, "body_rule") || compileIngressText(t, func(s *IngressSpec) { s.Backends[0].UnrecordedBodyPaths = []string{} }) != plain {
		t.Fatal("no list must compile to the same bytes as before")
	}
	const cond = `(request.path == "/v1/orders" || request.path.startsWith("/v1/orders/") || request.path == "/v1/people" || request.path.startsWith("/v1/people/"))`
	for _, otlp := range []*BodiesOTLP{nil, {Host: "172.17.0.1:4318", Path: "/otlp/ingress/0123456789abcdefTOKEN"}} {
		spec := loadIngressExample(t)
		spec.Pool.BodiesOTLP = otlp
		spec.Backends[0].UnrecordedBodyPaths = []string{"/v1/people", "/v1/orders"}
		spec.Backends[1].UnrecordedBodyPaths = []string{"/v1/orders"} // 两个后端写了同一条，只比一次
		art, err := CompileIngress(spec)
		if err != nil {
			t.Fatal(err)
		}
		add := compiledAdd(t, art)
		for _, side := range []string{"req_body", "resp_body"} {
			if !strings.HasPrefix(add[side], "      "+side+": '"+cond+` ? "" : `) {
				t.Errorf("%s: %s", side, add[side])
			}
		}
		if add["body_rule"] != "      body_rule: '"+cond+` ? "unrecorded" : ""'` {
			t.Errorf("body_rule: %s", add["body_rule"])
		}
		if !strings.Contains(add["req_body_size"], "size(request.body)") || strings.Contains(add["req_body_size"]+add["resp_body_size"]+add["req_h"]+add["resp_h"], "/v1/orders") {
			t.Error("sizes and headers stay as they were")
		}
	}
	for name, bad := range map[string][]string{"root": {"/"}, "slash": {"/v1/orders/"}, "template": {"/v1/orders/{id}"}, "relative": {"v1"}, "quote": {`/v1/"x`},
		"twice": {"/v1/a", "/v1/a"}, "too many": strings.Split(strings.Repeat("/x,", 16)+"/x", ",")} {
		spec := loadIngressExample(t)
		spec.Backends[0].UnrecordedBodyPaths = bad
		if _, err := CompileIngress(spec); !refusalHas(err, "UNRECORDED_BODY_PATHS") {
			t.Errorf("%s: %v was not refused: %v", name, bad, err)
		}
	}
}
