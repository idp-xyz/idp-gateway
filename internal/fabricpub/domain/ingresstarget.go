package domain

// IngressTargetFormat 是摘录的格式名。
const IngressTargetFormat = "idp-ingress-target/v1"

// IngressTarget 是入口目标的摘录（docs/adr/ADR-0043.md 决定 5）：Fabric 只能看到这里列出的字段。
// 与 deploy/install/install/mkfabric.py 的 ingress_target() 同一份内容，靠 contracts/fabric/ingress-target.golden.json 对住。
type IngressTarget struct {
	Format             string                 `json:"format"`
	GatewayPool        string                 `json:"gateway_pool"`
	GatewayEnvironment string                 `json:"gateway_environment"`
	Backends           []IngressTargetBackend `json:"backends"`
}

// IngressTargetBackend 是一个交给 Fabric 的后端。
type IngressTargetBackend struct {
	BackendKey        string   `json:"backend_key"`
	PublicHostname    string   `json:"public_hostname"`
	BackendServiceRef string   `json:"backend_service_ref"`
	PathPrefixes      []string `json:"path_prefixes"`
	// Methods 为空表示方法都开放。
	Methods           []string             `json:"methods"`
	HandwrittenRoutes []IngressTargetRoute `json:"handwritten_routes"`
}

// IngressTargetRoute 是一条手写路由。
type IngressTargetRoute struct {
	Path    string   `json:"path"`
	Methods []string `json:"methods"`
}

// Target 是底稿的摘录，发布过什么不改变它。
func (b IngressBase) Target() IngressTarget {
	out := IngressTarget{Format: IngressTargetFormat, GatewayPool: b.Name, GatewayEnvironment: b.Environment, Backends: []IngressTargetBackend{}}
	for _, key := range b.Opened() {
		backend := b.backends[key]
		one := IngressTargetBackend{BackendKey: key, PublicHostname: backend.Hostname, BackendServiceRef: backend.BackendServiceRef,
			PathPrefixes: backend.Fabric.PathPrefixes, Methods: append([]string{}, backend.Fabric.Methods...),
			HandwrittenRoutes: []IngressTargetRoute{}}
		for _, route := range b.handwritten(key) {
			one.HandwrittenRoutes = append(one.HandwrittenRoutes, IngressTargetRoute{Path: route.LogicalPath, Methods: route.AllowedMethods})
		}
		out.Backends = append(out.Backends, one)
	}
	return out
}
