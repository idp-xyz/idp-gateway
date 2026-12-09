package httpapi

import (
	"context"
	"errors"
	"net/http"
	"time"

	"go.idp.xyz/idp-gateway/internal/fabricpub/application"
	"go.idp.xyz/idp-gateway/internal/platform/workloadtls"
)

// PathOpsStatus 是运维控制台读 Fabric 发布状态的路径（docs/adr/ADR-0032.md 决策 10）。
// 它挂在另一个监听上（gateway-fabric --ops-listen），不在 Fabric 的两个路径那个监听上：
// 那个监听的客户端 CA 只签 Fabric 的工作负载，不放宽。
const PathOpsStatus = "/v1/ops/fabric-status"

// OpsAPI 是运维口要的应用服务。*application.Service 满足它。
type OpsAPI interface {
	OpsStatus(ctx context.Context) (application.OpsStatusView, error)
}

type opsHandler struct {
	api      OpsAPI
	identity string
}

// NewOpsHandler 构造运维口的处理器：只有 PathOpsStatus 一个只读路径，只认 identity 这一个客户端身份；
// Fabric 的两个路径在这里是 404，Fabric 的身份在这里也是 401。
func NewOpsHandler(api OpsAPI, identity string) (http.Handler, error) {
	if api == nil || identity == "" {
		return nil, errors.New("fabric ops http: an API and the operator identity are required")
	}
	return &opsHandler{api: api, identity: identity}, nil
}

// opsIntentBody 是最近一次收到的发布意图。
type opsIntentBody struct {
	IntentID       string `json:"intent_id"`
	ReleaseRef     string `json:"release_ref"`
	State          string `json:"state"`
	Terminal       bool   `json:"terminal"`
	ReceivedAt     string `json:"received_at"`
	DesiredDigest  string `json:"desired_digest"`
	ObservedDigest string `json:"observed_digest"`
}

type opsActiveBody struct {
	IntentID    string `json:"intent_id"`
	OperationID string `json:"operation_id"`
	Method      string `json:"method"`
	LogicalPath string `json:"logical_path"`
}

// opsStatusBody 是 200 的正文。Received 为假（没有收到过任何意图）时 LastIntent 为 null。
type opsStatusBody struct {
	TargetID string `json:"target_id"`
	Pool     string `json:"pool"`
	Received bool   `json:"received"`
	// LastIntent 是状态目录里最近一次收到的发布意图；没有收到过时为 null。
	LastIntent *opsIntentBody `json:"last_intent"`
	// ActiveIntents 是现在记着的目标：已经并进有效集的意图。
	ActiveIntents []opsActiveBody `json:"active_intents"`
}

func (h *opsHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != PathOpsStatus {
		writeJSON(w, http.StatusNotFound, errorBody{Error: "not_found"})
		return
	}
	if workloadtls.PeerIdentity(r.TLS) != h.identity {
		writeJSON(w, http.StatusUnauthorized, errorBody{Error: "unauthorized"})
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeJSON(w, http.StatusMethodNotAllowed, errorBody{Error: "method_not_allowed"})
		return
	}
	view, err := h.api.OpsStatus(r.Context())
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody{Error: "unavailable"})
		return
	}
	body := opsStatusBody{TargetID: view.TargetID, Pool: view.Pool, Received: view.Last != nil, ActiveIntents: []opsActiveBody{}}
	if view.Last != nil {
		body.LastIntent = &opsIntentBody{
			IntentID: view.Last.IntentID, ReleaseRef: view.Last.ReleaseRef, State: string(view.Last.State), Terminal: view.Last.Terminal,
			ReceivedAt:    view.Last.ReceivedAt.UTC().Format(time.RFC3339),
			DesiredDigest: view.Last.DesiredDigest, ObservedDigest: view.Last.ObservedDigest,
		}
	}
	for _, item := range view.Active {
		body.ActiveIntents = append(body.ActiveIntents, opsActiveBody{IntentID: item.IntentID, OperationID: item.OperationID, Method: item.Method, LogicalPath: item.LogicalPath})
	}
	writeJSON(w, http.StatusOK, body)
}
