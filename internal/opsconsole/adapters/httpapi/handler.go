// Package httpapi 是运维控制台的 HTTP 接口（/v1/…，契约在 contracts/console/openapi.yaml）。
// 它拿到的路径已经剥掉了基路径（cmd/gateway-console 负责）；每个 /v1/ 请求先验令牌，再谈路径与方法。
package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"go.idp.xyz/idp-gateway/internal/opsconsole/application"
	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
	"go.idp.xyz/idp-gateway/internal/platform/audit"
)

const (
	maxBodyBytes = 16 << 10
	maxIDBytes   = 256
	defaultLimit = 50
	maxLimit     = 200
)

// 下游（限流服务）的路径。前缀是 /v1/ops/，不是 admin：架构测试把产品源码里的 admin 路径当作验收控制接口的痕迹。
const (
	limiterBlocks     = "/v1/ops/blocks"
	limiterBlockRm    = "/v1/ops/blocks/remove"
	limiterLimits     = "/v1/ops/limits"
	limiterUpsertRule = "/v1/ops/limits/upsert_rule"
	limiterRemoveRule = "/v1/ops/limits/remove_rule"
	limiterGrants     = "/v1/ops/grants"
	limiterSetGrant   = "/v1/ops/grants/set"
	limiterRmGrant    = "/v1/ops/grants/remove"
)

// Options 是装配进来的东西。
type Options struct {
	Service *application.Service
	// PublicOrigin 是写请求的 Origin 必须精确等于的那个值，例如 https://gw.idp.xyz（scheme 加主机，没有路径）。
	PublicOrigin string
	// AuditLog 是原有的 --audit-log（gateway-authz 的审计文件）；空则 GET /v1/audit 是 404。
	AuditLog string
	// EnvironmentLabel 是页面上显示的环境标识（--environment-label），由 /v1/me 带给页面；空则不带。
	// 内容已经由 cmd/gateway-console 检查过长度与字符；页面把它当文本显示。
	EnvironmentLabel string
	Log              *slog.Logger
	// PoolDetail 是池页的路由、发布历史与 Fabric 状态（pooldetail.go）；不给则这几个路径是 404。
	PoolDetail *application.PoolDetail
	// PoolRollback 是池回滚（poolrollback.go）；不给则 POST /v1/pools/rollback 是 404。
	PoolRollback *application.PoolRollback
	// Site 是页面要用的几个地址（ADR-0044），由 /v1/me 带给页面；一个也没给就不带。
	Site Site
	// Onboarding 是在页面上建客户账号（onboarding.go）；不给则那两个路径是 404。
	Onboarding *application.Onboarding
	// RollbackTimeout 是等看守做完一次回滚最多多久（写应答的期限据此延长）；0 用 DefaultRollbackTimeout。
	RollbackTimeout time.Duration
}

// Site 是人要去的地方和对外的地址，都来自启动参数，都可空。它们是给人看的公开地址，不是凭证。
type Site struct {
	FabricURL string `json:"fabric_url,omitempty"`
	DocsURL   string `json:"docs_url,omitempty"`
	APIBase   string `json:"api_base,omitempty"`
	TokenURL  string `json:"token_url,omitempty"`
	// Onboarding：接上了代建程序，页面上能直接建客户账号。
	Onboarding bool `json:"onboarding,omitempty"`
}

type handler struct {
	Options
	routes map[string]route
}

type route struct {
	get   func(http.ResponseWriter, *http.Request, application.Principal)
	write func(http.ResponseWriter, *http.Request, application.Principal)
}

