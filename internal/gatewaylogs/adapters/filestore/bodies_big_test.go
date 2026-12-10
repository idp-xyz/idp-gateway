package filestore

import (
	"context"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// 一个带正文的大日子，按 req_id 找一个请求要多久：顺着读 对 用索引（ADR-0033 工作包 3 量的）。
// 默认不跑（要写几个 GB）：GATEWAY_BODIES_BIG=1000000 go test ./internal/gatewaylogs/adapters/filestore -run TestBodiesLookupOfABigDay -v -timeout 1h
// 目录用 GATEWAY_BODIES_BIG_DIR（缺省是测试的临时目录）。
func TestBodiesLookupOfABigDay(t *testing.T) {
	n, _ := strconv.Atoi(os.Getenv("GATEWAY_BODIES_BIG"))
	if n == 0 {
		t.Skip("set GATEWAY_BODIES_BIG=<requests>")
	}
	dir := os.Getenv("GATEWAY_BODIES_BIG_DIR")
	if dir == "" {
		dir = t.TempDir()
	}
	s, err := New(Options{Dir: dir, RetentionDays: 14, MaxBytes: 1 << 40, DirMode: 0o750, FileMode: 0o600})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	reqBody, respBody := strings.Repeat("a", 2000), strings.Repeat("b", 3000)
	start := time.Now()
	for i := 1; i <= n; i++ {
		rec := bodiesRec(uuidN(i), reqBody, at)
		rec.Resp.Body, rec.Resp.BodyState = respBody, "recorded"
		if err := s.AppendBodies("egress", rec, at); err != nil {
			t.Fatal(err)
		}
	}
	s.Close()
	bi, _ := os.Stat(BodiesFile(dir, "egress", at))
	ii, _ := os.Stat(strings.TrimSuffix(BodiesFile(dir, "egress", at), bodiesExt) + idxExt)
	t.Logf("%d requests: bodies file %.2f GB, index %.1f MB (%.2f%%), written with the index in %s", n, float64(bi.Size())/1e9, float64(ii.Size())/1e6, 100*float64(ii.Size())/float64(bi.Size()), time.Since(start).Round(time.Second))

	hidden := strings.TrimSuffix(BodiesFile(dir, "egress", at), bodiesExt) + idxExt
	find := func(label string, id string) {
		if os.Getenv("GATEWAY_BODIES_BIG_COLD") != "" { // 每次查之前把两个文件从页缓存里丢掉（posix_fadvise DONTNEED）：冷缓存的数
			dropCache(BodiesFile(dir, "egress", at))
			dropCache(hidden)
			dropCache(hidden + ".off")
		}
		t0 := time.Now()
		_, err := FindBodies(context.Background(), dir, "egress", at, id)
		t.Logf("%-34s %-8v %s", label, time.Since(t0).Round(time.Millisecond), errString(err))
	}
	targets := map[string]string{"first request": uuidN(1), "middle": uuidN(n / 2), "last": uuidN(n), "not there": uuidN(n + 5)}
	order := []string{"first request", "middle", "last", "not there"}
	t.Log("with the index:")
	for _, k := range order {
		find(k, targets[k])
	}
	if err := os.Rename(hidden, hidden+".off"); err != nil {
		t.Fatal(err)
	}
	t.Log("without it (a scan of the whole file):")
	for _, k := range order {
		find(k, targets[k])
	}
	_ = os.Rename(hidden+".off", hidden)
	// 索引从正文文件重建要多久（Sweep 里，一块一块读）
	_ = os.Remove(hidden)
	again, err := New(Options{Dir: dir, RetentionDays: 14, MaxBytes: 1 << 40, DirMode: 0o750, FileMode: 0o600})
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	t0 := time.Now()
	if _, err := again.Sweep(at); err != nil {
		t.Fatal(err)
	}
	t.Logf("rebuilding the index from the bodies file (Sweep): %s", time.Since(t0).Round(time.Second))
	find("middle, after the rebuild", targets["middle"])
}

func errString(err error) string {
	if err == nil {
		return "found"
	}
	return err.Error()
}

func dropCache(path string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	_ = f.Sync()
	_, _, _ = syscall.Syscall6(syscall.SYS_FADVISE64, f.Fd(), 0, 0, 4, 0, 0) // POSIX_FADV_DONTNEED
}
