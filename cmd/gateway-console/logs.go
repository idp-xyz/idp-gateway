package main

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	logfiles "go.idp.xyz/idp-gateway/internal/gatewaylogs/adapters/filestore"
	logs "go.idp.xyz/idp-gateway/internal/gatewaylogs/domain"
	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
	"go.idp.xyz/idp-gateway/internal/opsconsole/ports"
)

// logReader 把 gateway-logd 的按天文件接成控制台的 ports.Logs。限界上下文之间不能互相导入，
// 所以这一层胶水在 cmd 里：它是唯一同时认识 gatewaylogs 与 opsconsole 的地方。
type logReader struct{}

var _ ports.Logs = logReader{}

// Search 读一页（internal/gatewaylogs/adapters/filestore 的 Page：从最新的一行往回读，一页读够了就停）。
// 一条请求是网关的一行加上与它同一个 decision_id 的判定行（入口是限流服务的，出站是 gateway-authz 的）；
// 只有判定行的也是一条请求，它的 gateway 是 null。条件都对整条请求判（rows.go），不只看网关行。
func (logReader) Search(ctx context.Context, pool domain.Pool, q domain.LogQuery) (domain.RequestResult, error) {
	source := logs.SourceAuthz
	if pool.Kind == domain.KindIngress {
		source = logs.SourceLimiter
	}
	if q.ScanLimit == 0 {
		q.ScanLimit = domain.MaxScanLines
	}
	pq := logfiles.PageQuery{Pool: pool.Name, Since: q.Since, Until: q.Until, DecisionSource: source, DecisionID: q.DecisionID,
		Keep: keepRow(q), Limit: q.Limit, MaxLines: q.ScanLimit}
	if q.Resume != nil {
		pq.Before = &logfiles.Position{Day: q.Resume.Day, Off: q.Resume.Off}
		pq.BeforeTs, _ = time.Parse(time.RFC3339Nano, q.Resume.Ts)
		if pq.BeforeTs.IsZero() {
			return domain.RequestResult{}, errors.New("bad query: cursor")
		}
	}
	page, err := logfiles.Page(ctx, pool.LogRoot, pq)
	if err != nil {
		return domain.RequestResult{}, err
	}
	result := domain.RequestResult{Requests: make([]domain.RequestRow, 0, len(page.Rows)), MissingDays: page.MissingDays,
		ScanLimitReached: page.BudgetHit, ScannedLines: page.LinesRead}
	if page.Next != nil {
		result.Next = &domain.PageResume{Day: page.Next.Day, Off: page.Next.Off, Ts: page.NextTs.UTC().Format(time.RFC3339Nano)}
	}
	for _, r := range page.Rows {
		req := r.Request
		row := domain.RequestRow{Decisions: []map[string]any{}, Class: classOf(req), Forwarded: forwardedOf(req), DurationMS: durationOf(req)}
		if id := traceIDOf(req); id != "" {
			row.TraceID = &id
		}
		row.At = r.AnchorTs.UTC().Format(time.RFC3339Nano)
		if req.Gateway != nil {
			row.Gateway = asMap(*req.Gateway)
			row.At = req.Gateway.Ts
		} else if len(req.Decisions) > 0 {
			row.At = req.Decisions[0].Ts
		}
		for _, d := range req.Decisions {
			row.Decisions = append(row.Decisions, asMap(d))
		}
		result.Requests = append(result.Requests, row)
	}
	return result, nil
}

func asMap(e logs.Entry) map[string]any {
	raw, _ := json.Marshal(e)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return m
}
