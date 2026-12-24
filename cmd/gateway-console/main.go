// Command gateway-console 是运维控制台的后端（docs/adr/ADR-0031.md，起源 docs/adr/ADR-0019.md）：
// 总览、请求查询、封禁、限额、改动记录，以及出站池的撤销与封禁。它只管运行，不管定义：不发布路由，
// 不回滚快照，不改任何配置文件，不碰 docker。
//
//	gateway-console --public-origin https://gw.idp.xyz [--base-path /ops] [--listen 127.0.0.1:19100]
//	    --jwks-file <文件> --issuer <URL> --audience <控制台专用受众>
//	    --roles-file <文件> --pools-file <文件> --console-audit <文件>
//	    [--client-cert <文件> --client-key <文件> [--client-ca <文件>]]   操作员客户端证书（运维控制台客户端 CA 签的，一张，
//	                                       限流服务的管理口与 gateway-authz 的操作员口都出示它）；各池服务端证书的 CA 写在池清单里
//	    [--authz <host:port> --authz-name <名字> --tls-ca <文件>]      池清单里出站池没写 authz 时的缺省
//	    [--tls-cert <文件> --tls-key <文件>]                         旧参数：给出站池另用一张证书；不给就用 --client-cert
//	    [--audit-log <文件>] [--ui <目录>] [--timeout 5s] [--log-stale-after 2m]
//	    [--attention-file <文件>]                                    把「需要处理」写给告警程序（gateway-alert，ADR-0037）；不给就不写
//	    [--fabric-url <URL>] [--docs-url <URL>] [--api-base <URL>] [--token-url <URL>]   页面上给人用的几个地址（ADR-0044）
//	    [--docs-pool <入口池> --docs-source <文件> --docs-status <文件>]   客户文档页的自动更新（ADR-0044）：写接口清单，读结果；三项一起给
//	    [--onboard-socket <套接字>]                                  在页面上建客户账号（ADR-0044）：连本机的代建程序；不给就没有
//
// 登录：每个 /v1/ 请求要带访问令牌。oauth2-proxy 以 --pass-access-token 启动时放在发往上游的
// X-Forwarded-Access-Token 里，控制台先认这个头，没有它再认 Authorization: Bearer。控制台自己验 RS256 签名
// （--jwks-file，文件变了就重读）、签发者、受众、exp 与 nbf（容 30 秒），取 sub；X-Forwarded-User 与
// X-Auth-Request-* 一律不读。角色来自 --roles-file（{"operators":[…],"viewers":[…]}，按 sub，
// 文件变了就重读，控制台从不改它）：不在名单上的 sub 连读也是 403，查看者只读，操作员可读可写。
// 文件里可以另有 "names"（sub 到名字），只用来显示，不给权限。
//
// 写请求（POST）要 Origin 恰好等于 --public-origin、Content-Type 是 application/json、理由 1 到 512 字节，
// 否则 400、403 或 415，而且不会有任何下游调用。每个写请求（含出站的撤销与封禁）在 --console-audit 追加一行（0600）。
//
// 基路径：控制台自己认 --base-path 前缀（默认 /ops），代理不剥它：nginx 的 location ^~ /ops/ 与 oauth2-proxy 的
// --proxy-prefix=/ops/oauth2、上游 http://127.0.0.1:19100 都原样转发路径。页面在 /ops/，接口在 /ops/v1/…。
//
// --listen 只能是回环地址上的 host:port，写成 IP，不写主机名。0.0.0.0 和空主机拒掉，进程不监听。
// 回环不是认人的依据：宿主机是共用的，任何本机进程都连得到这个端口，所以"回环上不登录"已经退役，
// 令牌验证对回环上的请求同样要做。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"go.idp.xyz/idp-gateway/internal/egressauthz/adapters/revokerclient"
	"go.idp.xyz/idp-gateway/internal/opsconsole/adapters/files"
	"go.idp.xyz/idp-gateway/internal/opsconsole/adapters/httpapi"
	"go.idp.xyz/idp-gateway/internal/opsconsole/adapters/keeper"
	"go.idp.xyz/idp-gateway/internal/opsconsole/adapters/limiter"
	"go.idp.xyz/idp-gateway/internal/opsconsole/adapters/onboard"
	"go.idp.xyz/idp-gateway/internal/opsconsole/application"
	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
	"go.idp.xyz/idp-gateway/internal/platform/workloadtls"
)

