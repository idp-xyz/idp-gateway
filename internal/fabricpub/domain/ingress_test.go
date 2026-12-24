package domain

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

const target = "fabric-target-ingress"

// ingressSpec 是契约里的入口规格示例，两个后端都划给 Fabric（change 可以再改）。
func ingressSpec(t *testing.T, change func(map[string]any)) []byte {
	t.Helper()
	raw, err := os.ReadFile("../../../contracts/gateway/ingress-compile-spec.example.json")
	if err != nil {
		t.Fatal(err)
	}
	return mutateEnvelope(t, raw, func(doc map[string]any) {
		doc["backends"].([]any)[0].(map[string]any)["fabric"] = map[string]any{"path_prefixes": []any{"/v1"}, "methods": []any{"GET", "HEAD", "POST"}}
		doc["backends"].([]any)[1].(map[string]any)["fabric"] = map[string]any{"path_prefixes": []any{"/"}}
		if change != nil {
			change(doc)
		}
	})
}

func ingressBase(t *testing.T, change func(map[string]any)) IngressBase {
	t.Helper()
	base, err := ParseIngressBase(ingressSpec(t, change))
	if err != nil {
		t.Fatal(err)
	}
	return base
}

func entry(path string, methods ...any) map[string]any {
	return map[string]any{"path": path, "methods": append([]any{}, methods...)}
}

