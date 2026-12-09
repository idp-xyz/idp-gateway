package application

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"time"
	"unicode"
	"unicode/utf8"

	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
	"go.idp.xyz/idp-gateway/internal/opsconsole/ports"
)

// 池回滚（docs/adr/ADR-0032.md 决策 11，工作包 6）：控制台只发请求，执行的是池的看守（它的操作员口上的
// POST /v1/ops/rollback，与 gateway-control rollback --to 同一段应用层代码）。控制台这一侧管：谁能发（操作员）、
// 理由、Fabric 发布的池不发、没配口的池不发、三种结果分开转给页面、审计。

// 看守的回滚路径，与 internal/gatewayconfig/adapters/opsapi.PathRollback 一致。
const keeperRollbackPath = "/v1/ops/rollback"

// maxBy 与看守的 MaxBy 一致；notePrefix 与它写进历史的备注的开头一致：理由加操作者加开头不能超过历史备注的 512 字节，
// 在这里先查，免得看守拒绝（看守那一侧也查）。
const (
	maxBy       = 128
	notePrefix  = "ops-console ("
	noteMiddle  = "): "
	maxNoteSize = 512
)

// PoolRollback 是回滚这一个用例。
type PoolRollback struct {
	pools   map[string]domain.Pool
	keeper  ports.KeeperWriter
	journal ports.Journal
	clock   ports.Clock
	log     *slog.Logger
}

// NewPoolRollback 构造它。keeper 可以是 nil（所有池都没有配 keeper_ops 时）。
func NewPoolRollback(pools []domain.Pool, keeper ports.KeeperWriter, journal ports.Journal, clock ports.Clock, log *slog.Logger) *PoolRollback {
	r := &PoolRollback{pools: map[string]domain.Pool{}, keeper: keeper, journal: journal, clock: clock, log: log}
	for _, p := range pools {
		r.pools[p.Name] = p
	}
	if r.log == nil {
		r.log = slog.New(slog.NewTextHandler(discard{}, nil))
	}
	return r
}

// RollbackRequest 是页面发来的。
type RollbackRequest struct {
	Pool          string
	To            uint64
	ExpectCurrent uint64
	Reason        string
}

// RollbackReply 是给页面的应答。AuditFailed 为真：下游做成了，控制台的审计行没写成。
type RollbackReply struct {
	Status      int
	Body        json.RawMessage
	AuditFailed bool
}

func refusal(code, detail string) RollbackReply {
	body, _ := json.Marshal(map[string]string{"error": code, "detail": detail})
	return RollbackReply{Status: 422, Body: body}
}

