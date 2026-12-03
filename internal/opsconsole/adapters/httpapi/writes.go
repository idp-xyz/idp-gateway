package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"go.idp.xyz/idp-gateway/internal/opsconsole/application"
	"go.idp.xyz/idp-gateway/internal/opsconsole/ports"
)

// 写请求的共同形状：poolName 可省（只有一个同类池时），reason 必填，by 不由调用方给——
// 传给限流服务的 by 永远是令牌里的 sub。

func shortID(id string) bool {
	return id != "" && len(id) <= maxIDBytes && !strings.ContainsAny(id, "\r\n")
}

func (h *handler) mutate(w http.ResponseWriter, r *http.Request, p application.Principal, c application.Change, call func(context.Context) (ports.Reply, error)) {
	result, err := h.Service.Mutate(r.Context(), p, c, call)
	if err != nil {
		h.fail(w, err)
		return
	}
	if result.AuditFailed && result.Status == http.StatusOK {
		// 下游已经改了，审计没写成：不是一次干净的成功，操作员要知道去查下游的改动记录。
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "change_in_effect_console_audit_not_written", "downstream": json.RawMessage(result.Body)})
		return
	}
	writeRaw(w, result.Status, result.Body)
}

func (h *handler) addBlock(w http.ResponseWriter, r *http.Request, p application.Principal) {
	var body struct {
		Pool      string `json:"pool"`
		Kind      string `json:"kind"`
		Value     string `json:"value"`
		Backend   string `json:"backend"`
		ExpiresAt string `json:"expires_at"`
		Reason    string `json:"reason"`
	}
	if !decodeBody(w, r, &body) {
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}
	pool, err := h.Service.IngressPool(body.Pool)
	if err != nil {
		h.fail(w, err)
		return
	}
	target := body.Kind + ":" + body.Value
	if body.Backend != "" {
		target += "@" + body.Backend
	}
	payload, _ := json.Marshal(map[string]string{"kind": body.Kind, "value": body.Value, "backend": body.Backend,
		"expires_at": body.ExpiresAt, "reason": body.Reason, "by": p.Sub})
	h.mutate(w, r, p, application.Change{Operation: "block.add", Pool: pool.Name, Target: target, Reason: body.Reason},
		func(ctx context.Context) (ports.Reply, error) {
			return h.Service.Limiter.Call(ctx, pool.Name, http.MethodPost, limiterBlocks, payload)
		})
}

func (h *handler) removeBlock(w http.ResponseWriter, r *http.Request, p application.Principal) {
	var body struct {
		Pool   string `json:"pool"`
		ID     string `json:"id"`
		Reason string `json:"reason"`
	}
	if !decodeBody(w, r, &body) || !shortID(body.ID) {
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}
	pool, err := h.Service.IngressPool(body.Pool)
	if err != nil {
		h.fail(w, err)
		return
	}
	payload, _ := json.Marshal(map[string]string{"id": body.ID, "reason": body.Reason, "by": p.Sub})
	h.mutate(w, r, p, application.Change{Operation: "block.remove", Pool: pool.Name, Target: body.ID, Reason: body.Reason},
		func(ctx context.Context) (ports.Reply, error) {
			return h.Service.Limiter.Call(ctx, pool.Name, http.MethodPost, limiterBlockRm, payload)
		})
}

func (h *handler) upsertRule(w http.ResponseWriter, r *http.Request, p application.Principal) {
	var body struct {
		Pool            string          `json:"pool"`
		Rule            json.RawMessage `json:"rule"`
		ExpectedVersion string          `json:"expected_version"`
		Reason          string          `json:"reason"`
	}
	if !decodeBody(w, r, &body) || len(body.Rule) == 0 {
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}
	pool, err := h.Service.IngressPool(body.Pool)
	if err != nil {
		h.fail(w, err)
		return
	}
	var id struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(body.Rule, &id)
	payload, _ := json.Marshal(map[string]any{"rule": body.Rule, "expected_version": body.ExpectedVersion, "reason": body.Reason, "by": p.Sub})
	h.mutate(w, r, p, application.Change{Operation: "limits.upsert_rule", Pool: pool.Name, Target: id.ID, Reason: body.Reason},
		func(ctx context.Context) (ports.Reply, error) {
			return h.Service.Limiter.Call(ctx, pool.Name, http.MethodPost, limiterUpsertRule, payload)
		})
}

func (h *handler) removeRule(w http.ResponseWriter, r *http.Request, p application.Principal) {
	var body struct {
		Pool            string `json:"pool"`
		ID              string `json:"id"`
		ExpectedVersion string `json:"expected_version"`
		Reason          string `json:"reason"`
	}
	if !decodeBody(w, r, &body) || !shortID(body.ID) {
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}
	pool, err := h.Service.IngressPool(body.Pool)
	if err != nil {
		h.fail(w, err)
		return
	}
	payload, _ := json.Marshal(map[string]string{"id": body.ID, "expected_version": body.ExpectedVersion, "reason": body.Reason, "by": p.Sub})
	h.mutate(w, r, p, application.Change{Operation: "limits.remove_rule", Pool: pool.Name, Target: body.ID, Reason: body.Reason},
		func(ctx context.Context) (ports.Reply, error) {
			return h.Service.Limiter.Call(ctx, pool.Name, http.MethodPost, limiterRemoveRule, payload)
		})
}

func (h *handler) revoke(w http.ResponseWriter, r *http.Request, p application.Principal) {
	var body struct {
		Pool      string `json:"pool"`
		AccountID string `json:"account_id"`
		Revoked   *bool  `json:"revoked"`
		Reason    string `json:"reason"`
	}
	if !decodeBody(w, r, &body) || body.Revoked == nil || !shortID(body.AccountID) {
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}
	pool, err := h.Service.EgressPool(body.Pool)
	if err != nil {
		h.fail(w, err)
		return
	}
	op := "account.restore"
	call := func(ctx context.Context) (ports.Reply, error) {
		return h.Service.Revoker.Restore(ctx, pool.Name, body.AccountID)
	}
	if *body.Revoked {
		op = "account.revoke"
		call = func(ctx context.Context) (ports.Reply, error) {
			return h.Service.Revoker.Revoke(ctx, pool.Name, body.AccountID, body.Reason)
		}
	}
	h.mutate(w, r, p, application.Change{Operation: op, Pool: pool.Name, Target: body.AccountID, Reason: body.Reason}, call)
}

func (h *handler) ban(w http.ResponseWriter, r *http.Request, p application.Principal) {
	var body struct {
		Pool        string `json:"pool"`
		OperationID string `json:"operation_id"`
		Banned      *bool  `json:"banned"`
		Reason      string `json:"reason"`
	}
	if !decodeBody(w, r, &body) || body.Banned == nil || !shortID(body.OperationID) {
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}
	pool, err := h.Service.EgressPool(body.Pool)
	if err != nil {
		h.fail(w, err)
		return
	}
	op := "operation.unban"
	call := func(ctx context.Context) (ports.Reply, error) {
		return h.Service.Revoker.Unban(ctx, pool.Name, body.OperationID)
	}
	if *body.Banned {
		op = "operation.ban"
		call = func(ctx context.Context) (ports.Reply, error) {
			return h.Service.Revoker.Ban(ctx, pool.Name, body.OperationID, body.Reason)
		}
	}
	h.mutate(w, r, p, application.Change{Operation: op, Pool: pool.Name, Target: body.OperationID, Reason: body.Reason}, call)
}
