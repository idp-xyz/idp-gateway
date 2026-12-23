package domain

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"
)

// 入口池这一支（docs/adr/ADR-0039.md）。出站的目录列着每一条可以启用的路由；入口没有目录，路由由 API Fabric 的契约生成，
// 网关这一侧只划范围：哪些后端交给 Fabric（fabric），其中哪些路径、哪些方法可以开放。范围写在池的入口规格里，Fabric 改不了。

var (
	reIngressPath     = regexp.MustCompile(`^(?:/(?:[A-Za-z0-9_~-][A-Za-z0-9._~-]*|\{[a-z][a-z0-9_]{0,31}\}))+/?$`)
	reIngressTemplate = regexp.MustCompile(`\{([^}]*)\}`)
	reBackendKey      = regexp.MustCompile(`^[a-z][a-z0-9-]{1,31}$`)
	reBackendService  = regexp.MustCompile(`^service:[a-z0-9][a-z0-9._/-]{2,127}$`)
	reAPIAsset        = regexp.MustCompile(`^apiasset:[a-z0-9][a-z0-9._/-]{2,127}$`)
	reRouteID         = regexp.MustCompile(`^[a-z][a-z0-9-]{2,63}$`)
)

var ingressIntentFields = map[string]struct{}{
	"intent_id": {}, "gateway_pool": {}, "traffic_class": {}, "environment": {}, "logical_path": {},
	"allowed_methods": {}, "public_hostname": {}, "backend_service_ref": {}, "backend_key": {}, "api_asset_ref": {},
	"authz_profile": {}, "approval_ref": {}, "expected_generation": {}, "transport": {}, "policy_bundle_ref": {},
	"contract_ref": {}, "route_priority": {},
}

// IngressBase 是只读的入口编译规格。池和后端原样带着，本包只看它要的几个字段；整份规格合不合规则由编译器在启动时核一遍。
type IngressBase struct {
	Name        string
	Environment string
	pool        json.RawMessage
	rawBackends []json.RawMessage
	backends    map[string]ingressBackend
	routes      []IngressRoute
}

type ingressBackend struct {
	Key               string        `json:"key"`
	BackendServiceRef string        `json:"backend_service_ref"`
	Hostname          string        `json:"hostname"`
	Fabric            *ingressScope `json:"fabric"`
}

type ingressScope struct {
	PathPrefixes []string `json:"path_prefixes"`
	Methods      []string `json:"methods"`
}

// IngressRoute 是入口规格里的一条路由，字段与规格相同；另记它是不是从手写的规格接过来的。
type IngressRoute struct {
	IntentID           string   `json:"intent_id"`
	RouteID            string   `json:"route_id"`
	Backend            string   `json:"backend"`
	LogicalPath        string   `json:"logical_path"`
	AllowedMethods     []string `json:"allowed_methods"`
	APIAssetRef        string   `json:"api_asset_ref"`
	AuthzProfile       string   `json:"authz_profile"`
	ApprovalRef        string   `json:"approval_ref"`
	ExpectedGeneration int      `json:"expected_generation"`
	Transport          string   `json:"transport"`
	PolicyBundleRef    string   `json:"policy_bundle_ref"`
}

// ActiveRoute 是有效集里属于 Fabric 的一条。Handwritten 为真：它来自接手之前的手写规格，Fabric 还没有发布过它。
type ActiveRoute struct {
	IngressRoute
	Handwritten bool `json:"handwritten,omitempty"`
}

