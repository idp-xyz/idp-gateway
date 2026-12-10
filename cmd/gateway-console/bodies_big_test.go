package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	logfiles "go.idp.xyz/idp-gateway/internal/gatewaylogs/adapters/filestore"
	logs "go.idp.xyz/idp-gateway/internal/gatewaylogs/domain"
	"go.idp.xyz/idp-gateway/internal/opsconsole/adapters/files"
	"go.idp.xyz/idp-gateway/internal/opsconsole/application"
	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
)

// 一个请求的两个方向各 2 MiB 时，控制台后端读加遮要多久、多少内存、应答多大（ADR-0033 工作包 4 的控制台一半量的）。
// 默认不跑：GATEWAY_CONSOLE_BODIES_BIG=1 go test ./cmd/gateway-console -run TestBigBodiesCost -v
func bigShipments(limit int) string {
	var b strings.Builder
	b.WriteString("[")
	for i := 0; b.Len() < limit-600; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"shipmentId":"SHP-%08d","status":"in_transit","weightKg":%d.%d,"receiverInfo":{"contact":"Recipient Number %d","phoneNo":"4155%07d","email":"person%d@mail-example.test","address":"%d Example Street, Exampleton","postCode":"9%04d"},"items":[{"sku":"SKU-%d","qty":%d,"name":"Widget %d"}],"events":[{"at":"2026-12-09T07:%02d:00Z","what":"Departed facility"}]}`,
			i, i%9, i%10, i, i, i, i, i%10000, i%1000, i%5+1, i, i%60)
	}
	b.WriteString("]")
	return b.String()
}

func bigText(limit int) string {
	line := "2026-12-09 07:59:30 INFO order 12345678 handled by worker-7 in 12ms; note: nothing personal here, just a long plain-text log line to fill the body.\n"
	return strings.Repeat(line, limit/len(line))
}

func TestBigBodiesCost(t *testing.T) {
	if os.Getenv("GATEWAY_CONSOLE_BODIES_BIG") == "" {
		t.Skip("set GATEWAY_CONSOLE_BODIES_BIG=1")
	}
	const limit = 2 << 20
	req, resp := bigShipments(limit), bigText(limit)
	root := t.TempDir()
	store, err := logfiles.New(logfiles.Options{Dir: root, RetentionDays: 14, MaxBytes: 1 << 33, DirMode: 0o750, FileMode: 0o600})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	id := "9a1b2c3d-4e5f-4a6b-8c7d-0e1f2a3b4c5d"
	size1, size2 := int64(len(req)), int64(len(resp))
	rec := logs.BodiesRecord{V: 1, ReqID: id, Ts: at.Format(time.RFC3339Nano),
		Req:  logs.Side{HeadersState: "recorded", Headers: map[string]string{"content-type": "application/json"}, Masked: []logs.MaskedHeader{}, BodyState: "recorded", Body: req, BodySize: &size1},
		Resp: logs.Side{HeadersState: "recorded", Headers: map[string]string{"content-type": "text/plain"}, Masked: []logs.MaskedHeader{}, BodyState: "recorded", Body: resp, BodySize: &size2}}
	if err := store.AppendBodies("egress", rec, at); err != nil {
		t.Fatal(err)
	}
	_ = store.Close()
	line, _ := rec.MarshalLine()
	t.Logf("bodies line: %.2f MB (request %.2f MB of JSON, response %.2f MB of text)", float64(len(line))/1e6, float64(len(req))/1e6, float64(len(resp))/1e6)

	pool := domain.Pool{Name: "egress", Kind: domain.KindEgress, LogRoot: root}
	svc := application.New(application.Config{Pools: []domain.Pool{pool}, Bodies: bodiesReader{}, Log: slog.New(slog.NewTextHandler(devNull{}, nil))})
	operator := application.Principal{Sub: "op", Role: domain.RoleOperator}

	// 峰值：一个 goroutine 每毫秒读一次堆；基线是开始时的堆
	measure := func(label string, fn func() int) {
		runtime.GC()
		var base runtime.MemStats
		runtime.ReadMemStats(&base)
		var peak atomic.Uint64
		stop := make(chan struct{})
		done := make(chan struct{})
		go func() {
			defer close(done)
			var m runtime.MemStats
			for {
				runtime.ReadMemStats(&m)
				if m.HeapAlloc > peak.Load() {
					peak.Store(m.HeapAlloc)
				}
				select {
				case <-stop:
					return
				case <-time.After(time.Millisecond):
				}
			}
		}()
		t0 := time.Now()
		n := fn()
		el := time.Since(t0)
		close(stop)
		<-done
		t.Logf("%-46s %8s  answer %8.2f MB  peak heap +%6.1f MB", label, el.Round(100*time.Microsecond), float64(n)/1e6, (float64(peak.Load())-float64(base.HeapAlloc))/1e6)
	}
	measure("read only (index lookup + decode)", func() int {
		got, err := bodiesReader{}.Find(context.Background(), domain.BodiesKey{Pool: pool, Ts: at, ReqID: id})
		if err != nil {
			t.Fatal(err)
		}
		return len(got.Req.Body) + len(got.Resp.Body)
	})
	for i := 0; i < 2; i++ {
		measure("detail (read + mask + marshal)", func() int {
			out, err := svc.RequestBodies(context.Background(), operator, "egress", at.Format(time.RFC3339Nano), id)
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(out)
			return len(raw)
		})
	}
	svc.Config.Journal, svc.Config.Clock = nopJournal{}, files.SystemClock{}
	measure("reveal req (read + marshal)", func() int {
		out, err := svc.RevealBody(context.Background(), operator, "egress", at.Format(time.RFC3339Nano), id, "req")
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(out)
		return len(raw)
	})
}

type devNull struct{}

func (devNull) Write(p []byte) (int, error) { return len(p), nil }

type nopJournal struct{}

func (nopJournal) Append(domain.AuditRecord) error              { return nil }
func (nopJournal) Recent(string, int) ([]map[string]any, error) { return nil, nil }
func (nopJournal) ConsoleAuditPath() string                     { return "" }
