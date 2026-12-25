package domain

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// 一份快照里的业务路由，读出来给人看（docs/adr/ADR-0032.md 决策 9）。读的是 routecompile 写出的 YAML
// （出站、入口、AI 三种）和手写的同形配置；读不出的字段留空，不编：
//
//   - 路由没有给人读的标题，名字就是 name。
//   - 入口的路径模板 {x} 编译成正则，模板里的名字丢了，读回来写成 {*}。
//   - 出站的路径是登记的前缀（matches 里的 pathPrefix）；授权规则里更严的路径形状不读。
//   - AI 的 MCP 路由没有 requestTimeout，超时为空；后端是目标的主机、端口和路径。
//   - 回读口上的那一条（gateways 只有 read-back）不是业务路由，不列。

// 路径怎么匹配。
const (
	PathExact    = "exact"
	PathPrefix   = "prefix"
	PathTemplate = "template"
	PathRegex    = "regex"
)

// templateSegmentClass 是 routecompile 把路径模板 {name} 写成正则时的那一段
// （internal/routecompile/domain 的 ingressTemplateSegmentClass）。两处要一致：
// cmd/gateway-control 里有一个测试拿真的编译输出核对。
const templateSegmentClass = `[A-Za-z0-9_~-][A-Za-z0-9._~-]{0,127}`

// SnapshotRoute 是快照里的一条路由。
type SnapshotRoute struct {
	Name string `json:"name"`
	// Method 是这条路由匹配的方法；有几个时按字母序用逗号连起来（AI 的 MCP 路由有三个）。
	Method string `json:"method"`
	// PathMatch 是 exact、prefix、template 或 regex；Path 是路径，template 里的变量写成 {*}。
	PathMatch string `json:"path_match"`
	Path      string `json:"path"`
	// Backend 是第一个后端：主机:端口。
	Backend string `json:"backend"`
	// Timeout 是 policies.timeout.requestTimeout 的原文，例如 9s。
	Timeout string `json:"timeout"`
	// App 是入口路由属于哪个应用：规格里后端的 key，也是对外地址的第一段。取自网关告诉限流服务的那个头，
	// 出站和没有限流服务的入口配置读不出，留空。Backend 不能代替它：经桥的应用，Backend 都是桥的地址。
	App string `json:"app,omitempty"`
	// RouteID 是这个接口的编号，网关告诉限流服务的就是它：接口权限（docs/adr/ADR-0045.md）按它和方法记。
	// 一个接口收几种方法时，每种方法一条路由，名字不同，编号相同。出站的不写：那边没有按接口的权限。
	RouteID string `json:"route_id,omitempty"`
}

// SnapshotApp 是一个入口应用对调用方的要求：接入一个客户时要告诉对方的几样（docs/adr/ADR-0041.md）。
type SnapshotApp struct {
	App string `json:"app"`
	// Hostname 是网关按它选路由的主机名；front 从地址的第一段换成它，客户用不到。
	Hostname string `json:"hostname"`
	// Issuer、Audiences 是令牌要对上的签发者和受众。
	Issuer    string   `json:"issuer"`
	Audiences []string `json:"audiences"`
	// JSONErrors 为真：池自己答的错是 JSON，带原因和请求编号（ADR-0038）。
	JSONErrors bool `json:"json_errors"`
	// ForwardedHeaders 是调用方的请求头里转给应用的那几个（小写）；名单外的网关删掉，所以给客户的说明只写这些。
	// 不含 authorization：它由网关收，转不转是应用的事。读不出时没有这一项。
	ForwardedHeaders []string `json:"forwarded_headers,omitempty"`
}

// ReadRoutes 从快照的内容里读出业务路由，按名字排序。读不懂时返回错误。
func ReadRoutes(content []byte) ([]SnapshotRoute, error) {
	routes, _, err := ReadRoutesAndApps(content)
	return routes, err
}

// ReadRoutesAndApps 另外读出入口的各个应用，按 key 排序；不是入口时是空的。一个应用取它的第一条路由写的：编译器给同一个后端的每条写的都一样。
func ReadRoutesAndApps(content []byte) ([]SnapshotRoute, []SnapshotApp, error) {
	entries, err := routeEntries(content)
	if err != nil {
		return nil, nil, err
	}
	routes, apps, seen := []SnapshotRoute{}, []SnapshotApp{}, map[string]bool{}
	for i, entry := range entries {
		route := readRoute(entry)
		if route.Name == "" {
			return nil, nil, fmt.Errorf("route %d of the snapshot has no name", i+1)
		}
		if seen["route "+route.Name] {
			return nil, nil, fmt.Errorf("the snapshot has two routes named %q", route.Name)
		}
		seen["route "+route.Name] = true
		routes = append(routes, route)
		if route.App != "" && !seen["app "+route.App] {
			seen["app "+route.App] = true
			apps = append(apps, readApp(route.App, entry))
		}
	}
	sort.Slice(routes, func(a, b int) bool { return routes[a].Name < routes[b].Name })
	sort.Slice(apps, func(a, b int) bool { return apps[a].App < apps[b].App })
	return routes, apps, nil
}

