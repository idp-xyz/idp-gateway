package main

// 看守的回滚写路径（docs/adr/ADR-0032.md 决策 11，工作包 6）：运维控制台口上的 POST /v1/ops/rollback。
//
//	--ops-allow-rollback [--ops-rollback-timeout 90s]
//
// 默认关：不给时这个路径答 404 rollback_disabled，读路径照常。由 Fabric 发布的池的看守不开它。
// 开它要把 gateway-control rollback 要的东西也给看守：--history-dir、--pool，和离线加载用的
// --image、--staging-publish、--staging-tls-dir、--staging-work-dir、--staging-name、--staging-container-port
// （--staging-read-back-name、--staging-tls-* 与 publish 一样可以另给）。看守做回滚用的是 publish() 同一段装配，
// 与 gateway-control rollback --to 同一个应用层调用（Publisher.RollbackExpecting，多一道占着池之后的核对）。
// 带重启的回滚不做。

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"sort"
	"time"

	"go.idp.xyz/idp-gateway/internal/gatewayconfig/adapters/opsapi"
	"go.idp.xyz/idp-gateway/internal/gatewayconfig/adapters/scratch"
	"go.idp.xyz/idp-gateway/internal/gatewayconfig/application"
	"go.idp.xyz/idp-gateway/internal/gatewayconfig/ports"
)

// addStagingFlags 登记离线加载用的参数。publish、restart、rollback 里它们是必须的（mandatory）；看守里只有开了回滚才要。
func addStagingFlags(flags *flag.FlagSet, o *options, text func(*string, string, string, bool), mandatory bool) {
	text(&o.image, "image", "池里跑的网关镜像，按摘要引用（仓库@sha256:…）；离线加载用同一个", mandatory)
	text(&o.staging.address, "staging-publish", "离线加载用的临时容器，回读口映射到本机的哪个回环地址，host:port", mandatory)
	text(&o.stagingTLSDir, "staging-tls-dir", "挂进临时容器 "+scratch.TLSMount+" 的目录（绝对路径）", mandatory)
	text(&o.stagingWorkDir, "staging-work-dir", "放候选配置的目录（绝对路径），docker 要能挂载它", mandatory)
	text(&o.stagingName, "staging-name", "临时容器的名字", mandatory)
	flags.IntVar(&o.stagingPort, "staging-container-port", 0, "回读口在容器里的端口（由配置里的回读监听决定）")
	text(&o.staging.name, "staging-read-back-name", "临时容器回读口证书上的名字；不设则与 --read-back-name 相同", false)
	text(&o.staging.cert, "staging-tls-cert", "读临时容器回读口用的证书；不设则与 --tls-cert 相同", false)
	text(&o.staging.key, "staging-tls-key", "读临时容器回读口用的私钥；不设则与 --tls-key 相同", false)
	text(&o.staging.ca, "staging-tls-ca", "签发临时容器回读口证书的 CA；不设则与 --tls-ca 相同", false)
	flags.DurationVar(&o.stagingTimeout, "staging-timeout", 20*time.Second, "最多等临时容器里的网关这么久")
}

// addKeepRollbackFlags 登记看守的回滚开关和它要的离线加载参数（后者不是必须的：没开回滚时不看）。
func addKeepRollbackFlags(flags *flag.FlagSet, o *options, text func(*string, string, string, bool)) {
	flags.BoolVar(&o.ops.allowRollback, "ops-allow-rollback", false, "运维控制台口上打开 POST /v1/ops/rollback（回滚到历史里到过 ACTIVE 的一条，不带重启）；默认关，关着时它答 404。要同时给 --history-dir、--pool 和离线加载用的 --image、--staging-*。由 Fabric 发布的池不要开")
	flags.DurationVar(&o.ops.rollbackTimeout, "ops-rollback-timeout", opsapi.DefaultRollbackTimeout, "一次回滚最多做多久（离线加载、换上去、等网关、记历史）；到时没做完的，发布器照常把上一份放回去")
	addStagingFlags(flags, o, text, false)
}

// finishStaging 是离线加载参数的后半：时限，读临时容器的证书要么整套另给要么整套沿用池的，名字的默认。
func finishStaging(o *options) error {
	if o.stagingTimeout <= 0 {
		return errors.New("--staging-timeout must be positive")
	}
	if o.stopTimeout < 0 || o.stopTimeout%time.Second != 0 {
		return errors.New("--stop-timeout must be a whole number of seconds")
	}
	// 读临时容器的证书要么整套另给，要么整套沿用池的：混着用多半是写错了。
	own := 0
	for _, value := range []string{o.staging.cert, o.staging.key, o.staging.ca} {
		if value != "" {
			own++
		}
	}
	switch own {
	case 0:
		o.staging.cert, o.staging.key, o.staging.ca = o.pool.cert, o.pool.key, o.pool.ca
	case 3:
	default:
		return errors.New("--staging-tls-cert, --staging-tls-key and --staging-tls-ca go together")
	}
	if o.staging.name == "" {
		o.staging.name = o.pool.name
	}
	return nil
}

// checkRollbackFlags 在开了 --ops-allow-rollback 时检查它要的东西都给了。没开回滚时给了回滚的参数不算错
// （compose 的变量展开可能给空串），但 --ops-rollback-timeout 要是正的。
func checkRollbackFlags(o *options) error {
	if o.ops.rollbackTimeout <= 0 {
		return errors.New("--ops-rollback-timeout must be positive")
	}
	if !o.ops.allowRollback {
		return nil
	}
	if !o.ops.on() {
		return errors.New("--ops-allow-rollback needs the operator port (--ops-listen and the flags that go with it)")
	}
	var missing []string
	for name, value := range map[string]string{
		"--history-dir": o.historyDir, "--pool": o.poolName, "--image": o.image, "--staging-publish": o.staging.address,
		"--staging-tls-dir": o.stagingTLSDir, "--staging-work-dir": o.stagingWorkDir, "--staging-name": o.stagingName,
	} {
		if value == "" {
			missing = append(missing, name)
		}
	}
	if o.stagingPort == 0 {
		missing = append(missing, "--staging-container-port")
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return fmt.Errorf("--ops-allow-rollback also needs %v (the same as gateway-control rollback)", missing)
	}
	return finishStaging(o)
}

// busyWait 是回滚碰到「池被占着」时最多再等多久：看守自己每个间隔都要占一下池看一眼、对账也占着它读网关，
// 都是很短的事，为它们让操作员重按一次不值得。等不到（别的发布、回滚占着，它们要几秒）就是 busy，不排队。
// 测试里换掉它。
var busyWait = 3 * time.Second

// rollbackRoller 是看守做回滚的那一个函数：每次现装一个发布器（与命令行同一段 publish()），占着池做完。
func rollbackRoller(o options, docker dockerRunner) opsapi.Roller {
	return func(ctx context.Context, request opsapi.RollbackRequest) (application.Result, error) {
		run := o
		run.command, run.rollbackTo, run.rollbackExpect = commandRollback, request.To, request.ExpectCurrent
		run.withRestart, run.note = false, request.Note
		until := time.Now().Add(busyWait)
		for {
			result, err := publish(ctx, run, docker)
			if !errors.Is(err, ports.ErrBusy) || !time.Now().Before(until) {
				return result, err
			}
			select {
			case <-ctx.Done():
				return result, err
			case <-time.After(25 * time.Millisecond):
			}
		}
	}
}