// setBody 是 shipment 的一套：默认带上两条手写路由要的全部方法。
func setBody(t *testing.T, change func(body, set map[string]any)) []byte {
	t.Helper()
	set := map[string]any{"gateway_pool": "ingress-test", "environment": "TEST", "public_hostname": "api.cargopai.example",
		"backend_service_ref": "service:cargopai/shipment-api", "api_asset_ref": "apiasset:cargopai/shipment/v1",
		"approval_ref": "APPROVAL-0001", "expected_generation": 0,
		"routes": []any{entry("/v1/shipments", "GET", "HEAD"), entry("/v1/shipments/{shipmentId}", "HEAD", "GET")}}
	body := map[string]any{"idempotency_key": "fabric-op:0000000001:1", "release_ref": "fabric-release:1", "target_id": target, "route_set": set}
	if change != nil {
		change(body, set)
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func routeSet(t *testing.T, change func(body, set map[string]any)) RouteSet {
	t.Helper()
	set, err := ParseRouteSet("shipment", setBody(t, change))
	if err != nil {
		t.Fatal(err)
	}
	return set
}

func withRoutes(routes ...any) func(_, set map[string]any) {
	return func(_, set map[string]any) { set["routes"] = append([]any{}, routes...) }
}

func described(routes []IngressRoute) []string {
	out := []string{}
	for _, r := range routes {
		out = append(out, r.RouteID+" "+strings.Join(r.AllowedMethods, ",")+" "+r.LogicalPath)
	}
	return out
}

func TestRouteSetSchema(t *testing.T) {
	good := string(setBody(t, nil))
	for name, body := range map[string]string{
		"多一个顶层成员":   strings.Replace(good, `{"idempotency_key"`, `{"x":1,"idempotency_key"`, 1),
		"多一个集合成员":   strings.Replace(good, `"gateway_pool"`, `"x":1,"gateway_pool"`, 1),
		"路由多一个成员":   strings.Replace(good, `"path":"/v1/shipments"`, `"x":1,"path":"/v1/shipments"`, 1),
		"重复的键":      strings.Replace(good, `"gateway_pool"`, `"gateway_pool":"a","gateway_pool"`, 1),
		"尾随内容":      good + "{}",
		"不是 JSON":   "{",
		"代次是字符串":    strings.Replace(good, `"expected_generation":0`, `"expected_generation":"0"`, 1),
		"代次是负数":     strings.Replace(good, `"expected_generation":0`, `"expected_generation":-1`, 1),
		"路径不是字符串":   strings.Replace(good, `"path":"/v1/shipments"`, `"path":1`, 1),
		"方法是空的":     strings.Replace(good, `"methods":["GET","HEAD"]`, `"methods":[]`, 1),
		"方法重复":      strings.Replace(good, `"methods":["GET","HEAD"]`, `"methods":["GET","GET"]`, 1),
		"方法不认得":     strings.Replace(good, `"methods":["GET","HEAD"]`, `"methods":["TRACE"]`, 1),
		"认下的不是数组":   strings.Replace(good, `"gateway_pool"`, `"acknowledged_closures":"x","gateway_pool"`, 1),
		"认下的是 null": strings.Replace(good, `"gateway_pool"`, `"acknowledged_closures":null,"gateway_pool"`, 1),
		"没有 routes": strings.Replace(good, `"routes"`, `"Routes"`, 1),
		"幂等键太短":     strings.Replace(good, `fabric-op:0000000001:1`, `short`, 1),
		"资产引用不合格":   strings.Replace(good, `apiasset:`, `asset:`, 1),
		"批准号带环境变量":  strings.Replace(good, `APPROVAL-0001`, `${APPROVAL}`, 1),
	} {
		if _, err := ParseRouteSet("shipment", []byte(body)); codeOf(err) != "schema" {
			t.Errorf("%s：得到 %q", name, codeOf(err))
		}
	}
	many := []any{}
	for i := range maxSetRoutes + 1 {
		many = append(many, entry("/v1/r"+strconv.Itoa(i), "GET"))
	}
	if _, err := ParseRouteSet("shipment", setBody(t, withRoutes(many...))); codeOf(err) != "schema" {
		t.Errorf("超过 1000 条：%v", err)
	}
	a, b := routeSet(t, nil), routeSet(t, nil)
	other, _ := ParseRouteSet("orders", setBody(t, nil))
	if a.Hash != b.Hash || a.Hash == other.Hash {
		t.Fatal("摘要应当只随正文和后端变")
	}
}

func TestRouteSetProblems(t *testing.T) {
	base := ingressBase(t, nil)
	served := map[string]Publication{"shipment": {TargetID: target}} // 发布过空的一套：不再要认下，也不被别的目标占着
	for name, c := range map[string]struct {
		key    string
		change func(_, set map[string]any)
		want   []Problem
	}{
		"照示例":        {"shipment", nil, nil},
		"别的池":        {"shipment", func(_, s map[string]any) { s["gateway_pool"] = "ingress-test-b" }, []Problem{{"pool_mismatch", "", ""}}},
		"别的环境":       {"shipment", func(_, s map[string]any) { s["environment"] = "PROD" }, []Problem{{"pool_mismatch", "", ""}}},
		"没有这个后端":     {"billing", nil, []Problem{{"backend_unknown", "", ""}}},
		"主机名不是这个后端的": {"shipment", func(_, s map[string]any) { s["public_hostname"] = "x.example" }, []Problem{{"backend_mismatch", "", ""}}},
		"服务引用不对":     {"shipment", func(_, s map[string]any) { s["backend_service_ref"] = "service:x/y" }, []Problem{{"backend_mismatch", "", ""}}},
		"表达不了": {"shipment", withRoutes(entry("/v1/{a}.json", "GET"), entry("/v1/$batch", "GET")),
			[]Problem{{"path_not_expressible", "/v1/{a}.json", ""}, {"path_not_expressible", "/v1/$batch", ""}}},
		"路径没开放": {"shipment", withRoutes(entry("/admin/users", "GET"), entry("/{x}/users", "GET"), entry("/v10/users", "GET")),
			[]Problem{{"path_not_opened", "/admin/users", ""}, {"path_not_opened", "/{x}/users", ""}, {"path_not_opened", "/v10/users", ""}}},
		"方法没开放": {"shipment", withRoutes(entry("/v1/a", "DELETE", "GET", "PUT")),
			[]Problem{{"method_not_opened", "/v1/a", "DELETE"}, {"method_not_opened", "/v1/a", "PUT"}}},
		"同一条路径两次": {"shipment", withRoutes(entry("/v1/a", "GET"), entry("/v1/a", "POST")), []Problem{{"duplicate_route", "/v1/a", ""}}},
		"同形状同方法": {"shipment", withRoutes(entry("/v1/a/{x}", "GET", "POST"), entry("/v1/a/{y}", "POST")),
			[]Problem{{"duplicate_route", "/v1/a/{y}", "POST"}}},
		"同形状不同方法可以": {"shipment", withRoutes(entry("/v1/a/{x}", "GET"), entry("/v1/a/{y}", "POST")), nil},
	} {
		set, err := ParseRouteSet(c.key, setBody(t, c.change))
		if err != nil {
			t.Fatal(name, err)
		}
		if _, got := base.Plan(set, served); !reflect.DeepEqual(got, c.want) && len(got)+len(c.want) != 0 {
			t.Errorf("%s：%v，想要 %v", name, got, c.want)
		}
	}
	closed := ingressBase(t, func(doc map[string]any) { delete(doc["backends"].([]any)[1].(map[string]any), "fabric") })
	orders, _ := ParseRouteSet("orders", setBody(t, withRoutes(entry("/v1/{a}.json", "GET"))))
	if _, got := closed.Plan(orders, nil); !reflect.DeepEqual(got, []Problem{{"backend_not_opened_to_fabric", "", ""}, {"path_not_expressible", "/v1/{a}.json", ""}}) {
		t.Errorf("没划给 Fabric 的后端：%v", got)
	}
}

func TestRouteSetProblemsAreAllFoundAtOnce(t *testing.T) {
	base := ingressBase(t, nil)
	set := routeSet(t, func(_, s map[string]any) {
		s["environment"], s["public_hostname"] = "PROD", "x.example"
		s["routes"] = []any{entry("/v1/x{a}", "GET"), entry("/admin", "PUT"), entry("/v1/a", "GET"), entry("/v1/a", "GET")}
	})
	_, got := base.Plan(set, map[string]Publication{})
	want := []Problem{{"pool_mismatch", "", ""}, {"backend_mismatch", "", ""}, {"path_not_expressible", "/v1/x{a}", ""},
		{"path_not_opened", "/admin", ""}, {"method_not_opened", "/admin", "PUT"}, {"duplicate_route", "/v1/a", ""},
		{"handwritten_route_would_close", "/v1/shipments", "GET"}, {"handwritten_route_would_close", "/v1/shipments", "HEAD"},
		{"handwritten_route_would_close", "/v1/shipments/{shipment_id}", "GET"}, {"handwritten_route_would_close", "/v1/shipments/{shipment_id}", "HEAD"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%v", got)
	}
}

func TestHandwrittenClosuresNeedAcknowledging(t *testing.T) {
	base := ingressBase(t, nil)
	routes := withRoutes(entry("/v1/shipments/{id}", "GET"))
	_, got := base.Plan(routeSet(t, routes), nil)
	want := []Problem{{"handwritten_route_would_close", "/v1/shipments", "GET"}, {"handwritten_route_would_close", "/v1/shipments", "HEAD"},
		{"handwritten_route_would_close", "/v1/shipments/{shipment_id}", "HEAD"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%v", got)
	}
	// 认下的路径也按形状比；认下没关掉的东西、写得不成样子的，不算错。
	_, got = base.Plan(routeSet(t, func(b, s map[string]any) {
		routes(b, s)
		s["acknowledged_closures"] = []any{"GET /v1/shipments", "HEAD /v1/shipments", "HEAD /v1/shipments/{anything}", "GET /v1/nothing", "junk"}
	}), nil)
	if len(got) != 0 {
		t.Fatalf("%v", got)
	}
	// 发布过一次之后只看这一套。
	if _, got := base.Plan(routeSet(t, routes), map[string]Publication{"shipment": {TargetID: target}}); len(got) != 0 {
		t.Fatalf("%v", got)
	}
}

func TestBackendHeldByTheTargetThatPublishedIt(t *testing.T) {
	base := ingressBase(t, nil)
	held := map[string]Publication{"shipment": {TargetID: "fabric-target-other", Routes: []IngressRoute{{Backend: "shipment"}}}}
	if _, got := base.Plan(routeSet(t, nil), held); !reflect.DeepEqual(got, []Problem{{"backend_held_by_another_target", "", ""}}) {
		t.Fatalf("%v", got)
	}
	held["shipment"] = Publication{TargetID: "fabric-target-other"}
	if _, got := base.Plan(routeSet(t, nil), held); len(got) != 0 {
		t.Fatalf("空的一套不占着后端：%v", got)
	}
}

func TestRouteSetNamesDefaultsAndOrder(t *testing.T) {
	base := ingressBase(t, nil)
	pub, problems := base.Plan(routeSet(t, withRoutes(
		entry("/v1/shipments/{shipmentId}", "HEAD", "GET"), entry("/v1/shipments", "POST", "HEAD", "GET"), entry("/v1/labels/{labelId}", "POST"))), nil)
	if len(problems) != 0 {
		t.Fatal(problems)
	}
	_, labels := RouteNames("shipment", "/v1/labels/{labelId}")
	want := []string{labels + " POST /v1/labels/{labelid}", "public-shipments-get GET,HEAD,POST /v1/shipments",
		"public-shipment-item GET,HEAD /v1/shipments/{shipmentid}"}
	if !reflect.DeepEqual(described(pub.Routes), want) {
		t.Fatalf("%v", described(pub.Routes))
	}
	if r := pub.Routes[1]; r.IntentID != "gwi-public-001" || r.ApprovalRef != "APPROVAL-0001" || r.APIAssetRef != "apiasset:cargopai/shipment/v1" || r.Transport != "HTTP" {
		t.Fatalf("%+v", r)
	}
	if r := pub.Routes[0]; r.AuthzProfile != defaultAuthzProfile || r.PolicyBundleRef != defaultPolicyBundle || r.IntentID != "gwi-"+labels {
		t.Fatalf("%+v", r)
	}
	// fabric 里写了授权档和策略包的，新路由用它；手写路由接下来的仍用手写的。
	own := ingressBase(t, func(doc map[string]any) {
		f := doc["backends"].([]any)[0].(map[string]any)["fabric"].(map[string]any)
		f["authz_profile"], f["policy_bundle_ref"] = "profile-x", "policy:other-v1"
	})
	pub, _ = own.Plan(routeSet(t, withRoutes(entry("/v1/new", "GET"), entry("/v1/shipments", "GET", "HEAD"))), map[string]Publication{"shipment": {}})
	if pub.Routes[0].AuthzProfile != "profile-x" || pub.Routes[0].PolicyBundleRef != "policy:other-v1" || pub.Routes[1].AuthzProfile != "public-oidc-jwt-v1" {
		t.Fatalf("%+v", pub.Routes)
	}
}

// 一个手写名字只给一条：同形状的两条里，给方法重合多的那条，另一条按路径起名。
func TestHandwrittenNameGoesToOneRouteOnly(t *testing.T) {
	base := ingressBase(t, nil)
	pub, problems := base.Plan(routeSet(t, withRoutes(entry("/v1/shipments/{a}", "POST"), entry("/v1/shipments/{b}", "GET", "HEAD"))),
		map[string]Publication{"shipment": {}})
	if len(problems) != 0 {
		t.Fatal(problems)
	}
	_, a := RouteNames("shipment", "/v1/shipments/{a}")
	if got := []string{pub.Routes[0].RouteID, pub.Routes[1].RouteID}; !reflect.DeepEqual(got, []string{a, "public-shipment-item"}) {
		t.Fatal(got)
	}
}

// 接手两个开放后端里的一个：另一个照旧走规格里手写的；收回范围之后手写的又算数。
func TestSpecTakesOverOneBackendOnly(t *testing.T) {
	base := ingressBase(t, nil)
	pub, problems := base.Plan(routeSet(t, nil), nil)
	if len(problems) != 0 {
		t.Fatal(problems)
	}
	served := map[string]Publication{"shipment": pub}
	routesOf := func(base IngressBase, served map[string]Publication) map[string][]string {
		raw, err := base.Spec(served)
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Backends []map[string]any `json:"backends"`
			Routes   []IngressRoute   `json:"routes"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil || len(doc.Backends) != 2 {
			t.Fatal(err)
		}
		out := map[string][]string{}
		for _, r := range doc.Routes {
			out[r.Backend] = append(out[r.Backend], r.RouteID)
		}
		return out
	}
	hand := routesOf(base, nil)
	got := routesOf(base, served)
	if !reflect.DeepEqual(got["orders"], hand["orders"]) || len(got["orders"]) != 4 || len(got["shipment"]) != 2 {
		t.Fatal(got)
	}
	served["shipment"] = Publication{TargetID: target, Routes: []IngressRoute{}}
	if got := routesOf(base, served); len(got["shipment"]) != 0 || len(got["orders"]) != 4 {
		t.Fatalf("空的一套：%v", got)
	}
	closed := ingressBase(t, func(doc map[string]any) { delete(doc["backends"].([]any)[0].(map[string]any), "fabric") })
	if got := routesOf(closed, served); !reflect.DeepEqual(got, hand) {
		t.Fatalf("收回之后：%v", got)
	}
}

func TestIngressBaseNeedsAnOpenedBackend(t *testing.T) {
	_, err := ParseIngressBase(ingressSpec(t, func(doc map[string]any) {
		for _, b := range doc["backends"].([]any) {
			delete(b.(map[string]any), "fabric")
		}
	}))
	if codeOf(err) != "no_backend_is_opened_to_fabric" {
		t.Fatalf("得到 %v", err)
	}
	if _, err := ParseIngressBase(ingressSpec(t, func(doc map[string]any) { doc["note"] = "x" })); codeOf(err) != "catalog" {
		t.Fatalf("不认得的字段：%v", err)
	}
}

// 单条的入口意图没有谁收了。
func TestEnvelopeTakesNoIngressIntent(t *testing.T) {
	raw, err := os.ReadFile("../../../contracts/gateway/route-intent.ingress.example.json")
	if err != nil {
		t.Fatal(err)
	}
	body := `{"idempotency_key":"pub-shipment-get-0001","release_ref":"fabric-release-0001","target_id":"` + target + `","intent":` + string(raw) + `}`
	if _, err := ParseEnvelope([]byte(body)); codeOf(err) != "traffic_class" {
		t.Fatalf("%v", err)
	}
}

// 装机的人把范围改小：范围外的路径和方法不再带着走，留下的原样；收回的后端整套不带。
func TestCarryKeepsWhatTheScopeStillOpens(t *testing.T) {
	route := func(path string, methods ...string) IngressRoute {
		return IngressRoute{Backend: "shop", LogicalPath: path, AllowedMethods: methods}
	}
	served := map[string]Publication{
		"shop":   {TargetID: "t", ReleaseRef: "r", Routes: []IngressRoute{route("/v1/a", "GET", "POST"), route("/v1/b", "POST"), route("/v2/c", "GET"), route("/v1x", "GET")}},
		"closed": {TargetID: "t", ReleaseRef: "r", Routes: []IngressRoute{route("/v1/a", "GET")}},
		"gone":   {TargetID: "t", ReleaseRef: "r", Routes: []IngressRoute{route("/v1/a", "GET")}},
	}
	base := IngressBase{backends: map[string]ingressBackend{
		"shop": {Key: "shop", Fabric: &ingressScope{PathPrefixes: []string{"/v1"}, Methods: []string{"GET"}}}, "closed": {Key: "closed"}}}
	got := base.Carry(served)
	want := map[string]Publication{"shop": {TargetID: "t", ReleaseRef: "r", Routes: []IngressRoute{route("/v1/a", "GET")}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
	if len(served["shop"].Routes) != 4 || len(served["shop"].Routes[0].AllowedMethods) != 2 {
		t.Fatal("记着的那一套被改了")
	}
	base.backends["shop"] = ingressBackend{Key: "shop", Fabric: &ingressScope{PathPrefixes: []string{"/"}}}
	if got := base.Carry(served); !reflect.DeepEqual(got["shop"], served["shop"]) {
		t.Fatalf("范围没有收窄：%+v", got)
	}
}

// 期望值是 mkfabric.py 写的（tests/contracts/test_ingress_target.py 保证文件与它一致）。比的是压缩后的字节，字段次序也算。
func TestIngressTargetGoldenVector(t *testing.T) {
	raw, err := os.ReadFile("../../../contracts/fabric/ingress-target.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var golden struct {
		Spec   json.RawMessage `json:"spec"`
		Target json.RawMessage `json:"target"`
	}
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatal(err)
	}
	base, err := ParseIngressBase(golden.Spec)
	if err != nil {
		t.Fatal(err)
	}
	var want bytes.Buffer
	if err := json.Compact(&want, golden.Target); err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(base.Target())
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want.String() {
		t.Fatalf("\n%s\n%s", got, want.String())
	}
}
