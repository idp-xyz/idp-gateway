// Command gateway-limiter 是入口池的限流服务，agentgateway 的 ExtAuthZ 目标（docs/adr/ADR-0028.md）。
//
// 每条入口路由在令牌验过之后问它一次：网关把验过的 subject、tenant、后端 key 和路由 id 作为请求头交给它，
// 它按限额文件里的规则扣额度，放行答 200，超额答 429 加 Retry-After 和原因码 RATE_LIMITED；
// 没有主体的请求答 403 和 UNAUTHENTICATED，并且不扣额度。调用方的令牌不交给它。
//
// 它在每个入口请求的路径上：只用标准库，不连数据库，桶在进程里（重启后是满的）。
// 这一跳是双向 TLS，只有 --gateway-identity 这一个工作负载身份能调。--limits 是必须的：
// 文件里没有秘密；启动时读不成就不启动，之后文件被换掉就重读，新文件读不成就沿用上一份。
//
// 它还拥有一张封禁表（--blocks）和一个管理接口（docs/adr/ADR-0031.md 决策 5、6）：封禁命中答 403 与 CALLER_BLOCKED，
// 不扣额度；管理接口在另一个监听（--admin-listen）上，也是双向 TLS，只认 --admin-identity 一个身份（控制台的证书，
// 不是网关的），可以列、加、删封禁，读限额、按规则改限额，每次写都要操作者与理由，并追加一行到 --changes-log。
// 管理口验客户端用 --admin-client-ca（运维控制台的客户端 CA，几个池共同信它，只为控制台的身份）；不给时用 --client-ca。
// GET /v1/ops/changes 读回最近的改动记录，改动记录文件本身仍是 0600。
//
// 给了 --grants（docs/adr/ADR-0045.md）还管哪个客户能调哪些接口：接口没有对它开通的答 403 与 ROUTE_NOT_ALLOWED，不扣额度。
// 没给就没有这一层，谁都能调应用的全部接口。
// 限额文件与封禁文件、接口权限文件、改动记录要放在同一个它可写的目录里（写靠临时文件改名）。
//
// gateway-limiter check --limits FILE 只检查限额文件、不监听：退出码 0 是文件能被启动，1 是不能。
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"go.idp.xyz/idp-gateway/internal/ingresslimit/adapters/filestore"
	"go.idp.xyz/idp-gateway/internal/ingresslimit/adapters/httpapi"
	"go.idp.xyz/idp-gateway/internal/ingresslimit/application"
	"go.idp.xyz/idp-gateway/internal/ingresslimit/ports"
	"go.idp.xyz/idp-gateway/internal/platform/stopsignal"
	"go.idp.xyz/idp-gateway/internal/platform/workloadtls"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "check" {
		os.Exit(check(os.Args[2:], os.Stdout, os.Stderr))
	}
	ctx, stop := stopsignal.NotifyContext(context.Background())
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
	blocks          string
	grants          string
	changesLog      string
	adminListen     string
	adminIdentity   string
	adminClientCA   string
}

// check 是 `gateway-limiter check --limits FILE`：用服务启动时读限额文件的同一条路径检查它，不监听、不写任何东西。
// install.sh layout 在把文件换进限流服务的目录之前用它，坏文件在装的时候就露出来，不等到 start。
func check(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("gateway-limiter check", flag.ContinueOnError)
	flags.SetOutput(stderr)
	path := flags.String("limits", "", "限额文件")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if *path == "" || flags.NArg() > 0 {
		fmt.Fprintln(stderr, "usage: gateway-limiter check --limits FILE")
		return 2
	}
	version, rules, err := filestore.Check(*path)
	if err != nil {
		fmt.Fprintln(stderr, "gateway-limiter check:", err)
		return 1
	}
	fmt.Fprintf(stdout, "ok: version %s, %d rules\n", version, rules)
	return 0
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
	add(&o.blocks, "blocks", "封禁文件（JSON：entries），0600；启动时读不成就不启动。没有封禁是写着 {\"entries\":[]} 的文件，不是没有文件")
	add(&o.changesLog, "changes-log", "改动记录（JSONL，0600），管理接口每次写追加一行；所在目录要对本服务可写")
	add(&o.adminListen, "admin-listen", "管理接口的监听地址，host:port，与 --listen 不同；双向 TLS")
	add(&o.adminIdentity, "admin-identity", "管理接口唯一认的工作负载身份（控制台证书里的 URI），不能是网关的身份")
	// 管理口验客户端用哪张 CA：不给就是 --client-ca（以前的样子）；给了就只信这一张，网关一路的 CA 在这里不被信任。
	// 它不是必填：必填的表在 add 里，这个另登。
	flags.StringVar(&o.adminClientCA, "admin-client-ca", "", "管理接口验客户端证书的 CA（PEM，运维控制台的客户端 CA）；不给则用 --client-ca。"+
		"给了之后管理口只信它，网关一路的 CA 签的证书上不了管理口，它签的证书也上不了网关一路")
	// 接口权限也不是必填：以前装的池没有这个文件，换上新程序照样要起得来。
	flags.StringVar(&o.grants, "grants", "", "接口权限文件（JSON：version 与 entries），0600；不给就不按接口管，谁都能调应用的全部接口。"+
		"给了而启动时读不成就不启动。谁也没有限制是写着 {\"version\":\"0\",\"entries\":[]} 的文件，不是没有文件")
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
	if o.adminIdentity == o.gatewayIdentity {
		return o, errors.New("--admin-identity must not be the gateway identity: the console and the gateway are two callers")
	}
	return o, nil
}

