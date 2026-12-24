package main

import (
	"strings"

	logs "go.idp.xyz/idp-gateway/internal/gatewaylogs/domain"
	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
)

// 一条请求的几个由后端算好的东西（ADR-0032 决策 6）：结果类别、有没有转给后端、总耗时、trace id，
// 以及一个框搜的匹配。规则写在 contracts/console/openapi.yaml 的 RequestRow 里，这里是它们的实现。

func decisionLines(r logs.Request) []logs.Entry { return r.DecisionLines() }

// 类别、转发、trace id、耗时的判定是共享的：规则与实现在 internal/gatewaylogs/domain/classify.go，
// gateway-logd 的流量计数用的是同一份（ADR-0032 工作包 3）。
func classOf(r logs.Request) string        { return logs.ClassOf(r) }
func forwardedOf(r logs.Request) string    { return logs.ForwardedOf(r) }
func traceIDOf(r logs.Request) string      { return logs.TraceIDOf(r) }
func durationOf(r logs.Request) *int64     { return logs.DurationOf(r) }
func allLines(r logs.Request) []logs.Entry { return r.AllLines() }

// matchesQ：q 是不分大小写的子串（不是正则，不是整词、没有通配符）。同时看调用方（subject）、租户、路径、后端、
// 判定编号、请求编号（调用方在应答里拿到的 X-Request-Id）、trace id（traceparent 里那一段，不是整个 traceparent）、账户、操作、
// 拒绝它的额度规则（refused_by）。这一条请求的任何一行有一个字段包含它就算。
func matchesQ(r logs.Request, q string) bool {
	q = strings.ToLower(q)
	has := func(v string) bool { return v != "" && strings.Contains(strings.ToLower(v), q) }
	if has(traceIDOf(r)) {
		return true
	}
	for _, e := range allLines(r) {
		if has(e.Subject) || has(e.Tenant) || has(e.Path) || has(e.Backend) || has(e.DecisionID) || has(e.RequestID) || has(e.Account) || has(e.OperationID) || has(e.RefusedBy) {
			return true
		}
	}
	return false
}

func rowStatus(r logs.Request) int { return logs.RowStatus(r) }

// keepRow 把查询里的条件合成对一条请求的判断。调用方、后端、状态码、判定编号的条件看这条请求的所有行
// （限流服务的行有 backend，网关行没有；出站的网关行没有 subject，gateway-authz 的行有）。
func keepRow(q domain.LogQuery) func(logs.Request) bool {
	return func(r logs.Request) bool {
		if q.Subject != "" || q.Backend != "" || q.DecisionID != "" {
			var subject, backend, id bool
			for _, e := range allLines(r) {
				subject = subject || e.Subject == q.Subject
				backend = backend || e.Backend == q.Backend
				id = id || e.DecisionID == q.DecisionID
			}
			if (q.Subject != "" && !subject) || (q.Backend != "" && !backend) || (q.DecisionID != "" && !id) {
				return false
			}
		}
		if q.Route != "" || q.NoRoute {
			if route := logs.RouteOf(r); route != q.Route || (q.NoRoute && route != "") {
				return false
			}
		}
		if q.Status != 0 && rowStatus(r) != q.Status {
			return false
		}
		if q.Class != "" && classOf(r) != q.Class {
			return false
		}
		return q.Q == "" || matchesQ(r, q.Q)
	}
}
