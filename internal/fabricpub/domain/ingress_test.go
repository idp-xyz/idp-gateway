package domain

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
)

const ingressTarget = "fabric-target-ingress"

// ingressBase 是契约里的入口规格示例，把 shipment 这个后端划给 Fabric（change 可以再改）。
func ingressBase(t *testing.T, change func(map[string]any)) IngressBase {
	t.Helper()
	base, err := ParseIngressBase(ingressSpec(t, change))
	if err != nil {
		t.Fatal(err)
	}
	return base
}

func ingressSpec(t *testing.T, change func(map[string]any)) []byte {
	t.Helper()
	raw, err := os.ReadFile("../../../contracts/gateway/ingress-compile-spec.example.json")
	if err != nil {
		t.Fatal(err)
	}
	return mutateEnvelope(t, raw, func(doc map[string]any) {
		doc["backends"].([]any)[0].(map[string]any)["fabric"] = map[string]any{"path_prefixes": []any{"/v1"}, "methods": []any{"GET", "HEAD", "POST"}}
		if change != nil {
			change(doc)
		}
	})
}

func ingressEnvelope(t *testing.T, change func(intent map[string]any)) Envelope {
	t.Helper()
	env, err := ParseEnvelope(ingressRaw(t, change))
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func ingressRaw(t *testing.T, change func(intent map[string]any)) []byte {
	t.Helper()
	raw, err := os.ReadFile("../../../contracts/gateway/route-intent.ingress.example.json")
	if err != nil {
		t.Fatal(err)
	}
	var intent map[string]any
	if err := json.Unmarshal(raw, &intent); err != nil {
		t.Fatal(err)
	}
	if change != nil {
		change(intent)
	}
	out, err := json.Marshal(map[string]any{
		"idempotency_key": "pub-shipment-get-0001", "release_ref": "fabric-release-0001", "target_id": ingressTarget, "intent": intent,
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestIngressEnvelope(t *testing.T) {
	env := ingressEnvelope(t, nil)
	in := env.Intent
	if in.TrafficClass != "INGRESS" || in.BackendKey != "shipment" || in.LogicalPath != "/v1/shipments/{shipment_id}" ||
		in.APIAssetRef == "" || in.PolicyBundleRef == "" || in.AuthzProfile == "" || in.ApprovalRef == "" || in.Transport != "HTTP" {
		t.Fatalf("字段没有读全：%+v", in)
	}
	for name, change := range map[string]func(map[string]any){
		"没有 backend_key": func(in map[string]any) { delete(in, "backend_key") },
		"模板不是整段":         func(in map[string]any) { in["logical_path"] = "/v1/s-{id}" },
		"同名模板两次":         func(in map[string]any) { in["logical_path"] = "/v1/{id}/x/{id}" },
		"编码的字符":          func(in map[string]any) { in["logical_path"] = "/v1/%2e%2e" },
		"方法重复":           func(in map[string]any) { in["allowed_methods"] = []any{"GET", "GET"} },
		"没有方法":           func(in map[string]any) { in["allowed_methods"] = []any{} },
		"池名是出站的":         func(in map[string]any) { in["gateway_pool"] = "egress-test" },
		"环境对不上池名":        func(in map[string]any) { in["environment"] = "PROD" },
	} {
		if _, err := ParseEnvelope(ingressRaw(t, change)); codeOf(err) != "schema" {
			t.Errorf("%s：得到 %q", name, codeOf(err))
		}
	}
	if _, err := ParseEnvelope(ingressRaw(t, func(in map[string]any) { in["provider_id"] = "ups" })); codeOf(err) != "unknown_field" {
		t.Errorf("入口的意图带了出站字段：%q", codeOf(err))
	}
}

func TestIngressBaseNeedsAnOpenedBackend(t *testing.T) {
	_, err := ParseIngressBase(ingressSpec(t, func(doc map[string]any) {
		delete(doc["backends"].([]any)[0].(map[string]any), "fabric")
	}))
	if codeOf(err) != "no_backend_is_opened_to_fabric" {
		t.Fatalf("得到 %v", err)
	}
	if _, err := ParseIngressBase(ingressSpec(t, func(doc map[string]any) { doc["note"] = "x" })); codeOf(err) != "catalog" {
		t.Fatalf("不认得的字段：%v", err)
	}
}

func TestIngressCheck(t *testing.T) {
	base := ingressBase(t, nil)
	for name, c := range map[string]struct {
		code   string
		change func(map[string]any)
	}{
		"照示例":           {"", nil},
		"别的池":           {"pool_mismatch", func(in map[string]any) { in["gateway_pool"] = "ingress-test-b" }},
		"没有这个后端":        {"backend_unknown", func(in map[string]any) { in["backend_key"] = "billing" }},
		"后端没有划给 Fabric": {"backend_not_opened_to_fabric", func(in map[string]any) { in["backend_key"] = "orders" }},
		"主机名不是这个后端的":    {"backend_mismatch", func(in map[string]any) { in["public_hostname"] = "other.cargopai.example" }},
		"服务引用不是这个后端的":   {"backend_mismatch", func(in map[string]any) { in["backend_service_ref"] = "service:cargopai/other" }},
		"方法没有开放":        {"method_not_opened", func(in map[string]any) { in["allowed_methods"] = []any{"DELETE"} }},
		"路径没有开放":        {"path_not_opened", func(in map[string]any) { in["logical_path"] = "/admin/users" }},
		"模板借前缀的壳":       {"path_not_opened", func(in map[string]any) { in["logical_path"] = "/{x}/users" }},
		"前缀按整段比":        {"path_not_opened", func(in map[string]any) { in["logical_path"] = "/v10/users" }},
	} {
		if got := codeOf(base.Check(ingressEnvelope(t, c.change).Intent)); got != c.code {
			t.Errorf("%s：得到 %q，想要 %q", name, got, c.code)
		}
	}
}

func paths(routes []ActiveRoute) []string {
	var out []string
	for _, r := range routes {
		mark := ""
		if r.Handwritten {
			mark = " 手写"
		}
		out = append(out, r.RouteID+" "+strings.Join(r.AllowedMethods, ",")+" "+r.LogicalPath+mark)
	}
	return out
}

// 第一次发布：手写的路由全部还在，同一个形状的那条被接过来；没有划出去的后端照旧。
func TestIngressMergeTakesOverHandwrittenRoutes(t *testing.T) {
	handmade := func(id, path string, methods ...any) map[string]any {
		return map[string]any{"intent_id": "gwi-hand-" + id, "route_id": "hand-" + id, "backend": "shipment", "logical_path": path,
			"allowed_methods": methods, "api_asset_ref": "apiasset:cargopai/shipment/v1", "authz_profile": "public-oidc-jwt-v1",
			"approval_ref": "HAND-0001", "expected_generation": 0, "transport": "HTTP", "policy_bundle_ref": "policy:ingress-standard-v1"}
	}
	base := ingressBase(t, func(doc map[string]any) {
		var kept []any
		for _, raw := range doc["routes"].([]any) {
			if raw.(map[string]any)["backend"] != "shipment" {
				kept = append(kept, raw)
			}
		}
		doc["routes"] = append(kept, handmade("list", "/v1/shipments", "GET", "HEAD"), handmade("one", "/v1/shipments/{id}", "GET", "POST"))
	})
	start := base.Effective(nil, nil)
	if want := []string{"hand-list GET,HEAD /v1/shipments 手写", "hand-one GET,POST /v1/shipments/{id} 手写"}; !reflect.DeepEqual(paths(start), want) {
		t.Fatalf("起点 %v", paths(start))
	}
	// 意图写 GET、HEAD，模板名不同、形状相同：从手写那条接走 GET，它剩下 POST。
	spec, next, err := MergeIngress(base, start, ingressEnvelope(t, func(in map[string]any) { in["intent_id"] = "gwi-shipment-get" }), ingressTarget)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"hand-list GET,HEAD /v1/shipments 手写", "shipment-get GET,HEAD /v1/shipments/{shipment_id}", "hand-one POST /v1/shipments/{id} 手写"}
	if !reflect.DeepEqual(paths(next), want) {
		t.Fatalf("接手之后 %v", paths(next))
	}
	var doc struct {
		Backends []map[string]any `json:"backends"`
		Routes   []IngressRoute   `json:"routes"`
	}
	if err := json.Unmarshal(spec, &doc); err != nil {
		t.Fatal(err)
	}
	others := 0
	for _, route := range doc.Routes {
		if route.Backend == "orders" {
			others++
		}
	}
	if others == 0 || len(doc.Routes) != others+3 || len(doc.Backends) != 2 || doc.Backends[0]["fabric"] == nil || strings.Contains(string(spec), "handwritten") {
		t.Fatalf("整份规格不对：%s", spec)
	}
	// 接手过了：规格里手写的那些不再算数，只看有效集。
	if got := base.Effective(next, []string{"shipment"}); !reflect.DeepEqual(got, next) {
		t.Fatalf("接手之后还在读手写的：%v", paths(got))
	}
	// 同一个 intent_id 再来一次是换掉，原地。
	_, again, err := MergeIngress(base, next, ingressEnvelope(t, func(in map[string]any) {
		in["intent_id"], in["allowed_methods"] = "gwi-shipment-get", []any{"GET"}
	}), ingressTarget)
	if err != nil || len(again) != 3 || again[1].RouteID != "shipment-get" || len(again[1].AllowedMethods) != 1 {
		t.Fatalf("替换 %v %v", paths(again), err)
	}
	// 别的意图不能占 Fabric 已经发布的形状和方法；换个方法可以。
	if _, _, err := MergeIngress(base, next, ingressEnvelope(t, func(in map[string]any) { in["intent_id"] = "gwi-shipment-other" }), ingressTarget); codeOf(err) != "route_taken_by_another_intent" {
		t.Fatalf("得到 %v", err)
	}
	// 撤下：去掉那一条，别的不动；不在有效集里的，说得出来。
	_, left, err := WithdrawIngress(base, next, "gwi-shipment-get")
	if err != nil || !reflect.DeepEqual(paths(left), []string{want[0], want[2]}) {
		t.Fatalf("撤下之后 %v %v", paths(left), err)
	}
	if _, _, err := WithdrawIngress(base, left, "gwi-shipment-get"); !errors.Is(err, ErrNotActive) {
		t.Fatalf("得到 %v", err)
	}
	// 后端不再划给 Fabric：记着的那些不算数，规格里手写的又生效。
	closed := base
	closed.backends = map[string]ingressBackend{}
	for key, b := range base.backends {
		b.Fabric = nil
		closed.backends[key] = b
	}
	if got := closed.Effective(next, []string{"shipment"}); len(got) != 0 {
		t.Fatalf("收回之后还有 %v", paths(got))
	}
}

func TestWithdrawalBody(t *testing.T) {
	good := `{"idempotency_key":"wd-shipment-get-0001","release_ref":"fabric-release-0002","target_id":"fabric-target-ingress","approval_ref":"APPROVAL-0002","expected_generation":3}`
	w, err := ParseWithdrawal("gwi-shipment-get", []byte(good))
	if err != nil || w.ExpectedGeneration != 3 || w.ApprovalRef != "APPROVAL-0002" {
		t.Fatalf("%+v %v", w, err)
	}
	other, err := ParseWithdrawal("gwi-shipment-list", []byte(good))
	if err != nil || other.Hash == w.Hash {
		t.Fatal("撤另一条意图，摘要应当不同")
	}
	for name, c := range map[string][2]string{
		"缺 approval_ref": {strings.Replace(good, `"approval_ref":"APPROVAL-0002",`, "", 1), "schema"},
		"代次是负数":          {strings.Replace(good, `:3}`, `:-1}`, 1), "schema"},
		"多了一个字段":         {strings.Replace(good, `:3}`, `:3,"intent":{}}`, 1), "unknown_field"},
		"键重复":            {strings.Replace(good, `:3}`, `:3,"target_id":"x"}`, 1), "duplicate_key"},
	} {
		if _, err := ParseWithdrawal("gwi-shipment-get", []byte(c[0])); codeOf(err) != c[1] {
			t.Errorf("%s：得到 %q，想要 %q", name, codeOf(err), c[1])
		}
	}
	if _, err := ParseWithdrawal("../x", []byte(good)); codeOf(err) != "schema" {
		t.Errorf("路径里的编号没有核：%v", err)
	}
}

func TestRouteIDOf(t *testing.T) {
	if got := routeIDOf("gwi-myshop-get-order"); got != "myshop-get-order" {
		t.Fatal(got)
	}
	long := "gwi-" + strings.Repeat("a", 90)
	if got := routeIDOf(long); !reRouteID.MatchString(got) || got == routeIDOf(long+"b") {
		t.Fatal(got)
	}
}
