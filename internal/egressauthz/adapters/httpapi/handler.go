// Package httpapi 把出站判定接到 HTTP 上：agentgateway 的 HTTP ExtAuthZ 交换，只返回判定、
// 不返回凭证的 JSON 接口，以及改撤销表和封禁操作的接口。线上契约是 contracts/gatekeeper/openapi.yaml
// 里的 /v1/extauthz/check、/v1/egress/authorizations/decision、/v1/egress/revocations
// 与 /v1/egress/operation-bans。配置了发布者身份时，GET /v1/egress/policy-version 只返回当前
// 登记表版本：不放行、不取凭证、不改撤销表。
//
// 调用方是谁只看 TLS 握手中已验证的客户端证书，不看任何请求头。
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"go.idp.xyz/idp-gateway/internal/egressauthz/application"
	"go.idp.xyz/idp-gateway/internal/egressauthz/ports"
	"go.idp.xyz/idp-gateway/internal/platform/workloadtls"
)

const (
	PathHealth        = "/healthz"
	PathExtAuthz      = "/v1/extauthz/check"
	PathDecision      = "/v1/egress/authorizations/decision"
	PathRevocations   = "/v1/egress/revocations"
	PathOperationBans = "/v1/egress/operation-bans"
	PathPolicyVersion = "/v1/egress/policy-version"
)

// 网关写入的可信上下文。每一项都必须恰好出现零次或一次：出现第二份，说明有网关以外的
// 东西往请求里加了头。
const (
	headerSubject     = "X-Idp-Verified-Subject"
	headerTenant      = "X-Idp-Verified-Tenant"
	headerTokenEnv    = "X-Idp-Verified-Env"
	headerRoute       = "X-Idp-Route-Id"
	headerProvider    = "X-Idp-Provider-Id"
	headerOperation   = "X-Idp-Operation-Id"
	headerEnvironment = "X-Idp-Environment"
	headerMethod      = "X-Idp-Method"
	headerPath        = "X-Idp-Path"
	// 唯一来自调用方的输入：对账户的申请。
	headerAccount = "X-Provider-Account"
)

// headerDecisionID 是 ExtAuthZ 应答里的判定编号：放行和做出了判定的拒绝都带，没走到判定的不带。
const headerDecisionID = "X-Idp-Decision-Id"

const (
	resultAllow         = "ALLOW"
	resultDeny          = "DENY"
	resultIndeterminate = "INDETERMINATE"

	reasonCallerUnauthenticated  = "GATEWAY_WORKLOAD_UNAUTHENTICATED"
	reasonRevokerUnauthenticated = "REVOKER_WORKLOAD_UNAUTHENTICATED"
	reasonAmbiguousContext       = "AMBIGUOUS_TRUSTED_CONTEXT"
	reasonAmbiguousAccount       = "AMBIGUOUS_ACCOUNT_REQUEST"
)

// decisionTTL 是只返回判定的接口给出的有效期。
const decisionTTL = 30 * time.Second

const (
	maxDecisionRequestBytes   = 64 << 10
	maxRevocationRequestBytes = 8 << 10
	// 账户名和撤销原因的长度上限（字节）。原因是自由文本，会进撤销表和日志。
	maxAccountIDBytes = 256
	maxReasonBytes    = 512
)

// Callers 是允许调用本服务的工作负载身份（证书 subjectAltName 里的 URI）。
type Callers struct {
	// Gateway 可以要判定，也可以要凭证。
	Gateway string
	// Broker 只能要判定。为空表示没有这样的调用方。
	Broker string
	// Revoker 可以改撤销表，别的都不能做。为空表示没有这样的调用方，改撤销表的接口也就不存在。
	Revoker string
	// Publisher 只能读当前登记表版本，不能要判定、不能要凭证、不能改撤销或封禁。
	// 为空表示没有这样的调用方，版本接口也就不存在。
	Publisher string
}

// MayCall 报告持有该身份的工作负载能否调用该路径。
func (c Callers) MayCall(path, identity string) bool {
	if identity == "" {
		return false
	}
	switch path {
	case PathExtAuthz:
		return identity == c.Gateway
	case PathDecision:
		return identity == c.Gateway || identity == c.Broker
	case PathRevocations, PathOperationBans:
		return identity == c.Revoker
	case PathPolicyVersion:
		return identity == c.Publisher
	}
	return false
}

