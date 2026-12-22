package stopsignal

import (
	"context"
	"syscall"
	"testing"
	"time"
)

// 向测试进程自己发信号：NotifyContext 挂着的时候，这个信号不会结束进程。
func TestEachStopSignalCancelsTheContext(t *testing.T) {
	cases := []struct {
		sig   syscall.Signal
		extra bool
	}{{sig: syscall.SIGINT}, {sig: syscall.SIGTERM}, {sig: syscall.SIGQUIT}, {sig: syscall.SIGHUP, extra: true}}
	for _, c := range cases {
		t.Run(c.sig.String(), func(t *testing.T) {
			ctx, stop := NotifyContext(context.Background())
			if c.extra {
				stop()
				ctx, stop = NotifyContext(context.Background(), c.sig)
			}
			defer stop()
			if err := ctx.Err(); err != nil {
				t.Fatalf("还没有发信号就取消了：%v", err)
			}
			if err := syscall.Kill(syscall.Getpid(), c.sig); err != nil {
				t.Fatal(err)
			}
			select {
			case <-ctx.Done():
			case <-time.After(5 * time.Second):
				t.Fatalf("发了 %v，context 没有取消", c.sig)
			}
		})
	}
}
