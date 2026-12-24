package onboard_test

import (
	"bufio"
	"context"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/opsconsole/adapters/onboard"
)

// serve 起一个只答一次的套接字；answer 为空是收下请求就挂断。
func serve(t *testing.T, answer string, wait time.Duration) (string, chan string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "s")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	got := make(chan string, 1)
	go func() {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		line, _ := bufio.NewReader(conn).ReadString('\n')
		got <- line
		time.Sleep(wait)
		_, _ = conn.Write([]byte(answer))
	}()
	return path, got
}

func TestOneLineGoesAndOneLineComesBack(t *testing.T) {
	path, got := serve(t, "{\"result\":\"ok\"}\n", 0)
	raw, err := onboard.New(path, 2*time.Second).Ask(context.Background(), []byte(`{"v":1}`))
	if err != nil || strings.TrimSpace(string(raw)) != `{"result":"ok"}` || <-got != "{\"v\":1}\n" {
		t.Fatalf("%q %v", raw, err)
	}
}

func TestAnythingShortOfAWholeAnswerIsAnErrorWithoutItsContent(t *testing.T) {
	for name, c := range map[string]struct {
		answer string
		wait   time.Duration
	}{"hung up": {"", 0}, "cut off": {`{"client_secret":"abc`, 0}, "too slow": {"{}\n", 600 * time.Millisecond}} {
		path, _ := serve(t, c.answer, c.wait)
		raw, err := onboard.New(path, 200*time.Millisecond).Ask(context.Background(), []byte(`{}`))
		if err == nil || raw != nil || strings.Contains(err.Error(), "abc") {
			t.Errorf("%s: %q %v", name, raw, err)
		}
	}
	if _, err := onboard.New(filepath.Join(t.TempDir(), "none"), time.Second).Ask(context.Background(), []byte(`{}`)); err == nil {
		t.Error("nobody was listening and there was no error")
	}
}
