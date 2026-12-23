// Command gateway-alert 把运维控制台的「需要处理」发到企业微信的群里（docs/adr/ADR-0037.md）。
//
//	gateway-alert --attention-file <控制台写的状态文件> --state-file <自己的状态> --webhook-file <收信地址>
//	    [--console-url https://gw.idp.xyz/ops/] [--daily-at 09:00] [--repeat 4h] [--hold 1m] [--clear-after 5m]
//	    [--stale-after 2m] [--every 15s]
//	gateway-alert --webhook-file <收信地址> [--console-url …] --test     发一条测试消息就退出
//
// 它是单独的进程，不在控制台里：控制台手里有能改网关的客户端证书，不该再有出公网的路。两边只隔着一个文件，控制台写、这里读。
// 它只有一条往外的路（企业微信），没有任何网关的凭证，不监听任何端口。
//
// 收信地址就是密钥，只从 --webhook-file 读（0600 或 0640），不从命令行收，不写进日志和错误。
// 退出码：收到 SIGINT 或 SIGTERM 正常结束是 0；参数不对 2；别的错 1（--test 没发成也是 1）。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"go.idp.xyz/idp-gateway/internal/opsalert/adapters/files"
	"go.idp.xyz/idp-gateway/internal/opsalert/adapters/wecom"
	"go.idp.xyz/idp-gateway/internal/opsalert/application"
	"go.idp.xyz/idp-gateway/internal/opsalert/domain"
)

const (
	exitOK    = 0
	exitError = 1
	exitUsage = 2
)

type options struct {
	attention, state, webhook string
	consoleURL, dailyAt       string
	every, staleAfter         time.Duration
	policy                    domain.Policy
	test                      bool
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	o, err := parse(args, stderr)
	if err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(stderr, "gateway-alert:", err)
		}
		return exitUsage
	}
	webhook := func() (wecom.Webhook, error) {
		raw, err := files.Secret(o.webhook)
		if err != nil {
			return wecom.Webhook{}, fmt.Errorf("--webhook-file: %w", err)
		}
		return wecom.ParseWebhook(raw)
	}
	// 启动时就读一遍：地址写错了现在就说，不等到出事那天。
	if _, err := webhook(); err != nil {
		fmt.Fprintln(stderr, "gateway-alert:", err)
		return exitError
	}
	sender := wecom.New(webhook)
	if o.test {
		if err := sender.Send(ctx, application.TestMessage(time.Now(), o.consoleURL)); err != nil {
			fmt.Fprintln(stderr, "gateway-alert: the test message was not sent:", err)
			return exitError
		}
		fmt.Fprintln(stdout, "gateway-alert: the test message was sent; look for it in the group")
		return exitOK
	}
	log := slog.New(slog.NewTextHandler(stderr, nil))
	service, err := application.New(application.Config{
		Source: files.Attention{Path: o.attention}, Store: files.State{Path: o.state}, Sender: sender, Clock: files.SystemClock{},
		Log: log, Policy: o.policy, StaleAfter: o.staleAfter, DailyAt: o.dailyAt, ConsoleURL: o.consoleURL,
	})
	if err != nil {
		fmt.Fprintln(stderr, "gateway-alert:", err)
		return exitError
	}
	log.Info("gateway-alert is watching", "attention_file", o.attention, "every", o.every.String(), "daily_at", o.dailyAt)
	ticker := time.NewTicker(o.every)
	defer ticker.Stop()
	for {
		service.Tick(ctx)
		select {
		case <-ctx.Done():
			return exitOK
		case <-ticker.C:
		}
	}
}

func parse(args []string, stderr io.Writer) (options, error) {
	var o options
	flags := flag.NewFlagSet("gateway-alert", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&o.attention, "attention-file", "", "控制台写的状态文件（gateway-console --attention-file），只读")
	flags.StringVar(&o.state, "state-file", "", "告警程序自己的状态：说过哪些、今天的小结发了没有；重启后靠它不重复说。所在目录要能写")
	flags.StringVar(&o.webhook, "webhook-file", "", "企业微信群机器人的收信地址，一行；它就是密钥，文件要 0600 或 0640。变了不用重启")
	flags.StringVar(&o.consoleURL, "console-url", "", "消息末尾「打开控制台」的链接；不给就没有")
	flags.StringVar(&o.dailyAt, "daily-at", "09:00", "每天什么时候发小结，本机时间")
	flags.DurationVar(&o.every, "every", 15*time.Second, "隔多久看一次状态文件；每次最多发一条。5 秒到 5 分钟")
	flags.DurationVar(&o.policy.Hold, "hold", time.Minute, "一件事持续这么久才说。0 到 1 小时")
	flags.DurationVar(&o.policy.ClearAfter, "clear-after", 5*time.Minute, "一件事不见了这么久才算过去。1 分钟到 1 小时")
	flags.DurationVar(&o.policy.Repeat, "repeat", 4*time.Hour, "「要处理」的一直没解决，隔这么久再说一次；0 是不再说，别的要 10 分钟以上")
	flags.DurationVar(&o.staleAfter, "stale-after", 2*time.Minute, "控制台多久没更新状态文件就算它停了（它每 15 秒写一次）。1 分钟到 1 小时")
	flags.BoolVar(&o.test, "test", false, "发一条测试消息就退出")
	if err := flags.Parse(args); err != nil {
		return o, err
	}
	if flags.NArg() > 0 {
		return o, errors.New("unexpected argument; every option is a flag") // 不回显：有人会把收信地址写在这里
	}
	if strings.Contains(o.webhook, "://") {
		return o, errors.New("--webhook-file takes the path of a file that holds the address, not the address itself")
	}
	needed := map[string]string{"--webhook-file": o.webhook}
	if !o.test {
		needed["--attention-file"], needed["--state-file"] = o.attention, o.state
	}
	for name, v := range needed {
		if v == "" {
			return o, fmt.Errorf("%s is required", name)
		}
	}
	if o.consoleURL != "" {
		if u, err := url.Parse(o.consoleURL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
			return o, errors.New("--console-url must look like https://gw.idp.xyz/ops/")
		}
	}
	for _, c := range []struct {
		name          string
		v, least, max time.Duration
		zero          bool
	}{
		{"--every", o.every, 5 * time.Second, 5 * time.Minute, false},
		{"--hold", o.policy.Hold, time.Second, time.Hour, true},
		{"--clear-after", o.policy.ClearAfter, time.Minute, time.Hour, false},
		{"--repeat", o.policy.Repeat, 10 * time.Minute, 7 * 24 * time.Hour, true},
		{"--stale-after", o.staleAfter, time.Minute, time.Hour, false},
	} {
		if c.zero && c.v == 0 {
			continue
		}
		if c.v < c.least || c.v > c.max {
			return o, fmt.Errorf("%s must be between %s and %s", c.name, c.least, c.max)
		}
	}
	if _, err := time.Parse("15:04", o.dailyAt); err != nil || len(o.dailyAt) != 5 {
		return o, errors.New("--daily-at must look like 09:00")
	}
	return o, nil
}