// Handler 是本服务的全部 HTTP 接口。tel 为零时不追踪、不审计、不加指标。
type Handler struct {
	service *application.Service
	callers Callers
	log     *slog.Logger
	now     func() time.Time
	tel     Telemetry
	// operatorOnly 为真时只有撤销与封禁两个路径存在，别的路径对谁都是 404：操作员口的监听上没有判定、凭证、版本、健康。
	operatorOnly bool
}

// New 构造 Handler。
func New(service *application.Service, callers Callers, logger *slog.Logger) *Handler {
	return &Handler{service: service, callers: callers, log: logger, now: time.Now}
}

// NewOperator 构造操作员口的处理器：只提供撤销表与操作封禁这两个路径，唯一认 identity 这一个身份（它同时是这个处理器的
// "撤销者"）。它与 New 共用同一个 service，所以两个口改的是同一张表；它没有 Gateway、Broker、Publisher，
// 判定、凭证和版本的路径在这里是 404，不是 401：监听本身就不是它们的去处。
func NewOperator(service *application.Service, identity string, logger *slog.Logger) *Handler {
	h := New(service, Callers{Revoker: identity}, logger)
	h.operatorOnly = true
	return h
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h.operatorOnly && r.URL.Path != PathRevocations && r.URL.Path != PathOperationBans {
		writeJSON(w, http.StatusNotFound, errorBody{Error: "not_found"})
		return
	}
	if h.tel.active() {
		r = r.WithContext(context.WithValue(r.Context(), obsClock{}, time.Now()))
	}
	switch r.URL.Path {
	case PathHealth:
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	case PathExtAuthz:
		h.extAuthz(w, r)
	case PathDecision:
		h.decision(w, r)
	case PathRevocations, PathOperationBans:
		// 没有配置撤销者时，改撤销表和封禁操作的接口都不存在，对谁都一样。
		if h.callers.Revoker == "" {
			writeJSON(w, http.StatusNotFound, errorBody{Error: "not_found"})
			return
		}
		if r.URL.Path == PathOperationBans {
			h.operationBans(w, r)
			return
		}
		h.revocations(w, r)
	case PathPolicyVersion:
		// 没有配置发布者时，版本接口不存在，对谁都一样。
		if h.callers.Publisher == "" {
			writeJSON(w, http.StatusNotFound, errorBody{Error: "not_found"})
			return
		}
		h.policyVersion(w, r)
	default:
		writeJSON(w, http.StatusNotFound, errorBody{Error: "not_found"})
	}
}

// allowBody 是 ExtAuthZ 放行响应的正文。凭证不在正文里，只在 Authorization 响应头里。
type allowBody struct {
	DecisionID      string `json:"decision_id"`
	Result          string `json:"result"`
	ReasonCode      string `json:"reason_code"`
	PolicyVersion   string `json:"policy_version"`
	RevocationEpoch uint64 `json:"revocation_epoch"`
}

// denialBody 对应契约里的 ExtAuthzDenial。DecisionID 只在已经做出（或试图做出）一次判定时有：
// 没走到判定就被挡下的请求（身份不对、可信上下文有歧义）没有编号，字段省略，也不另造一个。
type denialBody struct {
	DecisionID      string `json:"decision_id,omitempty"`
	Result          string `json:"result"`
	ReasonCode      string `json:"reason_code"`
	PolicyVersion   string `json:"policy_version"`
	RevocationEpoch uint64 `json:"revocation_epoch"`
}

type errorBody struct {
	Error string `json:"error"`
}

