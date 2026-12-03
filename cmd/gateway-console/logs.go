package main

import (
	"context"
	"encoding/json"
	"sort"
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

// decisionWindow 是找判定行时，在命中的网关行的时间前后各放宽多少：网关行是请求结束时写的，
// 限流服务的判定行在请求开始时，两者相差一个请求的耗时。
const (
	decisionBefore = 5 * time.Minute
	decisionAfter  = time.Minute
)

// Search 分两趟。第一趟按条件只在网关行里找（每次请求恰有一行，条数上限就是请求数上限）；
// 有 decision_id 筛选时不限来源，免得网关那一行不在时判定行也找不到。第二趟在命中行的时间窗里读这个池的判定行
// （入口是限流服务的，出站是 gateway-authz 的），按 decision_id 取出对得上的，再用 gatewaylogs 的 Join 合起来。
// 判定行不按调用方等条件筛：状态码、后端等字段在判定行与网关行里并不相同。
func (logReader) Search(ctx context.Context, pool domain.Pool, q domain.LogQuery) (domain.RequestResult, error) {
	first := logfiles.Query{Pool: pool.Name, Since: q.Since, Until: q.Until, Now: q.Until,
		Subject: q.Subject, Backend: q.Backend, Status: q.Status, DecisionID: q.DecisionID, Limit: q.Limit}
	if q.DecisionID == "" {
		first.Source = string(logs.SourceGateway)
	}
	found, err := logfiles.Scan(ctx, pool.LogRoot, first)
	if err != nil {
		return domain.RequestResult{}, err
	}
	entries := found.Entries
	if q.DecisionID == "" && len(entries) > 0 {
		wanted := map[string]bool{}
		var lo, hi time.Time
		for _, e := range entries {
			if e.DecisionID != "" {
				wanted[e.DecisionID] = true
			}
			if at, err := e.Time(); err == nil {
				if lo.IsZero() || at.Before(lo) {
					lo = at
				}
				if at.After(hi) {
					hi = at
				}
			}
		}
		if len(wanted) > 0 && !lo.IsZero() {
			source := logs.SourceAuthz
			if pool.Kind == domain.KindIngress {
				source = logs.SourceLimiter
			}
			second, err := logfiles.Scan(ctx, pool.LogRoot, logfiles.Query{Pool: pool.Name, Source: string(source),
				Since: lo.Add(-decisionBefore), Until: hi.Add(decisionAfter), Now: q.Until, Limit: logfiles.MaxLimit})
			if err != nil {
				return domain.RequestResult{}, err
			}
			for _, e := range second.Entries {
				if wanted[e.DecisionID] {
					entries = append(entries, e)
				}
			}
		}
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].Ts < entries[j].Ts })
	joined := logs.Join(entries)
	result := domain.RequestResult{Requests: make([]domain.RequestRow, 0, len(joined)), Truncated: found.Truncated, MissingDays: found.MissingDays}
	for i := len(joined) - 1; i >= 0; i-- { // 新的在前
		row := domain.RequestRow{Decisions: []map[string]any{}}
		if joined[i].Gateway != nil {
			row.Gateway = asMap(*joined[i].Gateway)
		}
		for _, d := range joined[i].Decisions {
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
