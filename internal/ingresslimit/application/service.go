// Package application 是一次限流判定：先看四个值配不配得上去扣额度，再过限额表。
package application

import (
	"crypto/rand"
	"encoding/hex"
	"time"

	"go.idp.xyz/idp-gateway/internal/ingresslimit/domain"
	"go.idp.xyz/idp-gateway/internal/ingresslimit/ports"
)

// 原因码。RATE_LIMITED 与出站相同（ADR-0017）；UNAUTHENTICATED 是令牌验得过却没有（合格的）主体，
// 或网关交来的值形状不对（ADR-0028「动代码之前又量的」第 2 条）。
const (
	ReasonAllowed         = "WITHIN_LIMITS"
	ReasonRateLimited     = "RATE_LIMITED"
	ReasonUnauthenticated = "UNAUTHENTICATED"
)

// Outcome 是一次判定的结果。拒绝时 Allowed 为 false；RetryAfterSeconds 与 RefusedBy 只在限流拒绝时有。
type Outcome struct {
	DecisionID        string
	Allowed           bool
	Reason            string
	RetryAfterSeconds int
	RefusedBy         string
}

// Service 做判定。now 与 newID 是测试要换的两个缝。
type Service struct {
	limits ports.Limits
	now    func() time.Time
	newID  func() string
}

// New 构造 Service。
func New(limits ports.Limits) *Service {
	return &Service{limits: limits, now: time.Now, newID: randomDecisionID}
}

// Decide 做一次判定。形状不对的请求没有身份可言，直接拒绝，不碰任何桶。
func (s *Service) Decide(req domain.Request) Outcome {
	out := Outcome{DecisionID: s.newID()}
	if err := domain.ValidateRequest(req); err != nil {
		out.Reason = ReasonUnauthenticated
		return out
	}
	verdict := s.limits.Current().Allow(s.now(), req)
	if verdict.Allowed {
		out.Allowed, out.Reason = true, ReasonAllowed
		return out
	}
	out.Reason, out.RetryAfterSeconds, out.RefusedBy = ReasonRateLimited, verdict.RetryAfterSeconds, verdict.RefusedBy
	return out
}

// NewDecisionID 给没走到判定的应答（身份不对）也发一个编号，网关的访问日志要用它对账。
func (s *Service) NewDecisionID() string { return s.newID() }

func randomDecisionID() string {
	var b [6]byte
	// crypto/rand.Read 在受支持的平台上不返回错误；万一失败，Go 运行时会直接终止进程。
	_, _ = rand.Read(b[:])
	return "dec-" + hex.EncodeToString(b[:])
}
