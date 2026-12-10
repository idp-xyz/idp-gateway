package httpapi

import (
	"net/http"

	"go.idp.xyz/idp-gateway/internal/opsconsole/application"
)

// revealBody 是「显示完整」（ADR-0033 决策 6、8）：角色、Origin、内容类型在 ServeHTTP 里已经查过（与别的写口一样）。
// 不要理由。应答里是这一个方向的整份正文，只有审计行写成了才给。
func (h *handler) revealBody(w http.ResponseWriter, r *http.Request, p application.Principal) {
	var body struct {
		Pool  string `json:"pool"`
		Ts    string `json:"ts"`
		ReqID string `json:"req_id"`
		Side  string `json:"side"`
	}
	if !decodeBody(w, r, &body) {
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}
	if body.Pool == "" || body.Ts == "" || body.ReqID == "" {
		h.fail(w, badRequest("pool, ts and req_id are required"))
		return
	}
	out, err := h.Service.RevealBody(r.Context(), p, body.Pool, body.Ts, body.ReqID, body.Side)
	if err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
