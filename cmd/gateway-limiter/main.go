// Command gateway-limiter 是入口池的限流服务，agentgateway 的 ExtAuthZ 目标（docs/adr/ADR-0028.md）。
//
// 每条入口路由在令牌验过之后问它一次：网关把验过的 subject、tenant、后端 key 和路由 id 作为请求头交给它，
// 它按限额文件里的规则扣额度，放行答 200，超额答 429 加 Retry-After 和原因码 RATE_LIMITED；
// 没有主体的请求答 403 和 UNAUTHENTICATED，并且不扣额度。调用方的令牌不交给它。
//
// 它在每个入口请求的路径上：只用标准库，不连数据库，桶在进程里（重启后是满的）。
// 这一跳是双向 TLS，只有 --gateway-identity 这一个工作负载身份能调。--limits 是必须的：
// 文件里没有秘密；启动时读不成就不启动，之后文件被换掉就重读，新文件读不成就沿用上一份。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"go.idp.xyz/idp-gateway/internal/ingresslimit/adapters/filestore"
	"go.idp.xyz/idp-gateway/internal/ingresslimit/adapters/httpapi"
	"go.idp.xyz/idp-gateway/internal/ingresslimit/application"
	"go.idp.xyz/idp-gateway/internal/platform/workloadtls"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	err := run(ctx, os.Args[1:], os.Stderr, nil)
	switch {
	case errors.Is(err, flag.ErrHelp):
		os.Exit(2)
	case err != nil:
		fmt.Fprintln(os.Stderr, "gateway-limiter:", err)
		os.Exit(1)
	}
}

type options struct {
	listen          string
	tlsCert         string
	tlsKey          string
	clientCA        string
	gatewayIdentity string
	limits          string
}

func parse(args []string, output io.Writer) (options, error) {
	var o options
	flags := flag.NewFlagSet("gateway-limiter", flag.ContinueOnError)
	flags.SetOutput(output)
	required := map[string]*string{}
	add := func(target *string, name, usage string) {
		flags.StringVar(target, name, "", usage)
		required[name] = target
	}
	add(&o.listen, "listen", "监听地址，host:port")
	add(&o.tlsCert, "tls-cert", "本服务的证书（PEM）")
	add(&o.tlsKey, "tls-key", "本服务的私钥（PEM）")
	add(&o.clientCA, "client-ca", "签发调用方工作负载证书的 CA（PEM）")
	add(&o.gatewayIdentity, "gateway-identity", "网关工作负载的身份（证书里的 URI）：唯一可以要限流判定的调用方")
	add(&o.limits, "limits", "限额文件（JSON：version 与 rules）。文件里没有秘密，0644 或 0600 都可以；"+
		"启动时读不成就不启动；文件被换掉之后重读，新文件读不成就沿用上一份")
	if err := flags.Parse(args); err != nil {
		return o, err
	}
	if flags.NArg() > 0 {
		return o, fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	var missing []string
	flags.VisitAll(func(f *flag.Flag) {
		if target, ok := required[f.Name]; ok && *target == "" {
			missing = append(missing, "--"+f.Name)
		}
	})
	if len(missing) > 0 {
		return o, errors.New("missing required flags: " + strings.Join(missing, ", "))
	}
	return o, nil
}

// run 启动服务，直到 ctx 取消。ready 非 nil 时在开始接受连接前被调用一次。
func run(ctx context.Context, args []string, output io.Writer, ready func(net.Addr)) error {
	o, err := parse(args, output)
	if err != nil {
		return err
	}
	logger := slog.New(slog.NewJSONHandler(output, nil))

	limits, err := filestore.Load(o.limits, logger)
	if err != nil {
		return err
	}
	tlsConfig, err := workloadtls.ServerConfigWithLogger(o.tlsCert, o.tlsKey, o.clientCA, logger)
	if err != nil {
		return err
	}
	handler := httpapi.New(application.New(limits), o.gatewayIdentity, logger)
	listener, err := net.Listen("tcp", o.listen)
	if err != nil {
		return err
	}
	server := &http.Server{
		Handler:           handler,
		TLSConfig:         tlsConfig,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          log.New(&serverLogWriter{logger: logger}, "", 0),
	}
	logger.Info("gateway-limiter listening", "addr", listener.Addr().String(),
		"limits_version", limits.Version(), "rules", limits.Len(), "gateway_identity", o.gatewayIdentity)
	if ready != nil {
		ready(listener.Addr())
	}

	served := make(chan error, 1)
	go func() { served <- server.ServeTLS(listener, "", "") }()
	select {
	case err := <-served:
		if errors.Is(err, http.ErrServerClosed) {
			logger.Info("gateway-limiter stopped")
			return nil
		}
		return err
	case <-ctx.Done():
	}
	// 停止接受新连接，等在途的判定答完。
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdown); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	logger.Info("gateway-limiter stopped")
	return nil
}

// serverLogWriter 把 net/http 自己写的日志行（被拒绝的 TLS 握手等）并入结构化日志。
type serverLogWriter struct{ logger *slog.Logger }

func (w *serverLogWriter) Write(p []byte) (int, error) {
	w.logger.Warn("http server", "detail", strings.TrimSpace(string(p)))
	return len(p), nil
}
