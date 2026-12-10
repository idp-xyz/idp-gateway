// Command gateway-logd 收 docker 的 syslog 驱动（UDP，回环）送来的日志，只留请求行与判定行，
// 按池、按天写成 JSONL（docs/adr/ADR-0031.md 决策 4）。
//
//	gateway-logd [serve] --listen 127.0.0.1:端口 --dir <目录> --pools 池名,池名 --max-size 5GiB [--retention-days 14]
//	    [--alive-every 5s] [--stats-every 30s] [--settle-lag 6m] [--max-callers 200] …
//	gateway-logd query   --dir <目录> --pool <池> [--since … --until … --subject … --status … --limit N]
//
// 留的是：网关的 request 行、限流服务的 ingress limit 与 ingress limit refused、gateway-authz 的 egress authorization 与
// egress authorization refused；每种行只留 domain/normalise.go 里点名的字段，别的丢掉。落盘前路径里 "?" 起的部分切掉、
// 看着像令牌或私钥的内容换成占位。它不要 root，不碰 docker，只写 --dir；--dir 之外它什么也不读不写。
//
// 流量计数（ADR-0032 工作包 3）：除了天文件，它还在 <目录> 里写三样东西，都是天文件的派生物，缺了坏了能从天文件重算：
//
//	<池>/<日期>.bodies.jsonl  每个带 req_id 的请求一行：请求与应答的头和正文（ADR-0033；算进 --max-size，与天文件同一个保留期）
//	<池>/<日期>.stats.jsonl   每分钟一格（按后端：总数、五类、被拦下的原因、网关 5xx、延迟直方图）和每小时的调用方表
//	_logd/alive.json          存活标记，每 --alive-every 写一次：时间戳、每个池最后一行是什么时候收到的
//	_logd/pending.json        还没定下来的分钟（最近 --settle-lag 之内），每 --stats-every 重算一次
//
// 一分钟结束 --settle-lag（缺省 6 分钟：拼请求的窗口 5 分钟加 1 分钟余量）之后才落盘；起来时在后台对账，不挡收日志：
// 计数文件缺了、坏了的整天从天文件重建，重启前没落盘的分钟补算。计数文件与天文件同保留期、同算进 --max-size。
//
// 日志不是审计证据：UDP 丢了不补，它停着的那段没有记录。退出码：收到 SIGINT 或 SIGTERM 正常结束是 0；参数不对 2；别的错 1。
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"go.idp.xyz/idp-gateway/internal/gatewaylogs/adapters/filestore"
	"go.idp.xyz/idp-gateway/internal/gatewaylogs/adapters/otlp"
	"go.idp.xyz/idp-gateway/internal/gatewaylogs/adapters/udp"
	"go.idp.xyz/idp-gateway/internal/gatewaylogs/application"
	"go.idp.xyz/idp-gateway/internal/gatewaylogs/domain"
)