// extAuthz 是 agentgateway 的 HTTP ExtAuthZ 交换：2xx 表示放行，其余都表示不转发。
// 放行时 Authorization 响应头携带本次请求要用的 Provider 凭证。
func (h *Handler) extAuthz(w http.ResponseWriter, r *http.Request) {
	caller := workloadtls.PeerIdentity(r.TLS)
	// 只有网关可以要凭证。同一信任域里的其他工作负载，包括只能要判定的 Broker，都不行。
	if !h.callers.MayCall(PathExtAuthz, caller) {
		h.refuse(w, r, PathExtAuthz, caller, http.StatusUnauthorized, reasonCallerUnauthenticated)
		return
	}
	in, ok := trustedContext(r.Header)
	if !ok {
		h.refuse(w, r, PathExtAuthz, caller, http.StatusForbidden, reasonAmbiguousContext)
		return
	}
	accounts := r.Header.Values(headerAccount)
	if len(accounts) > 1 {
		h.refuse(w, r, PathExtAuthz, caller, http.StatusForbidden, reasonAmbiguousAccount)
		return
	}
	if len(accounts) == 1 {
		in.RequestedAccount = accounts[0]
	}

	out, credential, err := h.service.Authorize(r.Context(), in)
	switch {
	case err != nil:
		// 判定没能完成。按拒绝处理，但用 503 与策略拒绝区分开。
		w.Header().Set(headerDecisionID, out.DecisionID)
		writeJSON(w, http.StatusServiceUnavailable, denialBody{DecisionID: out.DecisionID, Result: resultIndeterminate, ReasonCode: out.Reason,
			PolicyVersion: out.PolicyVersion, RevocationEpoch: out.RevocationEpoch})
		h.record(r, PathExtAuthz, caller, http.StatusServiceUnavailable, resultIndeterminate, in, out, err)
	case !out.Allowed && out.RateLimited:
		// 配额拒绝。429 和 Retry-After 由网关原样转给调用方。这里不写 Authorization：
		// 被限流的请求没有取过凭证，应答里也不许出现它。
		w.Header().Set("Retry-After", strconv.Itoa(max(1, out.RetryAfter)))
		w.Header().Set(headerDecisionID, out.DecisionID)
		writeJSON(w, http.StatusTooManyRequests, denialBody{DecisionID: out.DecisionID, Result: resultDeny, ReasonCode: out.Reason,
			PolicyVersion: out.PolicyVersion, RevocationEpoch: out.RevocationEpoch})
		h.record(r, PathExtAuthz, caller, http.StatusTooManyRequests, resultDeny, in, out, nil)
	case !out.Allowed:
		w.Header().Set(headerDecisionID, out.DecisionID)
		writeJSON(w, http.StatusForbidden, denialBody{DecisionID: out.DecisionID, Result: resultDeny, ReasonCode: out.Reason,
			PolicyVersion: out.PolicyVersion, RevocationEpoch: out.RevocationEpoch})
		h.record(r, PathExtAuthz, caller, http.StatusForbidden, resultDeny, in, out, nil)
	default:
		w.Header().Set("Authorization", credential.Reveal())
		w.Header().Set(headerDecisionID, out.DecisionID)
		writeJSON(w, http.StatusOK, allowBody{DecisionID: out.DecisionID, Result: resultAllow, ReasonCode: out.Reason,
			PolicyVersion: out.PolicyVersion, RevocationEpoch: out.RevocationEpoch})
		h.record(r, PathExtAuthz, caller, http.StatusOK, resultAllow, in, out, nil)
	}
}

func trustedContext(header http.Header) (application.Input, bool) {
	var in application.Input
	for name, field := range map[string]*string{
		headerSubject: &in.Subject, headerTenant: &in.Tenant, headerTokenEnv: &in.TokenEnvironment,
		headerRoute: &in.RouteID, headerProvider: &in.ProviderID, headerOperation: &in.OperationID,
		headerEnvironment: &in.Environment, headerMethod: &in.Method, headerPath: &in.Path,
	} {
		values := header.Values(name)
		if len(values) > 1 {
			return application.Input{}, false
		}
		if len(values) == 1 {
			*field = values[0]
		}
	}
	return in, true
}

// decisionRequest 对应契约里的 DecisionRequest。必填项用指针，是为了区分"没有给"和"给了空串"。
type decisionRequest struct {
	RequestID          *string `json:"request_id"`
	RouteID            *string `json:"route_id"`
	OperationID        *string `json:"operation_id"`
	ProviderID         *string `json:"provider_id"`
	RequestedAccountID *string `json:"requested_account_id"`
	Environment        *string `json:"environment"`
	Method             *string `json:"method"`
	Path               *string `json:"path"`
	ConfigDigest       *string `json:"config_digest"`
	ServiceID          string  `json:"service_id"`
	TenantID           string  `json:"tenant_id"`
	TokenEnvironment   string  `json:"token_environment"`
	// DelegatedSubject 按契约接受，目前不参与判定。
	DelegatedSubject string `json:"delegated_subject"`
}

