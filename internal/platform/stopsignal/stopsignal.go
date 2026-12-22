// Package stopsignal 给在池里跑的几个程序同一套“被叫停”的信号。
//
// 这些程序跑在按摘要锁定的 nginx 镜像里，那个镜像的停止信号（StopSignal）是 SIGQUIT：docker stop 和
// compose restart 发给它们的是 SIGQUIT，不是 SIGTERM。不接它，Go 运行时就打印全部 goroutine 的堆栈、
// 立刻以 2 退出，在途的请求被切断，各程序里等在途请求做完的那一段根本走不到。
//
// 代价：接了之后，向这些进程发 SIGQUIT 不再打印 goroutine 堆栈。
package stopsignal

import (
	"context"
	"os"
	"os/signal"
	"syscall"
)

// NotifyContext 同 signal.NotifyContext：收到 SIGINT、SIGTERM、SIGQUIT 或 extra 里的任一个时取消返回的 context。
func NotifyContext(parent context.Context, extra ...os.Signal) (context.Context, context.CancelFunc) {
	signals := append([]os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGQUIT}, extra...)
	return signal.NotifyContext(parent, signals...)
}