// routeEntries 是快照里的业务路由，还没有读成 SnapshotRoute。
func routeEntries(content []byte) ([]map[string]any, error) {
	root, err := readYAML(content)
	if err != nil {
		return nil, fmt.Errorf("the snapshot is not readable as a gateway configuration: %w", err)
	}
	top, ok := root.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("the snapshot is not a gateway configuration: the top level is not a mapping")
	}
	raw, present := top["routes"]
	if !present || raw == nil {
		return nil, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("the snapshot's routes are not a list")
	}
	entries := make([]map[string]any, 0, len(list))
	for i, item := range list {
		entry, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("route %d of the snapshot is not a mapping", i+1)
		}
		if !onlyReadBack(entry) {
			entries = append(entries, entry)
		}
	}
	return entries, nil
}

// at 顺着键往下找；哪一层不是映射就是 nil。
func at(value any, keys ...string) any {
	for _, key := range keys {
		inner, ok := value.(map[string]any)
		if !ok {
			return nil
		}
		value = inner[key]
	}
	return value
}

// 编译器写的请求头名单（routecompile 的 ingressFilterExpr）。别的写法当作读不出，不猜。
var (
	forwardFilter = regexp.MustCompile(`^request\.headers\.filterKeys\(k, k in \[((?:"[a-z0-9-]+"(?:, )?)+)\]\)$`)
	quotedName    = regexp.MustCompile(`[a-z0-9-]+`)
)

func forwardedHeaders(backend any) []string {
	expr := forwardFilter.FindStringSubmatch(text(at(backend, "policies", "transformations", "request", "replace")))
	if expr == nil {
		return nil
	}
	names := []string{}
	for _, name := range quotedName.FindAllString(expr[1], -1) {
		if name != "authorization" {
			names = append(names, name)
		}
	}
	return names
}

func readApp(key string, entry map[string]any) SnapshotApp {
	app := SnapshotApp{App: key, Issuer: text(at(entry, "policies", "jwtAuth", "issuer")), Audiences: []string{}}
	if names, ok := entry["hostnames"].([]any); ok && len(names) > 0 {
		app.Hostname = text(names[0])
	}
	if list, ok := at(entry, "policies", "jwtAuth", "audiences").([]any); ok {
		for _, item := range list {
			if name := text(item); name != "" {
				app.Audiences = append(app.Audiences, name)
			}
		}
	}
	if backends, ok := entry["backends"].([]any); ok && len(backends) > 0 {
		app.JSONErrors = at(backends[0], "policies", "transformations", "response", "set", "x-idp-answered-by") != nil
		app.ForwardedHeaders = forwardedHeaders(backends[0])
	}
	return app
}

func onlyReadBack(route map[string]any) bool {
	gateways, ok := route["gateways"].([]any)
	if !ok || len(gateways) == 0 {
		return false
	}
	for _, gateway := range gateways {
		if gateway != "read-back" {
			return false
		}
	}
	return true
}

func readRoute(entry map[string]any) SnapshotRoute {
	route := SnapshotRoute{Name: text(entry["name"])}
	methods := map[string]bool{}
	if matches, ok := entry["matches"].([]any); ok {
		for _, item := range matches {
			match, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if method := text(match["method"]); method != "" {
				methods[method] = true
			}
			if route.Path == "" {
				route.PathMatch, route.Path = readPath(match["path"])
			}
		}
	}
	names := make([]string, 0, len(methods))
	for method := range methods {
		names = append(names, method)
	}
	sort.Strings(names)
	route.Method = strings.Join(names, ", ")
	route.Timeout = text(at(entry, "policies", "timeout", "requestTimeout"))
	// 编译器把 key 写成 CEL 的字符串字面量：'"shipment"'。
	route.App = strings.Trim(text(at(entry, "policies", "extAuthz", "protocol", "http", "addRequestHeaders", "x-idp-backend")), `"`)
	if route.App != "" {
		route.RouteID = strings.Trim(text(at(entry, "policies", "extAuthz", "protocol", "http", "addRequestHeaders", "x-idp-route-id")), `"`)
	}
	if backends, ok := entry["backends"].([]any); ok && len(backends) > 0 {
		if backend, ok := backends[0].(map[string]any); ok {
			route.Backend = readBackend(backend)
		}
	}
	return route
}