func (d *decisionRequest) complete() bool {
	for _, required := range []*string{d.RequestID, d.RouteID, d.OperationID, d.ProviderID, d.RequestedAccountID,
		d.Environment, d.Method, d.Path, d.ConfigDigest} {
		if required == nil {
			return false
		}
	}
	return true
}

// decisionResponse 对应 contracts/gatekeeper/authz-decision.schema.json。里面没有凭证，
// 只有放行时的凭证句柄。
type decisionResponse struct {
	DecisionID       string `json:"decision_id"`
	Result           string `json:"result"`
	ReasonCode       string `json:"reason_code"`
	PolicyVersion    string `json:"policy_version"`
	RevocationEpoch  uint64 `json:"revocation_epoch"`
	RequestID        string `json:"request_id"`
	ExpiresAt        string `json:"expires_at"`
	CredentialHandle string `json:"credential_handle,omitempty"`
}

// decision 只返回判定和凭证句柄，从不返回凭证。
func (h *Handler) decision(w http.ResponseWriter, r *http.Request) {
	caller := workloadtls.PeerIdentity(r.TLS)
	if !h.callers.MayCall(PathDecision, caller) {
		h.refuse(w, r, PathDecision, caller, http.StatusUnauthorized, reasonCallerUnauthenticated)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeJSON(w, http.StatusMethodNotAllowed, errorBody{Error: "method_not_allowed"})
		h.observeClientError(r, PathDecision, caller, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	request, err := readDecisionRequest(w, r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "invalid_decision_request"})
		h.observeClientError(r, PathDecision, caller, http.StatusBadRequest, "invalid_decision_request")
		return
	}
	in := application.Input{
		Subject: request.ServiceID, Tenant: request.TenantID, TokenEnvironment: request.TokenEnvironment,
		RouteID: *request.RouteID, ProviderID: *request.ProviderID, OperationID: *request.OperationID,
		Environment: *request.Environment, Method: *request.Method, Path: *request.Path,
		RequestedAccount: *request.RequestedAccountID,
	}
	out, err := h.service.Decide(r.Context(), in)
	// 配额拒绝在这个接口上仍是 200、result DENY、reason_code RATE_LIMITED。
	// 契约 authz-decision.schema.json 不带 Retry-After；429 只出现在 ExtAuthZ。
	result := resultDeny
	switch {
	case err != nil:
		result = resultIndeterminate
	case out.Allowed:
		result = resultAllow
	}
	writeJSON(w, http.StatusOK, decisionResponse{
		DecisionID: out.DecisionID, Result: result, ReasonCode: out.Reason, PolicyVersion: out.PolicyVersion,
		RevocationEpoch: out.RevocationEpoch, RequestID: *request.RequestID,
		ExpiresAt:        h.now().Add(decisionTTL).UTC().Format(time.RFC3339),
		CredentialHandle: out.CredentialHandle(),
	})
	h.record(r, PathDecision, caller, http.StatusOK, result, in, out, err)
}

func readDecisionRequest(w http.ResponseWriter, r *http.Request) (*decisionRequest, error) {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxDecisionRequestBytes))
	decoder.DisallowUnknownFields()
	var request decisionRequest
	if err := decoder.Decode(&request); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("unexpected data after the request document")
	}
	if !request.complete() {
		return nil, errors.New("required field missing")
	}
	return &request, nil
}

// revocationRequest 对应契约里的 RevocationRequest：把一个账户置为撤销或没有撤销。两项必填用
// 指针，是为了区分"没有给"和"给了零值"；撤销时还必须写原因。
type revocationRequest struct {
	AccountID *string `json:"account_id"`
	Revoked   *bool   `json:"revoked"`
	Reason    string  `json:"reason"`
}

// revocationChange 对应契约里的 RevocationChange。出错时 Error 说明是哪一种，其余各项仍是
// 这次调用之后的实际情况。
type revocationChange struct {
	AccountID       string `json:"account_id"`
	Revoked         bool   `json:"revoked"`
	Changed         bool   `json:"changed"`
	RevocationEpoch uint64 `json:"revocation_epoch"`
	Error           string `json:"error,omitempty"`
}

