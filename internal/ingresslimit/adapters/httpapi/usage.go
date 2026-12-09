package httpapi

import (
	"net/http"
	"strconv"
	"time"

	"go.idp.xyz/idp-gateway/internal/ingresslimit/domain"
)

// PathAdminUsage 是用量读口：每条规则最接近上限的桶。只读；写方法 405。
const PathAdminUsage = "/v1/ops/limits/usage"

// readUsage 答 GET /v1/ops/limits/usage?per_rule=N（缺省 10，最多 50）。读它不改任何桶。
func (a *Admin) readUsage(w http.ResponseWriter, r *http.Request) {
	perRule := domain.DefaultUsagePerRule
	if raw := r.URL.Query().Get("per_rule"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, adminError{Error: "invalid_request", Detail: "per_rule is not a number"})
			return
		}
		perRule = n
	}
	view, err := a.service.Usage(perRule)
	if err != nil {
		status, body := errorStatus(err)
		writeJSON(w, status, body)
		return
	}
	rules := make([]map[string]any, len(view.Rules))
	for i, rule := range view.Rules {
		nearest := make([]map[string]any, len(rule.Nearest))
		for j, bucket := range rule.Nearest {
			nearest[j] = map[string]any{"key": bucket.Key, "remaining": bucket.Remaining, "capacity": bucket.Capacity,
				"seconds_to_full": bucket.SecondsToFull}
		}
		item := map[string]any{"rule_id": rule.RuleID, "key_dimensions": rule.KeyDimensions, "max_requests": rule.MaxRequests,
			"window_seconds": rule.WindowSeconds, "buckets": rule.Buckets, "nearest": nearest}
		if rule.Burst > 0 {
			item["burst"] = rule.Burst
		}
		rules[i] = item
	}
	writeJSON(w, http.StatusOK, map[string]any{"version": view.Version, "read_at": time.Now().UTC().Format(time.RFC3339Nano), "rules": rules})
}
