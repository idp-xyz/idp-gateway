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
		if !p.RecordsBodies() {
			out.State = domain.BodiesPoolOff // 池清单说这个池不记：没有 req_id 是因为这个，不是「上线之前」
		}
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

// present 把读到的一个方向变成给这个角色看的样子。查看者：只有事实，没有头和正文的字段。
// 操作员：头、缩短的头、遮过的正文（MaskBody）；整份正文不在这个应答里，要走 RevealBody。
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
		m := MaskBody(in.Body, contentTypeOf(in.Headers), in.BodyTrunc)
		side.Body = &m.Text
		side.BodyMasked, side.MaskedCount, side.DigitHint = m.Count > 0, m.Count, m.Hint()
	}
	return side
}

func contentTypeOf(h map[string]any) string {
	switch v := h["content-type"].(type) {
	case string:
		return v
	case []string:
		if len(v) > 0 {
			return v[0]
		}
	}
	return ""
}

// RevealBody 是「显示完整」：操作员对这一个请求的一个方向要整份正文。先查角色，再按 pool、ts、req_id 找这一行；
// 找不到或者这一侧没有正文，不写审计、不给正文；找到了先写一行审计，写成了才把整份正文放进应答，写不成就不给（ErrAuditNotWritten）。
// 不要理由（决策 8）；也没有次数限制：点一次写一行，页面在请求在路上时把按钮灰掉。
func (s *Service) RevealBody(ctx context.Context, who Principal, poolName, ts, reqID, side string) (domain.RevealedBody, error) {
	if !who.Role.CanWrite() {
		return domain.RevealedBody{}, ErrForbidden
	}
	if side != "req" && side != "resp" {
		return domain.RevealedBody{}, fmt.Errorf("%w: side must be req or resp", ErrBadRequest)
	}
	if !validReqID(reqID) {
		return domain.RevealedBody{}, fmt.Errorf("%w: req_id", ErrBadRequest)
	}
	p, err := s.pool(poolName, "")
	if err != nil {
		return domain.RevealedBody{}, err
	}
	if p.LogRoot == "" || s.Bodies == nil {
		return domain.RevealedBody{}, fmt.Errorf("%w: pool %q has no log_root", ErrNotConfigured, p.Name)
	}
	at, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return domain.RevealedBody{}, fmt.Errorf("%w: ts is not RFC 3339", ErrBadRequest)
	}
	out := domain.RevealedBody{State: domain.BodiesOK, ReqID: reqID, Side: side}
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
		s.Log.Warn("bodies file unreadable", "pool", p.Name, "error", err.Error())
		out.State = domain.BodiesUnreadable
		return out, nil
	}
	chosen := stored.Req
	if side == "resp" {
		chosen = stored.Resp
	}
	if chosen.BodyState != "recorded" {
		out.State = domain.RevealNoBody
		return out, nil
	}
	record := domain.AuditRecord{Time: s.Clock.Now().UTC().Format(time.RFC3339Nano), Sub: who.Sub, Role: string(who.Role),
		Operation: OperationRevealBody, Pool: p.Name, Target: reqID + ":" + side, Result: "ok"}
	if err := s.Journal.Append(record); err != nil {
		s.Log.Error("console audit line not written; the body is not given", "operation", OperationRevealBody, "pool", p.Name, "error", err.Error())
		return domain.RevealedBody{}, ErrAuditNotWritten
	}
	text := chosen.Body
	out.Body, out.BodySize, out.BodyTrunc = &text, chosen.BodySize, chosen.BodyTrunc
	return out, nil
}

// OperationRevealBody 是审计行里的操作名；target 是「req_id:req」或「req_id:resp」。
const OperationRevealBody = "request.body.reveal"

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
