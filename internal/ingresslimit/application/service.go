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
// 或网关交来的值形状不对（ADR-0028「动代码之前又量的」第 2 条）；CALLER_BLOCKED 是封禁表命中（ADR-0031 决策 5）；
// ROUTE_NOT_ALLOWED 是这个调用方没有开通这个接口（ADR-0045）。
const (
	ReasonAllowed         = "WITHIN_LIMITS"
	ReasonRateLimited     = "RATE_LIMITED"
	ReasonUnauthenticated = "UNAUTHENTICATED"
	ReasonCallerBlocked   = "CALLER_BLOCKED"
	ReasonRouteNotAllowed = "ROUTE_NOT_ALLOWED"
)

// Outcome 是一次判定的结果。拒绝时 Allowed 为 false；RetryAfterSeconds 与 RefusedBy 只在限流拒绝时有。
type Outcome struct {
	DecisionID        string
	Allowed           bool
	Reason            string
	RetryAfterSeconds int
	RefusedBy         string
	// BlockID 只在被封禁时有，是命中的那一项的 id，写进判定日志，方便从一次 403 找到是谁封的。
	BlockID string
	// GrantKind 只在接口没有开通时有：拿来判的是哪一种（subject、tenant 或 default），写进判定日志。
	GrantKind string
}

// Service 做判定。now 与 newID 是测试要换的两个缝。
type Service struct {
	limits ports.Limits
	blocks ports.Blocks
	grants ports.Grants
	now    func() time.Time
	newID  func() string
}

// New 构造 Service。grants 可以是 nil：没有配接口权限的文件，谁都能调应用的全部接口。
func New(limits ports.Limits, blocks ports.Blocks, grants ports.Grants) *Service {
	return &Service{limits: limits, blocks: blocks, grants: grants, now: time.Now, newID: randomDecisionID}
}

// Decide 做一次判定。形状不对的请求没有身份可言，直接拒绝，不碰任何桶。
// 封禁在形状检查之后、限额之前查：被封的请求不扣任何额度，也不建桶（封一个调用方不该顺带烧掉它那份共用的额度）。
// 接口权限在封禁之后、限额之前，同样不扣额度：没有开通的接口怎么调也调不通，不该再占它能调的那些接口的额度。
func (s *Service) Decide(req domain.Request) Outcome {
	out := Outcome{DecisionID: s.newID()}
	if err := domain.ValidateRequest(req); err != nil {
		out.Reason = ReasonUnauthenticated
		return out
	}
	if block, ok := s.blocks.Current().Find(s.now(), req); ok { // control:no-block-check
		out.Reason, out.BlockID = ReasonCallerBlocked, block.ID
		return out
	}
	if s.grants != nil {
		if grant, ok := s.grants.Current().Find(req); ok && !grant.Allows(req.Route, req.Method) {
			out.Reason, out.GrantKind = ReasonRouteNotAllowed, grant.Kind
			return out
		}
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
