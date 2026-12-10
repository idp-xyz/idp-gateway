package httpapi

import (
	"net/http"
	"strconv"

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

// requestBodyPart 是遮过的正文的一段（ADR-0033 工作包 4）：详情只给头一段，页面要看更多就来这里取。只有操作员；永远是遮过的。
func (h *handler) requestBodyPart(w http.ResponseWriter, r *http.Request, who application.Principal) {
	q := r.URL.Query()
	for _, name := range []string{"pool", "ts", "req_id", "side"} {
		if q.Get(name) == "" {
			h.fail(w, badRequest(name+" is required"))
			return
		}
	}
	num := func(name string) (int, bool) {
		raw := q.Get(name)
		if raw == "" {
			return 0, true
		}
		n, err := strconv.Atoi(raw)
		return n, err == nil && n >= 0 && strconv.Itoa(n) == raw
	}
	offset, ok1 := num("offset")
	limit, ok2 := num("limit")
	if !ok1 || !ok2 {
		h.fail(w, badRequest("offset and limit are non-negative integers"))
		return
	}
	out, err := h.Service.RequestBodyPart(r.Context(), who, q.Get("pool"), q.Get("ts"), q.Get("req_id"), q.Get("side"), offset, limit)
	if err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
