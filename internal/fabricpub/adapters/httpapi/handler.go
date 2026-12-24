// Package httpapi 实现 Fabric 的发布路径：出站池的单条意图，入口池的整套路由（ADR-0039）。
// 入口池另给一份只读的目标摘录（ADR-0043）。契约是 contracts/fabric/route-publication-intent.openapi.yaml。
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode"

	"go.idp.xyz/idp-gateway/internal/fabricpub/application"
	"go.idp.xyz/idp-gateway/internal/fabricpub/domain"
	"go.idp.xyz/idp-gateway/internal/platform/workloadtls"
)

const (
	// PathSubmit 是 POST 收下一条发布意图的路径。
	PathSubmit = "/v1/route-intents"
	// PathStatus 是 GET 查询一条意图的路径，写在这里好跟契约对照。
	PathStatus = "/v1/route-intents/{intent_id}/status"
	// PathRouteSet 是 POST 发布一个后端整套路由的路径（只有入口池有）。
	PathRouteSet = "/v1/route-sets/{backend_key}"
	// PathRouteSetStatus 是 GET 查一个后端状态的路径。
	PathRouteSetStatus = "/v1/route-sets/{backend_key}/status"
	// PathIngressTarget 是 GET 读入口目标摘录的路径（只有入口池有）。
	PathIngressTarget = "/v1/ingress-target"

	maxBody = 1 << 20
)

// API 是处理器要的应用服务。*application.Service 满足它。
type API interface {
	Submit(ctx context.Context, rawBody []byte) (application.SubmitResult, error)
	Status(ctx context.Context, intentID string) (application.StatusView, bool, error)
	// Ingress 报告这是不是入口池：整套路径和摘录只有入口池有，出站池上是 404。
	Ingress() bool
	SubmitRouteSet(ctx context.Context, backendKey string, rawBody []byte) (application.RouteSetResult, error)
	RouteSetStatus(ctx context.Context, backendKey string) (application.RouteSetView, bool, error)
	IngressTarget(ctx context.Context) (application.IngressTargetView, bool, error)
}

type handler struct {
	api      API
	identity string
}

// acceptedBody 是 202 的正文。三个键都写上。
type acceptedBody struct {
	IntentID   string `json:"intent_id"`
	ReleaseRef string `json:"release_ref"`
	State      string `json:"state"`
}

// statusBody 是 200 的正文。五个键都写上，还没有的摘要是空串。
type statusBody struct {
	IntentID       string `json:"intent_id"`
	ReleaseRef     string `json:"release_ref"`
	DesiredDigest  string `json:"desired_digest"`
	ObservedDigest string `json:"observed_digest"`
	State          string `json:"state"`
}

// setAcceptedBody 是整套发布的 202。
type setAcceptedBody struct {
	BackendKey string `json:"backend_key"`
	ReleaseRef string `json:"release_ref"`
	State      string `json:"state"`
}

type servingBody struct {
	Source     string `json:"source"`
	ReleaseRef string `json:"release_ref"`
	TargetID   string `json:"target_id"`
	RouteCount int    `json:"route_count"`
}

type latestBody struct {
	IdempotencyKey string `json:"idempotency_key"`
	ReleaseRef     string `json:"release_ref"`
	TargetID       string `json:"target_id"`
	State          string `json:"state"`
	DesiredDigest  string `json:"desired_digest"`
	ObservedDigest string `json:"observed_digest"`
	ReceivedAt     string `json:"received_at"`
}

// setStatusBody 是整套状态的 200；从没发布过时 latest 是 null。
type setStatusBody struct {
	BackendKey string      `json:"backend_key"`
	Generation int         `json:"generation"`
	Serving    servingBody `json:"serving"`
	Latest     *latestBody `json:"latest"`
}

// ingressTargetBody 是摘录的 200。
type ingressTargetBody struct {
	Generation int                  `json:"generation"`
	Target     domain.IngressTarget `json:"target"`
}

