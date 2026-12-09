package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	logfiles "go.idp.xyz/idp-gateway/internal/gatewaylogs/adapters/filestore"
	logs "go.idp.xyz/idp-gateway/internal/gatewaylogs/domain"
	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
)

// 一百万行的一天，请求查询各种查法的耗时（ADR-0032 工作包 2）。平时不跑：
//
//	GATEWAY_CONSOLE_SCAN_LINES=1000000 go test ./cmd/gateway-console -run TestRequestQueryCostOfABigDay -v
//
// 一半是网关行、一半是限流行（一个请求两行），调用方 500 个；约 1% 是 429（限流），0.1% 是 502；ts 每 86 毫秒一行，
// 铺满一天。时间范围是整天，until 是这一天的最后。
func TestRequestQueryCostOfABigDay(t *testing.T) {
	raw := os.Getenv("GATEWAY_CONSOLE_SCAN_LINES")
	if raw == "" {
		t.Skip("GATEWAY_CONSOLE_SCAN_LINES 没设")
	}
	lines, err := strconv.Atoi(raw)
	if err != nil || lines < 2 {
		t.Fatal(raw)
	}
	root := t.TempDir()
	day := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	path := logfiles.DayFile(root, "ingress", day)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w := bufio.NewWriterSize(file, 1<<20)
	step := 24 * time.Hour / time.Duration(lines)
	for i := 0; i < lines; i += 2 {
		at := day.Add(time.Duration(i) * step)
		id := fmt.Sprintf("dec-%012x", i/2)
		subject := fmt.Sprintf("caller-%03d.ingress.example", (i/2)%500)
		status, result, reason := 200, "ALLOW", "WITHIN_LIMITS"
		switch {
		case (i/2)%97 == 0:
			status, result, reason = 429, "DENY", "RATE_LIMITED"
		case (i/2)%1009 == 0:
			status = 502
		}
		dec := logs.Entry{Ts: at.Format(time.RFC3339Nano), Pool: "ingress", Source: logs.SourceLimiter, Event: logs.EventLimit, DecisionID: id,
			Subject: subject, Tenant: "tenant-a.example", Backend: "bridged", Route: "bridged-items", Status: map[bool]int{true: 200, false: 429}[status != 429], Result: result, Reason: reason}
		gwl := logs.Entry{Ts: at.Add(4 * time.Millisecond).Format(time.RFC3339Nano), Pool: "ingress", Source: logs.SourceGateway, Event: logs.EventRequest, DecisionID: id,
			Subject: subject, Tenant: "tenant-a.example", Route: "default/bridged-items-get", Endpoint: "backend-bridge.idp.test:9443", Method: "GET", Path: "/v1/items", Status: status,
			DurationMS: 4, Listener: "ingress-test", LimitDecisionID: id}
		for _, e := range []logs.Entry{dec, gwl} {
			line, _ := json.Marshal(e)
			_, _ = w.Write(append(line, '\n'))
		}
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	file.Close()
	info, _ := os.Stat(path)
	pool := domain.Pool{Name: "ingress", Kind: domain.KindIngress, LogRoot: root}
	until := day.Add(24*time.Hour - time.Second)
	now := until.Add(time.Second)

	run := func(name string, cursor string, mod func(*domain.LogQuery)) domain.RequestResult {
		q := domain.LogQuery{Pool: "ingress", Since: day, Until: until, Limit: 50, Cursor: cursor}
		if mod != nil {
			mod(&q)
		}
		q, err := q.Bound(now)
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		res, err := logReader{}.Search(context.Background(), pool, q)
		elapsed := time.Since(start)
		if err != nil {
			t.Fatal(err)
		}
		if res.Next != nil {
			res.NextCursor = q.EncodeCursor(*res.Next)
		}
		t.Logf("%d 行、%d MB：%s：%v，解码 %d 行，返回 %d 行，达到读取上限=%v，有下一页=%v", lines, info.Size()>>20, name, elapsed.Round(time.Millisecond), res.ScannedLines, len(res.Requests), res.ScanLimitReached, res.NextCursor != "")
		return res
	}

	first := run("不带筛选的第一页（最新 50 条）", "", nil)
	cursor := first.NextCursor
	for page := 2; page <= 20; page++ {
		name := fmt.Sprintf("翻到第 %d 页", page)
		res := run(name, cursor, nil)
		cursor = res.NextCursor
	}
	run("class=blocked 第一页（约 1% 的请求）", "", func(q *domain.LogQuery) { q.Class = domain.ClassBlocked })
	run("class=upstream_error 第一页（约 0.1%）", "", func(q *domain.LogQuery) { q.Class = domain.ClassUpstreamError })
	run("q=一个只有 0.2% 请求有的调用方 第一页", "", func(q *domain.LogQuery) { q.Q = "caller-042.ingress" })
	run("q=没有任何请求有的串（整天扫完）", "", func(q *domain.LogQuery) { q.Q = "no-such-thing-anywhere" })
	run("class=other（没有一条，整天扫完）", "", func(q *domain.LogQuery) { q.Class = domain.ClassOther })
	run("q=没有任何请求有的串，预算 200000 行（停下并给游标）", "", func(q *domain.LogQuery) { q.Q, q.ScanLimit = "no-such-thing-anywhere", 200000 })
	run("按判定编号查", "", func(q *domain.LogQuery) { q.DecisionID = "dec-00000001e240" })
	run("按调用方查（子串预筛没有了：整行解码）", "", func(q *domain.LogQuery) { q.Subject = "caller-042.ingress.example" })
}
