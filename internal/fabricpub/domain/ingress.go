package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"
)

// 入口池这一支（docs/adr/ADR-0039.md）。出站的目录列着每一条可以启用的路由；入口没有目录，路由由 API Fabric 的契约生成，
// 网关这一侧只划范围：哪些后端交给 Fabric（fabric），其中哪些路径、哪些方法可以开放。范围写在池的入口规格里，Fabric 改不了。

var (
	reIngressTemplate = regexp.MustCompile(`\{([^}]*)\}`)
	reBackendKey      = regexp.MustCompile(`^[a-z][a-z0-9-]{1,31}$`)
	reAPIAsset        = regexp.MustCompile(`^apiasset:[a-z0-9][a-z0-9._/-]{2,127}$`)
)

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
	// 下面两项是 Fabric 发布的路由带什么授权档和策略包；不写用缺省。Fabric 不送它们。
	AuthzProfile    string `json:"authz_profile"`
	PolicyBundleRef string `json:"policy_bundle_ref"`
}

// IngressRoute 是入口规格里的一条路由，字段与规格相同。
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

// IsOpened 报告这个后端是不是划给了 Fabric。
func (b IngressBase) IsOpened(key string) bool { return b.backends[key].Fabric != nil }

// handwritten 是规格里这个后端手写的路由。
func (b IngressBase) handwritten(key string) []IngressRoute {
	var out []IngressRoute
	for _, route := range b.routes {
		if route.Backend == key {
			out = append(out, route)
		}
	}
	return out
}

// Routes 是一个后端现在应当放行的路由：划给了 Fabric 并且发布过，就是发布的那一套（可以是空的）；否则是规格里手写的。
// 范围从规格里拿掉之后，手写的又算数。
func (b IngressBase) Routes(key string, served map[string]Publication) []IngressRoute {
	if current, ok := served[key]; ok && b.IsOpened(key) {
		return current.Routes
	}
	return b.handwritten(key)
}

// Carry 是下一次发布要带着走的：记着的每一套，去掉已经收回的后端，也去掉现在的范围之外的路径和方法。
// 范围是装机的人定的上限，改小了就随下一次发布关掉；留着的话，编译器会因为它们不收整个池，别的后端跟着发布不了。
func (b IngressBase) Carry(served map[string]Publication) map[string]Publication {
	out := map[string]Publication{}
	for key, current := range served {
		scope := b.backends[key].Fabric
		if scope == nil {
			continue
		}
		kept := make([]IngressRoute, 0, len(current.Routes))
		for _, route := range current.Routes {
			if !scope.coversPath(route.LogicalPath) {
				continue
			}
			if len(scope.Methods) > 0 {
				methods := []string{}
				for _, method := range route.AllowedMethods {
					if contains(scope.Methods, method) {
						methods = append(methods, method)
					}
				}
				if len(methods) == 0 {
					continue
				}
				route.AllowedMethods = methods
			}
			kept = append(kept, route)
		}
		current.Routes = kept
		out[key] = current
	}
	return out
}

// Spec 写出整份入口规格：每个后端照 Routes。
func (b IngressBase) Spec(served map[string]Publication) ([]byte, error) {
	doc := struct {
		TrafficClass string            `json:"traffic_class"`
		Pool         json.RawMessage   `json:"pool"`
		Backends     []json.RawMessage `json:"backends"`
		Routes       []IngressRoute    `json:"routes"`
	}{"INGRESS", b.pool, b.rawBackends, []IngressRoute{}}
	for _, route := range b.routes {
		if !b.IsOpened(route.Backend) {
			doc.Routes = append(doc.Routes, route)
		}
	}
	for _, key := range b.Opened() {
		doc.Routes = append(doc.Routes, b.Routes(key, served)...)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(doc); err != nil {
		return nil, invalid("catalog")
	}
	return buf.Bytes(), nil
}

// coversPath 按整段比前缀；模板段只等于它自己的写法，所以 /{x} 不在 /v1 之内：它也匹配得到 /admin。
func (s *ingressScope) coversPath(logical string) bool {
	path := strings.TrimSuffix(logical, "/")
	for _, prefix := range s.PathPrefixes {
		if prefix == "/" || path == prefix || strings.HasPrefix(path, prefix+"/") {
			return true
		}
	}
	return false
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
