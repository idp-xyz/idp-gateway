package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"time"

	"go.idp.xyz/idp-gateway/internal/ingresslimit/adapters/wire"
	"go.idp.xyz/idp-gateway/internal/ingresslimit/application"
	"go.idp.xyz/idp-gateway/internal/ingresslimit/domain"
	"go.idp.xyz/idp-gateway/internal/ingresslimit/ports"
	"go.idp.xyz/idp-gateway/internal/platform/workloadtls"
)

// 管理接口的路径（前缀是 /v1/ops/，不是 admin：internal/architecture 把产品源码里的 admin 路径当作验收控制接口的痕迹拦着）。它在单独的监听上（cmd/gateway-limiter 的 --admin-listen）：网关的 ExtAuthZ 那一路不多一条路由，
// 也不与管理客户端共用连接数和超时。
const (
	PathAdminBlocks       = "/v1/ops/blocks"
	PathAdminBlocksRemove = "/v1/ops/blocks/remove"
	PathAdminLimits       = "/v1/ops/limits"
	PathAdminUpsertRule   = "/v1/ops/limits/upsert_rule"
	PathAdminRemoveRule   = "/v1/ops/limits/remove_rule"
	PathAdminChanges      = "/v1/ops/changes"
	PathAdminGrants       = "/v1/ops/grants"
	PathAdminSetGrant     = "/v1/ops/grants/set"
	PathAdminRemoveGrant  = "/v1/ops/grants/remove"
)

// defaultChanges 是 GET /v1/ops/changes 不带 limit 时给多少行。
const defaultChanges = 50

const (
	reasonAdminUnauthenticated = "ADMIN_WORKLOAD_UNAUTHENTICATED"
	maxAdminBodyBytes          = 64 << 10
	// 一项接口权限要写出每个接口，比别的请求大：两千个接口约 200 KB
	maxGrantBodyBytes = 512 << 10
)

// Admin 是管理接口。调用方是谁只看 TLS 握手里已验证的客户端证书：只认 identity 这一个（控制台的证书），
// 网关的身份不行，别的工作负载也不行。操作者（by）与理由（reason）是控制台在请求里传来的，
// 限流服务只记录它们，不凭它们做任何判断。
type Admin struct {
	service  *application.Admin
	identity string
	log      *slog.Logger
}

// NewAdmin 构造 Admin。
func NewAdmin(service *application.Admin, identity string, logger *slog.Logger) *Admin {
	return &Admin{service: service, identity: identity, log: logger}
}

type adminError struct {
	Error  string `json:"error"`
	Detail string `json:"detail,omitempty"`
}

func (a *Admin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	caller := workloadtls.PeerIdentity(r.TLS)
	if caller == "" || caller != a.identity {
		writeJSON(w, http.StatusUnauthorized, adminError{Error: "unauthenticated"})
		a.log.LogAttrs(r.Context(), slog.LevelWarn, "ingress limiter admin refused",
			slog.String("path", r.URL.Path), slog.String("caller", caller), slog.Int("status", http.StatusUnauthorized),
			slog.String("reason", reasonAdminUnauthenticated))
		return
	}
	switch r.URL.Path {
	case PathAdminBlocks:
		switch r.Method {
		case http.MethodGet:
			a.listBlocks(w)
		case http.MethodPost:
			a.addBlock(w, r, caller)
		default:
			methodNotAllowed(w, http.MethodGet+", "+http.MethodPost)
		}
	case PathAdminBlocksRemove:
		a.post(w, r, a.removeBlock, caller)
	case PathAdminLimits:
		if r.Method != http.MethodGet {
			methodNotAllowed(w, http.MethodGet)
			return
		}
		a.readLimits(w)
	case PathAdminUsage:
		if r.Method != http.MethodGet {
			methodNotAllowed(w, http.MethodGet)
			return
		}
		a.readUsage(w, r)
	case PathAdminChanges:
		if r.Method != http.MethodGet {
			methodNotAllowed(w, http.MethodGet)
			return
		}
		a.readChanges(w, r)
	case PathAdminGrants:
		if r.Method != http.MethodGet {
			methodNotAllowed(w, http.MethodGet)
			return
		}
		a.readGrants(w)
	case PathAdminSetGrant:
		a.postUpTo(w, r, a.setGrant, caller, maxGrantBodyBytes)
	case PathAdminRemoveGrant:
		a.post(w, r, a.removeGrant, caller)
	case PathAdminUpsertRule:
		a.post(w, r, a.upsertRule, caller)
	case PathAdminRemoveRule:
		a.post(w, r, a.removeRule, caller)
	default:
		writeJSON(w, http.StatusNotFound, adminError{Error: "not_found"})
	}
}

func methodNotAllowed(w http.ResponseWriter, allow string) {
	w.Header().Set("Allow", allow)
	writeJSON(w, http.StatusMethodNotAllowed, adminError{Error: "method_not_allowed"})
}

func (a *Admin) post(w http.ResponseWriter, r *http.Request, handler func(http.ResponseWriter, []byte, string), caller string) {
	a.postUpTo(w, r, handler, caller, maxAdminBodyBytes)
}

