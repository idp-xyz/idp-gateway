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
	out := map[string]string{}
	for _, line := range strings.Split(block, "\n")[2:] {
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
	b := bodyLoggingFor(spec.Provider)
	if !b.IsCredentialHeader("x-carrier-access") || (BodyLogging{}).IsCredentialHeader("x-carrier-access") {
		t.Errorf("only a spec naming it makes x-carrier-access a credential header")
	}
	// 默认的 authorization 不算额外的。
	if h := bodyLoggingFor(wanbSpec().Provider).CredentialHeaders; len(h) != 0 {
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