// revocationState 对应契约里的 RevocationState：整张撤销表。
type revocationState struct {
	RevocationEpoch uint64           `json:"revocation_epoch"`
	RevokedAccounts []revokedAccount `json:"revoked_accounts"`
}

type revokedAccount struct {
	AccountID string `json:"account_id"`
	RevokedAt string `json:"revoked_at"`
	RevokedBy string `json:"revoked_by"`
	Reason    string `json:"reason"`
}

const (
	errorUnknownAccount        = "unknown_account"
	errorRevocationNotWritten  = "revocation_in_effect_but_not_written"
	errorRevocationsNotChanged = "revocations_not_changed"
)

// revocations 是改撤销表的接口（docs/adr/ADR-0012.md）：GET 读出整张表，POST 撤销或恢复一个账户。
// 只有撤销者的身份能调，应答里没有凭证。
func (h *Handler) revocations(w http.ResponseWriter, r *http.Request) {
	caller := workloadtls.PeerIdentity(r.TLS)
	if !h.callers.MayCall(PathRevocations, caller) {
		h.refuse(w, r, PathRevocations, caller, http.StatusUnauthorized, reasonRevokerUnauthenticated)
		return
	}
	switch r.Method {
	case http.MethodGet:
		accounts, epoch, err := h.service.RevokedAccounts(r.Context())
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, errorBody{Error: "revocations_unavailable"})
			return
		}
		state := revocationState{RevocationEpoch: epoch, RevokedAccounts: make([]revokedAccount, 0, len(accounts))}
		for _, account := range accounts {
			state.RevokedAccounts = append(state.RevokedAccounts, revokedAccount{AccountID: account.AccountID,
				RevokedAt: account.At.UTC().Format(time.RFC3339), RevokedBy: account.By, Reason: account.Reason})
		}
		writeJSON(w, http.StatusOK, state)
	case http.MethodPost:
		h.changeRevocation(w, r, caller)
	default:
		w.Header().Set("Allow", http.MethodGet+", "+http.MethodPost)
		writeJSON(w, http.StatusMethodNotAllowed, errorBody{Error: "method_not_allowed"})
	}
}

func (h *Handler) changeRevocation(w http.ResponseWriter, r *http.Request, caller string) {
	request, err := readRevocationRequest(w, r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "invalid_revocation_request"})
		h.observeClientError(r, PathRevocations, caller, http.StatusBadRequest, "invalid_revocation_request")
		return
	}
	account, action := *request.AccountID, "restore"
	var change ports.RevocationChange
	if *request.Revoked {
		action = "revoke"
		change, err = h.service.RevokeAccount(r.Context(), account, caller, request.Reason)
	} else {
		change, err = h.service.RestoreAccount(r.Context(), account)
	}
	status := http.StatusOK
	body := revocationChange{AccountID: account, Revoked: change.Revoked, Changed: change.Changed, RevocationEpoch: change.Epoch}
	switch {
	case err == nil:
	case errors.Is(err, application.ErrUnknownAccount):
		status, body.Error = http.StatusUnprocessableEntity, errorUnknownAccount
	case errors.Is(err, ports.ErrRevocationNotWritten):
		// 撤销已经生效，只是重启之后就没有了。调用方要知道，所以不是 200。
		status, body.Error = http.StatusInternalServerError, errorRevocationNotWritten
	default:
		status, body.Error = http.StatusInternalServerError, errorRevocationsNotChanged
	}
	writeJSON(w, status, body)

	// 每次改动一行：谁、哪个账户、撤销还是恢复、为什么、之后的代次。
	level := slog.LevelInfo
	attrs := []slog.Attr{
		slog.String("endpoint", PathRevocations), slog.String("caller", caller), slog.Int("status", status),
		slog.String("action", action), slog.String("account", account), slog.String("reason", request.Reason),
		slog.Bool("changed", change.Changed), slog.Bool("revoked", change.Revoked), slog.Uint64("revocation_epoch", change.Epoch),
	}
	if err != nil {
		level = slog.LevelError
		attrs = append(attrs, slog.String("error", err.Error()))
	}
	h.log.LogAttrs(r.Context(), level, "egress revocation", attrs...)
	h.observeMutation(r, PathRevocations, caller, account, "", action, request.Reason, body.Error, status, change.Epoch, err)
}

