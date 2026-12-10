package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestParseSizeAndMode(t *testing.T) {
	for in, want := range map[string]int64{"5GiB": 5 << 30, "800MiB": 800 << 20, "1KiB": 1024, "10B": 10} {
		if got, err := parseSize(in); err != nil || got != want {
			t.Errorf("%s: %d %v", in, got, err)
		}
	}
	for _, in := range []string{"", "5", "GiB", "-1GiB", "0MiB", "1.5GiB", "5gib", "99999999999999GiB"} {
		if _, err := parseSize(in); err == nil {
			t.Errorf("%q 该拒绝", in)
		}
	}
	for in, want := range map[string]os.FileMode{"0600": 0o600, "0750": 0o750, "640": 0o640} {
		if got, err := parseMode(in); err != nil || got != want {
			t.Errorf("%s: %v %v", in, got, err)
		}
	}
	for _, in := range []string{"", "rw", "0999", "01000"} {
		if _, err := parseMode(in); err == nil {
			t.Errorf("%q 该拒绝", in)
		}
	}
}

func TestUsageErrorsExitTwoAndWriteNothing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "logs")
	good := []string{"--listen", "127.0.0.1:0", "--dir", dir, "--pools", "ingress", "--max-size", "1MiB"}
	with := func(extra ...string) []string { return append(append([]string(nil), good...), extra...) }
	without := func(flag string) []string {
		var out []string
		for i := 0; i < len(good); i += 2 {
			if good[i] != flag {
				out = append(out, good[i], good[i+1])
			}
		}
		return out
	}
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"没有 --listen", without("--listen"), "--listen"},
		{"没有 --dir", without("--dir"), "--dir"},
		{"没有 --pools", without("--pools"), "--pools"},
		{"没有上限", without("--max-size"), "--max-size"},
		{"上限没有单位", with("--max-size", "100"), "--max-size"},
		{"池名不合法", with("--pools", "a,../b"), "--pools"},
		{"权限不是八进制", with("--file-mode", "rw"), "--file-mode"},
		{"多余的参数", with("extra"), "unexpected argument"},
		{"保留天数是负的", with("--retention-days", "-1"), "retention"},
		{"正文保留比日志长", with("--retention-days", "7", "--bodies-retention-days", "8"), "--bodies-retention-days"},
		{"正文保留是负的（不是 -1）", with("--bodies-retention-days", "-2"), "--bodies-retention-days"},
		{"存活间隔是 0", with("--alive-every", "0s"), "--alive-every"},
		{"落盘间隔是负的", with("--stats-every", "-1s"), "--stats-every"},
		{"调用方上限是 0", with("--max-callers", "0"), "--max-callers"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if code := run(ctx, tc.args, &out, &errOut); code != 2 || !strings.Contains(errOut.String(), tc.want) {
				t.Fatalf("退出码 %d：%s", code, errOut.String())
			}
		})
	}
	// 回环以外的地址：绑不上，退出码 1，不是用法错。
	var errOut bytes.Buffer
	args := append(without("--listen"), "--listen", "0.0.0.0:0")
	if code := run(context.Background(), args, &bytes.Buffer{}, &errOut); code != 1 || !strings.Contains(errOut.String(), "loopback") {
		t.Fatalf("%d %s", code, errOut.String())
	}
}

// 行里的时刻取「现在前一分钟」：query 按行里的时间筛，写死的日期过了 --since 的窗口测试就坏了（2026-12-03 写的，12-04 起失败）。
var (
	lineAt    = time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	limitLine = `{"time":"` + lineAt.Add(500*time.Millisecond).Format("2006-01-02T15:04:05.0Z") + `","level":"INFO","msg":"ingress limit","decision_id":"dec-1","status":429,"result":"DENY","reason":"RATE_LIMITED","backend":"b","route_id":"r","subject":"alice","tenant":"t"}`
	gwLine    = lineAt.Add(600*time.Millisecond).Format("2006-01-02T15:04:05.0Z") + "\tinfo\trequest listener=l route=default/r-get http.method=GET http.status=429 http.path=\"/v1/items?marker=QMARK&x=1\" tenant_ref=\"t\" subject_ref=\"alice\" limit_decision_id=\"dec-1\""
)

