package main

// 看守给运维控制台的只读口（docs/adr/ADR-0032.md 决策 9、工作包 5）。
//
//	--ops-listen <host:port> --ops-client-ca <PEM> --ops-identity <URI> --ops-tls-cert <PEM> --ops-tls-key <PEM>
//
// 五个一起给才开；都不给时 keep 与没有这个口时一字不差。口自己的监听、自己的 TLS 配置：只认运维控制台客户端 CA
// （--ops-client-ca，不是池的 CA）签的证书，处理器再按证书里的身份认，只认 --ops-identity 那一个。它只服务三个读路径
// （发布列表、某一条发布里的路由、两条发布之间路由的增删改），别的路径 404。这一版没有任何写。
//
// 服务端证书要另给：--tls-cert、--tls-key 是发布器的客户端证书（只有 clientAuth），不能拿来当服务端证书。
// 历史用 --history-dir 和 --pool；没给或打不开时这几个读口答 503 history_unavailable，看守照常干活。

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"time"

	"go.idp.xyz/idp-gateway/internal/gatewayconfig/adapters/opsapi"
	"go.idp.xyz/idp-gateway/internal/gatewayconfig/ports"
	"go.idp.xyz/idp-gateway/internal/platform/workloadtls"
)

type opsOptions struct {
	listen, clientCA, identity, tlsCert, tlsKey string
	// 回滚的写路径（keep_rollback.go）：开关和一次最多做多久。
	allowRollback   bool
	rollbackTimeout time.Duration
}

func (o opsOptions) on() bool { return o.listen != "" }

func addOpsFlags(flags *flag.FlagSet, o *opsOptions) {
	flags.StringVar(&o.listen, "ops-listen", "", "运维控制台的只读口的监听地址，host:port，双向 TLS；只提供发布列表、某一条发布的路由、两条发布之间路由的差别。与 --ops-client-ca、--ops-identity、--ops-tls-cert、--ops-tls-key 一起给；不给就不开")
	flags.StringVar(&o.clientCA, "ops-client-ca", "", "签发运维控制台证书的 CA（PEM），只用于这个口：池的 CA 签的证书上不了这个口")
	flags.StringVar(&o.identity, "ops-identity", "", "这个口唯一认的工作负载身份（运维控制台证书里的 URI）")
	flags.StringVar(&o.tlsCert, "ops-tls-cert", "", "这个口的服务端证书（PEM）；--tls-cert 是发布器的客户端证书，不能用")
	flags.StringVar(&o.tlsKey, "ops-tls-key", "", "这个口的服务端私钥（PEM）")
}

// checkOpsFlags：五个参数一起给或一起不给；空值与没给一样（compose 的 ${VAR-} 在没有开关时展开成空串）。
func checkOpsFlags(o options) error {
	values := []string{o.ops.listen, o.ops.clientCA, o.ops.identity, o.ops.tlsCert, o.ops.tlsKey}
	given := 0
	for _, v := range values {
		if v != "" {
			given++
		}
	}
	switch {
	case given == 0:
		return nil
	case given != len(values):
		return errors.New("--ops-listen, --ops-client-ca, --ops-identity, --ops-tls-cert and --ops-tls-key go together")
	}
	if host, port, err := net.SplitHostPort(o.ops.listen); err != nil || host == "" || port == "" {
		return fmt.Errorf("--ops-listen must be host:port, with the host written out; got %q", o.ops.listen)
	}
	if o.metricsListen != "" && o.ops.listen == o.metricsListen {
		return errors.New("--ops-listen must differ from --metrics-listen")
	}
	if strings.ContainsAny(o.ops.identity, " \t\r\n") || !strings.Contains(o.ops.identity, "://") {
		return errors.New("--ops-identity must be a URI")
	}
	return nil
}

// startOps 开操作员口。返回关它的函数；没有给参数时什么都不做。占不了地址、证书读不成就不启动。
func startOps(o options, stderr io.Writer, docker dockerRunner) (stop func(), err error) {
	if !o.ops.on() {
		return func() {}, nil
	}
	tlsConfig, err := workloadtls.ServerConfig(o.ops.tlsCert, o.ops.tlsKey, o.ops.clientCA)
	if err != nil {
		return nil, fmt.Errorf("ops port: %w", err)
	}
	handler, err := opsapi.New(func() (ports.History, error) {
		history, err := openHistoryFor(o)
		if err != nil {
			return nil, err
		}
		if history == nil {
			return nil, opsapi.ErrNoHistory
		}
		return history, nil
	}, o.poolName, o.ops.identity)
	if err != nil {
		return nil, err
	}
	if o.ops.allowRollback {
		handler.WithRollback(rollbackRoller(o, docker), o.ops.rollbackTimeout, log.New(stderr, "gateway-control: ops port: ", 0))
		handler.WithRecordGuard(recordGuard(o, docker))
	}
	listener, err := net.Listen("tcp", o.ops.listen)
	if err != nil {
		return nil, fmt.Errorf("ops port: %w", err)
	}
	server := &http.Server{
		Handler: handler, TLSConfig: tlsConfig, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second,
		ErrorLog: log.New(stderr, "gateway-control: ops port: ", 0),
	}
	go func() { _ = server.ServeTLS(listener, "", "") }()
	return func() { _ = server.Close() }, nil
}