func readRevocationRequest(w http.ResponseWriter, r *http.Request) (*revocationRequest, error) {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRevocationRequestBytes))
	decoder.DisallowUnknownFields()
	var request revocationRequest
	if err := decoder.Decode(&request); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("unexpected data after the request document")
	}
	switch {
	case request.AccountID == nil || request.Revoked == nil:
		return nil, errors.New("required field missing")
	case *request.AccountID == "" || !plainText(*request.AccountID, maxAccountIDBytes):
		return nil, errors.New("account_id is empty, too long or not plain text")
	case !plainText(request.Reason, maxReasonBytes):
		return nil, errors.New("reason is too long or not plain text")
	case *request.Revoked && strings.TrimSpace(request.Reason) == "":
		return nil, errors.New("a revocation needs a reason")
	}
	return &request, nil
}

// plainText 报告 s 是不是一段不超过 limit 字节、没有控制字符的 UTF-8 文本。
func plainText(s string, limit int) bool {
	return len(s) <= limit && utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl)
}

// refuse 回答没有进入判定的请求：调用方身份不对，或可信上下文有歧义。
func (h *Handler) refuse(w http.ResponseWriter, r *http.Request, endpoint, caller string, status int, reason string) {
	epoch := h.service.RevocationEpoch(r.Context())
	writeJSON(w, status, denialBody{Result: resultDeny, ReasonCode: reason,
		PolicyVersion: h.service.PolicyVersion(), RevocationEpoch: epoch})
	h.log.LogAttrs(r.Context(), slog.LevelWarn, "egress authorization refused",
		slog.String("endpoint", endpoint), slog.String("caller", caller), slog.Int("status", status),
		slog.String("result", resultDeny), slog.String("reason", reason))
	h.observeRefusal(r, endpoint, caller, status, reason, epoch)
}

// record 为每次判定写一行日志。ExtAuthZ 请求带着 traceparent 时，这一行记上那个值。
// 没有这个头就不写这个字段，也不另造一个。这一行不写 Authorization，也不写凭证。
func (h *Handler) record(r *http.Request, endpoint, caller string, status int, result string, in application.Input, out application.Outcome, err error) {
	level := slog.LevelInfo
	attrs := []slog.Attr{
		slog.String("endpoint", endpoint), slog.String("caller", caller), slog.Int("status", status),
		slog.String("result", result), slog.String("reason", out.Reason), slog.String("decision_id", out.DecisionID),
		slog.String("route_id", in.RouteID), slog.String("provider_id", in.ProviderID),
		slog.String("operation_id", in.OperationID), slog.String("environment", in.Environment),
		slog.String("tenant", in.Tenant), slog.String("subject", in.Subject), slog.String("account", out.Account),
		slog.String("policy_version", out.PolicyVersion), slog.Uint64("revocation_epoch", out.RevocationEpoch),
	}
	if endpoint == PathExtAuthz {
		if value, ok := incomingTraceparent(r.Header); ok {
			attrs = append(attrs, slog.String("traceparent", value))
		}
	}
	if err != nil {
		level = slog.LevelError
		attrs = append(attrs, slog.String("error", err.Error()))
	}
	h.log.LogAttrs(r.Context(), level, "egress authorization", attrs...)
	h.observeDecision(r, endpoint, caller, status, result, in, out, err)
}

// incomingTraceparent 取调用方送来的那一个 traceparent。没有这个头，或值是空的，就不算有。
// 不生成新的 trace id。有多份时取第一份非空的值，不把它们拼成一个新的。
func incomingTraceparent(header http.Header) (string, bool) {
	for _, value := range header.Values("Traceparent") {
		if value == "" || len(value) > 128 || strings.ContainsAny(value, "\r\n") {
			continue
		}
		return value, true
	}
	return "", false
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	encoded, err := json.Marshal(body)
	if err != nil {
		// 这里的正文都是本包定义的结构，编码不会失败；万一失败也不能把半截响应当作放行。
		w.Header().Del("Authorization")
		http.Error(w, `{"error":"internal"}`, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(encoded)))
	w.WriteHeader(status)
	_, _ = w.Write(encoded)
}