func send(t *testing.T, addr, tag, text string) {
	t.Helper()
	conn, err := net.Dial("udp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Write([]byte("<30>1 " + lineAt.Format(time.RFC3339) + " tops " + tag + " 1 " + tag + " - " + text)); err != nil {
		t.Fatal(err)
	}
}

// 起一个真的 logd，发几个数据报，看文件和查询。
func TestServeWritesTheKeptLinesAndQueryFindsThem(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "logs")
	// 找一个空的回环端口。
	probe, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := probe.LocalAddr().String()
	probe.Close()

	ctx, cancel := context.WithCancel(context.Background())
	errOut := &syncBuffer{}
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, []string{"serve", "--listen", addr, "--dir", dir, "--pools", "ingress", "--max-size", "1MiB"}, &bytes.Buffer{}, errOut)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(errOut.String(), "listening on") {
		if time.Now().After(deadline) {
			t.Fatalf("没有起来：%s", errOut.String())
		}
		time.Sleep(10 * time.Millisecond)
	}

	send(t, addr, "ingress.gateway-limiter", limitLine)
	send(t, addr, "ingress.agentgateway", gwLine)
	send(t, addr, "ingress.agentgateway", lineAt.Add(-4*time.Second).Format("2006-01-02T15:04:05Z")+"\tinfo\tagentgateway_app::commands::run\tversion: 1.7.0\t")
	send(t, addr, "other.agentgateway", gwLine)
	today := time.Now().UTC().Format("2006-01-02")
	file := filepath.Join(dir, "ingress", today+".jsonl")
	var body []byte
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if body, _ = os.ReadFile(file); strings.Count(string(body), "\n") == 2 {
			break
		}
	}
	if strings.Count(string(body), "\n") != 2 {
		t.Fatalf("文件里该有 2 行：%q", body)
	}
	if strings.Contains(string(body), "QMARK") || strings.Contains(string(body), "?") {
		t.Fatalf("查询串落了盘：%s", body)
	}
	info, _ := os.Stat(file)
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("%v", info.Mode())
	}

	// query：按判定编号，合起来。logd 的"今天"是收到的时刻，查询用 --since 取一个够宽的范围。
	var out, qerr bytes.Buffer
	code := run(context.Background(), []string{"query", "--dir", dir, "--pool", "ingress", "--since", "24h", "--decision-id", "dec-1", "--join"}, &out, &qerr)
	if code != 0 {
		t.Fatalf("%d %s", code, qerr.String())
	}
	var joined struct {
		Gateway   map[string]any   `json:"Gateway"`
		Decisions []map[string]any `json:"Decisions"`
	}
	if err := json.Unmarshal(out.Bytes(), &joined); err != nil {
		t.Fatalf("%v：%s", err, out.String())
	}
	if joined.Gateway["path"] != "/v1/items" || len(joined.Decisions) != 1 || joined.Decisions[0]["reason"] != "RATE_LIMITED" {
		t.Fatalf("%s", out.String())
	}

	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("退出码 %d：%s", code, errOut.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("取消之后没有退出")
	}
	// 退出时的那一行计数：收到 4 个，留下 2 个，query_cut 1。
	if last := errOut.String(); !strings.Contains(last, `"kept":2`) || !strings.Contains(last, `"received":4`) || !strings.Contains(last, `"query_cut":1`) {
		t.Fatalf("%s", last)
	}
}

func TestQueryUsage(t *testing.T) {
	for name, args := range map[string][]string{
		"没有目录": {"query", "--pool", "p"},
		"没有池":  {"query", "--dir", "x"},
		"时间写错": {"query", "--dir", "x", "--pool", "p", "--since", "yesterday"},
		"位置参数": {"query", "--dir", "x", "--pool", "p", "extra"},
	} {
		var out, errOut bytes.Buffer
		if code := run(context.Background(), args, &out, &errOut); code != 2 {
			t.Errorf("%s: 退出码 %d：%s", name, code, errOut.String())
		}
	}
	var out, errOut bytes.Buffer
	if code := run(context.Background(), []string{"query", "--dir", t.TempDir(), "--pool", "p", "--limit", "0"}, &out, &errOut); code != 1 {
		t.Errorf("--limit 0：退出码 %d", code)
	}
}

