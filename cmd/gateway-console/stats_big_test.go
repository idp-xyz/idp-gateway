package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	logfiles "go.idp.xyz/idp-gateway/internal/gatewaylogs/adapters/filestore"
	"go.idp.xyz/idp-gateway/internal/gatewaylogs/application"
	logs "go.idp.xyz/idp-gateway/internal/gatewaylogs/domain"
	opsapp "go.idp.xyz/idp-gateway/internal/opsconsole/application"
	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
)

// 流量计数的代价（ADR-0032 工作包 3 要留的数）：七天、每天 L 行（一半网关行一半限流行）、一个池、五个后端、两百个调用方。平时不跑：
//
//	GATEWAY_CONSOLE_STATS_LINES=1000000 go test ./cmd/gateway-console -run TestTrafficCostOfBigDays -v -timeout 30m
//
// 量：从日志重建一天的计数要多久；一天的计数文件多大；控制台读 1 小时、24 小时、7 天的 /v1/stats 各要多久。
func TestTrafficCostOfBigDays(t *testing.T) {
	raw := os.Getenv("GATEWAY_CONSOLE_STATS_LINES")
	if raw == "" {
		t.Skip("GATEWAY_CONSOLE_STATS_LINES 没设")
	}
	lines, err := strconv.Atoi(raw)
	if err != nil || lines < 2 {
		t.Fatal(raw)
	}
	const days = 7
	root := t.TempDir()
	first := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	for d := 0; d < days; d++ {
		writeBigDay(t, root, first.AddDate(0, 0, d), lines)
	}
	var logBytes int64
	for d := 0; d < days; d++ {
		info, _ := os.Stat(logfiles.DayFile(root, "ingress", first.AddDate(0, 0, d)))
		logBytes += info.Size()
	}
	t.Logf("%d 天、每天 %d 行，天文件共 %d MB（每天 %d MB）", days, lines, logBytes>>20, logBytes>>20/days)

	now := first.AddDate(0, 0, days).Add(10 * time.Minute) // 最后一天也过去了、定下来了
	clock := &testClock{t: now}
	store, err := logfiles.New(logfiles.Options{Dir: root, RetentionDays: 30, MaxBytes: 100 << 30, DirMode: 0o750, FileMode: 0o640})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	eng, err := application.NewTraffic(application.TrafficConfig{Pools: []string{"ingress"}, Files: logfiles.NewFiles(store), Now: clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	// 起来时重建：没有任何计数文件，七天从日志重建
	started := time.Now()
	if err := eng.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	rebuild := time.Since(started)
	t.Logf("(b) 启动时从日志重建 %d 天的计数：%v，一天 %v（%d 行/天）", days, rebuild.Round(time.Millisecond), (rebuild / days).Round(time.Millisecond), lines)
	var statsBytes int64
	for d := 0; d < days; d++ {
		info, err := os.Stat(logfiles.StatsFile(root, "ingress", first.AddDate(0, 0, d)))
		if err != nil {
			t.Fatal(err)
		}
		statsBytes += info.Size()
	}
	oneDay, _ := os.Stat(logfiles.StatsFile(root, "ingress", first))
	sd, _ := logfiles.ReadStats(root, "ingress", "2026-12-03")
	minutes, hours, callers := 0, 0, 0
	for _, l := range sd.Lines {
		if l.Kind == logs.StatsMinute {
			minutes++
		} else {
			hours++
			callers += len(l.Callers)
		}
	}
	t.Logf("(d) 一天的计数文件 %d KB（%d 个分钟格子、%d 个小时表共 %d 个调用方）；七天 %d KB，是天文件的 %.3f%%", oneDay.Size()>>10, minutes, hours, callers, statsBytes>>10, 100*float64(statsBytes)/float64(logBytes))
	if oneDay.Size() > 0 {
		var minuteBytes, hourBytes int
		for _, l := range sd.Lines {
			b, _ := json.Marshal(l)
			if l.Kind == logs.StatsMinute {
				minuteBytes += len(b) + 1
			} else {
				hourBytes += len(b) + 1
			}
		}
		t.Logf("    其中分钟格子 %d KB（每个约 %d 字节），小时表 %d KB（每个约 %d 字节）", minuteBytes>>10, minuteBytes/minutes, hourBytes>>10, hourBytes/hours)
	}

	// 引擎在跑时每一轮的代价：时钟拨到最后一天的中午（那一天已有整天的日志，平均每分钟约 700 条请求）
	mid := first.AddDate(0, 0, days-1).Add(12*time.Hour + 30*time.Minute + 30*time.Second)
	clock.Set(mid)
	live, err := application.NewTraffic(application.TrafficConfig{Pools: []string{"ingress"}, Files: logfiles.NewFiles(store), Now: clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	s0 := time.Now()
	if err := live.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Logf("(e) 起来时对账（计数文件都在、都完整）：%v", time.Since(s0).Round(time.Millisecond))
	for i := 0; i < 3; i++ {
		s1 := time.Now()
		if err := live.Refresh(context.Background()); err != nil {
			t.Fatal(err)
		}
		t.Logf("(e) 一轮 Refresh，没有新定下来的分钟（只重算 pending：这一小时里已有的请求）：%v", time.Since(s1).Round(time.Millisecond))
	}
	for i := 0; i < 3; i++ {
		clock.Add(time.Minute)
		s2 := time.Now()
		if err := live.Refresh(context.Background()); err != nil {
			t.Fatal(err)
		}
		t.Logf("(e) 一轮 Refresh，新定下来一分钟（落盘这一分钟，再重算 pending）：%v", time.Since(s2).Round(time.Millisecond))
	}

	// 读：控制台读 1 小时、24 小时、7 天
	svc := opsapp.New(opsapp.Config{Pools: []domain.Pool{{Name: "ingress", Kind: domain.KindIngress, LogRoot: root}}, Logs: logReader{}, Stats: statsReader{}, Clock: clock})
	clock.Set(first.AddDate(0, 0, days))
	for _, r := range []struct {
		name string
		span time.Duration
	}{{"1 小时", time.Hour}, {"24 小时", 24 * time.Hour}, {"7 天", 7 * 24 * time.Hour}} {
		var times []time.Duration
		var body []byte
		for i := 0; i < 7; i++ {
			s := time.Now()
			rep, err := svc.Traffic(context.Background(), domain.StatsQuery{Pool: "ingress", Since: clock.Now().Add(-r.span)})
			if err != nil {
				t.Fatal(err)
			}
			times = append(times, time.Since(s))
			body, _ = json.Marshal(rep)
			if rep.Summary.Requests == nil || *rep.Summary.Requests == 0 {
				t.Fatalf("%s: no requests", r.name)
			}
		}
		sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })
		t.Logf("(c) 读 %s 的 /v1/stats：最快 %v，中位 %v，最慢 %v；应答 %d KB", r.name, times[0].Round(time.Microsecond), times[len(times)/2].Round(time.Microsecond), times[len(times)-1].Round(time.Microsecond), len(body)>>10)
	}
	// 作对比：同一个范围，用请求页的办法数（翻 24 小时里 blocked 一类，条件很少命中）
	if os.Getenv("GATEWAY_CONSOLE_STATS_COMPARE") != "" {
		s := time.Now()
		n := 0
		cursor := ""
		for {
			res, err := svc.SearchRequests(context.Background(), "ingress", domain.LogQuery{Since: clock.Now().Add(-24 * time.Hour), Until: clock.Now(), Class: "blocked", Limit: 200, Cursor: cursor})
			if err != nil {
				t.Fatal(err)
			}
			n += len(res.Requests)
			if res.NextCursor == "" {
				break
			}
			cursor = res.NextCursor
		}
		t.Logf("    对比：用请求页的办法数 24 小时里 blocked 一类（%d 条）：%v", n, time.Since(s).Round(time.Millisecond))
	}
}

// writeBigDay 写一天的天文件：lines 行，一半网关行一半限流行；5 个后端、200 个调用方；约 1% 被限流，0.1% 是 502；
// 耗时 1 到 40 毫秒；ts 铺满一天。
func writeBigDay(t *testing.T, root string, day time.Time, lines int) {
	t.Helper()
	path := logfiles.DayFile(root, "ingress", day)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w := bufio.NewWriterSize(f, 1<<20)
	step := 24 * time.Hour / time.Duration(lines/2)
	var b strings.Builder
	for i := 0; i < lines/2; i++ {
		at := day.Add(time.Duration(i) * step)
		id := fmt.Sprintf("dec-%s-%d", day.Format("0102"), i)
		subject := fmt.Sprintf("caller-%03d.ingress.example", i%200)
		status, result, reason := 200, "ALLOW", "WITHIN_LIMITS"
		switch {
		case i%97 == 0:
			status, result, reason = 429, "DENY", "RATE_LIMITED"
		case i%1009 == 0:
			status = 502
		}
		dec := logs.Entry{Ts: at.Format(time.RFC3339Nano), Pool: "ingress", Source: logs.SourceLimiter, Event: logs.EventLimit, DecisionID: id, Subject: subject, Tenant: "tenant-a.example",
			Backend: fmt.Sprintf("backend-%d", i%5), Route: "bridged-items", Status: map[bool]int{true: 200, false: 429}[status != 429], Result: result, Reason: reason}
		gw := logs.Entry{Ts: at.Add(4 * time.Millisecond).Format(time.RFC3339Nano), Pool: "ingress", Source: logs.SourceGateway, Event: logs.EventRequest, DecisionID: id, Subject: subject,
			Tenant: "tenant-a.example", Route: "default/bridged-items-get", Endpoint: "backend-bridge.idp.test:9443", Method: "GET", Path: "/v1/items", Status: status,
			DurationMS: int64(1 + i%40), Listener: "ingress-test", LimitDecisionID: id}
		for _, e := range []logs.Entry{dec, gw} {
			b.Reset()
			raw, _ := json.Marshal(e)
			b.Write(raw)
			b.WriteByte('\n')
			_, _ = w.WriteString(b.String())
		}
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
}
