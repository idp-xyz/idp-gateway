package filestore

import (
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/gatewaylogs/application"
)

// 收日志的代价（ADR-0032 工作包 3 要留的第一个数）：一百万行（五十万条请求，一条两行）一口气灌进 Ingest.Handle，
// 数每秒收多少行。平时不跑：
//
//	GATEWAY_LOGD_INGEST_LINES=1000000 go test ./internal/gatewaylogs/adapters/filestore -run 'TestIngestThroughput|TestIngestWithTheTrafficEngine' -v
//
// 这个文件只用 Ingest 和 Store，不碰计数引擎：同一个文件放进改动之前的树里也能跑，比出「多做这些慢了多少」。

// syslogDatagrams 造 n 条请求（2n 行）的 syslog 数据报：入口池，网关行加限流行，5 个后端，200 个调用方，ts 从 start 起每条请求隔 step。
func syslogDatagrams(n int, start time.Time, step time.Duration) [][]byte {
	out := make([][]byte, 0, 2*n)
	for i := 0; i < n; i++ {
		at := start.Add(time.Duration(i) * step)
		id := fmt.Sprintf("dec-%012x", i)
		subject := fmt.Sprintf("caller-%03d.ingress.example", i%200)
		backend := fmt.Sprintf("backend-%d", i%5)
		status, result, reason := 200, "ALLOW", "WITHIN_LIMITS"
		if i%97 == 0 {
			status, result, reason = 429, "DENY", "RATE_LIMITED"
		}
		lim := fmt.Sprintf(`{"time":%q,"level":"INFO","msg":"ingress limit","decision_id":%q,"status":%d,"result":%q,"reason":%q,"backend":%q,"route_id":"r","subject":%q,"tenant":"tenant-a.example"}`,
			at.Format(time.RFC3339Nano), id, status, result, reason, backend, subject)
		gw := fmt.Sprintf("%s\tinfo\trequest listener=ingress-test route=default/bridged-items-get http.method=GET http.status=%d http.path=\"/v1/items\" tenant_ref=\"tenant-a.example\" subject_ref=%q limit_decision_id=%q duration=%dms",
			at.Add(4*time.Millisecond).Format(time.RFC3339Nano), status, subject, id, 1+i%40)
		out = append(out,
			[]byte("<30>1 "+at.Format(time.RFC3339)+" host ingress.gateway-limiter 1 ingress.gateway-limiter - "+lim),
			[]byte("<30>1 "+at.Format(time.RFC3339)+" host ingress.agentgateway 1 ingress.agentgateway - "+gw))
	}
	return out
}

func ingestLines(t *testing.T) int {
	raw := os.Getenv("GATEWAY_LOGD_INGEST_LINES")
	if raw == "" {
		t.Skip("GATEWAY_LOGD_INGEST_LINES 没设")
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 2 {
		t.Fatal(raw)
	}
	return n
}

func newIngest(t *testing.T, dir string) (*application.Ingest, *Store) {
	store, err := New(Options{Dir: dir, RetentionDays: 14, MaxBytes: 100 << 30, DirMode: 0o750, FileMode: 0o640})
	if err != nil {
		t.Fatal(err)
	}
	ing, err := application.NewIngest(store, []string{"ingress"}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	return ing, store
}

func TestIngestThroughput(t *testing.T) {
	lines := ingestLines(t)
	data := syslogDatagrams(lines/2, time.Now(), 10*time.Microsecond)
	for run := 1; run <= 3; run++ {
		ing, store := newIngest(t, t.TempDir())
		start := time.Now()
		for _, d := range data {
			ing.Handle(d)
		}
		elapsed := time.Since(start)
		s := ing.Stats()
		t.Logf("收日志，只有 Ingest：第 %d 次，%d 行（留下 %d）%v，每秒 %.0f 行", run, len(data), s.Kept, elapsed.Round(time.Millisecond), float64(len(data))/elapsed.Seconds())
		_ = store.Close()
	}
}