// 已经装着的单元不给新参数：照样跑，照样写存活标记；收到一行之后标记里有这个池最后一行的时间；退出时再写一次心跳。
func TestServeWritesTheAliveMarkerWithoutAnyNewFlag(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "logs")
	probe, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := probe.LocalAddr().String()
	probe.Close()
	ctx, cancel := context.WithCancel(context.Background())
	errOut := &syncBuffer{}
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, []string{"--listen", addr, "--dir", dir, "--pools", "ingress,wan", "--max-size", "1MiB"}, &bytes.Buffer{}, errOut)
	}()
	alive := filepath.Join(dir, "_logd", "alive.json")
	read := func() (a struct {
		V        int               `json:"v"`
		At       string            `json:"at"`
		PID      int               `json:"pid"`
		LastLine map[string]string `json:"last_line"`
	}) {
		raw, _ := os.ReadFile(alive)
		_ = json.Unmarshal(raw, &a)
		return
	}
	for end := time.Now().Add(5 * time.Second); read().At == "" && time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
	}
	first := read()
	if first.V != 1 || first.At == "" || first.PID != os.Getpid() || len(first.LastLine) != 0 {
		t.Fatalf("%+v：%s", first, errOut.String())
	}
	if info, err := os.Stat(filepath.Join(dir, "_logd")); err != nil || info.Mode().Perm() != 0o750 {
		t.Fatalf("%v %v", info, err)
	}
	send(t, addr, "ingress.gateway-limiter", limitLine)
	// 缺省的心跳是 5 秒；退出时记最后一次心跳，那时标记里有这个池最后一行的时间
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if strings.Contains(errOut.String(), `"received"`) || fileHasLine(dir) {
			break
		}
	}
	time.Sleep(200 * time.Millisecond)
	cancel()
	if code := <-done; code != 0 {
		t.Fatalf("退出码 %d：%s", code, errOut.String())
	}
	last := read()
	if last.At <= first.At || last.LastLine["ingress"] == "" || last.LastLine["wan"] != "" {
		t.Fatalf("退出时没有记最后一次心跳：%+v → %+v", first, last)
	}
}

func fileHasLine(dir string) bool {
	entries, _ := filepath.Glob(filepath.Join(dir, "ingress", "*.jsonl"))
	for _, e := range entries {
		if info, err := os.Stat(e); err == nil && info.Size() > 0 {
			return true
		}
	}
	return false
}

// --bodies-retention-days（ADR-0033 工作包 3）：启动时的第一次清理就删过期的头与正文文件（和索引），天文件留着；
// 周期计数行里有按年龄删掉的数；不给这个参数时与以前一样（正文跟着天文件）。
func TestBodiesRetentionDeletesOnlyBodiesAndCountsThem(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "logs")
	pool := filepath.Join(dir, "egress")
	if err := os.MkdirAll(pool, 0o750); err != nil {
		t.Fatal(err)
	}
	old := time.Now().UTC().AddDate(0, 0, -3).Format("2006-01-02")
	for _, name := range []string{old + ".jsonl", old + ".bodies.jsonl", old + ".bodies.idx"} {
		if err := os.WriteFile(filepath.Join(pool, name), []byte("x\n"), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	probe, _ := net.ListenPacket("udp", "127.0.0.1:0")
	addr := probe.LocalAddr().String()
	probe.Close()
	ctx, cancel := context.WithCancel(context.Background())
	errOut := &syncBuffer{}
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, []string{"--listen", addr, "--dir", dir, "--pools", "egress", "--max-size", "1MiB", "--retention-days", "14", "--bodies-retention-days", "1"}, &bytes.Buffer{}, errOut)
	}()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(pool, old+".bodies.jsonl")); err != nil {
			break
		}
	}
	cancel()
	if code := <-done; code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	for _, gone := range []string{old + ".bodies.jsonl", old + ".bodies.idx"} {
		if _, err := os.Stat(filepath.Join(pool, gone)); err == nil {
			t.Fatalf("%s is still there", gone)
		}
	}
	if _, err := os.Stat(filepath.Join(pool, old+".jsonl")); err != nil {
		t.Fatalf("the day file must stay: %v", err)
	}
	if !strings.Contains(errOut.String(), `"bodies_removed_by_age":1`) || !strings.Contains(errOut.String(), `"bodies_removed_by_size":0`) {
		t.Fatalf("the counters are not in the stats line: %s", errOut.String())
	}
}
