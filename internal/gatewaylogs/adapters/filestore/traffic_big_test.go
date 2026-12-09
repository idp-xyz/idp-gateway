package filestore

import (
	"context"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/gatewaylogs/application"
)

// 同上，但计数引擎在旁边跑：缺省的间隔（存活标记 5 秒、落盘 30 秒），和每秒一轮的压力情形。灌进去的行 ts 是现在起每 10 微秒一条请求（与灌进去的速度相当），
// 所以引擎每一轮要重算的「还没定下来的」就是已经灌进去的全部：这是最坏的情形（一天的量在几十秒里到齐）。
func TestIngestWithTheTrafficEngine(t *testing.T) {
	lines := ingestLines(t)
	data := syslogDatagrams(lines/2, time.Now(), 10*time.Microsecond)
	for _, c := range []struct {
		name         string
		alive, every time.Duration
	}{{"引擎缺省（心跳 5 秒、落盘 30 秒）", 5 * time.Second, 30 * time.Second}, {"引擎压力（心跳 1 秒、落盘 1 秒）", time.Second, time.Second}} {
		dir := t.TempDir()
		ing, store := newIngest(t, dir)
		eng, err := application.NewTraffic(application.TrafficConfig{Pools: []string{"ingress"}, Files: NewFiles(store), Now: time.Now, LastLines: ing.LastLines})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); eng.Run(ctx, c.alive, c.every) }()
		time.Sleep(200 * time.Millisecond)
		start := time.Now()
		for _, d := range data {
			ing.Handle(d)
		}
		elapsed := time.Since(start)
		t.Logf("收日志，%s：%d 行 %v，每秒 %.0f 行", c.name, len(data), elapsed.Round(time.Millisecond), float64(len(data))/elapsed.Seconds())
		cancel()
		<-done
		_ = store.Close()
	}
}