const (
	exitOK    = 0
	exitError = 1
	exitUsage = 2

	defaultListen  = "127.0.0.1:19100"
	defaultBase    = "/ops"
	defaultTimeout = 5 * time.Second
	// defaultRollbackTimeout 比看守的 90 秒多一点。宿主机前面的代理（nginx、oauth2-proxy）读超时默认 60 秒，要同时放宽。
	defaultRollbackTimeout = 100 * time.Second
	keeperTimeout          = 2 * time.Second
	maxConfigBytes         = 1 << 20
	flagMustBeGiven        = "is required"
)

type options struct {
	listen       string
	basePath     string
	publicOrigin string
	ui           string
	auditLog     string
	envLabel     string

	jwksFile, issuer, audience string
	rolesFile, poolsFile       string
	callersFile                string
	consoleAudit               string
	// attentionFile：把「需要处理」写到这个文件，给 gateway-alert 读；空是不写。
	attentionFile string
	// site：页面上给人用的几个地址；都空就不带。
	site httpapi.Site
	// docsPool、docsSource、docsStatus：客户文档页的自动更新，三项一起给或都不给。
	docsPool, docsSource, docsStatus string
	// onboardSocket：代建客户账号的程序（ADR-0044）；空是没有接上。
	onboardSocket string

	clientCert, clientKey, clientCA string

	address, name, cert, key, ca string
	authzSet                     bool

	timeout time.Duration
	// logStaleAfter：gateway-logd 的存活标记多久没动就算日志收集没在跑。
	logStaleAfter time.Duration
	// rollbackTimeout：等看守做完一次回滚最多多久（poolrollback.go）。
	rollbackTimeout time.Duration
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	o, err := parse(args, stderr)
	if err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(stderr, "gateway-console:", err)
		}
		return exitUsage
	}
	log := slog.New(slog.NewTextHandler(stderr, nil))
	service, handler, err := assemble(o, log)
	if err != nil {
		fmt.Fprintln(stderr, "gateway-console:", err)
		return exitError
	}
	listener, err := net.Listen("tcp", o.listen)
	if err != nil {
		fmt.Fprintln(stderr, "gateway-console:", err)
		return exitError
	}
	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	fmt.Fprintf(stderr, "gateway-console: listening on %s base=%s origin=%s ui=%t\n", listener.Addr(), o.basePath, o.publicOrigin, o.ui != "")
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	errc := make(chan error, 1)
	go func() { errc <- server.Serve(listener) }()
	go sampleKeepers(ctx, service, o.attentionFile, log)
	if service.Docs != nil {
		go syncDocs(ctx, service.Docs, log)
	}
	select {
	case err := <-errc:
		if errors.Is(err, http.ErrServerClosed) {
			return exitOK
		}
		fmt.Fprintln(stderr, "gateway-console:", err)
		return exitError
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdown); err != nil {
		fmt.Fprintln(stderr, "gateway-console:", err)
		return exitError
	}
	return exitOK
}

// sampleEvery 是后台抓一次各池看守的间隔。总览的「需要处理」里带 for: 和「一段时间内增加了多少」的几条要靠样本算
// （internal/opsconsole/application/history.go）；没有人开着页面时也要有样本。只读回环上的指标，不碰别的。
const sampleEvery = 15 * time.Second

// attentionFile 不为空时，每次抓的是整个总览（它也把看守的样本记下），再把「需要处理」写进那个文件；为空时与以前一样只抓看守。
func sampleKeepers(ctx context.Context, service *application.Service, attentionFile string, log *slog.Logger) {
	look := service.SampleKeepers
	if attentionFile != "" {
		look = attentionWriter(service, attentionFile, log)
	}
	look(ctx)
	ticker := time.NewTicker(sampleEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			look(ctx)
		}
	}
}

// attentionWriter 看一遍总览，把「需要处理」写给告警程序。写不成不影响控制台：记一条日志（接连写不成只记第一次），
// 告警程序那边会因为文件不再更新而出声。
func attentionWriter(service *application.Service, path string, log *slog.Logger) func(context.Context) {
	file, failing := files.NewAttentionFile(path), false
	return func(ctx context.Context) {
		report := service.Report(ctx)
		if ctx.Err() != nil { // 正在停：读到一半的总览满是「读不到」，不能当真
			return
		}
		err := file.Write(report, service.Clock.Now())
		if err != nil && !failing {
			log.Error("the attention file for gateway-alert was not written", "error", err.Error())
		} else if err == nil && failing {
			log.Info("the attention file for gateway-alert is written again")
		}
		failing = err != nil
	}
}

