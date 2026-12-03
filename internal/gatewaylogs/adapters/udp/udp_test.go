package udp

import (
	"context"
	"net"
	"sync"
	"testing"
	"time"
)

func TestListenOnlyOnLoopbackWithTheAddressWrittenOut(t *testing.T) {
	for addr, ok := range map[string]bool{
		"127.0.0.1:0":     true,
		"[::1]:0":         true,
		"0.0.0.0:0":       false,
		"[::]:0":          false,
		":0":              false,
		"192.168.1.5:514": false,
		"localhost:0":     false, // 要写明地址，不让名字解析替它决定
		"127.0.0.1":       false,
	} {
		conn, err := Listen(addr, 0)
		if conn != nil {
			conn.Close()
		}
		if addr == "[::1]:0" && err != nil {
			t.Logf("这台机器没有 IPv6 回环：%v", err)
			continue
		}
		if (err == nil) != ok {
			t.Errorf("%s: %v", addr, err)
		}
	}
}

func TestServeHandsOverEachDatagramAndStopsWithTheContext(t *testing.T) {
	conn, err := Listen("127.0.0.1:0", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var mu sync.Mutex
	var got []string
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Serve(ctx, conn, func(b []byte) {
			mu.Lock()
			got = append(got, string(b))
			mu.Unlock()
		})
	}()
	sender, err := net.Dial("udp", conn.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer sender.Close()
	for _, m := range []string{"one", "two", "three"} {
		if _, err := sender.Write([]byte(m)); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		mu.Lock()
		n := len(got)
		mu.Unlock()
		if n == 3 || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("取消之后该是正常返回：%v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("取消之后没有返回")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 3 || got[0] != "one" || got[2] != "three" {
		t.Fatalf("%v", got)
	}
}