func readBackend(backend map[string]any) string {
	if host := text(backend["host"]); host != "" {
		return host
	}
	mcp, ok := backend["mcp"].(map[string]any)
	if !ok {
		return ""
	}
	targets, ok := mcp["targets"].([]any)
	if !ok || len(targets) == 0 {
		return ""
	}
	target, ok := targets[0].(map[string]any)
	if !ok {
		return ""
	}
	inner, ok := target["mcp"].(map[string]any)
	if !ok {
		return ""
	}
	host := text(inner["host"])
	if host == "" {
		return ""
	}
	if port := text(inner["port"]); port != "" {
		host += ":" + port
	}
	return host + text(inner["path"])
}

func readPath(raw any) (match, path string) {
	spec, ok := raw.(map[string]any)
	if !ok {
		return "", ""
	}
	switch {
	case spec["exact"] != nil:
		return PathExact, text(spec["exact"])
	case spec["pathPrefix"] != nil:
		return PathPrefix, text(spec["pathPrefix"])
	case spec["regex"] != nil:
		pattern := text(spec["regex"])
		if template, ok := templateOf(pattern); ok {
			return PathTemplate, template
		}
		return PathRegex, pattern
	}
	return "", ""
}

func text(value any) string {
	s, _ := value.(string)
	return s
}

// templateOf 把 routecompile 写的那种正则 ^/a/<段>/b$ 读回路径模板；不是那种形状时 ok 为假。
func templateOf(pattern string) (string, bool) {
	if !strings.HasPrefix(pattern, "^/") || !strings.HasSuffix(pattern, "$") {
		return "", false
	}
	body := strings.TrimSuffix(strings.TrimPrefix(pattern, "^"), "$")
	segments := strings.Split(body, "/")
	templated := false
	for i, segment := range segments[1:] {
		i++
		if segment == templateSegmentClass {
			segments[i] = "{*}"
			templated = true
			continue
		}
		literal, ok := unescapeLiteral(segment)
		if !ok {
			return "", false
		}
		segments[i] = literal
	}
	return strings.Join(segments, "/"), templated
}

func unescapeLiteral(segment string) (string, bool) {
	const special = `.+*?()[]{}^$|\`
	var b strings.Builder
	for i := 0; i < len(segment); i++ {
		c := segment[i]
		if c == '\\' {
			i++
			if i >= len(segment) || !strings.ContainsRune(special, rune(segment[i])) {
				return "", false
			}
			b.WriteByte(segment[i])
			continue
		}
		if strings.ContainsRune(special, rune(c)) {
			return "", false
		}
		b.WriteByte(c)
	}
	return b.String(), true
}

// 路由的哪几个字段变了，用这几个词。
const (
	FieldMethod  = "method"
	FieldPath    = "path"
	FieldBackend = "backend"
	FieldTimeout = "timeout"
)

// RouteChange 是同名的一条路由在两份快照之间变了。
type RouteChange struct {
	Name   string        `json:"name"`
	Fields []string      `json:"fields"`
	Before SnapshotRoute `json:"before"`
	After  SnapshotRoute `json:"after"`
}

// RouteDiff 是两份快照之间路由的增、删、改。三个切片都不为 nil，按名字排序。
type RouteDiff struct {
	Added   []SnapshotRoute `json:"added"`
	Removed []SnapshotRoute `json:"removed"`
	Changed []RouteChange   `json:"changed"`
}

// DiffRoutes 比较两份路由：以名字为准。
func DiffRoutes(from, to []SnapshotRoute) RouteDiff {
	diff := RouteDiff{Added: []SnapshotRoute{}, Removed: []SnapshotRoute{}, Changed: []RouteChange{}}
	before := map[string]SnapshotRoute{}
	for _, route := range from {
		before[route.Name] = route
	}
	after := map[string]bool{}
	for _, route := range to {
		after[route.Name] = true
		old, existed := before[route.Name]
		if !existed {
			diff.Added = append(diff.Added, route)
			continue
		}
		var fields []string
		if old.Method != route.Method {
			fields = append(fields, FieldMethod)
		}
		if old.PathMatch != route.PathMatch || old.Path != route.Path {
			fields = append(fields, FieldPath)
		}
		if old.Backend != route.Backend {
			fields = append(fields, FieldBackend)
		}
		if old.Timeout != route.Timeout {
			fields = append(fields, FieldTimeout)
		}
		if len(fields) > 0 {
			diff.Changed = append(diff.Changed, RouteChange{Name: route.Name, Fields: fields, Before: old, After: route})
		}
	}
	for _, route := range from {
		if !after[route.Name] {
			diff.Removed = append(diff.Removed, route)
		}
	}
	byName := func(a, b string) bool { return a < b }
	sort.Slice(diff.Added, func(i, j int) bool { return byName(diff.Added[i].Name, diff.Added[j].Name) })
	sort.Slice(diff.Removed, func(i, j int) bool { return byName(diff.Removed[i].Name, diff.Removed[j].Name) })
	sort.Slice(diff.Changed, func(i, j int) bool { return byName(diff.Changed[i].Name, diff.Changed[j].Name) })
	return diff
}
