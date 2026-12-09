package httpapi

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"go.idp.xyz/idp-gateway/internal/opsconsole/application"
)

// callerNames 是 GET /v1/callers/names：名单的状态、生成时间、条数与全部条目。查看者以上都读得到。
// 读不成时 status 是 stale（沿用上一份，loaded_at 是那一份读成的时间）或 unreadable（没有上一份），error 说原因，不带路径。
func (h *handler) callerNames(w http.ResponseWriter, _ *http.Request, _ application.Principal) {
	list := h.Service.CallerNames()
	body := map[string]any{"status": list.Status, "count": len(list.Callers), "callers": list.Callers,
		"generated_at": nil, "loaded_at": nil}
	if !list.GeneratedAt.IsZero() {
		body["generated_at"] = list.GeneratedAt.UTC().Format(time.RFC3339)
	}
	if !list.LoadedAt.IsZero() {
		body["loaded_at"] = list.LoadedAt.UTC().Format(time.RFC3339)
	}
	if list.Error != "" {
		body["error"] = list.Error
		body["error_at"] = list.ErrorAt.UTC().Format(time.RFC3339)
	}
	writeJSON(w, http.StatusOK, body)
}

// limitsUsage 是 GET /v1/limits/usage?pool=&per_rule=：入口池限流服务的用量原样转出（连不上是 502 downstream_unreachable，
// 与别的限流读口一样）。出站池没有限流服务：404 no_limiter。
func (h *handler) limitsUsage(w http.ResponseWriter, r *http.Request, _ application.Principal) {
	q := r.URL.Query()
	perRule := 0
	if raw := q.Get("per_rule"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > application.MaxUsagePerRule {
			h.fail(w, badRequest("per_rule"))
			return
		}
		perRule = n
	}
	surfaced, err := h.Service.ReadLimiterUsage(r.Context(), q.Get("pool"), perRule)
	if errors.Is(err, application.ErrNoLimiter) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no_limiter", "detail": "this pool has no limiter"})
		return
	}
	if err != nil {
		h.fail(w, err)
		return
	}
	writeRaw(w, surfaced.Status, surfaced.Body)
}