// setRefusedBody 是整套发布的 422。
type setRefusedBody struct {
	Error        string           `json:"error"`
	Reason       string           `json:"reason"`
	Problems     []domain.Problem `json:"problems"`
	ProblemCount int              `json:"problem_count"`
}

type errorBody struct {
	Error  string `json:"error"`
	Reason string `json:"reason,omitempty"`
}

// NewHandler 构造只接受 fabricIdentity 这一个客户端身份的处理器。
func NewHandler(api API, fabricIdentity string) (http.Handler, error) {
	if api == nil || fabricIdentity == "" {
		return nil, errors.New("fabric http: an API and the fabric identity are required")
	}
	return &handler{api: api, identity: fabricIdentity}, nil
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if len(r.Header.Values("Host")) > 1 {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "bad_request"})
		return
	}
	if workloadtls.PeerIdentity(r.TLS) != h.identity {
		writeJSON(w, http.StatusUnauthorized, errorBody{Error: "unauthorized"})
		return
	}
	if r.URL.Path == PathSubmit {
		h.accept(w, r)
		return
	}
	if id, ok := segment(r.URL.Path, "/v1/route-intents/", "/status"); ok {
		h.status(w, r, id)
		return
	}
	if h.api.Ingress() {
		if r.URL.Path == PathIngressTarget {
			h.ingressTarget(w, r)
			return
		}
		if key, ok := segment(r.URL.Path, "/v1/route-sets/", "/status"); ok {
			h.setStatus(w, r, key)
			return
		}
		if key, ok := segment(r.URL.Path, "/v1/route-sets/", ""); ok {
			h.acceptSet(w, r, key)
			return
		}
	}
	writeJSON(w, http.StatusNotFound, errorBody{Error: "not_found"})
}

// readBody 读 POST 的正文；读不了时 reason 说为什么。方法不对时自己答了 405，ok 为假。
func readBody(w http.ResponseWriter, r *http.Request) (body []byte, reason string, ok bool) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeJSON(w, http.StatusMethodNotAllowed, errorBody{Error: "method_not_allowed"})
		return nil, "", false
	}
	if r.ContentLength > maxBody {
		return nil, "body_too_large", true
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil {
		return nil, "body_unreadable", true
	}
	if len(body) > maxBody {
		return nil, "body_too_large", true
	}
	return body, "", true
}

func (h *handler) accept(w http.ResponseWriter, r *http.Request) {
	body, reason, ok := readBody(w, r)
	if !ok {
		return
	}
	if reason != "" {
		writeJSON(w, http.StatusUnprocessableEntity, errorBody{Error: "invalid", Reason: reason})
		return
	}
	result, err := h.api.Submit(r.Context(), body)
	if err != nil {
		writeCallError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, acceptedBody{IntentID: result.IntentID, ReleaseRef: result.ReleaseRef, State: string(result.State)})
}

func (h *handler) acceptSet(w http.ResponseWriter, r *http.Request, backendKey string) {
	body, reason, ok := readBody(w, r)
	if !ok {
		return
	}
	if reason != "" {
		// 整套的 422 只有一种形状；正文读不成或超限就是不合格式。
		writeJSON(w, http.StatusUnprocessableEntity, setRefusedBody{Error: "invalid", Reason: "schema",
			Problems: []domain.Problem{{Reason: "schema"}}, ProblemCount: 1})
		return
	}
	result, err := h.api.SubmitRouteSet(r.Context(), backendKey, body)
	if err != nil {
		var call *application.CallError
		if errors.As(err, &call) && call.Status == http.StatusUnprocessableEntity {
			writeJSON(w, http.StatusUnprocessableEntity, setRefusedBody{Error: "invalid", Reason: safeReason(call.Reason),
				Problems: call.Problems, ProblemCount: call.ProblemCount})
			return
		}
		writeCallError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, setAcceptedBody{BackendKey: result.BackendKey, ReleaseRef: result.ReleaseRef, State: string(result.State)})
}

