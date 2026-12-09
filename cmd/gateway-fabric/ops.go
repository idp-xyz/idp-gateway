package main

// 给运维控制台的只读状态口（docs/adr/ADR-0032.md 决策 10、工作包 5）：
//
//	--ops-listen <host:port> --ops-client-ca <PEM> --ops-identity <URI>
//
// 三个一起给才开；都不给时与没有这个口一字不差。它是另一个监听，不是在 Fabric 的那个监听上多开一个路径：
// Fabric 那个监听的客户端 CA（--client-ca）只签 Fabric 的工作负载，要让运维控制台的证书过握手就得放宽它
// （两张 CA 并进一个池，任何一张 CA 都能冒充另一边的身份）。另开监听，各认各的 CA、各认各的身份，现有的检查一个字没动。
// 服务端证书沿用 --tls-cert、--tls-key。

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"go.idp.xyz/idp-gateway/internal/fabricpub/adapters/httpapi"
	"go.idp.xyz/idp-gateway/internal/platform/workloadtls"
)

type opsOptions struct {
	listen, clientCA, identity string
}

func (o opsOptions) on() bool { return o.listen != "" }

func addOpsFlags(flags *flag.FlagSet, o *opsOptions) {
	flags.StringVar(&o.listen, "ops-listen", "", "运维控制台的只读状态口的监听地址，host:port，双向 TLS，与 --listen 不同；只提供 "+httpapi.PathOpsStatus+"。与 --ops-client-ca、--ops-identity 一起给；不给就不开")
	flags.StringVar(&o.clientCA, "ops-client-ca", "", "签发运维控制台证书的 CA（PEM），只用于这个口：Fabric 的 CA 签的证书上不了这个口")
	flags.StringVar(&o.identity, "ops-identity", "", "这个口唯一认的工作负载身份（运维控制台证书里的 URI）；必须与 --fabric-identity 不同")
}

func checkOpsOptions(o options) error {
	values := []string{o.ops.listen, o.ops.clientCA, o.ops.identity}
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
		return errors.New("--ops-listen, --ops-client-ca and --ops-identity go together")
	}
	if err := checkListen(o.ops.listen, "--ops-listen"); err != nil {
		return err
	}
	if o.ops.listen == o.listen {
		return errors.New("--ops-listen must differ from --listen")
	}
	if strings.ContainsAny(o.ops.identity, " \t\r\n") || !strings.Contains(o.ops.identity, "://") {
		return errors.New("--ops-identity must be a URI")
	}
	if o.ops.identity == o.fabricIdentity {
		return errors.New("--ops-identity must differ from --fabric-identity: the two ports serve two different callers")
	}
	return nil
}

// startOps 开运维口。没有给参数时什么都不做。返回的 stop 关掉它。
func startOps(ctx context.Context, o options, api httpapi.OpsAPI, logger *slog.Logger) (stop func(), err error) {
	if !o.ops.on() {
		return func() {}, nil
	}
	handler, err := httpapi.NewOpsHandler(api, o.ops.identity)
	if err != nil {
		return nil, err
	}
	opsTLS, err := workloadtls.ServerConfigWithLogger(o.tlsCert, o.tlsKey, o.ops.clientCA, logger)
	if err != nil {
		return nil, fmt.Errorf("--ops-client-ca: %w", err)
	}
	listener, err := tls.Listen("tcp", o.ops.listen, opsTLS)
	if err != nil {
		return nil, fmt.Errorf("--ops-listen: %w", err)
	}
	server := &http.Server{
		Handler: handler, TLSConfig: opsTLS, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second,
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	go func() { _ = server.Serve(listener) }()
	return func() { _ = server.Close() }, nil
}
