package application

import (
	"context"
	"fmt"

	"go.idp.xyz/idp-gateway/internal/gatewayconfig/domain"
	"go.idp.xyz/idp-gateway/internal/gatewayconfig/ports"
)

// LogDriverSyslog 是网关容器日志驱动里唯一不靠 OTLP 也有记录的：标准输出的行经 docker 的 syslog 驱动去 gateway-logd。
const LogDriverSyslog = "syslog"

// RecordGuard 是回滚前的一道检查（ADR-0033「没演练过的几条路」）：网关容器的日志驱动是 local 或 none 时（OTLP 的第二阶段），
// 这个池的请求记录只经在跑的配置里的 accessLog.otlp 到 gateway-logd；历史里更早的发布没有它。回到那样的一条，
// 驱动还是 local，从那以后什么都不记，也没有任何一处说一声（2026-12-10 宿主机上入口池就是这样丢了三分半钟）。
//
// 规则：目标没有 otlp、在跑的配置有 otlp、网关容器的驱动不是 syslog，就挡下（Refused，码 would_lose_records，池没有被碰过）。
// 驱动读不到时同样挡下，原因里说读不到：看不见的时候不放行。Override 为真（命令行明说 --allow-losing-records）时不挡，
// 在 Warnings 里写明；看守的口没有这个开关。目标有 otlp、在跑的配置本来就没有 otlp（修复的方向）、驱动是 syslog，都放行，
// 也不去读驱动。
type RecordGuard struct {
	// Driver 为 nil 表示没有办法读驱动（命令行没给项目名）：要用到它时按「读不到」处理。
	Driver   ports.LogDriver
	Override bool
}

// WithRecordGuard 给回滚加上这道检查。没有调用它的发布器（发布、重启、对账）不查。
func (p *Publisher) WithRecordGuard(guard RecordGuard) *Publisher {
	p.recordGuard = &guard
	return p
}

// LosesRecords 判断把 target 换上去会不会让这个池没有请求记录。live 是现在放着的那一份（ok 为假：什么也没有）。
// 返回的 reason 不为空就是挡下的理由；warning 不为空是放行但要说一声。调用的人占着池。
func (g RecordGuard) LosesRecords(ctx context.Context, target, live domain.Snapshot, hasLive bool) (reason, warning string) {
	if target.HasOTLP() || !hasLive || !live.HasOTLP() {
		return "", ""
	}
	var driver string
	var err error
	if g.Driver == nil {
		err = fmt.Errorf("no compose project was given, so the log driver of the gateway container cannot be read")
	} else {
		driver, err = g.Driver.GatewayLogDriver(ctx)
	}
	if err == nil && driver == LogDriverSyslog {
		return "", ""
	}
	what := fmt.Sprintf("the gateway container uses the %q log driver", driver)
	if err != nil {
		what = "the log driver of the gateway container could not be read (" + oneLine(err.Error()) + ")"
	}
	if g.Override {
		return "", "this snapshot has no accessLog.otlp while " + what + ": from now on this pool records no requests (--allow-losing-records)"
	}
	return "this snapshot has no accessLog.otlp, the configuration in use has it, and " + what + ": " +
		"after the rollback nothing would record this pool's requests. Switch the gateway container back to the syslog driver first, " +
		"or roll back to a release that has the otlp channel", ""
}

func oneLine(text string) string {
	out := make([]rune, 0, len(text))
	for _, r := range text {
		if r == '\n' || r == '\r' || r == '\t' {
			r = ' '
		}
		out = append(out, r)
	}
	if len(out) > 200 {
		out = out[:200]
	}
	return string(out)
}

// recordsRefusal 在占着池时做检查；返回真表示结局已经写在 result 里（池没有被碰过）。
func (p *Publisher) recordsRefusal(ctx context.Context, snapshot domain.Snapshot, result *Result) bool {
	if p.recordGuard == nil {
		return false
	}
	live, has, err := p.delivery.Current(ctx)
	if err != nil {
		return false // 读不成文件的，让后面的检查去说
	}
	reason, warning := p.recordGuard.LosesRecords(ctx, snapshot, live, has)
	if warning != "" {
		result.Warnings = append(result.Warnings, warning)
	}
	if reason == "" {
		return false
	}
	result.Outcome, result.Code, result.Reason = OutcomeRefused, CodeWouldLoseRecords, reason
	return true
}
