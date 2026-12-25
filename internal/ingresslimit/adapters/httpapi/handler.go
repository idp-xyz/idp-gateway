// Package httpapi 把入口限流接到 HTTP 上：agentgateway 的 HTTP ExtAuthZ 交换（ADR-0028）。
// 应答的头名与正文形状沿用 gateway-authz（internal/egressauthz/adapters/httpapi）。
//
// 调用方是谁只看 TLS 握手中已验证的客户端证书，不看任何请求头。
package httpapi

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"

	"go.idp.xyz/idp-gateway/internal/ingresslimit/application"
	"go.idp.xyz/idp-gateway/internal/ingresslimit/domain"
	"go.idp.xyz/idp-gateway/internal/platform/workloadtls"
)

const (
	PathHealth = "/healthz"
	PathLimit  = "/v1/limit"
)

// 网关写入的可信上下文。每一项必须恰好出现零次或一次（租户可以零次，其余零次会被判为没有主体、后端或路由）：
// 出现第二份，说明有网关以外的东西往请求里加了头。
const (
	headerSubject = "X-Idp-Verified-Subject"
	headerTenant  = "X-Idp-Verified-Tenant"
	headerBackend = "X-Idp-Backend"
	headerRoute   = "X-Idp-Route-Id"
)

// 应答头。X-Idp-Decision-Id 与 gateway-authz 同名，网关把它记进访问日志。
// X-Idp-Reason 是 ADR-0028 量到的那一个：原因码，随 429 与 403 一起原样交到调用方。
const (
	headerDecisionID = "X-Idp-Decision-Id"
	headerReason     = "X-Idp-Reason"
)

const (
	resultAllow = "ALLOW"
	resultDeny  = "DENY"

	reasonCallerUnauthenticated = "GATEWAY_WORKLOAD_UNAUTHENTICATED"
)

// Handler 是本服务的全部 HTTP 接口。
type Handler struct {
	service *application.Service
	gateway string
	log     *slog.Logger
}

// New 构造 Handler。gateway 是唯一可以调 /v1/limit 的工作负载身份（证书里的 URI）。
func New(service *application.Service, gateway string, logger *slog.Logger) *Handler {
	return &Handler{service: service, gateway: gateway, log: logger}
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case PathHealth:
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	case PathLimit:
		h.limit(w, r)
	default:
		writeJSON(w, http.StatusNotFound, errorBody{Error: "not_found"})
	}
}

// body 对应 gateway-authz 的 denialBody 去掉与登记表、撤销表有关的两项。
type body struct {
	DecisionID string `json:"decision_id"`
	Result     string `json:"result"`
	ReasonCode string `json:"reason_code"`
}

type errorBody struct {
	Error string `json:"error"`
}

// limit 是 ExtAuthZ 交换：2xx 表示放行，其余都表示不转发。网关用原请求的方法调它（1.7.0 上对七种方法都量过，ADR-0045），
// 所以哪种方法都答；方法只用来查接口权限。正文不读。
func (h *Handler) limit(w http.ResponseWriter, r *http.Request) {
	caller := workloadtls.PeerIdentity(r.TLS)
	if caller == "" || caller != h.gateway {
		id := h.service.NewDecisionID()
		h.answer(w, http.StatusUnauthorized, id, resultDeny, reasonCallerUnauthenticated)
		h.log.LogAttrs(r.Context(), slog.LevelWarn, "ingress limit refused",
			slog.String("decision_id", id), slog.String("caller", caller), slog.Int("status", http.StatusUnauthorized),
			slog.String("result", resultDeny), slog.String("reason", reasonCallerUnauthenticated))
		return
	}
	req, unique := trustedContext(r.Header)
	req.Method = r.Method
	var out application.Outcome
	if unique {
		out = h.service.Decide(req)
	} else {
		// 同一个头出现两次：不挑一个，当作没有主体处理，不扣额度。
		out = application.Outcome{DecisionID: h.service.NewDecisionID(), Reason: application.ReasonUnauthenticated}
	}
	status, result := http.StatusOK, resultAllow
	switch {
	case out.Allowed:
	case out.Reason == application.ReasonRateLimited:
		status, result = http.StatusTooManyRequests, resultDeny
		// 429 与 Retry-After 由网关原样转给调用方。
		w.Header().Set("Retry-After", strconv.Itoa(max(1, out.RetryAfterSeconds)))
	default:
		status, result = http.StatusForbidden, resultDeny
	}
	h.answer(w, status, out.DecisionID, result, out.Reason)
	// 每次判定一行。只写这几个值，且只写形状合格的：不写任何别的请求头，也没有令牌可写。
	logged := req.Loggable()
	attrs := []slog.Attr{
		slog.String("decision_id", out.DecisionID), slog.Int("status", status),
		slog.String("result", result), slog.String("reason", out.Reason),
	}
	if out.RefusedBy != "" {
		attrs = append(attrs, slog.String("refused_by", out.RefusedBy))
	}
	if out.BlockID != "" {
		attrs = append(attrs, slog.String("block_id", out.BlockID))
	}
	if out.GrantKind != "" {
		attrs = append(attrs, slog.String("grant", out.GrantKind))
	}
	attrs = append(attrs, slog.String("backend", logged.Backend), slog.String("route_id", logged.Route),
		slog.String("subject", logged.Subject), slog.String("tenant", logged.Tenant))
	h.log.LogAttrs(r.Context(), slog.LevelInfo, "ingress limit", attrs...)
}

// trustedContext 取四个头。unique 为 false 表示有头出现了不止一份。
func trustedContext(header http.Header) (req domain.Request, unique bool) {
	unique = true
	for name, field := range map[string]*string{
		headerSubject: &req.Subject, headerTenant: &req.Tenant, headerBackend: &req.Backend, headerRoute: &req.Route,
	} {
		values := header.Values(name)
		if len(values) > 1 {
			unique = false
		}
		if len(values) == 1 {
			*field = values[0]
		}
	}
	return req, unique
}

func (h *Handler) answer(w http.ResponseWriter, status int, decisionID, result, reason string) {
	w.Header().Set(headerDecisionID, decisionID)
	if status != http.StatusOK {
		w.Header().Set(headerReason, reason)
	}
	writeJSON(w, status, body{DecisionID: decisionID, Result: result, ReasonCode: reason})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		// 这里的正文都是本包定义的结构，编码不会失败；万一失败也不能把半截响应当作放行。
		http.Error(w, `{"error":"internal"}`, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(encoded)))
	w.WriteHeader(status)
	_, _ = w.Write(encoded)
}