// onboardTimeout：建一个账号最多等多久。
const onboardTimeout = 75 * time.Second

// docsEvery 是看在用的发布和限额变没变的间隔；没变就什么也不写。
const docsEvery = 30 * time.Second

// syncDocs 把「现在对外开放了什么」写给写客户文档页的程序（ADR-0044）。读不到、写不成都不影响控制台，网上那一页照旧：记一条日志，接连不成只记第一次。
func syncDocs(ctx context.Context, docs *application.Docs, log *slog.Logger) {
	ticker := time.NewTicker(docsEvery)
	defer ticker.Stop()
	for failing := false; ; {
		err := docs.Look(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil && !failing {
			log.Warn("the interface list for the documentation page was not refreshed", "error", err.Error())
		} else if err == nil && failing {
			log.Info("the interface list for the documentation page is refreshed again")
		}
		failing = err != nil
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// build 把适配器接成处理器。读不成的配置在这里就报错，进程不监听。
func build(o options, log *slog.Logger) (http.Handler, error) {
	_, handler, err := assemble(o, log)
	return handler, err
}

// assemble 同 build，另把用例集合也给出来：run 要用它隔一阵抓一次看守（sampleEvery）。
func assemble(o options, log *slog.Logger) (*application.Service, http.Handler, error) {
	pools, err := readPools(o.poolsFile)
	if err != nil {
		return nil, nil, err
	}
	keys, err := files.OpenKeys(o.jwksFile, log)
	if err != nil {
		return nil, nil, err
	}
	roles, err := files.OpenRoles(o.rolesFile, log)
	if err != nil {
		return nil, nil, err
	}
	journal, err := files.OpenJournal(o.consoleAudit)
	if err != nil {
		return nil, nil, err
	}
	ingress := false
	for _, p := range pools {
		ingress = ingress || p.Kind == domain.KindIngress
	}
	var limiterClient *limiter.Client
	if ingress {
		if o.clientCert == "" || o.clientKey == "" {
			return nil, nil, errors.New("--client-cert and --client-key are required: the pool list has an ingress pool")
		}
		if limiterClient, err = limiter.New(pools, o.clientCert, o.clientKey, o.clientCA, o.timeout); err != nil {
			return nil, nil, err
		}
	} else {
		limiterClient, _ = limiter.New(nil, "", "", "", o.timeout)
	}
	revoker, err := buildRevokers(o, pools)
	if err != nil {
		return nil, nil, err
	}
	detail, err := buildPoolDetail(o, pools)
	if err != nil {
		return nil, nil, err
	}
	var docs *application.Docs
	if o.docsPool != "" {
		if docs, err = application.NewDocs(pools, o.docsPool, detail, limiterClient, files.NewDocsFiles(o.docsSource, o.docsStatus)); err != nil {
			return nil, nil, err
		}
	}
	service := application.New(application.Config{
		Verifier: domain.Verifier{Issuer: o.issuer, Audience: o.audience},
		Pools:    pools, Keys: keys, Roles: roles,
		Keeper: keeper.New(keeperTimeout), Certs: files.Certs{}, Logs: logReader{}, Bodies: bodiesReader{}, Stats: statsReader{}, LogStaleAfter: o.logStaleAfter,
		Limiter: limiterClient, Revoker: revoker, Journal: journal, Clock: files.SystemClock{}, Log: log,
		Callers: files.OpenCallers(o.callersFile, log), Docs: docs,
	})
	rollback, err := buildPoolRollback(o, pools, journal, log)
	if err != nil {
		return nil, nil, err
	}
	var onboarding *application.Onboarding
	if o.onboardSocket != "" {
		onboarding = application.NewOnboarding(pools, detail, onboard.New(o.onboardSocket, onboardTimeout), journal, files.SystemClock{}, log)
		o.site.Onboarding = true
	}
	api := httpapi.New(httpapi.Options{Onboarding: onboarding, Service: service, PublicOrigin: o.publicOrigin, AuditLog: o.auditLog, EnvironmentLabel: o.envLabel, Site: o.site, Log: log, PoolDetail: detail,
		PoolRollback: rollback, RollbackTimeout: o.rollbackTimeout})
	s := &server{api: api, base: o.basePath}
	if o.ui != "" {
		s.ui = &uiHandler{root: o.ui}
	}
	return service, s, nil
}

// buildRevokers 为每个有操作员口的出站池建客户端：出示控制台的那一张客户端证书（--client-cert，操作员 CA 签的），
// 按这个池自己的 CA（池清单里的 authz.ca，没写用 --tls-ca）和名字验这个池的服务端证书。
// 旧的 --tls-cert/--tls-key 给了就用它们（旧装法里撤销者证书是池的 CA 签的另一张）。
func buildRevokers(o options, pools []domain.Pool) (*revokers, error) {
	out := &revokers{byPool: map[string]*revokerclient.Client{}}
	cert, key := o.clientCert, o.clientKey
	if o.cert != "" {
		cert, key = o.cert, o.key
	}
	for _, p := range pools {
		if p.Kind != domain.KindEgress {
			continue
		}
		address, name, ca := o.address, o.name, o.ca
		if p.Authz != nil {
			address, name = p.Authz.Address, p.Authz.ServerName
			if p.Authz.CA != "" {
				ca = p.Authz.CA
			}
		}
		if address == "" {
			continue
		}
		if cert == "" || key == "" || ca == "" {
			return nil, fmt.Errorf("pool %s has a gateway-authz address: --client-cert, --client-key and a CA (authz.ca in the pool list, or --tls-ca) are required", p.Name)
		}
		tlsConfig, err := workloadtls.ClientConfig(cert, key, ca, name)
		if err != nil {
			return nil, fmt.Errorf("pool %s: %w", p.Name, err)
		}
		client, err := revokerclient.New(revokerclient.Config{Address: address, TLS: tlsConfig, Timeout: o.timeout})
		if err != nil {
			return nil, err
		}
		out.byPool[p.Name] = client
	}
	return out, nil
}

func readPools(path string) ([]domain.Pool, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("--pools-file: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() > maxConfigBytes {
		return nil, errors.New("--pools-file must be a regular file under 1 MiB")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("--pools-file: %w", err)
	}
	return domain.ParsePools(raw)
}

func parse(args []string, stderr io.Writer) (options, error) {
	var o options
	flags := flag.NewFlagSet("gateway-console", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&o.listen, "listen", defaultListen, "监听地址，只能是回环 IP 加端口，例如 127.0.0.1:19100")
	flags.StringVar(&o.basePath, "base-path", defaultBase, "控制台在公网来源下的路径前缀，不带结尾的斜杠；代理不剥它")
	flags.StringVar(&o.publicOrigin, "public-origin", "", "写请求的 Origin 必须恰好等于它，例如 https://gw.idp.xyz")
	flags.StringVar(&o.ui, "ui", "", "静态页面目录，通常是 console/dist。不给则只有 /v1 接口。必须是目录，不能是符号链接")
	flags.StringVar(&o.auditLog, "audit-log", "", "gateway-authz 的审计 JSONL（只读）。不给则 GET /v1/audit 是 404。文件须是普通文件且组和其他人不可读")
	flags.StringVar(&o.envLabel, "environment-label", "", "页面上显示的环境标识，例如 沙箱环境；最多 32 个字，只许字母、数字、空格和 - _ . · : / ( )。不给就不显示")
	flags.StringVar(&o.jwksFile, "jwks-file", "", "登录签发者的 JWKS 文件（gateway-control sync-jwks 维护），变了就重读")
	flags.StringVar(&o.issuer, "issuer", "", "令牌的 iss，精确相等")
	flags.StringVar(&o.audience, "audience", "", "令牌的 aud 里必须有它：一个只给控制台的受众，不与网关的受众共用")
	flags.StringVar(&o.rolesFile, "roles-file", "", "角色名单（JSON，operators 与 viewers 按 sub），变了就重读；不许组或其他人可写")
	flags.StringVar(&o.poolsFile, "pools-file", "", "池清单（JSON 数组）")
	flags.StringVar(&o.callersFile, "callers-file", "", "调用方名单（JSON，onboard_client.py export-callers 导出），可选：不给就是没有名单；变了就重读，读不成沿用上一份；不许组或其他人可写")
	flags.StringVar(&o.attentionFile, "attention-file", "", "把「需要处理」每 15 秒写到这个文件，给告警程序（gateway-alert，ADR-0037）读；可选，不给就不写。目录要能写")
	flags.StringVar(&o.site.FabricURL, "fabric-url", "", "API Fabric 的地址，「发布接口」页给一个去那里的链接；可选")
	flags.StringVar(&o.site.DocsURL, "docs-url", "", "客户文档页的地址，页面上给一个链接；可选")
	flags.StringVar(&o.site.APIBase, "api-base", "", "对外的地址，写进给客户的说明，例如 https://api.idp.xyz；可选")
	flags.StringVar(&o.site.TokenURL, "token-url", "", "客户取令牌的地址，写进给客户的说明；可选")
	flags.StringVar(&o.docsPool, "docs-pool", "", "客户文档页写的是哪个入口池（ADR-0044）；与 --docs-source、--docs-status 一起给")
	flags.StringVar(&o.docsSource, "docs-source", "", "把在用的接口清单写到这个文件，给 docs_site.py 读；目录要能写")
	flags.StringVar(&o.docsStatus, "docs-status", "", "docs_site.py 写的结果，只读")
	flags.StringVar(&o.onboardSocket, "onboard-socket", "", "代建客户账号的程序的 unix 套接字（onboard_helper.py，ADR-0044）；可选，不给就没有这个功能")
	flags.StringVar(&o.consoleAudit, "console-audit", "", "控制台自己的审计文件 console-audit.jsonl，追加，0600")
	flags.StringVar(&o.clientCert, "client-cert", "", "操作员客户端证书（运维控制台客户端 CA 签的，身份 spiffe://idp.xyz/ops-console）：访问各池限流服务的管理口和 gateway-authz 的操作员口")
	flags.StringVar(&o.clientKey, "client-key", "", "上面证书的私钥")
	flags.StringVar(&o.clientCA, "client-ca", "", "验证限流服务证书的 CA；池清单里某个池自己写了 limiter.ca 的以它为准（每个池有自己的 CA）")
	flags.StringVar(&o.address, "authz", "", "gateway-authz 的地址，host:port；池清单里出站池没写 authz 时用它。和证书三个参数一起给，或不给")
	flags.StringVar(&o.name, "authz-name", "", "验证 gateway-authz 证书时要对上的名字")
	flags.StringVar(&o.cert, "tls-cert", "", "旧参数：访问 gateway-authz 撤销者口用的证书（PEM）；不给就用 --client-cert")
	flags.StringVar(&o.key, "tls-key", "", "旧参数：上面那张证书的私钥（PEM）")
	flags.StringVar(&o.ca, "tls-ca", "", "验证 gateway-authz 证书的 CA（PEM）；池清单里某个池自己写了 authz.ca 的以它为准")
	flags.DurationVar(&o.logStaleAfter, "log-stale-after", domain.AliveStaleAfter, "gateway-logd 的存活标记（<log_root>/_logd/alive.json，它每 5 秒写一次）多久没动就算日志收集没在跑，总览里报「要留意」；10 秒到 1 小时")
	flags.DurationVar(&o.timeout, "timeout", defaultTimeout, "向下游发一次请求最多等多久")
	flags.DurationVar(&o.rollbackTimeout, "rollback-timeout", defaultRollbackTimeout, "池回滚：等看守做完一次回滚最多多久（看守要离线加载、换上去、等网关回读）；到时没有应答就记成不知道做成没有。要比看守的 --ops-rollback-timeout 长；10 秒到 10 分钟")
	if err := flags.Parse(args); err != nil {
		return o, err
	}
	if flags.NArg() > 0 {
		return o, fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	if o.logStaleAfter < 10*time.Second || o.logStaleAfter > time.Hour {
		return o, errors.New("--log-stale-after must be between 10s and 1h")
	}
	if err := validateListen(o.listen); err != nil {
		return o, err
	}
	for name, v := range map[string]string{"--public-origin": o.publicOrigin, "--jwks-file": o.jwksFile, "--issuer": o.issuer,
		"--audience": o.audience, "--roles-file": o.rolesFile, "--pools-file": o.poolsFile, "--console-audit": o.consoleAudit} {
		if v == "" {
			return o, fmt.Errorf("%s %s", name, flagMustBeGiven)
		}
		if strings.ContainsAny(v, "\r\n") {
			return o, fmt.Errorf("%s must be a single line", name)
		}
	}
	if err := validateOrigin(o.publicOrigin); err != nil {
		return o, err
	}
	if err := validateBase(o.basePath); err != nil {
		return o, err
	}
	if err := validateEnvironmentLabel(o.envLabel); err != nil {
		return o, err
	}
	if strings.ContainsAny(o.attentionFile, "\r\n") {
		return o, errors.New("--attention-file must be a single line")
	}
	for name, v := range map[string]string{"--fabric-url": o.site.FabricURL, "--docs-url": o.site.DocsURL, "--api-base": o.site.APIBase, "--token-url": o.site.TokenURL} {
		if err := validateSiteURL(name, v); err != nil {
			return o, err
		}
	}
	if o.onboardSocket != "" && (!strings.HasPrefix(o.onboardSocket, "/") || strings.ContainsAny(o.onboardSocket, "\r\n")) {
		return o, errors.New("--onboard-socket must be an absolute path")
	}
	if some := o.docsPool + o.docsSource + o.docsStatus; some != "" && (o.docsPool == "" || o.docsSource == "" || o.docsStatus == "" || strings.ContainsAny(some, "\r\n")) {
		return o, errors.New("--docs-pool, --docs-source and --docs-status go together")
	}
	if strings.ContainsAny(o.auditLog, "\r\n") {
		return o, errors.New("--audit-log must be a single line")
	}
	if o.ui != "" {
		if err := checkUIDir(o.ui); err != nil {
			return o, err
		}
	}
	if (o.clientCert == "") != (o.clientKey == "") {
		return o, errors.New("--client-cert and --client-key go together")
	}
	if (o.cert == "") != (o.key == "") {
		return o, errors.New("--tls-cert and --tls-key go together")
	}
	given := 0
	for _, v := range []string{o.address, o.name} {
		if v != "" {
			given++
		}
	}
	if given == 1 {
		return o, errors.New("--authz and --authz-name go together")
	}
	if o.address != "" {
		if host, port, err := net.SplitHostPort(o.address); err != nil || host == "" || port == "" {
			return o, fmt.Errorf("--authz must be host:port, with the host written out; got %q", o.address)
		}
	}
	o.authzSet = o.address != ""
	if o.rollbackTimeout < 10*time.Second || o.rollbackTimeout > 10*time.Minute {
		return o, errors.New("--rollback-timeout must be between 10s and 10m")
	}
	if o.timeout <= 0 {
		return o, errors.New("--timeout must be positive")
	}
	return o, nil
}

// validateOrigin：scheme 加主机（可带端口），没有路径、查询、结尾斜杠。它要与浏览器发的 Origin 逐字相等，
// 所以不做任何规范化：写成什么就比什么。
func validateOrigin(origin string) error {
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.Path != "" || u.RawQuery != "" ||
		u.Fragment != "" || u.User != nil || origin != u.Scheme+"://"+u.Host {
		return fmt.Errorf("--public-origin must look like https://gw.idp.xyz (scheme and host, nothing after), got %q", origin)
	}
	return nil
}

// validateSiteURL：这些地址会成为页面上的链接、写进给客户的说明，所以只收完整的 https 地址，不带用户名、查询和片段。空是合法的。
func validateSiteURL(name, raw string) error {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(raw, " \t\r\n\"'<>\\") {
		return fmt.Errorf("%s must be a complete https:// address without a query or a fragment, got %q", name, raw)
	}
	return nil
}

// maxEnvironmentLabel 是环境标识的字数上限（字，不是字节）。
const maxEnvironmentLabel = 32

// validateEnvironmentLabel：环境标识由页面当文本显示，这里仍限住长度与字符，免得一个写错的参数把侧栏撑坏或带进控制字符。
// 空是合法的（不显示）；不许首尾有空格；字符只许字母、数字、空格和 - _ . · : / ( )。
func validateEnvironmentLabel(label string) error {
	if label == "" {
		return nil
	}
	if utf8.RuneCountInString(label) > maxEnvironmentLabel {
		return fmt.Errorf("--environment-label is longer than %d characters", maxEnvironmentLabel)
	}
	if label != strings.TrimSpace(label) {
		return errors.New("--environment-label must not start or end with a space")
	}
	for _, r := range label {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune(" -_.·:/()", r) {
			continue
		}
		return fmt.Errorf("--environment-label has a character that is not allowed: %q", r)
	}
	return nil
}

func validateBase(base string) error {
	if len(base) < 2 || base[0] != '/' || strings.HasSuffix(base, "/") || strings.ContainsAny(base, "?#\\ ") || strings.Contains(base, "//") {
		return fmt.Errorf("--base-path must start with / and not end with /, got %q", base)
	}
	return nil
}

// validateListen 只接受回环 IP 加端口。主机名不解析：localhost 不在这里放行。
// 不合格时调用方还没有 Listen。
func validateListen(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host == "" || port == "" {
		return fmt.Errorf("--listen must be a loopback IP and port, got %q", addr)
	}
	if _, err := net.LookupPort("tcp", port); err != nil {
		return fmt.Errorf("--listen must be a loopback IP and port, got %q", addr)
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("--listen must be a loopback IP and port, got %q", addr)
	}
	return nil
}
