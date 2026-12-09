package opsapi

import (
	"bytes"
	"encoding/json"
	"log"
	"strings"
	"testing"

	"go.idp.xyz/idp-gateway/internal/gatewayconfig/application"
)

// 读历史时的错误全文可能带路径：它只能出现在看守的日志里，不能出现在给控制台的应答里。
func TestAHistoryReadErrorWithAPathIsOnlyInTheLog(t *testing.T) {
	var logged bytes.Buffer
	h := &Handler{}
	h.WithRollback(nil, 0, log.New(&logged, "", 0))
	const secret = "/var/lib/idp-gateway/history/main/releases.log"
	result := application.Result{
		Outcome: application.OutcomeRefused, Code: "history_unavailable",
		Reason: "the release history could not be read, so nothing was done to the pool: open " + secret + ": permission denied",
	}
	status, body := h.describe(RollbackRequest{To: 1, ExpectCurrent: 2}, result, nil)
	raw, _ := json.Marshal(body)
	if status != 422 || body.Error != "history_unavailable" || body.PoolTouched == nil || *body.PoolTouched {
		t.Fatalf("%d %s", status, raw)
	}
	if strings.Contains(string(raw), secret) || strings.Contains(string(raw), "permission denied") || body.Detail == "" {
		t.Errorf("the reply carries the error text: %s", raw)
	}
	if !strings.Contains(logged.String(), secret) {
		t.Errorf("the log does not carry the full reason: %q", logged.String())
	}
}
