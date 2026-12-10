package otlp

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/gatewaylogs/domain"
)

type fakeIngest struct {
	mu       sync.Mutex
	pools    []string
	records  int
	requests []string
}

func (f *fakeIngest) HandleOTLP(pool string, r []domain.OTLPRecord) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pools = append(f.pools, pool)
	f.records += len(r)
	return len(r)
}
func (f *fakeIngest) OTLPRequest(reason string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, reason)
}

const token = "0123456789abcdefTOKEN-A"

// 最小的合法请求：一个记录，一个属性。
func payload() []byte {
	kv := []byte{0x0a, 0x05, 'r', 'o', 'u', 't', 'e', 0x12, 0x05, 0x0a, 0x03, 'a', '/', 'b'}
	rec := append([]byte{0x32, byte(len(kv))}, kv...)
	scope := append([]byte{0x12, byte(len(rec))}, rec...)
	res := append([]byte{0x12, byte(len(scope))}, scope...)
	return append([]byte{0x0a, byte(len(res))}, res...)
}

func start(t *testing.T, cfg Config) (string, *fakeIngest) {
	t.Helper()
	ing := &fakeIngest{}
	if cfg.Tokens == nil {
		cfg.Tokens = map[string]string{"egress": token}
	}
	if cfg.MaxRequest == 0 {
		cfg.MaxRequest = 1 << 16
	}
	if cfg.MaxRecord == 0 {
		cfg.MaxRecord = 1 << 15
	}
	if cfg.MaxConcurrent == 0 {
		cfg.MaxConcurrent = 2
	}
	if cfg.ReadTimeout == 0 {
		cfg.ReadTimeout = time.Second
	}
	cfg.MaxValue, cfg.MaxConns = 1<<16, 8
	srv, err := New(cfg, ing)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.Serve(ctx, ln); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return "http://" + ln.Addr().String(), ing
}

func post(t *testing.T, url string, body []byte, hdr map[string]string) int {
	t.Helper()
	req, _ := http.NewRequest("POST", url, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/x-protobuf")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

func TestTheReceiverAnswersEachWayAndNamesItsCounters(t *testing.T) {
	base, ing := start(t, Config{})
	good := base + "/otlp/egress/" + token
	if c := post(t, good, payload(), nil); c != 200 {
		t.Fatalf("good: %d", c)
	}
	for name, tc := range map[string]struct {
		url  string
		body []byte
		hdr  map[string]string
		want int
	}{
		"wrong token":           {base + "/otlp/egress/0123456789abcdefTOKEN-B", payload(), nil, 404},
		"unknown pool":          {base + "/otlp/other/" + token, payload(), nil, 404},
		"no token":              {base + "/v1/logs", payload(), nil, 404},
		"json":                  {good, payload(), map[string]string{"Content-Type": "application/json"}, 415},
		"gzip":                  {good, payload(), map[string]string{"Content-Encoding": "gzip"}, 415},
		"too large":             {good, bytes.Repeat([]byte{0}, 1<<17), nil, 413},
		"garbage":               {good, []byte("\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\x01"), nil, 400},
		"truncated":             {good, payload()[:9], nil, 400},
		"empty body is a no-op": {good, nil, nil, 200},
	} {
		if c := post(t, tc.url, tc.body, tc.hdr); c != tc.want {
			t.Errorf("%s: %d, want %d", name, c, tc.want)
		}
	}
	ing.mu.Lock()
	defer ing.mu.Unlock()
	if ing.records != 1 || len(ing.pools) != 1 || ing.pools[0] != "egress" {
		t.Fatalf("%+v", ing)
	}
	got := strings.Join(ing.requests, ",")
	for _, reason := range []string{"unknown_pool", "unsupported", "too_large", "bad_request"} {
		if !strings.Contains(got, reason) {
			t.Errorf("no %s in %s", reason, got)
		}
	}
}

func TestOverloadIsAnsweredAtOnceNotQueued(t *testing.T) {
	base, ing := start(t, Config{MaxConcurrent: 1, ReadTimeout: 5 * time.Second})
	good := base + "/otlp/egress/" + token
	pr, pw := io.Pipe()
	req, _ := http.NewRequest("POST", good, pr)
	req.Header.Set("Content-Type", "application/x-protobuf")
	slow := make(chan int, 1)
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			slow <- -1
			return
		}
		resp.Body.Close()
		slow <- resp.StatusCode
	}()
	_, _ = pw.Write(payload()[:3])
	time.Sleep(300 * time.Millisecond) // the first request holds the slot, its body not finished
	start := time.Now()
	r2, _ := http.NewRequest("POST", good, bytes.NewReader(payload()))
	r2.Header.Set("Content-Type", "application/x-protobuf")
	resp, err := http.DefaultClient.Do(r2)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 503 || resp.Header.Get("Retry-After") != "1" || time.Since(start) > time.Second {
		t.Fatalf("%d %q after %v", resp.StatusCode, resp.Header.Get("Retry-After"), time.Since(start))
	}
	_, _ = pw.Write(payload()[3:])
	pw.Close()
	if c := <-slow; c != 200 {
		t.Fatalf("the first request: %d", c)
	}
	ing.mu.Lock()
	defer ing.mu.Unlock()
	if !strings.Contains(strings.Join(ing.requests, ","), "overloaded") {
		t.Fatal(ing.requests)
	}
}

func TestASlowBodyTimesOut(t *testing.T) {
	base, ing := start(t, Config{ReadTimeout: 400 * time.Millisecond})
	conn, err := net.Dial("tcp", strings.TrimPrefix(base, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, _ = conn.Write([]byte("POST /otlp/egress/" + token + " HTTP/1.1\r\nHost: x\r\nContent-Type: application/x-protobuf\r\nContent-Length: 1000\r\n\r\nab"))
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 200)
	n, _ := conn.Read(buf)
	if !strings.Contains(string(buf[:n]), "408") && n != 0 {
		t.Fatalf("%q", buf[:n])
	}
	time.Sleep(100 * time.Millisecond)
	ing.mu.Lock()
	defer ing.mu.Unlock()
	if ing.records != 0 {
		t.Fatal("a half body was ingested")
	}
}

func TestListenAddressAndTokenFile(t *testing.T) {
	for _, ok := range []string{"127.0.0.1:4318", "172.17.0.1:4318", "10.0.0.5:1", "[::1]:4318"} {
		if err := CheckListen(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"0.0.0.0:4318", ":4318", "8.8.8.8:4318", "example.com:4318", "[::]:4318", "172.17.0.1"} {
		if CheckListen(bad) == nil {
			t.Errorf("%s should be refused", bad)
		}
	}
	dir := t.TempDir()
	write := func(s string) string {
		p := filepath.Join(dir, "t")
		_ = os.WriteFile(p, []byte(s), 0o600)
		return p
	}
	if m, err := LoadTokens(write("# c\negress " + token + "\n\ningress ABCDEFGHIJKLMNOP1234\n")); err != nil || len(m) != 2 {
		t.Fatalf("%v %v", m, err)
	}
	for _, bad := range []string{"", "egress short\n", "egress " + token + "\negress " + token + "\n", "../x " + token + "\n", "egress " + token + " extra\n"} {
		if _, err := LoadTokens(write(bad)); err == nil {
			t.Errorf("%q should be refused", bad)
		}
	}
}
