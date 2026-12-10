package application

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
)

// bodiesTimeout：一次找正文最多花多久。带正文的一天很大时是秒的量级（ADR-0033 量到的第 28 条），读不完就当读不了。
const bodiesTimeout = 12 * time.Second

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
		first, next := cutPart(m.Text, 0, domain.DefaultBodyPart)
		side.Body = &first
		side.BodyTotal, side.BodyShown, side.BodyMore = len(m.Text), len(first), next >= 0
		side.BodyMasked, side.MaskedCount, side.DigitHint = m.Count > 0, m.Count, m.Hint()
	}
	return side
}

// cutPart 从遮过的文字 text 的 offset 起取至多 limit 个字节：在字符的边界上断（不把一个 UTF-8 字符断开），也不断在一个遮住的值
// 里面（MaskStart 与 MaskEnd 之间，页面靠它们标出遮住的值；断在里面，下一段开头就没有起始标记了）。返回这一段和下一段的起点（没有了是 -1）。
// offset 必须是字符的开头；limit 至少 MinBodyPart（所以一定往前走）。遮罩是对整份做的，这里只是切输出，所以各段接起来就是整份。
func cutPart(text string, offset, limit int) (string, int) {
	if offset >= len(text) {
		return "", -1
	}
	end := offset + limit
	if end >= len(text) || end < offset {
		return text[offset:], -1
	}
	for end > offset && !utf8.RuneStart(text[end]) {
		end--
	}
	if end == offset { // limit 比一个字符还小：至少给一个字符，一定往前走
		for end++; end < len(text) && !utf8.RuneStart(text[end]); end++ {
		}
	}
	seg := text[offset:end]
	if ls := strings.LastIndex(seg, string(MaskStart)); ls > strings.LastIndex(seg, string(MaskEnd)) { // 断在遮住的值里
		if ls > 0 {
			end = offset + ls
		} else if i := strings.Index(text[offset:], string(MaskEnd)); i >= 0 {
			end = offset + i + len(string(MaskEnd))
		} else {
			end = len(text)
		}
	}
	if end >= len(text) {
		return text[offset:], -1
	}
	return text[offset:end], end
}

// RequestBodyPart 取一个请求的一个方向的遮过的正文的一段（GET /v1/requests/body）。只有操作员（正文文字只给操作员，查看者 403）；
// 给的永远是遮过的；整份没遮的只有 RevealBody 给，而且要写审计。offset 与 limit 的意思见 cutPart；limit 缺省是 DefaultBodyPart。
// 每次都是读一遍、遮一遍整份再切（遮罩要上下文，从中间的一段是遮不了的）：2 MiB 的正文约 90 毫秒。
func (s *Service) RequestBodyPart(ctx context.Context, who Principal, poolName, ts, reqID, side string, offset, limit int) (domain.BodyPart, error) {
	if !who.Role.CanWrite() {
		return domain.BodyPart{}, ErrForbidden
	}
	if side != "req" && side != "resp" {
		return domain.BodyPart{}, fmt.Errorf("%w: side must be req or resp", ErrBadRequest)
	}
	if limit == 0 {
		limit = domain.DefaultBodyPart
	}
	if offset < 0 || limit < domain.MinBodyPart || limit > domain.MaxBodyPart {
		return domain.BodyPart{}, fmt.Errorf("%w: offset or limit out of range", ErrBadRequest)
	}
	if !validReqID(reqID) {
		return domain.BodyPart{}, fmt.Errorf("%w: req_id", ErrBadRequest)
	}
	p, err := s.pool(poolName, "")
	if err != nil {
		return domain.BodyPart{}, err
	}
	if p.LogRoot == "" || s.Bodies == nil {
		return domain.BodyPart{}, fmt.Errorf("%w: pool %q has no log_root", ErrNotConfigured, p.Name)
	}
	at, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return domain.BodyPart{}, fmt.Errorf("%w: ts is not RFC 3339", ErrBadRequest)
	}
	out := domain.BodyPart{State: domain.BodiesOK, ReqID: reqID, Side: side, Offset: offset}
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
	m := MaskBody(chosen.Body, contentTypeOf(chosen.Headers), chosen.BodyTrunc)
	out.Total = len(m.Text)
	if offset > len(m.Text) || (offset < len(m.Text) && !utf8.RuneStart(m.Text[offset])) {
		return domain.BodyPart{}, fmt.Errorf("%w: offset is not the start of a character", ErrBadRequest)
	}
	text, next := cutPart(m.Text, offset, limit)
	out.Text = &text
	if next >= 0 {
		out.Next = &next
	}
	return out, nil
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
