package domain

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// 入口规格的 route_timeout 与契约的 pattern 相同：至少 1 秒，单位只有秒。
var reIngressRouteTimeout = regexp.MustCompile(`^[1-9][0-9]*s$`)

// 限流服务那一跳的超时：写法与 route_timeout 相同，上限 2 秒。ADR-0028 量到这一跳通常 2 毫秒；
// 它在每个入口请求的路径上，慢下来就是整个入口慢，所以不许写得比 2 秒大。
const ingressLimiterTimeoutMax = 2 * time.Second

// 限流服务的路径与 cmd/gateway-limiter 里 httpapi.PathLimit 是同一个，两边靠常量对不上就由部署套件发现。
const ingressLimiterPath = "/v1/limit"

// max_request_body 与契约的 pattern 相同：nginx 的大小写法，只收 k 与 m 两个单位，1k 到 999k 或 1m 到 64m。
// 上限 64m 的理由：网关自己不限请求体也不缓冲（2026-12-03 量到 256 MiB 内存不涨），所以上限不来自网关；
// 来自 front：它把请求体先收进 /tmp（tmpfs，占内存）再转，几个并发的大请求就是几倍的内存。
// 不收 0（nginx 里 0 是不限）也不收 g：「没人选过」正是这个字段要消灭的状态。
var reIngressMaxRequestBody = regexp.MustCompile(`^([1-9][0-9]{0,2}k|([1-9]|[1-5][0-9]|6[0-4])m)$`)

var reIngressPolicyBundle = regexp.MustCompile(`^policy:[a-z0-9][a-z0-9._/-]{2,127}$`)

// 入口路由名与契约的 route_id 相同。多个方法时再加小写方法，那个名字可以更长。
var reIngressRouteID = regexp.MustCompile(`^[a-z][a-z0-9-]{2,63}$`)

// 转到后端的请求头的默认名单。每个后端可以再列名字（forward_request_headers），
// 调用方的 JWT 只有 caller_token 为 PRESERVE 时才加进名单。
var ingressDefaultForwardHeaders = []string{"accept", "content-type", "traceparent"}

// 只有默认三项的白名单表达式。AI 路由也用它（ai.go），所以名字和输出都不能变。
var ingressHeaderFilter = ingressFilterExpr(ingressDefaultForwardHeaders)

// 路径模板 {name} 在正则里的那一段。整个入口只有这一处定义：首字符不是点，
// 是为了挡住一段全是点的 `..`（ADR-0027 量到的第 2、4 条）。
const ingressTemplateSegmentClass = `[A-Za-z0-9_~-][A-Za-z0-9._~-]{0,127}`

// 验过的令牌必须带 sub，并且与 gateway-authz 对主体标识的要求同一个字符集。
// 没有 sub 的令牌若只靠 jwtAuth 会 200 到后端（ADR-0027 量到的第 3、7 条）。
const ingressSubjectRule = `jwt.sub.matches("^[A-Za-z0-9][A-Za-z0-9._~-]{0,127}$")`

// 入口给后端的调用方身份：设在白名单之后，调用方自己送的同名头进不去（量到的第 7 条，含大小写变体）。
const (
	ingressSubjectHeader = "x-idp-verified-subject"
	ingressTenantHeader  = "x-idp-verified-tenant"
)

// caller_token 的两个取值。缺省按 STRIP：令牌留在网关，不到后端。
const (
	callerTokenStrip    = "STRIP"
	callerTokenPreserve = "PRESERVE"
)

