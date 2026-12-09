package httpapi

import (
	"net/http"
	"time"

	"go.idp.xyz/idp-gateway/internal/opsconsole/application"
)

// DefaultRollbackTimeout 是等看守做完一次回滚最多多久：看守自己最多做 90 秒（--ops-rollback-timeout 的默认），
// 这里再多留一点，免得控制台先放弃、看守却做成了。
const DefaultRollbackTimeout = 100 * time.Second

// addPoolRollbackRoute 加 POST /v1/pools/rollback（docs/adr/ADR-0032.md 工作包 6）。没有装配 PoolRollback 时不加。
// 角色（只有操作员）、Origin、内容类型都是 ServeHTTP 在读正文之前查的，与别的写口一样。
func (h *handler) addPoolRollbackRoute() {
	if h.PoolRollback == nil {
		return
	}
	h.routes["/v1/pools/rollback"] = route{write: h.poolRollback}
}

func (h *handler) poolRollback(w http.ResponseWriter, r *http.Request, p application.Principal) {
	var body struct {
		Pool          string  `json:"pool"`
		To            *uint64 `json:"to"`
		ExpectCurrent *uint64 `json:"expect_current"`
		Reason        string  `json:"reason"`
	}
	if !decodeBody(w, r, &body) || body.To == nil || body.ExpectCurrent == nil {
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}
	// 回滚要等看守加载、换上去、回读，比服务器默认的写超时长：给这一个请求另设。
	timeout := h.RollbackTimeout
	if timeout <= 0 {
		timeout = DefaultRollbackTimeout
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(timeout + 15*time.Second))
	reply, err := h.PoolRollback.Rollback(r.Context(), p, application.RollbackRequest{
		Pool: body.Pool, To: *body.To, ExpectCurrent: *body.ExpectCurrent, Reason: body.Reason,
	})
	if err != nil {
		h.fail(w, err)
		return
	}
	if reply.AuditFailed && reply.Status == http.StatusOK {
		// 看守已经回滚了，控制台的审计行没写成：不是一次干净的成功，操作员要知道去发布历史里核对。
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "change_in_effect_console_audit_not_written", "downstream": reply.Body})
		return
	}
	writeRaw(w, reply.Status, reply.Body)
}
