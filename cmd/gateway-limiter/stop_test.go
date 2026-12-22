package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/platform/workloadtls/tlstest"
)

// runMain 让测试二进制自己当 gateway-limiter 用：走真的 main()，信号怎么接、以什么码退出都是进程的。
const runMain = "GATEWAY_LIMITER_TEST_RUN_MAIN"

func TestMain(m *testing.M) {
	if os.Getenv(runMain) == "1" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// docker stop 发给这个程序的是镜像里设的停止信号 SIGQUIT。在途的请求要做完，进程以 0 退出，不打印堆栈。
// 在途的请求是管理接口的一次封禁：正文扣住不发，处理函数停在读正文上。
func TestStopSignalFinishesTheRequestInFlight(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGQUIT, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) { stopWithARequestInFlight(t, sig) })
	}
}

func stopWithARequestInFlight(t *testing.T, sig syscall.Signal) {
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, os.Args[0], h.args("127.0.0.1:0")...)
	command.Env = append(os.Environ(), runMain+"=1")
	stderr, err := command.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	listening, logged := make(chan [2]string, 1), make(chan string, 1)
	go func() {
		var all strings.Builder
		reader := bufio.NewReader(stderr)
		for {
			line, err := reader.ReadString('\n')
			all.WriteString(line)
			var entry struct {
				Msg   string `json:"msg"`
				Addr  string `json:"addr"`
				Admin string `json:"admin_addr"`
			}
			if json.Unmarshal([]byte(line), &entry) == nil && entry.Msg == "gateway-limiter listening" {
				listening <- [2]string{entry.Addr, entry.Admin}
			}
			if err != nil {
				logged <- all.String()
				return
			}
		}
	}()
	var addresses [2]string
	select {
	case addresses = <-listening:
	case output := <-logged:
		t.Fatalf("进程没有启动：%s", output)
	case <-ctx.Done():
		t.Fatal("进程没有启动")
	}

	const body = `{"kind":"subject","value":"client-a","reason":"r","by":"u"}`
	leaf := h.peers["console"]
	transport := &http.Transport{TLSClientConfig: tlstest.ClientConfig(h.ca, serverName, &leaf), ExpectContinueTimeout: 20 * time.Second}
	defer transport.CloseIdleConnections()
	reader, writer := io.Pipe()
	defer writer.Close()
	// 服务端在处理函数读正文时才回 100 Continue：收到它就知道请求已经在处理中。
	inFlight := make(chan struct{})
	traced := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{Got100Continue: func() { close(inFlight) }})
	request, err := http.NewRequestWithContext(traced, http.MethodPost, "https://"+addresses[1]+"/v1/ops/blocks", reader)
	if err != nil {
		t.Fatal(err)
	}
	request.ContentLength = int64(len(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Expect", "100-continue")
	type result struct {
		status int
		err    error
	}
	answered := make(chan result, 1)
	go func() {
		response, err := transport.RoundTrip(request)
		if err != nil {
			answered <- result{err: err}
			return
		}
		_, err = io.ReadAll(response.Body)
		_ = response.Body.Close()
		answered <- result{status: response.StatusCode, err: err}
	}()
	select {
	case <-inFlight:
	case <-ctx.Done():
		t.Fatal("请求没有进到处理函数")
	}

	if err := command.Process.Signal(sig); err != nil {
		t.Fatal(err)
	}
	// 等它停止接受新连接（旧的写法是整个进程没了，也是连不上），再把正文发出去。
	for {
		conn, err := net.DialTimeout("tcp", addresses[0], time.Second)
		if err != nil {
			break
		}
		_ = conn.Close()
		if ctx.Err() != nil {
			t.Fatal("发了信号之后还在接受新连接")
		}
		time.Sleep(10 * time.Millisecond)
	}
	go func() { _, _ = io.WriteString(writer, body) }()

	got := <-answered
	output := <-logged
	waitErr := command.Wait()
	if got.err != nil || got.status != http.StatusOK {
		t.Errorf("在途的请求：status=%d err=%v", got.status, got.err)
	}
	if waitErr != nil {
		t.Errorf("进程应以 0 退出：%v", waitErr)
	}
	if strings.Contains(output, "goroutine ") || strings.Contains(output, "SIGQUIT: quit") || !strings.Contains(output, "gateway-limiter stopped") {
		t.Errorf("进程的输出：\n%.3000s", output)
	}
}