const (
	// sweepEvery 是隔多久清一次旧的。保留天数是按天算的，所以这个间隔不影响哪些文件会被删，只影响删得多及时；
	// 大小上限另在每次写入时守。
	sweepEvery = 10 * time.Minute
	// statsEvery 是隔多久把计数写一行到标准错误（没有变化时不写）。
	statsEvery = time.Minute
	// defaultRecvBuffer：2026-12-03 量到一次性 20000 行（每行约 260 字节）在 8 MB 的接收缓冲下全部收到；这不是不丢的保证。
	defaultRecvBuffer = 8 << 20
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "query" {
		return runQuery(ctx, args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "serve" {
		args = args[1:]
	}
	return runServe(ctx, args, stderr)
}

type serveOptions struct {
	listen        string
	dir           string
	pools         string
	retentionDays int
	// bodiesRetentionDays：-1 是与 retentionDays 一样（缺省）；ADR-0033 工作包 3
	bodiesRetentionDays int
	maxSize             string
	dirMode             string
	fileMode            string
	recvBuffer          int
	aliveEvery          time.Duration
	statsEvery          time.Duration
	settleLag           time.Duration
	maxCallers          int
	bodyLimit           int64

	otlpListen, otlpTokens        string
	otlpConcurrent                int
	otlpMaxRequest, otlpMaxRecord int64
	otlpReadTimeout               time.Duration
}

func runServe(parent context.Context, args []string, stderr io.Writer) int {
	ctx, stop := context.WithCancel(parent)
	defer stop()
	var o serveOptions
	flags := flag.NewFlagSet("gateway-logd", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&o.listen, "listen", "", "听 UDP 的回环地址，ip:port，必须是 127.0.0.1 或 ::1 这样写明的回环地址（必填）")
	flags.StringVar(&o.dir, "dir", "", "日志目录：<目录>/<池>/<日期>.jsonl（必填）")
	flags.StringVar(&o.pools, "pools", "", "认的池名，逗号分隔（必填）。tag 的池名不在里面的行整行丢掉")
	flags.IntVar(&o.bodiesRetentionDays, "bodies-retention-days", -1, "头与正文文件（和它们的索引）比今天早多于这么多天就删，天文件留着。缺省 -1 是与 --retention-days 一样；可以更短，不能更长（正文没有元数据行没有用）。ADR-0033 决策 6")
	flags.IntVar(&o.retentionDays, "retention-days", 14, "天文件比今天早多于这么多天就删。ADR-0031 问题 3 的答复是请求日志 14 天")
	flags.StringVar(&o.maxSize, "max-size", "", "目录里所有天文件、计数文件（*.stats.jsonl）与 _logd 里的文件加起来的上限，如 5GiB、800MiB（必填）。到了从最旧的一天删起（天文件与它的计数文件一起走）；只剩今天还满就丢新来的行")
	flags.StringVar(&o.dirMode, "dir-mode", "0750", "新建的池目录的权限（八进制）。ADR-0031 决策 4：0750，属组是控制台的账号")
	flags.StringVar(&o.fileMode, "file-mode", "0600", "新建的天文件的权限（八进制）。控制台若是另一个账号，要读得到就改成 0640，并让目录的属组是控制台的账号")
	flags.IntVar(&o.recvBuffer, "recv-buffer", defaultRecvBuffer, "UDP 内核接收缓冲（字节）；0 不设")
	flags.DurationVar(&o.aliveEvery, "alive-every", 5*time.Second, "存活标记（_logd/alive.json）隔多久写一次；控制台据此判断 logd 在不在跑")
	flags.DurationVar(&o.statsEvery, "stats-every", 30*time.Second, "隔多久把新定下来的分钟落盘、重算还没定下来的（_logd/pending.json）")
	flags.DurationVar(&o.settleLag, "settle-lag", application.DefaultSettleLag, "一分钟结束多久之后才落盘。拼请求的窗口是 5 分钟，所以缺省 6 分钟；改小只为测试，更近的分钟之后还会变")
	flags.IntVar(&o.maxCallers, "max-callers", application.DefaultMaxCallers, "每个池每小时的调用方表里留多少个，其余并进「其它」")
	flags.Int64Var(&o.bodyLimit, "body-buffer-limit", domain.DefaultBodyBufferLimit, "网关的 maxBufferSize（字节，缺省 2 MiB）：网关的行里没有正文字段、而 content-length 超过它，bodies 文件里写 too_large（ADR-0033）")
	flags.StringVar(&o.otlpListen, "otlp-listen", "", "OTLP/HTTP 的接收口，ip:端口（ADR-0033 工作包 4），不写就不开。网关在池的网络命名空间里，够不着宿主机的回环，所以写池的网络的网关地址（docker0 的 172.17.0.1:4318 一类）：回环或私有地址，不收通配和公网。要同时写 --otlp-tokens-file")
	flags.StringVar(&o.otlpTokens, "otlp-tokens-file", "", "令牌文件：每行 `池 令牌`（令牌 16 到 128 个字符，A-Z a-z 0-9 _ -），只有 logd 的账号读得到；网关的 OTLP 路径是 /otlp/<池>/<令牌>")
	flags.IntVar(&o.otlpConcurrent, "otlp-max-concurrent", 4, "同时在读的 OTLP 请求数；再多的立刻答 503 加 Retry-After: 1")
	flags.Int64Var(&o.otlpMaxRequest, "otlp-max-request", 1<<30, "一个 OTLP 请求的字节上限（缺省 1 GiB）。网关按条数攒批次（一个 POST 几百条），2 MiB 的正文一批就是几百兆，所以它不是内存的上限，内存由下面的 --otlp-max-record 与并发数定")
	flags.Int64Var(&o.otlpMaxRecord, "otlp-max-record", 0, "一条 OTLP 记录的字节上限；0 取 6 倍 --body-buffer-limit 加 1 MiB（两个方向的正文各最多 3 倍：无效字节在网关里变成三个字节的替换符）。内存的上限是它乘 --otlp-max-concurrent")
	flags.DurationVar(&o.otlpReadTimeout, "otlp-read-timeout", 30*time.Second, "读一个 OTLP 请求（含正文）的时限")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	usage := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "gateway-logd: "+format+"\n", a...)
		return 2
	}
	if flags.NArg() > 0 {
		return usage("unexpected argument %q", flags.Arg(0))
	}
	var missing []string
	for _, r := range []struct{ name, value string }{{"--listen", o.listen}, {"--dir", o.dir}, {"--pools", o.pools}, {"--max-size", o.maxSize}} {
		if r.value == "" {
			missing = append(missing, r.name)
		}
	}
	if len(missing) > 0 {
		return usage("missing required flags: %s", strings.Join(missing, ", "))
	}
	maxBytes, err := parseSize(o.maxSize)
	if err != nil {
		return usage("--max-size: %v", err)
	}
	dirMode, err := parseMode(o.dirMode)
	if err != nil {
		return usage("--dir-mode: %v", err)
	}
	fileMode, err := parseMode(o.fileMode)
	if err != nil {
		return usage("--file-mode: %v", err)
	}
	if o.aliveEvery <= 0 || o.statsEvery <= 0 || o.settleLag <= 0 || o.maxCallers < 1 {
		return usage("--alive-every, --stats-every, --settle-lag must be positive and --max-callers at least 1")
	}
	var pools []string
	for _, p := range strings.Split(o.pools, ",") {
		pools = append(pools, strings.TrimSpace(p))
	}

	var bodiesRetention *int
	if o.bodiesRetentionDays != -1 {
		if o.bodiesRetentionDays < 0 || o.bodiesRetentionDays > o.retentionDays {
			return usage("--bodies-retention-days %d must be between 0 and --retention-days (%d), or -1 for the same: bodies without their request line are of no use", o.bodiesRetentionDays, o.retentionDays)
		}
		bodiesRetention = &o.bodiesRetentionDays
	}
	store, err := filestore.New(filestore.Options{
		Dir: o.dir, RetentionDays: o.retentionDays, BodiesRetentionDays: bodiesRetention, MaxBytes: maxBytes, DirMode: dirMode, FileMode: fileMode,
		Removed: func(pool, day, why string) {
			fmt.Fprintf(stderr, "gateway-logd: removed %s/%s.jsonl (%s)\n", pool, day, why)
		},
	})
	if err != nil {
		return usage("%v", err)
	}
	defer store.Close()
	if o.bodyLimit <= 0 {
		return usage("--body-buffer-limit must be positive")
	}
	ingest, err := application.NewIngest(store, pools, time.Now, application.WithBodyBufferLimit(o.bodyLimit))
	if err != nil {
		return usage("--pools: %v", err)
	}
	var otlpServer *otlp.Server
	var otlpLn net.Listener
	if (o.otlpListen == "") != (o.otlpTokens == "") {
		return usage("--otlp-listen and --otlp-tokens-file go together")
	}
	if o.otlpListen != "" {
		if err := otlp.CheckListen(o.otlpListen); err != nil {
			return usage("%v", err)
		}
		tokens, err := otlp.LoadTokens(o.otlpTokens)
		if err != nil {
			return usage("--otlp-tokens-file: %v", err)
		}
		for p := range tokens {
			if !strings.Contains(","+o.pools+",", ","+p+",") {
				return usage("--otlp-tokens-file names pool %q, which is not in --pools", p)
			}
		}
		if o.otlpMaxRecord == 0 {
			o.otlpMaxRecord = 6*o.bodyLimit + 1<<20
		}
		otlpServer, err = otlp.New(otlp.Config{Tokens: tokens, MaxRequest: o.otlpMaxRequest, MaxRecord: o.otlpMaxRecord, MaxValue: int(3 * o.bodyLimit), MaxConcurrent: o.otlpConcurrent,
			MaxConns: 64, ReadTimeout: o.otlpReadTimeout}, ingest)
		if err != nil {
			return usage("%v", err)
		}
		otlpLn, err = net.Listen("tcp", o.otlpListen)
		if err != nil {
			fmt.Fprintln(stderr, "gateway-logd:", err)
			return 1
		}
		defer otlpLn.Close()
		fmt.Fprintf(stderr, "gateway-logd: OTLP/HTTP on %s for pools %s, at most %d bytes a record, %d requests at a time\n", otlpLn.Addr(), strings.Join(sortedKeys(tokens), ","), o.otlpMaxRecord, o.otlpConcurrent)
	}
	conn, err := udp.Listen(o.listen, o.recvBuffer)
	if err != nil {
		fmt.Fprintln(stderr, "gateway-logd:", err)
		return 1
	}
	defer conn.Close()
	fmt.Fprintf(stderr, "gateway-logd: listening on %s, writing under %s, pools %s, %d days, at most %d bytes\n",
		conn.LocalAddr(), o.dir, strings.Join(pools, ","), o.retentionDays, maxBytes)

	traffic, err := application.NewTraffic(application.TrafficConfig{
		Pools: pools, Files: filestore.NewFiles(store), Now: time.Now, LastLines: ingest.LastLines,
		SettleLag: o.settleLag, MaxCallers: o.maxCallers,
		Log: func(format string, a ...any) { fmt.Fprintf(stderr, "gateway-logd: "+format+"\n", a...) },
	})
	if err != nil {
		return usage("%v", err)
	}
	trafficDone := make(chan struct{})
	go func() {
		defer close(trafficDone)
		traffic.Run(ctx, o.aliveEvery, o.statsEvery)
	}()
	go background(ctx, ingest, store, stderr)
	if otlpServer != nil {
		go func() {
			if err := otlpServer.Serve(ctx, otlpLn); err != nil {
				fmt.Fprintln(stderr, "gateway-logd: otlp:", err)
			}
		}()
	}
	err = udp.Serve(ctx, conn, ingest.Handle)
	stop() // Serve 因别的原因返回时也要让计数停下
	<-trafficDone
	if err != nil {
		fmt.Fprintln(stderr, "gateway-logd:", err)
		return 1
	}
	reportStats(ingest, store, stderr, "stopped")
	return 0
}