var (
	reIngressBackendKey    = regexp.MustCompile(`^[a-z][a-z0-9-]{1,31}$`)
	reIngressForwardHeader = regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}$`)
	reIngressLiteralSeg    = regexp.MustCompile(`^[A-Za-z0-9._~-]+$`)
	reIngressTemplateSeg   = regexp.MustCompile(`^\{([a-z][a-z0-9_]{0,31})\}$`)
)

// 不许放进 forward_request_headers 的名字：凭证、逐跳头、网关自己要定的头。
// 前缀类（x-forwarded-、x-idp-）见 ingressForwardHeaderRefused。
var ingressRefusedForwardHeaders = map[string]struct{}{
	"authorization": {}, "cookie": {}, "set-cookie": {}, "host": {}, "connection": {}, "keep-alive": {},
	"proxy-authenticate": {}, "proxy-authorization": {}, "proxy-connection": {}, "te": {}, "trailer": {},
	"transfer-encoding": {}, "upgrade": {}, "content-length": {}, "forwarded": {},
}

// 入口规格的 route_timeout 上限（ADR-0034）：front 和桥要等得比它久，所以它得有个上界；
// 300 秒是宿主机站点的 proxy_read_timeout 要超过的最大值的数量级，写得再大没有一个应用要这样的接口。
const ingressRouteTimeoutMax = 300 * time.Second

// response_location 的两个取值（ADR-0034 决定 2）。缺省 STRIP：网关去掉应答里的 Location。
// PREFIX_PATH：网关放行 Location，由 front 只留以 / 开头的路径并加上 /<key>，其余丢掉（mkfront.py）。
const (
	responseLocationStrip      = "STRIP"
	responseLocationPrefixPath = "PREFIX_PATH"
)

// 应答里去掉的头。入口没有判定编号可删。set-cookie 永远不透传（ADR-0034 决定 3：公网只有一个域名，
// 一个应用设的 cookie 会被送给别的应用）；location 默认也去掉（防止把调用方带去上游），
// 后端在规格里选了 PREFIX_PATH 才放行，见 ingressRemovedHeaders。
var ingressRemovedResponseHeaders = []string{"location", "set-cookie"}

// caller_errors 的唯一取值（ADR-0038）。
const callerErrorsJSON = "JSON"

// 应答上的记号，front 靠它分出是谁答的，再把它去掉：backend 原样放行，gateway 换成统一的形状。用 set 写，
// 应用自己送的同名头会被盖掉。请求没走到选定后端那一步就被拒的（令牌、路径、限流），应答上没有它。
//
// 选定后端之后网关自己造的 503、504（连不上、超时、应答读不懂）也经过这里，所以不能一律写 backend。
// 2026-12-23 在锁定的 1.7.0 上量到：网关造的应答恰好只有 content-type: text/plain 一个头，应用的应答至少还有长度或日期。
// 桥自己答的 502、504 对网关来说是后端的应答，桥在上面写了 x-idp-bridge-error（mkbridge.py，应用送来的同名头桥会去掉）。
const (
	ingressAnsweredByHeader = "x-idp-answered-by"
	ingressAnsweredBy       = `response.code >= 500 && (size(response.headers) == 1 && response.headers["content-type"] == "text/plain" ` +
		`|| "x-idp-bridge-error" in response.headers) ? "gateway" : "backend"`
)

func ingressRemovedHeaders(backend IngressBackend) []string {
	if backend.ResponseLocation == responseLocationPrefixPath {
		return []string{"set-cookie"}
	}
	return ingressRemovedResponseHeaders
}

// 一个后端最多写几条不留正文的路径：每条在每个请求的日志表达式里比两次。
const ingressUnrecordedPathsMax = 16

// IngressSpec 是入口编译的输入。主机名、签发者、受众和后端都在这份文档里，编译器不写死。
type IngressSpec struct {
	TrafficClass string           `json:"traffic_class"`
	Pool         IngressPool      `json:"pool"`
	Backends     []IngressBackend `json:"backends"`
	Routes       []IngressRoute   `json:"routes"`
}

// IngressPool 是入口监听和签发者那一组。没有承运商，也没有凭证。
// 公开主机名与受众按后端，不在池里：一个池可以挂几个应用。
type IngressPool struct {
	Name              string       `json:"name"`
	Environment       string       `json:"environment"`
	ListenPort        int          `json:"listen_port"`
	BindAddress       string       `json:"bind_address"`
	AdminAddr         string       `json:"admin_addr"`
	StatsAddr         string       `json:"stats_addr"`
	ReadinessAddr     string       `json:"readiness_addr"`
	ReadbackPort      int          `json:"readback_port"`
	PublisherIdentity string       `json:"publisher_identity"`
	TLSDir            string       `json:"tls_dir"`
	JWTIssuer         string       `json:"jwt_issuer"`
	JWKSFile          string       `json:"jwks_file"`
	Notes             string       `json:"notes,omitempty"`
	Tracing           *TracingSpec `json:"tracing,omitempty"`
	// Limiter 给了，每条业务路由在令牌验过之后多一个 extAuthz，问池里的限流服务（ADR-0028 决定 2）。
	Limiter *IngressLimiter `json:"limiter,omitempty"`
	// FrontendLimits 与出站同一个对象：不依赖限流服务的粗底线（ADR-0028 决定 3）。
	FrontendLimits *FrontendLimit `json:"frontend_limits,omitempty"`
	// RecordBodies：访问日志里记请求与应答的头和正文（ADR-0033 决策 9）。不写是开；false 时一个字段都不加。
	RecordBodies *bool `json:"record_bodies,omitempty"`
	// BodiesOTLP：头与正文走 OTLP（ADR-0033 工作包 4），不写就是只走 syslog。
	BodiesOTLP *BodiesOTLP `json:"bodies_otlp,omitempty"`
	// CallerErrors 写 JSON，调用方看到的报错是同一个形状，带请求编号（ADR-0038）。改写在 front（mkfront.py），
	// 编译器只做两件事：访问日志里记 front 给的编号，应用的应答上写一个记号让 front 分得出谁答的。不写，编出来的一字不差。
	CallerErrors string `json:"caller_errors,omitempty"`
}

// IngressLimiter 是到 gateway-limiter 的那一跳。这一跳是双向 TLS，证书用池的 tls_dir；
// 失败即拒绝（503），不在规格里让人选。
type IngressLimiter struct {
	Host        string `json:"host"`
	Port        int    `json:"port"`
	TLSHostname string `json:"tls_hostname"`
	Timeout     string `json:"timeout"`
}

// IngressBackend 是入口后面的一个服务。upstream_tls 只能是 VERIFY_REQUIRED。
// hostname 只在池的 front 与网关之间用（路由的 hostnames），不是公网名字；不同后端靠它分开。
// 网关不改写路径，去掉 /<key> 前缀是 front 的事。
type IngressBackend struct {
	Key                   string   `json:"key"`
	BackendServiceRef     string   `json:"backend_service_ref"`
	Hostname              string   `json:"hostname"`
	Audiences             []string `json:"audiences"`
	CallerToken           string   `json:"caller_token,omitempty"`
	ForwardRequestHeaders []string `json:"forward_request_headers,omitempty"`
	UpstreamHost          string   `json:"upstream_host"`
	UpstreamPort          int      `json:"upstream_port"`
	UpstreamTLS           string   `json:"upstream_tls"`
	UpstreamSNI           string   `json:"upstream_sni,omitempty"`
	RouteTimeout          string   `json:"route_timeout"`
	// MaxRequestBody 是这个后端接受的请求体上限，nginx 的大小写法（`1m`、`512k`）。必填，代码里没有默认值：
	// 编译器不用它（网关没有自己的请求体上限，量到的），它写进 front 的 client_max_body_size（mkfront.py）
	// 并由 ingresscheck.py 核对；放在这份规格里，是因为它按后端定，而规格是后端清单的唯一出处。
	MaxRequestBody string `json:"max_request_body"`
	// ResponseLocation：应答里的 Location 怎么办（ADR-0034 决定 2）。不写或 STRIP 是网关去掉它；
	// PREFIX_PATH 是网关放行，front 只把以 / 开头的路径加上 /<key> 交给调用方，别的形式一律丢掉（mkfront.py）。
	ResponseLocation string `json:"response_location,omitempty"`
	// UnrecordedBodyPaths 是请求和应答的正文都不留的路径（ADR-0046）：收件人的姓名、电话、地址这类东西，日志里只记大小。
	// 写后端收到的路径，按整段比。比的只有路径：别的后端有同样的路径，那里也不留。
	UnrecordedBodyPaths []string `json:"unrecorded_body_paths,omitempty"`
	// Fabric 给了，这个后端的路由由 API Fabric 经 gateway-fabric 发布（ADR-0039），只许在这里写的范围之内。
	// 编译出来的配置里没有它；这份规格里属于这个后端的路由是起点，gateway-fabric 第一次发布时接过去。
	Fabric *IngressFabric `json:"fabric,omitempty"`
}

// IngressFabric 是网关一侧给 API Fabric 划的范围：哪些路径、哪些方法可以开放。Fabric 改不了它。
type IngressFabric struct {
	PathPrefixes []string `json:"path_prefixes"`
	Methods      []string `json:"methods,omitempty"`
	// Fabric 发布的路由带的授权档和策略包；不写用缺省（public-oidc-jwt-v1、policy:ingress-standard-v1）。
	AuthzProfile    string `json:"authz_profile,omitempty"`
	PolicyBundleRef string `json:"policy_bundle_ref,omitempty"`
}

// IngressRoute 是一条入口路由。公开主机名不在这里，它跟着 backend 指名的那个后端。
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

// IngressDocument 判断原始 JSON 是不是入口规格。
// 只有对象里的 traffic_class 等于字符串 INGRESS 才算。缺这个字段、不是字符串，
// 或者是别的值，都返回 false，调用方继续走出站的 ParseSpec。
func IngressDocument(data []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		return false
	}
	class, ok := doc["traffic_class"].(string)
	return ok && class == ClassIngress
}

// ParseIngressSpec 解码入口规格。未知字段、环境变量引用和敏感键都拒绝。
// 语法错误不是 Refusal。不要把入口文档交给 ParseSpec：它没有 provider，解不进 CompileSpec。
func ParseIngressSpec(data []byte) (IngressSpec, error) {
	if envReference.Match(data) {
		return IngressSpec{}, &Refusal{Issues: []Issue{{Code: "ENV_REFERENCE", Reason: "spec contains an environment variable reference"}}}
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var spec IngressSpec
	if err := dec.Decode(&spec); err != nil {
		if strings.Contains(err.Error(), "unknown field") {
			return IngressSpec{}, &Refusal{Issues: []Issue{{Code: "UNKNOWN_FIELD", Reason: err.Error()}}}
		}
		return IngressSpec{}, fmt.Errorf("ingress compile spec: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return IngressSpec{}, fmt.Errorf("ingress compile spec: extra JSON value")
	}
	if issues := secretIssues(data); len(issues) > 0 {
		return IngressSpec{}, &Refusal{Issues: issues}
	}
	if spec.TrafficClass != ClassIngress {
		return IngressSpec{}, &Refusal{Issues: []Issue{{Code: "TRAFFIC_CLASS", Reason: "traffic_class must be INGRESS"}}}
	}
	return spec, nil
}

// CompileIngress 把入口规格编成网关 YAML 和一份没有承运商操作的策略 JSON。
// 任何一条不满足就整份拒绝，不返回半份配置。
func CompileIngress(spec IngressSpec) (CompiledArtifacts, error) {
	if issues := ingressIssues(spec); len(issues) > 0 {
		return CompiledArtifacts{}, &Refusal{Issues: issues}
	}
	report := Evaluate(nil, spec.intentRaws(), nil, PreflightOptions{})
	if report.IssueCount > 0 {
		return CompiledArtifacts{}, &Refusal{Issues: report.Issues}
	}
	gateway := emitIngressGateway(spec)
	policy := emitIngressPolicy(spec)
	if envReference.Match(gateway) || envReference.Match(policy) {
		return CompiledArtifacts{}, &Refusal{Issues: []Issue{{Code: "ENV_REFERENCE", Reason: "compiled output contains an environment variable reference"}}}
	}
	if bytes.Contains(gateway, []byte("\nsession:")) || bytes.Contains(gateway, []byte("\nsession :")) {
		return CompiledArtifacts{}, &Refusal{Issues: []Issue{{Code: "SESSION_KEY", Reason: "compiled gateway config contains a session key"}}}
	}
	return CompiledArtifacts{
		GatewayYAML:    gateway,
		PolicyJSON:     policy,
		GatewaySHA256:  sha256Hex(gateway),
		PolicySHA256:   sha256Hex(policy),
		RouteCount:     ingressRouteCount(spec),
		ExtAuthzRoutes: ingressExtAuthzRoutes(spec),
		WithExtAuthz:   func(keep map[int]struct{}) []byte { return emitIngressGatewayKeeping(spec, keep) },
	}, nil
}

func ingressIssues(spec IngressSpec) []Issue {
	var issues []Issue
	add := func(code, reason string) {
		issues = append(issues, Issue{Code: code, Reason: reason})
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		add("SPEC", err.Error())
		return issues
	}
	if envReference.Match(raw) {
		add("ENV_REFERENCE", "spec contains an environment variable reference")
	}
	issues = append(issues, otlpIssues(spec.Pool.BodiesOTLP, recordBodies(spec.Pool.RecordBodies))...)
	if spec.TrafficClass != ClassIngress {
		add("TRAFFIC_CLASS", "traffic_class must be INGRESS")
	}
	if spec.Pool.CallerErrors != "" && spec.Pool.CallerErrors != callerErrorsJSON {
		add("CALLER_ERRORS", "caller_errors must be JSON or left out")
	}
	if spec.Pool.JWTIssuer == "" || strings.ContainsAny(spec.Pool.JWTIssuer, " \n\r\t") {
		add("JWT_ISSUER", "jwt_issuer is empty or contains whitespace")
	}
	if len(spec.Routes) == 0 && !ingressFabricOpened(spec) {
		add("NO_ROUTES", "at least one route is required")
	}
	if spec.Pool.ListenPort < 1 || spec.Pool.ListenPort > 65535 {
		add("LISTEN_PORT", "listen_port is out of range")
	}
	if spec.Pool.ReadbackPort < 1 || spec.Pool.ReadbackPort > 65535 || spec.Pool.ReadbackPort == spec.Pool.ListenPort {
		add("READBACK_PORT", "readback_port must be a distinct TCP port")
	}
	// 示例里的回环地址不是唯一合法值。空的、带空白的、或者三个地址撞在一起的，写出来网关绑不上。
	if spec.Pool.BindAddress == "" || strings.ContainsAny(spec.Pool.BindAddress, " \n\r\t") {
		add("BIND_ADDRESS", "bind_address is empty or contains whitespace")
	}
	admin, stats, ready := spec.Pool.AdminAddr, spec.Pool.StatsAddr, spec.Pool.ReadinessAddr
	if admin == "" || stats == "" || ready == "" ||
		strings.ContainsAny(admin, " \n\r\t") || strings.ContainsAny(stats, " \n\r\t") || strings.ContainsAny(ready, " \n\r\t") ||
		admin == stats || admin == ready || stats == ready {
		add("ADMIN_ADDR", "admin_addr, stats_addr and readiness_addr must be distinct single-line addresses")
	}
	if !strings.HasPrefix(spec.Pool.PublisherIdentity, "spiffe://") || strings.ContainsAny(spec.Pool.PublisherIdentity, " \"\\$'\n\r\t") {
		add("PUBLISHER_IDENTITY", "publisher_identity must be a spiffe id without quotes or references")
	}
	if !relativePath(spec.Pool.TLSDir) || !relativePath(spec.Pool.JWKSFile) {
		add("TLS_PATH", "tls_dir and jwks_file must be relative paths")
	}
	issues = append(issues, tracingIssues(spec.Pool.Tracing, spec.Pool.Environment)...)
	issues = append(issues, ingressLimiterIssues(spec.Pool.Limiter)...)
	issues = append(issues, frontendLimitIssues(spec.Pool.FrontendLimits)...)

	if len(spec.Backends) == 0 {
		add("NO_BACKENDS", "at least one backend is required")
	}
	keys := map[string]struct{}{}
	hostnames := map[string]struct{}{}
	for _, backend := range spec.Backends {
		issues = append(issues, ingressBackendIssues(backend)...)
		if _, ok := keys[backend.Key]; ok {
			add("DUPLICATE_BACKEND_KEY", "backend key "+backend.Key+" is repeated")
		}
		keys[backend.Key] = struct{}{}
		// 不同后端靠主机名分开；两个后端同名，路由归谁就没有答案。
		if _, ok := hostnames[backend.Hostname]; ok {
			add("DUPLICATE_HOSTNAME", "hostname "+backend.Hostname+" is used by more than one backend")
		}
		hostnames[backend.Hostname] = struct{}{}
	}

	fabric := map[string]*IngressFabric{}
	for _, backend := range spec.Backends {
		fabric[backend.Key] = backend.Fabric
	}
	used := map[string]struct{}{}
	seenName := map[string]struct{}{}
	// 同一个后端、同一个方法、同一个形状：两条路由匹配同一批请求，哪条处理没有答案。
	seenShape := map[string]struct{}{}
	for _, route := range spec.Routes {
		if _, ok := keys[route.Backend]; ok {
			used[route.Backend] = struct{}{}
		} else {
			add("UNKNOWN_BACKEND", "route "+route.RouteID+" names backend "+strconv.Quote(route.Backend)+" which is not in backends")
		}
		if len(route.AllowedMethods) == 0 {
			add("ALLOWED_METHODS", "allowed_methods must not be empty")
		}
		if !reIngressRouteID.MatchString(route.RouteID) {
			add("ROUTE_ID", "route_id must match ^[a-z][a-z0-9-]{2,63}$")
		}
		shape, pathIssues := ingressPathShape(route.LogicalPath)
		for _, issue := range pathIssues {
			add(issue.Code, "route "+route.RouteID+": "+issue.Reason)
		}
		if len(pathIssues) == 0 && !fabric[route.Backend].covers(route) {
			add("OUTSIDE_FABRIC_SCOPE", "route "+route.RouteID+" is outside what backend "+route.Backend+" opens to API Fabric (fabric.path_prefixes, fabric.methods)")
		}
		for i, name := range ingressEmittedNames(route) {
			if _, ok := seenName[name]; ok {
				add("DUPLICATE_ROUTE", "route name "+name+" is repeated")
			}
			seenName[name] = struct{}{}
			method := ""
			if i < len(route.AllowedMethods) {
				method = route.AllowedMethods[i]
			}
			if len(pathIssues) > 0 {
				continue
			}
			key := route.Backend + " " + method + " " + shape
			if _, ok := seenShape[key]; ok {
				add("DUPLICATE_METHOD_SHAPE", "method and path shape "+method+" "+shape+" are repeated on backend "+route.Backend)
			}
			seenShape[key] = struct{}{}
		}
	}
	for _, backend := range spec.Backends {
		if _, ok := used[backend.Key]; !ok && backend.Fabric == nil {
			add("UNUSED_BACKEND", "backend "+backend.Key+" is named by no route")
		}
	}
	return issues
}

func ingressLimiterIssues(l *IngressLimiter) []Issue {
	if l == nil {
		return nil
	}
	var issues []Issue
	add := func(code, reason string) { issues = append(issues, Issue{Code: code, Reason: "limiter: " + reason}) }
	if !reHostname.MatchString(l.Host) {
		add("LIMITER_HOST", "host is not a DNS name")
	}
	if l.Port < 1 || l.Port > 65535 {
		add("LIMITER_PORT", "port is out of range")
	}
	if !reHostname.MatchString(l.TLSHostname) {
		add("LIMITER_TLS_HOSTNAME", "tls_hostname is not a DNS name")
	}
	if d, err := time.ParseDuration(l.Timeout); !reIngressRouteTimeout.MatchString(l.Timeout) || err != nil || d > ingressLimiterTimeoutMax {
		add("LIMITER_TIMEOUT", "timeout must match ^[1-9][0-9]*s$ and be at most 2s")
	}
	return issues
}

func ingressBackendIssues(backend IngressBackend) []Issue {
	var issues []Issue
	add := func(code, reason string) {
		issues = append(issues, Issue{Code: code, Reason: "backend " + backend.Key + ": " + reason})
	}
	if !reIngressBackendKey.MatchString(backend.Key) {
		add("BACKEND_KEY", "key must match ^[a-z][a-z0-9-]{1,31}$")
	}
	if !reHostname.MatchString(backend.Hostname) {
		add("HOSTNAME", "hostname is not a DNS name")
	}
	if !reHostname.MatchString(backend.UpstreamHost) {
		add("UPSTREAM_HOST", "upstream_host is not a DNS name")
	}
	if backend.UpstreamSNI != "" && !reHostname.MatchString(backend.UpstreamSNI) {
		add("UPSTREAM_SNI", "upstream_sni is not a DNS name")
	}
	if len(backend.Audiences) == 0 {
		add("JWT_AUDIENCE", "audiences must not be empty")
	}
	seenAudience := map[string]struct{}{}
	for _, audience := range backend.Audiences {
		if audience == "" || strings.ContainsAny(audience, " \n\r\t") {
			add("JWT_AUDIENCE", "jwt audience is empty or contains whitespace")
		}
		if _, ok := seenAudience[audience]; ok {
			add("DUPLICATE_AUDIENCE", "audience "+strconv.Quote(audience)+" is repeated")
		}
		seenAudience[audience] = struct{}{}
	}
	if backend.CallerToken != "" && backend.CallerToken != callerTokenStrip && backend.CallerToken != callerTokenPreserve {
		add("CALLER_TOKEN", "caller_token must be STRIP or PRESERVE")
	}
	seenHeader := map[string]struct{}{}
	for _, name := range backend.ForwardRequestHeaders {
		if !reIngressForwardHeader.MatchString(name) {
			add("FORWARD_HEADER", "forward_request_headers item "+strconv.Quote(name)+" must match ^[a-z][a-z0-9-]{0,63}$")
			continue
		}
		if ingressForwardHeaderRefused(name) {
			add("FORWARD_HEADER_REFUSED", "forward_request_headers item "+name+" is a credential, hop-by-hop or gateway-owned header")
		}
		if containsString(ingressDefaultForwardHeaders, name) {
			add("FORWARD_HEADER_DEFAULT", "forward_request_headers item "+name+" is already forwarded by default")
		}
		if _, ok := seenHeader[name]; ok {
			add("DUPLICATE_FORWARD_HEADER", "forward_request_headers item "+name+" is repeated")
		}
		seenHeader[name] = struct{}{}
	}
	if backend.UpstreamTLS != TLSVerifyRequired {
		add("UPSTREAM_TLS", "upstream_tls must be VERIFY_REQUIRED")
	}
	if !reIngressRouteTimeout.MatchString(backend.RouteTimeout) {
		add("ROUTE_TIMEOUT", "route_timeout must match ^[1-9][0-9]*s$")
	} else if d, err := time.ParseDuration(backend.RouteTimeout); err != nil || d > ingressRouteTimeoutMax {
		add("ROUTE_TIMEOUT", "route_timeout is at most 300s: front and the bridge wait longer than it")
	}
	if backend.ResponseLocation != "" && backend.ResponseLocation != responseLocationStrip && backend.ResponseLocation != responseLocationPrefixPath {
		add("RESPONSE_LOCATION", "response_location must be STRIP or PREFIX_PATH")
	}
	if len(backend.UnrecordedBodyPaths) > ingressUnrecordedPathsMax {
		add("UNRECORDED_BODY_PATHS", "unrecorded_body_paths has more than "+strconv.Itoa(ingressUnrecordedPathsMax)+" items")
	}
	seenUnrecorded := map[string]struct{}{}
	for _, path := range backend.UnrecordedBodyPaths {
		if !IsCanonicalPath(path) {
			add("UNRECORDED_BODY_PATHS", "unrecorded_body_paths item "+strconv.Quote(path)+" must be literal segments without a trailing slash")
		}
		if _, ok := seenUnrecorded[path]; ok {
			add("UNRECORDED_BODY_PATHS", "unrecorded_body_paths item "+strconv.Quote(path)+" is repeated")
		}
		seenUnrecorded[path] = struct{}{}
	}
	if !reIngressMaxRequestBody.MatchString(backend.MaxRequestBody) {
		add("MAX_REQUEST_BODY", "max_request_body is required and must be 1k to 999k or 1m to 64m")
	}
	if backend.UpstreamPort < 1 || backend.UpstreamPort > 65535 {
		add("UPSTREAM_PORT", "upstream_port is out of range")
	}
	for _, reason := range backend.Fabric.problems() {
		add("FABRIC_SCOPE", reason)
	}
	return issues
}

func ingressFabricOpened(spec IngressSpec) bool {
	for _, backend := range spec.Backends {
		if backend.Fabric != nil {
			return true
		}
	}
	return false
}

func (f *IngressFabric) problems() []string {
	if f == nil {
		return nil
	}
	var out []string
	if f.AuthzProfile != "" && (len(f.AuthzProfile) < 3 || len(f.AuthzProfile) > 100) {
		out = append(out, "fabric.authz_profile must be 3 to 100 characters")
	}
	if f.PolicyBundleRef != "" && !reIngressPolicyBundle.MatchString(f.PolicyBundleRef) {
		out = append(out, "fabric.policy_bundle_ref must match ^policy:[a-z0-9][a-z0-9._/-]{2,127}$")
	}
	if len(f.PathPrefixes) == 0 {
		out = append(out, "fabric.path_prefixes must not be empty; / opens every path")
	}
	seen := map[string]struct{}{}
	for _, prefix := range f.PathPrefixes {
		if prefix != "/" && !IsCanonicalPath(prefix) {
			out = append(out, "fabric.path_prefixes item "+strconv.Quote(prefix)+" must be / or literal segments without a trailing slash")
		}
		if _, ok := seen[prefix]; ok {
			out = append(out, "fabric.path_prefixes item "+strconv.Quote(prefix)+" is repeated")
		}
		seen[prefix] = struct{}{}
	}
	if f.Methods != nil && len(f.Methods) == 0 {
		out = append(out, "fabric.methods must not be empty; leave it out to open every method")
	}
	for _, method := range f.Methods {
		if _, ok := allowedMethods[method]; !ok {
			out = append(out, "fabric.methods item "+strconv.Quote(method)+" is not a supported method")
		}
	}
	return out
}

// covers 报告这条路由在不在划给 API Fabric 的范围里。没有划范围的后端不受限：它的路由就是这份规格里写的。
// 前缀按整段比；模板段只等于它自己的写法，所以 /{x} 不在 /v1 之内：它也匹配得到 /admin。
func (f *IngressFabric) covers(route IngressRoute) bool {
	if f == nil {
		return true
	}
	if len(f.Methods) > 0 {
		for _, method := range route.AllowedMethods {
			if !containsString(f.Methods, method) {
				return false
			}
		}
	}
	for _, prefix := range f.PathPrefixes {
		if under(strings.TrimSuffix(route.LogicalPath, "/"), prefix) {
			return true
		}
	}
	return false
}

func containsString(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

// authorization 只能经 caller_token: PRESERVE 转发；x-forwarded-、x-idp- 是网关与后端之间的约定，调用方不能借名单送进去。
func ingressForwardHeaderRefused(name string) bool {
	if _, ok := ingressRefusedForwardHeaders[name]; ok {
		return true
	}
	return strings.HasPrefix(name, "x-forwarded-") || strings.HasPrefix(name, "x-idp-")
}

// ingressSegment 是路径的一段：模板段只有 template（名字），字面段只有 literal。
type ingressSegment struct {
	literal  string
	template string
}

// parseIngressPath 是 logical_path 的唯一语法：形状、匹配表达式和错误都从它来。
//
// 末尾可以有一个 /，它是路径本身的一部分：真实应用的 OpenAPI 里有 /categories/ 与 /categories/{id} 并存，
// 网关不改写路径。带与不带的是两个形状，匹配不到同一个请求路径。
func parseIngressPath(path string) (segments []ingressSegment, trailingSlash bool, issues []Issue) {
	bad := func(code, reason string) {
		issues = append(issues, Issue{Code: code, Reason: reason})
	}
	if !strings.HasPrefix(path, "/") || len(path) == 1 {
		bad("LOGICAL_PATH", "logical_path must be / followed by one or more segments")
		return nil, false, issues
	}
	body := path[1:]
	if strings.HasSuffix(body, "/") {
		trailingSlash = true
		body = body[:len(body)-1]
	}
	names := map[string]struct{}{}
	for _, part := range strings.Split(body, "/") {
		switch {
		case reIngressTemplateSeg.MatchString(part):
			name := reIngressTemplateSeg.FindStringSubmatch(part)[1]
			if _, ok := names[name]; ok {
				bad("DUPLICATE_TEMPLATE_NAME", "template {"+name+"} appears twice in "+path)
			}
			names[name] = struct{}{}
			segments = append(segments, ingressSegment{template: name})
		case reIngressLiteralSeg.MatchString(part) && !strings.HasPrefix(part, "."):
			segments = append(segments, ingressSegment{literal: part})
		default:
			bad("LOGICAL_PATH", "segment "+strconv.Quote(part)+" is neither a literal [A-Za-z0-9._~-]+ not starting with a dot nor a {name} template")
		}
	}
	if len(issues) > 0 {
		return nil, false, issues
	}
	return segments, trailingSlash, nil
}

// ingressPathShape 返回路径的形状：每个 {name} 换成 {}，末尾的 / 保留（带与不带是两个形状）。
// 形状相同的两条路由匹配同一批请求。
func ingressPathShape(path string) (string, []Issue) {
	segments, trailingSlash, issues := parseIngressPath(path)
	if len(issues) > 0 {
		return "", issues
	}
	var b strings.Builder
	for _, seg := range segments {
		b.WriteByte('/')
		if seg.template != "" {
			b.WriteString("{}")
		} else {
			b.WriteString(seg.literal)
		}
	}
	if trailingSlash {
		b.WriteByte('/')
	}
	return b.String(), nil
}

// ingressPathMatch 是路径匹配的两种写法之一：没有模板时精确匹配，否则整段锚定的正则。
// 入口不用 pathPrefix，也不再靠授权规则补一道路径比较。
func ingressPathMatch(logicalPath string) (kind, value string) {
	segments, trailingSlash, _ := parseIngressPath(logicalPath)
	templated := false
	var b strings.Builder
	b.WriteByte('^')
	for _, seg := range segments {
		b.WriteByte('/')
		if seg.template != "" {
			templated = true
			b.WriteString(ingressTemplateSegmentClass)
		} else {
			b.WriteString(regexEscape(seg.literal))
		}
	}
	if trailingSlash {
		b.WriteByte('/')
	}
	b.WriteByte('$')
	if !templated {
		return "exact", logicalPath
	}
	return "regex", b.String()
}

// intentRaws 按 tests/contracts/test_ingress_compile_spec.py 拼 RouteIntent。
// 公开主机名和后端引用来自路由指名的后端，不来自路由上的另一个字段。预检用现成的 Evaluate，不另写一套。
//
// logical_path 不交给预检：预检的前缀重叠检查是 pathPrefix 时代的（/v1/a 与 /v1/a/b 同方法即拒绝），
// 入口现在是精确或锚定匹配，那一条不再适用。路径由 ingressIssues 按入口规格自己的规则管；这里换成每条路由
// 各一个不会互为前缀的占位（route_id 里没有斜杠），预检剩下的字段检查和同主机冲突检查照旧。
func (s IngressSpec) intentRaws() []map[string]any {
	backends := map[string]IngressBackend{}
	for _, backend := range s.Backends {
		backends[backend.Key] = backend
	}
	out := make([]map[string]any, len(s.Routes))
	for i, route := range s.Routes {
		methods := make([]any, len(route.AllowedMethods))
		for j, method := range route.AllowedMethods {
			methods[j] = method
		}
		backend := backends[route.Backend]
		out[i] = map[string]any{
			"intent_id":           route.IntentID,
			"gateway_pool":        s.Pool.Name,
			"traffic_class":       ClassIngress,
			"environment":         s.Pool.Environment,
			"logical_path":        "/" + route.RouteID,
			"allowed_methods":     methods,
			"public_hostname":     backend.Hostname,
			"backend_service_ref": backend.BackendServiceRef,
			"backend_key":         backend.Key,
			"api_asset_ref":       route.APIAssetRef,
			"authz_profile":       route.AuthzProfile,
			"approval_ref":        route.ApprovalRef,
			"expected_generation": route.ExpectedGeneration,
			"transport":           route.Transport,
			"policy_bundle_ref":   route.PolicyBundleRef,
		}
	}
	return out
}

// ingressRouteCount 只数业务路由。回读路由不计入，出站的 RouteCount 同样不计入 read-back。
func ingressRouteCount(spec IngressSpec) int {
	n := 0
	for _, route := range spec.Routes {
		n += len(route.AllowedMethods)
	}
	return n
}

// 一个方法时名字就是 route_id。多个方法时每个方法一条，名字是 route_id 加小写方法。
func ingressEmittedNames(route IngressRoute) []string {
	names := make([]string, len(route.AllowedMethods))
	for i, method := range route.AllowedMethods {
		if len(route.AllowedMethods) == 1 {
			names[i] = route.RouteID
			continue
		}
		names[i] = route.RouteID + "-" + strings.ToLower(method)
	}
	return names
}

func ingressAuthority(backend IngressBackend) string {
	if backend.UpstreamSNI != "" {
		return backend.UpstreamSNI
	}
	return backend.UpstreamHost
}

// ingressForwardFilter 写出这个后端的请求头白名单。排序让输出只取决于名字的集合，
// 不取决于规格里列的先后；只有默认三项时本来就是排序的，与旧输出一致。
func ingressForwardFilter(backend IngressBackend) string {
	names := append([]string(nil), ingressDefaultForwardHeaders...)
	names = append(names, backend.ForwardRequestHeaders...)
	if backend.CallerToken == callerTokenPreserve {
		names = append(names, "authorization")
	}
	return ingressFilterExpr(names)
}

func ingressFilterExpr(names []string) string {
	sorted := append([]string(nil), names...)
	sort.Strings(sorted)
	quoted := make([]string, len(sorted))
	for i, name := range sorted {
		quoted[i] = strconv.Quote(name)
	}
	return "request.headers.filterKeys(k, k in [" + strings.Join(quoted, ", ") + "])"
}

func emitIngressGateway(spec IngressSpec) []byte { return emitIngressGatewayKeeping(spec, nil) }

// ingressExtAuthzRoutes 是带 extAuthz 的路由名，顺序与 emitIngressGateway 里一致；池没有限流服务时为空。
func ingressExtAuthzRoutes(spec IngressSpec) []string {
	if spec.Pool.Limiter == nil {
		return nil
	}
	var names []string
	for _, route := range spec.Routes {
		names = append(names, ingressEmittedNames(route)...)
	}
	return names
}

// emitIngressGatewayKeeping 同 emitIngressGateway；keep 非空时，下标（ingressExtAuthzRoutes 的顺序）不在 keep 里的路由不带 extAuthz。
func emitIngressGatewayKeeping(spec IngressSpec, keep map[int]struct{}) []byte {
	backends := map[string]IngressBackend{}
	for _, backend := range spec.Backends {
		backends[backend.Key] = backend
	}
	var routes []*ynode
	index := 0
	for _, route := range spec.Routes {
		names := ingressEmittedNames(route)
		for i, method := range route.AllowedMethods {
			routes = append(routes, ingressBusinessRoute(spec, backends[route.Backend], names[i], method, route, keepExtAuthz(keep, index)))
			index++
		}
	}
	routes = append(routes, readBackRoute(spec.Pool.AdminAddr))
	root := ym(
		yp("config", ym(
			yp("adminAddr", ys(spec.Pool.AdminAddr)),
			yp("statsAddr", ys(spec.Pool.StatsAddr)),
			yp("readinessAddr", ys(spec.Pool.ReadinessAddr)),
			yp("storage", ym(yp("mode", ys("readOnly")))),
		)),
		yp("frontendPolicies", ingressFrontend(spec)),
		// 监听上没有 jwtAuth：它和路由级 jwtAuth 同时在时，别的后端受众的令牌也会在这条路由上被拒（量到的第 9 条）。
		yp("gateways", ym(
			yp("read-back", ym(
				yp("port", yi(spec.Pool.ReadbackPort)),
				yp("tls", ym(
					yp("cert", ys(tlsPath(spec.Pool.TLSDir, "gateway-readback.crt"))),
					yp("key", ys(tlsPath(spec.Pool.TLSDir, "gateway-readback.key"))),
					yp("root", ys(tlsPath(spec.Pool.TLSDir, "ca.crt"))),
				)),
			)),
			yp(spec.Pool.Name, ym(
				yp("port", yi(spec.Pool.ListenPort)),
				yp("bindAddress", ys(spec.Pool.BindAddress)),
				yp("protocol", ys("HTTP")),
			)),
		)),
		yp("routes", yq(routes...)),
	)
	var buf bytes.Buffer
	root.write(&buf, 0, false)
	return buf.Bytes()
}

func ingressFrontend(spec IngressSpec) *ynode {
	pairs := []ypair{
		yp("networkAuthorization", ym(
			yp("rules", yq(
				ym(yp("allow", ys("destination.port == "+strconv.Itoa(spec.Pool.ListenPort)))),
				ym(yp("allow", ys("destination.port == "+strconv.Itoa(spec.Pool.ReadbackPort)+" && source.spiffeId == "+strconv.Quote(spec.Pool.PublisherIdentity)))),
			)),
		)),
		// remove 去掉网关内置的 http.path（它带完整查询串），add 再写回不含查询串的同名字段：
		// 调用方把令牌、签名和个人信息放在查询串里（2026-12-03 真机上看到）。出站与 AI 的日志不动。
		yp("accessLog", accessLogNode(ingressAccessLogFields(spec), spec.Pool.BodiesOTLP, []string{"http.path"}, readBackFilterFor(spec.Pool.RecordBodies, spec.Pool.ReadbackPort))),
	}
	pairs = append(pairs, frontendLimitPairs(spec.Pool.FrontendLimits)...)
	if spec.Pool.Tracing != nil {
		pairs = append(pairs, yp("tracing", tracingPolicy(spec.Pool.Tracing, false)))
	}
	return ym(pairs...)
}

// ingressAccessLogFields 是访问日志里入口加的字段（ADR-0028 决定 7）：验过的租户与主体，
// 有限流那一跳时再加它的判定编号。头与正文按 ADR-0033 记（bodylog.go），带凭证的头先缩短，整串的令牌不记；没有令牌的请求取不到 jwt 字段，这些行就没有调用方。
// 后端不作为字段记：日志行本来就带路由名（含被拒绝的请求），路由经规格对应到后端；
// 而 request.host 会随 urlRewrite 的 authority 改写变化（2026-12-02 量到：转发的请求是上游主机，
// 改写之前被拒的请求是调用方的主机），同一个字段两种含义，会误导。
func ingressAccessLogFields(spec IngressSpec) []ypair {
	fields := []ypair{
		// request.path 是请求行里的路径原文，不含查询串，也不解码、不规范化（量到的），所以 IN-30 要的「原文」仍成立。
		yp("http.path", ys("request.path")),
		yp("tenant_ref", ys(fixedTenantRef)),
		yp("subject_ref", ys("jwt.sub")),
	}
	if spec.Pool.Limiter != nil {
		fields = append(fields, yp("limit_decision_id", ys(fixedAuthzDecision)))
	}
	if spec.Pool.CallerErrors == callerErrorsJSON {
		// front 每个请求写一个（调用方自己送的到不了这里），应答里还给调用方：对方报这个编号，就找得到这一行。
		// 日志在请求处理完才写：放行的请求那时头已经删过，编号从 metadata 取；没有走到后端的请求没有 metadata，头还在。
		fields = append(fields, yp("request_id", ys(`default(metadata.request_id, request.headers["x-request-id"])`)))
	}
	// 头与正文（ADR-0033）：入口没有注入的承运商凭证，要防的主要是被拒绝的请求里调用方的令牌，规则与出站是同一份。
	if recordBodies(spec.Pool.RecordBodies) {
		fields = append(fields, bodyLogPairs(BodyLogging{OTLP: spec.Pool.BodiesOTLP, UnrecordedPaths: ingressUnrecordedPaths(spec)})...)
	}
	return fields
}

// ingressUnrecordedPaths 是各后端 unrecorded_body_paths 合起来的一份，次序固定，后端换个先后编出来的一样。
func ingressUnrecordedPaths(spec IngressSpec) []string {
	var all []string
	for _, backend := range spec.Backends {
		all = append(all, backend.UnrecordedBodyPaths...)
	}
	all = uniqueSorted(all, nil)
	sort.Strings(all)
	return all
}

// ingressExtAuthz 是路由上问限流服务的那一步，形状与出站对 gateway-authz 的一样：失败即拒绝（503）、
// 双向 TLS 钉住名字、决定编号映射进 extauthz.decision_id。令牌不交给它，只交验过的主体与租户、
// 后端 key 和路由 id；后端与路由是编译时的常量，调用方改不了。
func ingressExtAuthz(spec IngressSpec, backend IngressBackend, route IngressRoute) *ynode {
	limiter := spec.Pool.Limiter
	return ym(
		yp("host", ys(limiter.Host+":"+strconv.Itoa(limiter.Port))),
		yp("failureMode", ym(yp("denyWithStatus", yi(503)))),
		yp("policies", ym(
			yp("backendTLS", certBundle(spec.Pool.TLSDir, limiter.TLSHostname)),
			yp("http", ym(yp("requestTimeout", ys(limiter.Timeout)))),
		)),
		yp("protocol", ym(yp("http", ym(
			yp("path", ys(strconv.Quote(ingressLimiterPath))),
			yp("addRequestHeaders", ym(
				yp("x-idp-verified-subject", ys("jwt.sub")),
				yp("x-idp-verified-tenant", ys("jwt.tenant_id")),
				yp("x-idp-backend", ys(strconv.Quote(backend.Key))),
				yp("x-idp-route-id", ys(strconv.Quote(route.RouteID))),
			)),
			yp("metadata", ym(yp("decision_id", ys(`response.headers["x-idp-decision-id"]`)))),
		)))),
	)
}

func ingressBusinessRoute(spec IngressSpec, backend IngressBackend, name, method string, route IngressRoute, withExtAuthz bool) *ynode {
	authority := ingressAuthority(backend)
	matchKind, matchValue := ingressPathMatch(route.LogicalPath)
	jwt := []ypair{
		yp("mode", ys("strict")),
		yp("issuer", ys(spec.Pool.JWTIssuer)),
		yp("audiences", stringSeq(backend.Audiences)),
		yp("jwks", ym(yp("file", ys(spec.Pool.JWKSFile)))),
	}
	if backend.CallerToken == callerTokenPreserve {
		jwt = append(jwt, yp("preserveToken", yb(true)))
	}
	// extAuthz 排在 jwtAuth 之后：被 jwtAuth 拒掉的请求到不了限流服务（ADR-0028 量到的第 1 条）；
	// 它排在主体规则之前执行，所以限流服务自己拒绝没有主体的请求（第 2 条）。
	policies := []ypair{
		yp("jwtAuth", ym(jwt...)),
		yp("authorization", ym(yp("rules", yq(ym(yp("allow", ys(ingressSubjectRule))))))),
	}
	if spec.Pool.Limiter != nil && withExtAuthz {
		policies = append(policies, yp("extAuthz", ingressExtAuthz(spec, backend, route)))
	}
	policies = append(policies,
		yp("urlRewrite", ym(
			yp("authority", ym(yp("full", ys(authority)))),
		)),
		yp("responseHeaderModifier", ym(yp("remove", stringSeq(ingressRemovedHeaders(backend))))),
		yp("timeout", ym(yp("requestTimeout", ys(backend.RouteTimeout)))),
	)
	request := []ypair{
		yp("replace", ys(ingressForwardFilter(backend))),
		yp("set", ym(
			yp(ingressSubjectHeader, ys("jwt.sub")),
			yp(ingressTenantHeader, ys("jwt.tenant_id")),
		)),
	}
	if spec.Pool.CallerErrors == callerErrorsJSON {
		// 取的是 replace 之前的头（1.7.0 上量到）；它只给访问日志用，不送给应用。
		request = append(request, yp("metadata", ym(yp("request_id", ys(`request.headers["x-request-id"]`)))))
	}
	transformations := []ypair{yp("request", ym(request...))}
	if spec.Pool.CallerErrors == callerErrorsJSON {
		transformations = append(transformations, yp("response", ym(yp("set", ym(yp(ingressAnsweredByHeader, ys(ingressAnsweredBy)))))))
	}
	return ym(
		yp("name", ys(name)),
		yp("gateways", stringSeq([]string{spec.Pool.Name})),
		yp("hostnames", stringSeq([]string{backend.Hostname})),
		yp("matches", yq(ym(
			yp("path", ym(yp(matchKind, ys(matchValue)))),
			yp("method", ys(method)),
		))),
		yp("policies", ym(policies...)),
		yp("backends", yq(ym(
			yp("host", ys(backend.UpstreamHost+":"+strconv.Itoa(backend.UpstreamPort))),
			yp("policies", ym(
				yp("backendTLS", certBundle(spec.Pool.TLSDir, authority)),
				yp("transformations", ym(transformations...)),
			)),
		))),
	)
}

// 入口的策略文件不是承运商登记表。没有 provider_id，没有凭证句柄，也没有账户。
// 它从来不列路由、主机名或受众，所以后端列表和按后端的受众不进这里；形状不变。
func emitIngressPolicy(spec IngressSpec) []byte {
	doc := ingressPolicyDocument{
		Version:              "ingress",
		DefaultDecision:      "DENY",
		RegisteredOperations: []any{},
		Notes:                spec.Pool.Notes,
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

type ingressPolicyDocument struct {
	Version              string `json:"version"`
	DefaultDecision      string `json:"default_decision"`
	RegisteredOperations []any  `json:"registered_operations"`
	Notes                string `json:"notes,omitempty"`
}
