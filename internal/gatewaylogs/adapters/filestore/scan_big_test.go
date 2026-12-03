package filestore

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/gatewaylogs/domain"
)

// 一天的百万行扫描耗时（ADR-0031 工作包 3 要留一个数）。平时不跑：
//
//	GATEWAY_LOGD_SCAN_LINES=1000000 go test ./internal/gatewaylogs/adapters/filestore -run TestScanOneDayOfLines -v
//
// 一行一半是网关行、一半是限流行，主体 500 个、一小部分是 429；查询是"某个主体的 429"。
func TestScanOneDayOfLines(t *testing.T) {
	raw := os.Getenv("GATEWAY_LOGD_SCAN_LINES")
	if raw == "" {
		t.Skip("GATEWAY_LOGD_SCAN_LINES 没设")
	}
	lines, err := strconv.Atoi(raw)
	if err != nil || lines < 1 {
		t.Fatal(raw)
	}
	dir := t.TempDir()
	at := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	path := DayFile(dir, "ingress", at)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w := bufio.NewWriterSize(file, 1<<20)
	for i := 0; i < lines; i++ {
		ts := at.Add(time.Duration(i) * 86 * time.Millisecond)
		subject := fmt.Sprintf("caller-%03d.ingress.example", i%500)
		id := fmt.Sprintf("dec-%012x", i/2)
		status := 200
		if i%97 == 0 {
			status = 429
		}
		e := domain.Entry{Ts: ts.Format(time.RFC3339Nano), Pool: "ingress", Subject: subject, Tenant: "tenant-a.example", DecisionID: id, Status: status}
		if i%2 == 0 {
			e.Source, e.Event, e.Route, e.Endpoint, e.Method, e.Path, e.DurationMS, e.LimitDecisionID, e.Listener =
				domain.SourceGateway, domain.EventRequest, "default/bridged-items-get", "backend-bridge.idp.test:9443", "GET", "/v1/items", 4, id, "ingress-test"
		} else {
			e.Source, e.Event, e.Result, e.Reason, e.Backend = domain.SourceLimiter, domain.EventLimit, "ALLOW", "WITHIN_LIMITS", "bridged"
			e.Route = "bridged-items"
		}
		line, _ := jsonLine(e)
		_, _ = w.Write(line)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	file.Close()
	info, _ := os.Stat(path)

	for _, tc := range []struct {
		name string
		q    Query
	}{
		{"某主体的 429（预筛后命中很少）", Query{Subject: "caller-042.ingress.example", Status: 429}},
		{"某主体（命中 0.2%）", Query{Subject: "caller-042.ingress.example"}},
		{"没有预筛条件的时间范围（每行都解码）", Query{Since: at.Add(time.Hour), Until: at.Add(time.Hour + time.Minute)}},
		{"某判定编号", Query{DecisionID: "dec-0000000abcde"}},
	} {
		q := tc.q
		q.Pool, q.Now, q.Limit = "ingress", at.Add(time.Hour), 200
		start := time.Now()
		res, err := Scan(context.Background(), dir, q)
		elapsed := time.Since(start)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%d 行、%d MB：%s：%v，读 %d 行，命中 %d，返回 %d", lines, info.Size()>>20, tc.name, elapsed.Round(time.Millisecond), res.LinesRead, res.Matched, len(res.Entries))
	}
}