// New 构造 /v1/ 的处理器。
func New(o Options) http.Handler {
	if o.Log == nil {
		o.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	h := &handler{Options: o}
	h.routes = map[string]route{
		"/v1/me":                   {get: h.me},
		"/v1/overview":             {get: h.overview},
		"/v1/requests":             {get: h.requests},
		"/v1/requests/detail":      {get: h.requestDetail},
		"/v1/requests/body":        {get: h.requestBodyPart},
		"/v1/requests/body/reveal": {write: h.revealBody},
		"/v1/stats":                {get: h.stats},
		"/v1/blocks":               {get: h.blocks, write: h.addBlock},
		"/v1/blocks/remove":        {write: h.removeBlock},
		"/v1/limits":               {get: h.limits},
		"/v1/limits/upsert_rule":   {write: h.upsertRule},
		"/v1/limits/remove_rule":   {write: h.removeRule},
		"/v1/grants":               {get: h.grants},
		"/v1/grants/set":           {write: h.setGrant},
		"/v1/grants/remove":        {write: h.removeGrant},
		"/v1/changes":              {get: h.changes},
		"/v1/roles":                {get: h.roles},
		"/v1/audit":                {get: h.audit},
		"/v1/revocations":          {get: h.revocations, write: h.revoke},
		"/v1/operation-bans":       {get: h.bans, write: h.ban},
		"/v1/callers/names":        {get: h.callerNames},
		"/v1/limits/usage":         {get: h.limitsUsage},
		"/v1/docs":                 {get: h.docs},
	}
	h.addPoolDetailRoutes()
	h.addPoolRollbackRoute()
	h.addOnboardingRoutes()
	return h
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	principal, err := h.authenticate(r)
	if err != nil {
		if errors.Is(err, application.ErrUnauthenticated) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="ops-console"`)
		}
		if errors.Is(err, application.ErrForbidden) && principal.Sub != "" {
			// 令牌验过、只是 sub 不在名单上：把这个人自己的 sub 还给他，页面显示它，他好发给所有者加进名单。
			// 只有这一种 403 带 sub；401 没有可信的 sub，查看者调写口、Origin 不对的 403 不带。
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden", "sub": principal.Sub})
			return
		}
		h.fail(w, err)
		return
	}
	rt, ok := h.routes[r.URL.Path]
	if !ok {
		writeError(w, http.StatusNotFound, "not_found")
		return
	}
	switch r.Method {
	case http.MethodGet:
		if rt.get == nil {
			methodNotAllowed(w, rt)
			return
		}
		rt.get(w, r, principal)
	case http.MethodPost:
		if rt.write == nil {
			methodNotAllowed(w, rt)
			return
		}
		// 角色与 Origin 与内容类型都在读正文之前查，任何一项不过，下游一次也不会被调用。
		if !principal.Role.CanWrite() {
			writeError(w, http.StatusForbidden, "forbidden")
			return
		}
		if !h.originOK(r) {
			writeError(w, http.StatusForbidden, "origin_not_allowed")
			return
		}
		if mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mediaType != "application/json" {
			writeError(w, http.StatusUnsupportedMediaType, "content_type_must_be_json")
			return
		}
		rt.write(w, r, principal)
	default:
		methodNotAllowed(w, rt)
	}
}

// 令牌从哪里来。oauth2-proxy 用 --pass-access-token 时把会话的访问令牌放在发往上游的
// X-Forwarded-Access-Token 里；它的 Authorization: Bearer（--pass-authorization-header、--set-authorization-header）
// 带的是 ID 令牌，受众是代理自己的客户端，对不上控制台的受众。所以这个头优先；没有它再看 Authorization: Bearer
// （直连的脚本、或者代理被配成用 Authorization 传访问令牌）。两处的令牌都要过同一套验证，认的只有令牌里的 sub：
// X-Forwarded-User、X-Auth-Request-* 一类的身份头不读。
const headerForwardedToken = "X-Forwarded-Access-Token"

func (h *handler) authenticate(r *http.Request) (application.Principal, error) {
	token := ""
	switch values := r.Header.Values(headerForwardedToken); len(values) {
	case 0:
		auth := r.Header.Values("Authorization")
		if len(auth) == 1 {
			if scheme, rest, ok := strings.Cut(auth[0], " "); ok && strings.EqualFold(scheme, "Bearer") {
				token = strings.TrimSpace(rest)
			}
		}
	case 1:
		token = strings.TrimSpace(values[0])
	}
	principal, err := h.Service.Authenticate(token)
	if err != nil && !errors.Is(err, application.ErrForbidden) {
		h.Log.Info("console request refused", "path", r.URL.Path, "reason", err.Error())
	}
	return principal, err
}

// originOK：写请求的 Origin 恰好是配置的公网来源。没有 Origin 头也不行：浏览器对跨来源的 POST 一定带它，
// 没带的是脚本，脚本没有登录会话也就没有令牌，这里宁可拒绝。
func (h *handler) originOK(r *http.Request) bool {
	values := r.Header.Values("Origin")
	return h.PublicOrigin != "" && len(values) == 1 && values[0] == h.PublicOrigin
}

func (h *handler) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, application.ErrUnauthenticated):
		writeError(w, http.StatusUnauthorized, "unauthenticated")
	case errors.Is(err, application.ErrForbidden):
		writeError(w, http.StatusForbidden, "forbidden")
	case errors.Is(err, application.ErrAuditNotWritten):
		writeError(w, http.StatusInternalServerError, "audit_not_written")
	case errors.Is(err, application.ErrBadRequest):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_request", "detail": detail(err)})
	case errors.Is(err, application.ErrUnknownPool), errors.Is(err, application.ErrNotConfigured):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found", "detail": detail(err)})
	default:
		h.Log.Error("console request failed", "error", err.Error())
		writeError(w, http.StatusInternalServerError, "internal")
	}
}

// detail 是给操作员看的原因；错误值里不带路径或地址。
func detail(err error) string {
	return strings.TrimPrefix(strings.TrimPrefix(err.Error(), application.ErrBadRequest.Error()+": "), application.ErrUnknownPool.Error()+": ")
}

// me 的应答是 sub、role，另有启动时给了 --environment-label 才有的 environment，和给了几个地址才有的 site。
func (h *handler) me(w http.ResponseWriter, _ *http.Request, p application.Principal) {
	site := &h.Site
	if h.Site == (Site{}) {
		site = nil
	}
	writeJSON(w, http.StatusOK, struct {
		application.Principal
		Environment string `json:"environment,omitempty"`
		Site        *Site  `json:"site,omitempty"`
	}{p, h.EnvironmentLabel, site})
}

// docs：客户文档页换到哪一次发布了（ADR-0044）。
func (h *handler) docs(w http.ResponseWriter, r *http.Request, _ application.Principal) {
	view, err := h.Service.DocsOf(r.URL.Query().Get("pool"))
	if err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (h *handler) overview(w http.ResponseWriter, r *http.Request, _ application.Principal) {
	report := h.Service.Report(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"generated_at": h.Service.Clock.Now().UTC().Format(time.RFC3339),
		"pools":        report.Pools,
		"attention":    report.Attention,
	})
}

func (h *handler) requests(w http.ResponseWriter, r *http.Request, _ application.Principal) {
	q := r.URL.Query()
	var query domain.LogQuery
	var err error
	if query.Since, err = timeParam(q.Get("since")); err != nil {
		h.fail(w, badRequest("since is not RFC 3339"))
		return
	}
	if query.Until, err = timeParam(q.Get("until")); err != nil {
		h.fail(w, badRequest("until is not RFC 3339"))
		return
	}
	if raw := q.Get("status"); raw != "" {
		if query.Status, err = strconv.Atoi(raw); err != nil || query.Status < 100 {
			h.fail(w, badRequest("status"))
			return
		}
	}
	// page_size 是每页条数；limit 是它原来的名字（页面还在用），两个都给时 page_size 为准。
	for _, name := range []string{"limit", "page_size"} {
		if raw := q.Get(name); raw != "" {
			if query.Limit, err = strconv.Atoi(raw); err != nil {
				h.fail(w, badRequest(name))
				return
			}
		}
	}
	query.Subject, query.Backend, query.DecisionID = q.Get("subject"), q.Get("backend"), q.Get("decision_id")
	query.Class, query.Q, query.Cursor = q.Get("class"), q.Get("q"), q.Get("cursor")
	query.Route = q.Get("route")
	var ok bool
	if query.NoRoute, ok = flag(q.Get("no_route")); !ok {
		h.fail(w, badRequest("no_route must be true or false"))
		return
	}
	if q.Get("pool") == "" {
		h.fail(w, badRequest("pool is required"))
		return
	}
	result, err := h.Service.SearchRequests(r.Context(), q.Get("pool"), query)
	if err != nil {
		h.fail(w, err)
		return
	}
	if result.Requests == nil {
		result.Requests = []domain.RequestRow{}
	}
	if result.MissingDays == nil {
		result.MissingDays = []string{}
	}
	writeJSON(w, http.StatusOK, result)
}

// requestDetail 是一个请求的请求头与正文（ADR-0033）：只在打开详情时取，请求列表不带它们。
// 状态（找不到的几种）答 200 加 state；参数不对 400，池不存在 404。角色在应用层定给什么（操作员看全，查看者只看事实）。
func (h *handler) requestDetail(w http.ResponseWriter, r *http.Request, who application.Principal) {
	q := r.URL.Query()
	if q.Get("pool") == "" {
		h.fail(w, badRequest("pool is required"))
		return
	}
	if q.Get("ts") == "" {
		h.fail(w, badRequest("ts is required"))
		return
	}
	result, err := h.Service.RequestBodies(r.Context(), who, q.Get("pool"), q.Get("ts"), q.Get("req_id"))
	if err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// flag 读一个是非参数：没给是假；只认 true 与 false。
func flag(raw string) (value, ok bool) {
	return raw == "true", raw == "" || raw == "true" || raw == "false"
}

// stats 是流量数字（ADR-0032 工作包 3）：读 gateway-logd 落盘的计数文件，不扫日志。
func (h *handler) stats(w http.ResponseWriter, r *http.Request, _ application.Principal) {
	q := r.URL.Query()
	var query domain.StatsQuery
	var err error
	if query.Since, err = timeParam(q.Get("since")); err != nil {
		h.fail(w, badRequest("since is not RFC 3339"))
		return
	}
	if query.Until, err = timeParam(q.Get("until")); err != nil {
		h.fail(w, badRequest("until is not RFC 3339"))
		return
	}
	if raw := q.Get("callers"); raw != "" {
		if query.Callers, err = strconv.Atoi(raw); err != nil {
			h.fail(w, badRequest("callers"))
			return
		}
	}
	var ok bool
	if query.CallerTrend, ok = flag(q.Get("caller_trend")); !ok {
		h.fail(w, badRequest("caller_trend must be true or false"))
		return
	}
	if query.Routes, ok = flag(q.Get("routes")); !ok {
		h.fail(w, badRequest("routes must be true or false"))
		return
	}
	query.Pool = q.Get("pool")
	report, err := h.Service.Traffic(r.Context(), query)
	if err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, report)
}

func (h *handler) blocks(w http.ResponseWriter, r *http.Request, _ application.Principal) {
	h.readLimiter(w, r, limiterBlocks)
}

func (h *handler) limits(w http.ResponseWriter, r *http.Request, _ application.Principal) {
	h.readLimiter(w, r, limiterLimits)
}

func (h *handler) grants(w http.ResponseWriter, r *http.Request, _ application.Principal) {
	h.readLimiter(w, r, limiterGrants)
}

func (h *handler) readLimiter(w http.ResponseWriter, r *http.Request, path string) {
	pool, err := h.Service.IngressPool(r.URL.Query().Get("pool"))
	if err != nil {
		h.fail(w, err)
		return
	}
	surfaced, err := h.Service.ReadLimiter(r.Context(), pool.Name, path)
	if err != nil {
		h.fail(w, err)
		return
	}
	writeRaw(w, surfaced.Status, surfaced.Body)
}

func (h *handler) changes(w http.ResponseWriter, r *http.Request, _ application.Principal) {
	q := r.URL.Query()
	query := application.ChangesQuery{Pool: q.Get("pool"), Source: q.Get("source")}
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			h.fail(w, badRequest("limit"))
			return
		}
		query.Limit = n
	}
	if raw := q.Get("offset"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			h.fail(w, badRequest("offset"))
			return
		}
		query.Offset = n
	}
	var err error
	if query.Since, err = timeParam(q.Get("since")); err != nil {
		h.fail(w, badRequest("since"))
		return
	}
	if query.Until, err = timeParam(q.Get("until")); err != nil {
		h.fail(w, badRequest("until"))
		return
	}
	result, err := h.Service.Changes(r.Context(), query)
	if err != nil {
		h.fail(w, err)
		return
	}
	body := map[string]any{"records": result.Records, "events": result.Events, "total": result.Total,
		"until": result.Until.UTC().Format(time.RFC3339Nano)}
	if len(result.Unavailable) > 0 {
		body["unavailable"] = result.Unavailable
	}
	if len(result.CutShort) > 0 {
		body["cut_short"] = result.CutShort
	}
	writeJSON(w, http.StatusOK, body)
}

// roles 给名单上每个人的 sub 和角色。只读：名单只由仓库所有者手改，控制台没有改它的口。读它的权限与别的读一样
// （查看者以上，不在名单上的在 ServeHTTP 里已经是 403）。应答里只有这两样，没有文件的路径或别的东西。
func (h *handler) roles(w http.ResponseWriter, _ *http.Request, _ application.Principal) {
	members, former := h.Service.RoleList()
	writeJSON(w, http.StatusOK, struct {
		Roles  []domain.Member `json:"roles"`
		Former []domain.Person `json:"former,omitempty"`
	}{members, former})
}

func (h *handler) revocations(w http.ResponseWriter, r *http.Request, _ application.Principal) {
	surfaced, err := h.Service.ReadRevocations(r.Context(), r.URL.Query().Get("pool"))
	if err != nil {
		h.fail(w, err)
		return
	}
	writeRaw(w, surfaced.Status, surfaced.Body)
}

func (h *handler) bans(w http.ResponseWriter, r *http.Request, _ application.Principal) {
	surfaced, err := h.Service.ReadBans(r.Context(), r.URL.Query().Get("pool"))
	if err != nil {
		h.fail(w, err)
		return
	}
	writeRaw(w, surfaced.Status, surfaced.Body)
}

// audit 是原有的 gateway-authz 审计读取，行为不变，只是现在要查看者以上。
func (h *handler) audit(w http.ResponseWriter, r *http.Request, _ application.Principal) {
	if h.AuditLog == "" {
		writeError(w, http.StatusNotFound, "audit log is not configured")
		return
	}
	limit, err := limitOf(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad request")
		return
	}
	info, err := os.Lstat(h.AuditLog)
	if err != nil {
		if os.IsNotExist(err) {
			writeError(w, http.StatusNotFound, "audit log is not available")
			return
		}
		writeError(w, http.StatusInternalServerError, "audit log cannot be read")
		return
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		writeError(w, http.StatusForbidden, "audit log cannot be read")
		return
	}
	records, err := audit.ReadRecent(h.AuditLog, audit.Filter{
		TraceID:    r.URL.Query().Get("trace_id"),
		DecisionID: r.URL.Query().Get("decision_id"),
		Outcome:    r.URL.Query().Get("outcome"),
	}, limit)
	if err != nil {
		status := http.StatusInternalServerError
		if os.IsNotExist(err) {
			status = http.StatusNotFound
		}
		writeError(w, status, "audit log cannot be read")
		return
	}
	if records == nil {
		records = []audit.Record{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"records": records})
}

func badRequest(msg string) error { return fmt.Errorf("%w: %s", application.ErrBadRequest, msg) }

func timeParam(raw string) (time.Time, error) {
	if raw == "" {
		return time.Time{}, nil
	}
	return time.Parse(time.RFC3339, raw)
}

func limitOf(r *http.Request) (int, error) {
	raw := r.URL.Query().Get("limit")
	if raw == "" {
		return defaultLimit, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > maxLimit || strconv.Itoa(n) != raw {
		return 0, errors.New("limit")
	}
	return n, nil
}

func methodNotAllowed(w http.ResponseWriter, rt route) {
	var allow []string
	if rt.get != nil {
		allow = append(allow, http.MethodGet)
	}
	if rt.write != nil {
		allow = append(allow, http.MethodPost)
	}
	w.Header().Set("Allow", strings.Join(allow, ", "))
	writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
}

// decodeBody 严格解正文：大小有上限、不认识的字段拒绝、后面不许有第二个值。
func decodeBody(w http.ResponseWriter, r *http.Request, into any) bool {
	return decodeBodyUpTo(w, r, into, maxBodyBytes)
}

func decodeBodyUpTo(w http.ResponseWriter, r *http.Request, into any, limit int64) bool {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return false
	}
	return errors.Is(decoder.Decode(&struct{}{}), io.EOF)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	encoded, err := json.Marshal(body)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal")
		return
	}
	writeRaw(w, status, encoded)
}

func writeRaw(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