// Rollback 做一次回滚。错误只有 ErrForbidden、ErrBadRequest、ErrUnknownPool：这些都在发给看守之前，也不记审计
// （没有发生改动，也避免谁都能往审计里灌行）。池清单里写了 fabric_status 的池、没写 keeper_ops 的池是 422
// fabric_published、not_configured，同样不发给看守、不记审计。
//
// 发给看守之后，无论结果怎样都追加一行审计，操作名 pool.rollback，target 是目标发布编号，ref 是新的发布编号
// （做成）或原因码（没做成、不知道）。看守答的 result 有三种，分开转给页面：
//
//	done      200  原样
//	rejected  看守的 400 404 409 422，原样（池没被碰过；pool_touched 为真的是换上去没生效、上一份已放回去）
//	其余       502  downstream_unreachable（没拿到应答）或 downstream_error（答了不认识的，或 result 是 unknown）：
//	           不知道做成没有，页面要说「去发布历史里看」
func (s *PoolRollback) Rollback(ctx context.Context, p Principal, req RollbackRequest) (RollbackReply, error) {
	if !p.Role.CanWrite() {
		return RollbackReply{}, ErrForbidden
	}
	if err := domain.ValidateReason(req.Reason); err != nil {
		return RollbackReply{}, fmt.Errorf("%w: %s", ErrBadRequest, err)
	}
	if req.To == 0 || req.ExpectCurrent == 0 {
		return RollbackReply{}, fmt.Errorf("%w: to and expect_current must be release numbers", ErrBadRequest)
	}
	if len(p.Sub) == 0 || len(p.Sub) > maxBy || !plain(p.Sub) {
		return RollbackReply{}, fmt.Errorf("%w: the signed-in subject cannot be recorded in the release history", ErrBadRequest)
	}
	if len(notePrefix)+len(p.Sub)+len(noteMiddle)+len(req.Reason) > maxNoteSize {
		return RollbackReply{}, fmt.Errorf("%w: the reason is too long to be written into the release history together with who gave it", ErrBadRequest)
	}
	if req.Pool == "" {
		return RollbackReply{}, fmt.Errorf("%w: pool is required", ErrBadRequest)
	}
	pool, ok := s.pools[req.Pool]
	if !ok {
		return RollbackReply{}, fmt.Errorf("%w: %q", ErrUnknownPool, req.Pool)
	}
	if pool.FabricStatus != nil {
		return refusal("fabric_published", "this pool is published by Fabric: roll back in Fabric"), nil
	}
	if pool.KeeperOps == nil || s.keeper == nil {
		return refusal("not_configured", "the pool list has no keeper_ops port for this pool"), nil
	}
	payload, _ := json.Marshal(map[string]any{"to": req.To, "reason": req.Reason, "by": p.Sub, "expect_current": req.ExpectCurrent})
	// 操作员的浏览器断开不能取消这一次：看守会把回滚做完，审计不能因此记成「不知道」。Poster 自己的客户端超时仍然限着它。
	reply, err := s.keeper.Post(context.WithoutCancel(ctx), pool.Name, keeperRollbackPath, payload)
	out, result, ref := classifyRollback(reply, err)
	record := domain.AuditRecord{
		Time: s.clock.Now().UTC().Format(time.RFC3339Nano), Sub: p.Sub, Role: string(p.Role), Operation: "pool.rollback",
		Pool: pool.Name, Target: strconv.FormatUint(req.To, 10), Reason: req.Reason, Result: result, Ref: ref,
	}
	if err == nil {
		record.DownstreamStatus = reply.Status
	}
	if err := s.journal.Append(record); err != nil {
		s.log.Error("console audit line not written", "operation", "pool.rollback", "pool", pool.Name, "error", err.Error())
		out.AuditFailed = true
	}
	return out, nil
}

func plain(text string) bool {
	if !utf8.ValidString(text) {
		return false
	}
	for _, r := range text {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// keeperBody 是看守的应答里控制台认的几个字段。
type keeperBody struct {
	Result  string      `json:"result"`
	Error   string      `json:"error"`
	Release json.Number `json:"release"`
}

// classifyRollback 把看守的应答整理成给页面的应答、审计里的 result（ok、refused、failed）和 ref。
func classifyRollback(reply ports.Reply, err error) (RollbackReply, string, string) {
	if err != nil {
		body, _ := json.Marshal(map[string]string{"error": "downstream_unreachable"})
		return RollbackReply{Status: 502, Body: body}, "failed", "downstream_unreachable"
	}
	var parsed keeperBody
	known := json.Valid(reply.Body) && json.Unmarshal(reply.Body, &parsed) == nil
	switch {
	case known && reply.Status == 200 && parsed.Result == "done" && parsed.Release.String() != "":
		return RollbackReply{Status: 200, Body: reply.Body}, "ok", parsed.Release.String()
	case known && parsed.Result == "rejected" && parsed.Error != "" && (reply.Status == 400 || reply.Status == 404 || reply.Status == 409 || reply.Status == 422):
		return RollbackReply{Status: reply.Status, Body: reply.Body}, "refused", parsed.Error
	}
	// 其余：看守说它不知道（result unknown），或答了控制台不认识的（别的状态、不是 JSON、result 对不上状态）。
	// 做成没有不知道：502，下游的正文原样放在 downstream 里。
	inner := reply.Body
	if !json.Valid(inner) {
		inner = []byte("null")
	}
	ref := "downstream_error"
	if known && parsed.Result == "unknown" {
		ref = "unknown"
	}
	body, _ := json.Marshal(map[string]any{"error": "downstream_error", "downstream_status": reply.Status, "downstream": json.RawMessage(inner)})
	return RollbackReply{Status: 502, Body: body}, "failed", ref
}