// run 启动服务，直到 ctx 取消。ready 非 nil 时在开始接受连接前被调用一次，给出两个监听的地址。
func run(ctx context.Context, args []string, output io.Writer, ready func(gateway, admin net.Addr)) error {
	o, err := parse(args, output)
	if err != nil {
		return err
	}
	logger := slog.New(slog.NewJSONHandler(output, nil))

	limits, err := filestore.Load(o.limits, logger)
	if err != nil {
		return err
	}
	blocks, err := filestore.LoadBlocks(o.blocks, logger)
	if err != nil {
		return err
	}
	// 没有配时两处都要传真的 nil，不能是装着空指针的接口
	var grants ports.Grants
	var grantStore ports.GrantStore
	restricted := 0
	if o.grants != "" {
		loaded, err := filestore.LoadGrants(o.grants, logger)
		if err != nil {
			return err
		}
		grants, grantStore, restricted = loaded, loaded, loaded.Current().Len()
	}
	changes, err := filestore.OpenChangeLog(o.changesLog)
	if err != nil {
		return err
	}
	// 两个监听各自一份 TLS 配置、一个 http.Server：管理接口的慢连接占不到网关那一路的连接，两边的超时也各自定。
	gatewayTLS, err := workloadtls.ServerConfigWithLogger(o.tlsCert, o.tlsKey, o.clientCA, logger)
	if err != nil {
		return err
	}
	adminCA := o.adminClientCA
	if adminCA == "" {
		adminCA = o.clientCA
	}
	adminTLS, err := workloadtls.ServerConfigWithLogger(o.tlsCert, o.tlsKey, adminCA, logger)
	if err != nil {
		return err
	}
	gatewayHandler := httpapi.New(application.New(limits, blocks, grants), o.gatewayIdentity, logger)
	adminHandler := httpapi.NewAdmin(application.NewAdmin(limits, blocks, grantStore, changes), o.adminIdentity, logger)
	gatewayListener, err := net.Listen("tcp", o.listen)
	if err != nil {
		return err
	}
	adminListener, err := net.Listen("tcp", o.adminListen)
	if err != nil {
		_ = gatewayListener.Close()
		return err
	}
	newServer := func(handler http.Handler, config *tls.Config) *http.Server {
		return &http.Server{
			Handler:           handler,
			TLSConfig:         config,
			ReadHeaderTimeout: 5 * time.Second,
			ReadTimeout:       10 * time.Second,
			WriteTimeout:      15 * time.Second,
			IdleTimeout:       60 * time.Second,
			MaxHeaderBytes:    64 << 10,
			ErrorLog:          log.New(&serverLogWriter{logger: logger}, "", 0),
		}
	}
	gatewayServer, adminServer := newServer(gatewayHandler, gatewayTLS), newServer(adminHandler, adminTLS)
	logger.Info("gateway-limiter listening", "addr", gatewayListener.Addr().String(), "admin_addr", adminListener.Addr().String(),
		"limits_version", limits.Version(), "rules", limits.Len(), "blocks", blocks.Current().Len(), "grants_configured", o.grants != "", "grants", restricted,
		"gateway_identity", o.gatewayIdentity, "admin_identity", o.adminIdentity, "admin_client_ca_separate", o.adminClientCA != "")
	if ready != nil {
		ready(gatewayListener.Addr(), adminListener.Addr())
	}

	served := make(chan error, 2)
	go func() { served <- gatewayServer.ServeTLS(gatewayListener, "", "") }()
	go func() { served <- adminServer.ServeTLS(adminListener, "", "") }()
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
	if err := errors.Join(gatewayServer.Shutdown(shutdown), adminServer.Shutdown(shutdown)); err != nil {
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