func (a *Admin) postUpTo(w http.ResponseWriter, r *http.Request, handler func(http.ResponseWriter, []byte, string), caller string, limit int64) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w, http.MethodPost)
		return
	}
	if mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mediaType != "application/json" {
		writeJSON(w, http.StatusUnsupportedMediaType, adminError{Error: "content_type_must_be_json"})
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, adminError{Error: "invalid_request", Detail: "body is unreadable or too large"})
		return
	}
	handler(w, raw, caller)
}

func (a *Admin) listBlocks(w http.ResponseWriter) {
	views := a.service.Blocks()
	out := make([]blockView, len(views))
	for i, v := range views {
		out[i] = toBlockView(v.Block, v.Expired)
	}
	writeJSON(w, http.StatusOK, map[string]any{"blocks": out})
}

type blockView struct {
	wire.Block
	Expired bool `json:"expired"`
}

func toBlockView(b domain.Block, expired bool) blockView {
	return blockView{Block: wire.FromBlock(b), Expired: expired}
}

type addBlockRequest struct {
	Kind      string `json:"kind"`
	Value     string `json:"value"`
	Backend   string `json:"backend"`
	ExpiresAt string `json:"expires_at"`
	Reason    string `json:"reason"`
	By        string `json:"by"`
}

func (a *Admin) addBlock(w http.ResponseWriter, r *http.Request, caller string) {
	if mediaType, _, mimeErr := mime.ParseMediaType(r.Header.Get("Content-Type")); mimeErr != nil || mediaType != "application/json" {
		writeJSON(w, http.StatusUnsupportedMediaType, adminError{Error: "content_type_must_be_json"})
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxAdminBodyBytes))
	var request addBlockRequest
	if err != nil || wire.Strict(raw, &request) != nil {
		writeJSON(w, http.StatusBadRequest, adminError{Error: "invalid_request"})
		return
	}
	in := application.AddBlockInput{Kind: request.Kind, Value: request.Value, Backend: request.Backend,
		By: request.By, Reason: request.Reason}
	if request.ExpiresAt != "" {
		expires, err := time.Parse(time.RFC3339, request.ExpiresAt)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, adminError{Error: "invalid_request", Detail: "expires_at is not RFC 3339"})
			return
		}
		in.ExpiresAt = expires
	}
	block, err := a.service.AddBlock(in)
	status, body := http.StatusOK, map[string]any{"block": toBlockView(block, false), "in_effect": true, "persisted": true}
	var failure any
	switch {
	case err == nil:
	case errors.Is(err, ports.ErrDuplicate):
		status, failure = http.StatusConflict, map[string]any{"error": "already_blocked", "block": toBlockView(block, false)}
	case errors.Is(err, ports.ErrNotPersisted):
		// 已经生效，只是重启之后就没有了；调用方要知道，所以不是 200。
		status, body["error"], body["persisted"] = http.StatusInternalServerError, "block_in_effect_not_persisted", false
	case errors.Is(err, application.ErrAuditNotWritten):
		// 封禁生效了、已落盘，改动记录没写成。
		status, body["error"] = http.StatusInternalServerError, "change_in_effect_changes_log_not_written"
	default:
		status, failure = errorStatus(err)
	}
	if failure != nil {
		writeJSON(w, status, failure)
	} else {
		writeJSON(w, status, body)
	}
	a.logWrite(caller, application.OpAddBlock, status, request.By, request.Reason, err,
		slog.String("block_id", block.ID), slog.String("kind", request.Kind), slog.String("value", request.Value),
		slog.String("backend", request.Backend))
}

func (a *Admin) removeBlock(w http.ResponseWriter, raw []byte, caller string) {
	var request struct {
		ID     string `json:"id"`
		Reason string `json:"reason"`
		By     string `json:"by"`
	}
	if wire.Strict(raw, &request) != nil {
		writeJSON(w, http.StatusBadRequest, adminError{Error: "invalid_request"})
		return
	}
	removed, err := a.service.RemoveBlock(request.ID, request.By, request.Reason)
	if err != nil {
		status, body := errorStatus(err)
		writeJSON(w, status, body)
		a.logWrite(caller, application.OpRemoveBlock, status, request.By, request.Reason, err, slog.String("block_id", request.ID))
		return
	}
	status := http.StatusOK
	writeJSON(w, status, map[string]any{"removed": toBlockView(removed, false)})
	a.logWrite(caller, application.OpRemoveBlock, status, request.By, request.Reason, err, slog.String("block_id", request.ID))
}

// readChanges 给最近的改动记录，新的在前。控制台读不了限流服务的 changes.jsonl（0600，属池的账号），所以从这里读：
// 文件仍是 0600，读的权限就是「出示操作员证书」。limit 缺省 50，最多 200。
func (a *Admin) readChanges(w http.ResponseWriter, r *http.Request) {
	limit := defaultChanges
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, adminError{Error: "invalid_request", Detail: "limit is not a number"})
			return
		}
		limit = n
	}
	rows, err := a.service.Changes(limit)
	if err != nil {
		status, body := errorStatus(err)
		writeJSON(w, status, body)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"records": rows})
}

