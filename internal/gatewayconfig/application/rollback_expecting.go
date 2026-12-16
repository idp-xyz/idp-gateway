package application

import (
	"context"
	"errors"
	"fmt"

	"go.idp.xyz/idp-gateway/internal/gatewayconfig/domain"
	"go.idp.xyz/idp-gateway/internal/gatewayconfig/ports"
)

// 回滚被挡下时的原因码（Result.Code）。
const (
	CodeReleaseNotFound = "release_not_found"
	CodeNeverActive     = "never_active"
	CodeAlreadyCurrent  = "already_current"
	CodeCurrentChanged  = "current_changed"
	// CodeWouldLoseRecords：回滚的目标没有 accessLog.otlp，而池的网关容器不用 syslog 驱动：换上去之后这个池的请求一条也不记（records_guard.go）。
	CodeWouldLoseRecords = "would_lose_records"
)

// OutcomeCurrentChanged：回滚的调用方说它看到的在用的那一条是 N，占着池之后核对，历史里此刻在用的不是 N
// （别的发布或回滚在这之间做完了，或者历史里没有在用的）。池没有被碰过，也没有往历史里写任何东西。
// Result.Current 是历史里此刻在用的那一条。只有 RollbackExpecting 返回它。
const OutcomeCurrentChanged Outcome = "CURRENT_CHANGED"

// RollbackExpecting 与 Rollback（不带重启）做的是同一件事，走同一段代码，另外多一道核对：占着池之后、动手之前，
// 历史里此刻在用的那一条（编号最大的 ACTIVE，与运维控制台的发布列表里 current 同一个意思）必须是 expectCurrent，
// 不是就以 OutcomeCurrentChanged 返回，什么都没动。核对在池的锁里做，所以它与别的发布、回滚、看守的对账之间没有空隙。
// expectCurrent 为 0 是调用的错。
func (p *Publisher) RollbackExpecting(ctx context.Context, number, expectCurrent uint64) (Result, error) {
	if expectCurrent == 0 {
		return Result{}, errors.New("gatewayconfig: RollbackExpecting needs the release the caller saw in use")
	}
	return p.rollback(ctx, number, false, expectCurrent)
}

// staleExpectation 在占着池时核对 expectCurrent。不一致时把结局写进 result 并返回真。历史读不成时也返回真，
// 结局是 REFUSED、码 history_unavailable：池没有被碰过。
func (p *Publisher) staleExpectation(ctx context.Context, expect uint64, result *Result) bool {
	if p.history == nil {
		result.Outcome, result.Reason, result.Code = OutcomeRefused, "a rollback needs the release history", "history_unavailable"
		return true
	}
	releases, err := p.history.List(ctx)
	if err != nil {
		result.Outcome, result.Code = OutcomeRefused, "history_unavailable"
		result.Reason = fmt.Sprintf("the release history could not be read, so nothing was done to the pool: %v", err)
		if errors.Is(err, ports.ErrHistoryDamaged) {
			result.Reason = "the release history is damaged, so nothing was done to the pool"
		}
		return true
	}
	last, ok := domain.LastActive(releases)
	if ok && last.Number == expect {
		return false
	}
	result.Outcome, result.Code, result.Current = OutcomeCurrentChanged, CodeCurrentChanged, 0
	if ok {
		result.Current = last.Number
	}
	result.Reason = fmt.Sprintf("the release in use is %d, not the %d the caller saw", result.Current, expect)
	return true
}