func (h *handler) setStatus(w http.ResponseWriter, r *http.Request, backendKey string) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeJSON(w, http.StatusMethodNotAllowed, errorBody{Error: "method_not_allowed"})
		return
	}
	view, found, err := h.api.RouteSetStatus(r.Context(), backendKey)
	if err != nil {
		writeCallError(w, err)
		return
	}
	if !found {
		writeJSON(w, http.StatusNotFound, errorBody{Error: "not_found"})
		return
	}
	body := setStatusBody{BackendKey: view.BackendKey, Generation: view.Generation, Serving: servingBody{
		Source: view.Serving.Source, ReleaseRef: view.Serving.ReleaseRef, TargetID: view.Serving.TargetID, RouteCount: view.Serving.RouteCount}}
	if l := view.Latest; l != nil {
		body.Latest = &latestBody{IdempotencyKey: l.IdempotencyKey, ReleaseRef: l.ReleaseRef, TargetID: l.TargetID, State: string(l.State),
			DesiredDigest: l.DesiredDigest, ObservedDigest: l.ObservedDigest, ReceivedAt: l.ReceivedAt.UTC().Format(time.RFC3339)}
	}
	writeJSON(w, http.StatusOK, body)
}

func (h *handler) ingressTarget(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeJSON(w, http.StatusMethodNotAllowed, errorBody{Error: "method_not_allowed"})
		return
	}
	view, found, err := h.api.IngressTarget(r.Context())
	if err != nil {
		writeCallError(w, err)
		return
	}
	if !found {
		writeJSON(w, http.StatusNotFound, errorBody{Error: "not_found"})
		return
	}
	writeJSON(w, http.StatusOK, ingressTargetBody{Generation: view.Generation, Target: view.Target})
}

func (h *handler) status(w http.ResponseWriter, r *http.Request, intentID string) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeJSON(w, http.StatusMethodNotAllowed, errorBody{Error: "method_not_allowed"})
		return
	}
	view, found, err := h.api.Status(r.Context(), intentID)
	if err != nil {
		writeCallError(w, err)
		return
	}
	if !found {
		writeJSON(w, http.StatusNotFound, errorBody{Error: "not_found"})
		return
	}
	writeJSON(w, http.StatusOK, statusBody{
		IntentID: view.IntentID, ReleaseRef: view.ReleaseRef, DesiredDigest: view.DesiredDigest,
		ObservedDigest: view.ObservedDigest, State: string(view.State),
	})
}

func segment(path, prefix, suffix string) (string, bool) {
	rest, ok := strings.CutPrefix(path, prefix)
	if !ok {
		return "", false
	}
	id, ok := strings.CutSuffix(rest, suffix)
	if !ok || id == "" || strings.Contains(id, "/") {
		return "", false
	}
	return id, true
}

func writeCallError(w http.ResponseWriter, err error) {
	var call *application.CallError
	if errors.As(err, &call) {
		switch call.Status {
		case http.StatusConflict:
			writeJSON(w, http.StatusConflict, errorBody{Error: "conflict", Reason: safeReason(call.Reason)})
		case http.StatusUnprocessableEntity:
			writeJSON(w, http.StatusUnprocessableEntity, errorBody{Error: "invalid", Reason: safeReason(call.Reason)})
		default:
			writeJSON(w, http.StatusServiceUnavailable, errorBody{Error: "unavailable"})
		}
		return
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		writeJSON(w, http.StatusServiceUnavailable, errorBody{Error: "unavailable"})
		return
	}
	writeJSON(w, http.StatusInternalServerError, errorBody{Error: "unavailable"})
}

func safeReason(reason string) string {
	reason = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, reason)
	if len(reason) > 180 {
		reason = reason[:180]
	}
	return reason
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	encoded, err := json.Marshal(body)
	if err != nil {
		http.Error(w, `{"error":"unavailable"}`, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(encoded)
}