// background 隔一阵清一次旧的、报一次计数。开头先清一次：重启之前停了几天的话，过期的文件这时就该走了。
func background(ctx context.Context, ingest *application.Ingest, store *filestore.Store, stderr io.Writer) {
	sweep := func() {
		if _, err := ingest.Sweep(); err != nil {
			fmt.Fprintln(stderr, "gateway-logd: sweep:", err)
		}
	}
	sweep()
	sweepTick, statsTick := time.NewTicker(sweepEvery), time.NewTicker(statsEvery)
	defer sweepTick.Stop()
	defer statsTick.Stop()
	var last application.Stats
	for {
		select {
		case <-ctx.Done():
			return
		case <-sweepTick.C:
			sweep()
		case <-statsTick.C:
			if now := ingest.Stats(); now.Received != last.Received {
				reportStats(ingest, store, stderr, "stats")
				last = now
			}
		}
	}
}

func reportStats(ingest *application.Ingest, store *filestore.Store, stderr io.Writer, kind string) {
	s := ingest.Stats()
	removed := store.BodiesRemoved()
	line, _ := json.Marshal(map[string]any{
		"gateway_logd": kind, "received": s.Received, "kept": s.Kept, "dropped": s.Dropped,
		// query_cut 不是 0：网关的访问日志又带上了查询串（ADR-0029 的 remove 丢了）。
		"query_cut": s.QueryCut, "redacted": s.Redacted,
		// ADR-0033：写进 bodies 文件的行数，和有 req_id 却没写进去的（按原因）。line_split（行太长被 docker 切开）在 dropped 里。
		"bodies_kept": s.BodiesKept, "bodies_dropped": s.BodiesDropped,
		// 工作包 3：删掉的正文文件，按年龄（过了 --bodies-retention-days）与按大小（目录到了 --max-size，正文先走）
		"bodies_removed_by_age": removed.ByAge, "bodies_removed_by_size": removed.BySize,
		// ADR-0033 工作包 4：OTLP 收到的请求数、读出的记录数、整个请求没收下的（按原因）。otlp_copy（在 dropped 里）是标准输出里另有 OTLP 记录的副本。
		"otlp_requests": s.OTLPRequests, "otlp_records": s.OTLPRecords, "otlp_rejected": s.OTLPRejected,
	})
	fmt.Fprintln(stderr, string(line))
}

func parseMode(s string) (fs.FileMode, error) {
	n, err := strconv.ParseUint(s, 8, 32)
	if err != nil || n > 0o777 {
		return 0, fmt.Errorf("%q is not an octal permission such as 0750", s)
	}
	return fs.FileMode(n), nil
}

func parseSize(s string) (int64, error) {
	units := []struct {
		suffix string
		factor int64
	}{{"GiB", 1 << 30}, {"MiB", 1 << 20}, {"KiB", 1 << 10}, {"B", 1}}
	for _, u := range units {
		if num, ok := strings.CutSuffix(s, u.suffix); ok {
			n, err := strconv.ParseInt(strings.TrimSpace(num), 10, 64)
			if err != nil || n <= 0 || n > (1<<62)/u.factor {
				return 0, fmt.Errorf("%q is not a positive size such as 5GiB", s)
			}
			return n * u.factor, nil
		}
	}
	return 0, fmt.Errorf("%q needs a unit: GiB, MiB, KiB or B", s)
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