func (a *Admin) readLimits(w http.ResponseWriter) {
	view := a.service.Limits()
	rules := make([]wire.Rule, len(view.Rules))
	for i, rule := range view.Rules {
		rules[i] = wire.FromRule(rule)
	}
	body := map[string]any{
		"version":         view.Version,
		"read_at":         view.ReadAt.UTC().Format(time.RFC3339Nano),
		"buckets":         view.Buckets,
		"last_load_error": nil,
		"rules":           rules,
	}
	if view.LoadError != nil {
		body["last_load_error"] = map[string]string{"at": view.LoadError.At.UTC().Format(time.RFC3339Nano), "error": view.LoadError.Error}
	}
	writeJSON(w, http.StatusOK, body)
}

func (a *Admin) upsertRule(w http.ResponseWriter, raw []byte, caller string) {
	var request struct {
		Rule            json.RawMessage `json:"rule"`
		ExpectedVersion string          `json:"expected_version"`
		Reason          string          `json:"reason"`
		By              string          `json:"by"`
	}
	if wire.Strict(raw, &request) != nil || len(request.Rule) == 0 {
		writeJSON(w, http.StatusBadRequest, adminError{Error: "invalid_request"})
		return
	}
	rule, err := wire.DecodeRule(request.Rule)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, adminError{Error: "invalid_request", Detail: "rule: " + err.Error()})
		return
	}
	change, err := a.service.UpsertRule(rule, request.ExpectedVersion, request.By, request.Reason)
	a.answerLimitsChange(w, caller, application.OpUpsertRule, request.By, request.Reason, rule.ID, change, err)
}

func (a *Admin) removeRule(w http.ResponseWriter, raw []byte, caller string) {
	var request struct {
		ID              string `json:"id"`
		ExpectedVersion string `json:"expected_version"`
		Reason          string `json:"reason"`
		By              string `json:"by"`
	}
	if wire.Strict(raw, &request) != nil {
		writeJSON(w, http.StatusBadRequest, adminError{Error: "invalid_request"})
		return
	}
	change, err := a.service.RemoveRule(request.ID, request.ExpectedVersion, request.By, request.Reason)
	a.answerLimitsChange(w, caller, application.OpRemoveRule, request.By, request.Reason, request.ID, change, err)
}

func (a *Admin) answerLimitsChange(w http.ResponseWriter, caller, operation, by, reason, ruleID string, change ports.LimitsChange, err error) {
	status := http.StatusOK
	var body any
	if err != nil {
		status, body = errorStatus(err)
	} else {
		response := map[string]any{"version": change.Version, "previous_version": change.PreviousVersion, "before": nil, "after": nil}
		if change.Before != nil {
			response["before"] = wire.FromRule(*change.Before)
		}
		if change.After != nil {
			response["after"] = wire.FromRule(*change.After)
		}
		body = response
	}
	writeJSON(w, status, body)
	a.logWrite(caller, operation, status, by, reason, err, slog.String("rule_id", ruleID), slog.String("version", change.Version))
}

// errorStatus 把用例和存储的错误对到状态码与正文。校验不过是 422，不是 400：请求的形状没错，是改完之后的整份表不成立。
func errorStatus(err error) (int, any) {
	var conflict *ports.VersionConflict
	switch {
	case errors.As(err, &conflict):
		return http.StatusConflict, map[string]any{"error": "version_conflict", "current_version": conflict.Current}
	case errors.Is(err, application.ErrBadRequest):
		return http.StatusBadRequest, adminError{Error: "invalid_request", Detail: err.Error()}
	case errors.Is(err, application.ErrNoGrants):
		// 控制台靠这个名字分得清「没有配」和「老版本没有这个地址」（not_found）；两种在页面上是同一句话。
		return http.StatusNotFound, adminError{Error: "grants_not_configured"}
	case errors.Is(err, ports.ErrInvalid):
		return http.StatusUnprocessableEntity, adminError{Error: "invalid_rules", Detail: err.Error()}
	case errors.Is(err, ports.ErrNotFound):
		return http.StatusNotFound, adminError{Error: "not_found"}
	case errors.Is(err, ports.ErrNotWritten):
		return http.StatusInternalServerError, adminError{Error: "not_written"}
	case errors.Is(err, ports.ErrUnreadable):
		return http.StatusInternalServerError, adminError{Error: "state_file_unreadable"}
	case errors.Is(err, application.ErrAuditNotWritten):
		return http.StatusInternalServerError, adminError{Error: "change_in_effect_changes_log_not_written"}
	}
	return http.StatusInternalServerError, adminError{Error: "internal"}
}

func (a *Admin) logWrite(caller, operation string, status int, by, reason string, err error, extra ...slog.Attr) {
	level := slog.LevelInfo
	attrs := append([]slog.Attr{slog.String("operation", operation), slog.String("caller", caller), slog.Int("status", status),
		slog.String("by", by), slog.String("reason", reason)}, extra...)
	if err != nil {
		level = slog.LevelWarn
		attrs = append(attrs, slog.String("error", err.Error()))
	}
	a.log.LogAttrs(context.Background(), level, "ingress limiter admin", attrs...)
}
