package application

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
)

// bodiesTimeout：一次找正文最多花多久。带正文的一天很大时是秒的量级（ADR-0033 量到的第 28 条），读不完就当读不了。
const bodiesTimeout = 15 * time.Second

// RequestBodies 取一个请求的请求头与正文（ADR-0033 决策 1、8）。ts 与 reqID 来自请求列表里这一条网关行的 ts 与 req_id。
//
// 谁看到什么在这里定，不在页面：操作员得到 FullSide（头、缩短的头、正文），查看者得到 FactsSide
// （头记没记、正文的状态与大小、有没有被截、没记的原因），后者的类型里没有放头和正文的地方。
func (s *Service) RequestBodies(ctx context.Context, who Principal, poolName, ts, reqID string) (domain.RequestBodies, error) {
	if !who.Role.CanRead() {
		return domain.RequestBodies{}, ErrForbidden
	}
	p, err := s.pool(poolName, "")
	if err != nil {
		return domain.RequestBodies{}, err
	}
	if p.LogRoot == "" || s.Bodies == nil {
		return domain.RequestBodies{}, fmt.Errorf("%w: pool %q has no log_root", ErrNotConfigured, p.Name)
	}
	at, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return domain.RequestBodies{}, fmt.Errorf("%w: ts is not RFC 3339", ErrBadRequest)
	}
	view := domain.ViewFacts
	if who.Role == domain.RoleOperator {
		view = domain.ViewFull
	}
	out := domain.RequestBodies{State: domain.BodiesOK, View: view, ReqID: reqID}
	if reqID == "" {
		out.State = domain.BodiesNoReqID
		return out, nil
	}
	if !validReqID(reqID) {
		return domain.RequestBodies{}, fmt.Errorf("%w: req_id", ErrBadRequest)
	}
	ctx, cancel := context.WithTimeout(ctx, bodiesTimeout)
	defer cancel()
	stored, err := s.Bodies.Find(ctx, domain.BodiesKey{Pool: p, Ts: at, ReqID: reqID})
	switch {
	case err == nil:
	case errors.Is(err, domain.ErrBodiesFileMissing):
		out.State = domain.BodiesFileMissing
		return out, nil
	case errors.Is(err, domain.ErrBodiesNotInFile):
		out.State = domain.BodiesNotInFile
		return out, nil
	default:
		s.Log.Warn("bodies file unreadable", "pool", p.Name, "error", err.Error()) // 日志里有原因，应答里没有路径
		out.State = domain.BodiesUnreadable
		return out, nil
	}
	out.Req, out.Resp = present(view, stored.Req), present(view, stored.Resp)
	return out, nil
}

// present 把读到的一个方向变成给这个角色看的样子。个人信息的遮罩（ADR-0033 决策 4、工作包 2）加在这里：
// 操作员的 Body 换成局部遮住的文字、BodyMasked 置真，「显示完整」另走一条写口；查看者的路径不变，它本来就没有正文。
func present(view domain.BodiesView, in domain.StoredSide) any {
	var why *string
	if in.Why != "" {
		w := in.Why
		why = &w
	}
	if view == domain.ViewFacts {
		return domain.FactsSide{HeadersState: in.HeadersState, BodyState: in.BodyState, BodySize: in.BodySize, BodyTrunc: in.BodyTrunc, Why: why}
	}
	side := domain.FullSide{HeadersState: in.HeadersState, Headers: in.Headers, Masked: in.Masked, BodyState: in.BodyState,
		BodySize: in.BodySize, BodyTrunc: in.BodyTrunc, Why: why}
	if side.Headers == nil {
		side.Headers = map[string]any{}
	}
	if side.Masked == nil {
		side.Masked = []domain.MaskedHeader{}
	}
	if in.BodyState == "recorded" {
		text := in.Body
		side.Body = &text
	}
	return side
}

func validReqID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for i, c := range id {
		ok := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || (i > 0 && (c == '-' || c == '_'))
		if !ok {
			return false
		}
	}
	return true
}