// ParseIngressBase 读取入口池的 --pool-base。至少要有一个后端划给了 Fabric，否则这个进程什么也发布不了。
func ParseIngressBase(data []byte) (IngressBase, error) {
	doc, err := parseDocument(data)
	if err != nil {
		return IngressBase{}, err
	}
	if _, ok := asObject(doc.Value); !ok {
		return IngressBase{}, invalid("catalog")
	}
	var spec struct {
		TrafficClass string            `json:"traffic_class"`
		Pool         json.RawMessage   `json:"pool"`
		Backends     []json.RawMessage `json:"backends"`
		Routes       []IngressRoute    `json:"routes"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&spec); err != nil {
		return IngressBase{}, invalid("catalog")
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return IngressBase{}, invalid("catalog")
	}
	var pool struct {
		Name        string `json:"name"`
		Environment string `json:"environment"`
	}
	if spec.TrafficClass != "INGRESS" || json.Unmarshal(spec.Pool, &pool) != nil || pool.Name == "" || pool.Environment == "" {
		return IngressBase{}, invalid("catalog")
	}
	base := IngressBase{Name: pool.Name, Environment: pool.Environment, pool: spec.Pool, rawBackends: spec.Backends,
		backends: map[string]ingressBackend{}, routes: spec.Routes}
	opened := false
	for _, raw := range spec.Backends {
		var b ingressBackend
		if err := json.Unmarshal(raw, &b); err != nil || !reBackendKey.MatchString(b.Key) {
			return IngressBase{}, invalid("catalog")
		}
		if _, dup := base.backends[b.Key]; dup || (b.Fabric != nil && len(b.Fabric.PathPrefixes) == 0) {
			return IngressBase{}, invalid("catalog")
		}
		opened = opened || b.Fabric != nil
		base.backends[b.Key] = b
	}
	if !opened {
		return IngressBase{}, invalid("no_backend_is_opened_to_fabric")
	}
	return base, nil
}

// Opened 是划给 Fabric 的后端，按规格里的先后。
func (b IngressBase) Opened() []string {
	out := []string{}
	for _, raw := range b.rawBackends {
		var one ingressBackend
		if json.Unmarshal(raw, &one) == nil && one.Fabric != nil {
			out = append(out, one.Key)
		}
	}
	return out
}

// Effective 给出现在属于 Fabric 的那些路由。taken 是已经接手过的后端：它们的路由只看 active；还没有接手过的后端，
// 从规格里手写的那些开始，所以接上 Fabric 的那一刻没有一条路由会消失。不再划给 Fabric 的后端，记着的那些不算数。
func (b IngressBase) Effective(active []ActiveRoute, taken []string) []ActiveRoute {
	owned := map[string]bool{}
	for _, key := range taken {
		owned[key] = true
	}
	out := []ActiveRoute{}
	for _, item := range active {
		if b.backends[item.Backend].Fabric != nil && owned[item.Backend] {
			out = append(out, item)
		}
	}
	for _, route := range b.routes {
		if b.backends[route.Backend].Fabric != nil && !owned[route.Backend] {
			out = append(out, ActiveRoute{IngressRoute: route, Handwritten: true})
		}
	}
	return out
}

// Check 核对一条意图能不能放进这个池：池、环境、后端认得、交给了 Fabric、在划的范围之内。
func (b IngressBase) Check(in Intent) error {
	if in.TrafficClass != "INGRESS" || in.GatewayPool != b.Name || in.Environment != b.Environment {
		return invalid("pool_mismatch")
	}
	backend, ok := b.backends[in.BackendKey]
	if !ok {
		return invalid("backend_unknown")
	}
	if backend.Fabric == nil {
		return invalid("backend_not_opened_to_fabric")
	}
	if in.PublicHostname != backend.Hostname || in.BackendServiceRef != backend.BackendServiceRef {
		return invalid("backend_mismatch")
	}
	if len(backend.Fabric.Methods) > 0 {
		for _, method := range in.AllowedMethods {
			if !contains(backend.Fabric.Methods, method) {
				return invalid("method_not_opened")
			}
		}
	}
	path := strings.TrimSuffix(in.LogicalPath, "/")
	for _, prefix := range backend.Fabric.PathPrefixes {
		// 整段比；模板段只等于它自己的写法，所以 /{x} 不在 /v1 之内：它也匹配得到 /admin。
		if prefix == "/" || path == prefix || strings.HasPrefix(path, prefix+"/") {
			return nil
		}
	}
	return invalid("path_not_opened")
}

// MergeIngress 把 incoming 并进有效集。同一个 intent_id 是换掉那一条；别的意图占着同一个后端、方法和形状的，拒绝；
// 占着的那条是手写的，就从它手里接过来（它只剩别的方法，一个也不剩就去掉）。
func MergeIngress(base IngressBase, effective []ActiveRoute, incoming Envelope, targetID string) ([]byte, []ActiveRoute, error) {
	if incoming.TargetID != targetID {
		return nil, nil, invalid("catalog")
	}
	if err := base.Check(incoming.Intent); err != nil {
		return nil, nil, err
	}
	in := incoming.Intent
	fresh := ActiveRoute{IngressRoute: IngressRoute{
		IntentID: in.IntentID, RouteID: routeIDOf(in.IntentID), Backend: in.BackendKey, LogicalPath: in.LogicalPath,
		AllowedMethods: append([]string(nil), in.AllowedMethods...), APIAssetRef: in.APIAssetRef, AuthzProfile: in.AuthzProfile,
		ApprovalRef: in.ApprovalRef, ExpectedGeneration: in.ExpectedGeneration, Transport: in.Transport, PolicyBundleRef: in.PolicyBundleRef,
	}}
	next := make([]ActiveRoute, 0, len(effective)+1)
	placed := false
	place := func() {
		if !placed {
			next = append(next, fresh)
			placed = true
		}
	}
	for _, item := range effective {
		if item.IntentID == fresh.IntentID {
			place()
			continue
		}
		if item.Backend == fresh.Backend && shapeOf(item.LogicalPath) == shapeOf(fresh.LogicalPath) {
			var left []string
			for _, method := range item.AllowedMethods {
				if !contains(fresh.AllowedMethods, method) {
					left = append(left, method)
				}
			}
			if len(left) != len(item.AllowedMethods) {
				if !item.Handwritten {
					return nil, nil, invalid("route_taken_by_another_intent")
				}
				place()
				if len(left) == 0 {
					continue
				}
				item.AllowedMethods = left
			}
		}
		next = append(next, item)
	}
	place()
	spec, err := base.spec(next)
	return spec, next, err
}

// WithdrawIngress 从有效集里去掉一条意图。手写的那些也撤得掉：接手之后它们与别的一样归 Fabric 管。
func WithdrawIngress(base IngressBase, effective []ActiveRoute, intentID string) ([]byte, []ActiveRoute, error) {
	next := make([]ActiveRoute, 0, len(effective))
	for _, item := range effective {
		if item.IntentID != intentID {
			next = append(next, item)
		}
	}
	if len(next) == len(effective) {
		return nil, nil, ErrNotActive
	}
	spec, err := base.spec(next)
	return spec, next, err
}

// ErrNotActive 表示要撤下的意图不在有效集里。
var ErrNotActive = errors.New("intent_not_active")

// spec 写出整份入口规格：没有划给 Fabric 的后端照规格里手写的路由，划给 Fabric 的照 routes。
func (b IngressBase) spec(routes []ActiveRoute) ([]byte, error) {
	doc := struct {
		TrafficClass string            `json:"traffic_class"`
		Pool         json.RawMessage   `json:"pool"`
		Backends     []json.RawMessage `json:"backends"`
		Routes       []IngressRoute    `json:"routes"`
	}{"INGRESS", b.pool, b.rawBackends, []IngressRoute{}}
	for _, route := range b.routes {
		if b.backends[route.Backend].Fabric == nil {
			doc.Routes = append(doc.Routes, route)
		}
	}
	for _, item := range routes {
		doc.Routes = append(doc.Routes, item.IngressRoute)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(doc); err != nil {
		return nil, invalid("catalog")
	}
	return buf.Bytes(), nil
}

// routeIDOf 从 intent_id 得到网关里的路由名（日志和统计按它记）：去掉 gwi-；剩下的不能当名字时用它的摘要。
func routeIDOf(intentID string) string {
	name := strings.TrimPrefix(intentID, "gwi-")
	if reRouteID.MatchString(name) {
		return name
	}
	sum := sha256.Sum256([]byte(intentID))
	return "r-" + hex.EncodeToString(sum[:8])
}

func shapeOf(path string) string { return reIngressTemplate.ReplaceAllString(path, "{}") }

func contains(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

// parseIngressIntent 解析 INGRESS 那一支的 RouteIntent。
func parseIngressIntent(obj map[string]any) (Intent, error) {
	if err := unknownFields(obj, ingressIntentFields); err != nil {
		return Intent{}, err
	}
	in, err := parseIntentHead(obj)
	if err != nil {
		return Intent{}, err
	}
	if in.LogicalPath, err = needPattern(obj, "logical_path", reIngressPath); err != nil {
		return Intent{}, err
	}
	names := map[string]struct{}{}
	for _, found := range reIngressTemplate.FindAllStringSubmatch(in.LogicalPath, -1) {
		if _, dup := names[found[1]]; dup {
			return Intent{}, invalid("schema")
		}
		names[found[1]] = struct{}{}
	}
	methods, ok := obj["allowed_methods"].([]any)
	if !ok || len(methods) == 0 {
		return Intent{}, invalid("schema")
	}
	for _, raw := range methods {
		method, ok := asString(raw)
		if _, allowed := allowedMethods[method]; !ok || !allowed || contains(in.AllowedMethods, method) {
			return Intent{}, invalid("schema")
		}
		in.AllowedMethods = append(in.AllowedMethods, method)
	}
	if in.PublicHostname, err = needPattern(obj, "public_hostname", rePublicHost); err != nil {
		return Intent{}, err
	}
	if in.BackendServiceRef, err = needPattern(obj, "backend_service_ref", reBackendService); err != nil {
		return Intent{}, err
	}
	if in.BackendKey, err = needPattern(obj, "backend_key", reBackendKey); err != nil {
		return Intent{}, err
	}
	if in.APIAssetRef, err = needPattern(obj, "api_asset_ref", reAPIAsset); err != nil {
		return Intent{}, err
	}
	if raw, ok := obj["contract_ref"]; ok {
		ref, ok := asString(raw)
		if !ok || ref == "" || len(ref) > 160 || !plainText(ref) {
			return Intent{}, invalid("schema")
		}
		in.ContractRef = ref
	}
	if err := parseIntentTail(obj, &in); err != nil {
		return Intent{}, err
	}
	return in, nil
}

// Withdrawal 是一次撤下：把一条已经生效的意图从池里去掉（ADR-0039）。它不带路由，只说哪一条、凭什么、在哪个代次上。
type Withdrawal struct {
	IntentID           string
	IdempotencyKey     string
	ReleaseRef         string
	TargetID           string
	ApprovalRef        string
	ExpectedGeneration int
	Hash               string
}

var withdrawalFields = map[string]struct{}{
	"idempotency_key": {}, "release_ref": {}, "target_id": {}, "approval_ref": {}, "expected_generation": {},
}

// ParseWithdrawal 严格解析撤下的正文；intent_id 在路径里。
func ParseWithdrawal(intentID string, data []byte) (Withdrawal, error) {
	if !reIntentID.MatchString(intentID) {
		return Withdrawal{}, invalid("schema")
	}
	doc, err := parseDocument(data)
	if err != nil {
		return Withdrawal{}, err
	}
	obj, ok := asObject(doc.Value)
	if !ok {
		return Withdrawal{}, invalid("schema")
	}
	if err := unknownFields(obj, withdrawalFields); err != nil {
		return Withdrawal{}, err
	}
	w := Withdrawal{IntentID: intentID}
	if w.IdempotencyKey, w.ReleaseRef, w.TargetID, err = envelopeHead(obj); err != nil {
		return Withdrawal{}, err
	}
	if w.ApprovalRef, err = needString(obj, "approval_ref"); err != nil || len(w.ApprovalRef) < 4 || len(w.ApprovalRef) > 128 {
		return Withdrawal{}, invalid("schema")
	}
	generation, ok := asInt(obj["expected_generation"])
	if !ok || generation < 0 {
		return Withdrawal{}, invalid("schema")
	}
	w.ExpectedGeneration = generation
	// 同一把键拿去撤另一条，或者拿发布用过的键来撤，都不是重放：摘要里带上动作和 intent_id。
	sum := sha256.Sum256([]byte("withdraw\n" + intentID + "\n" + string(doc.Canonical)))
	w.Hash = hex.EncodeToString(sum[:])
	return w, nil
}
