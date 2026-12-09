package main

import (
	"strings"

	logs "go.idp.xyz/idp-gateway/internal/gatewaylogs/domain"
	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
)

// 一条请求的几个由后端算好的东西（ADR-0032 决策 6）：结果类别、有没有转给后端、总耗时、trace id，
// 以及一个框搜的匹配。规则写在 contracts/console/openapi.yaml 的 RequestRow 里，这里是它们的实现。

// decisionLines 是这条请求里限流服务或 gateway-authz 的行（网关行不算：与旧的 Join 一样，同一个编号的第二条
// 网关行放在 Decisions 里，但它不是判定）。
func decisionLines(r logs.Request) []logs.Entry {
	var out []logs.Entry
	for _, d := range r.Decisions {
		if d.Source != logs.SourceGateway {
			out = append(out, d)
		}
	}
	return out
}

func isDeny(d logs.Entry) bool  { return strings.EqualFold(d.Result, "DENY") }
func isAllow(d logs.Entry) bool { return strings.EqualFold(d.Result, "ALLOW") }

// reasonNoCaller 是限流服务在令牌里找不到调用方时写的原因（internal/ingresslimit/application ReasonUnauthenticated）。
const reasonNoCaller = "UNAUTHENTICATED"

// classOf 给一条请求定类别。依据只有：网关行的 status、有没有判定行、判定行的 result 与 reason。顺序有意义，先中先得：
//
//  1. 有判定行的 result 是 DENY：令牌里没有调用方（reason 是 UNAUTHENTICATED，且所有拒绝都是这个）算 unauthenticated，
//     其余算 blocked（被限流、被封禁、出站被授权拒绝，以及网关的身份没通过判定服务）。
//  2. 没有判定行、网关行的 status 是 401 或 403：unauthenticated（没走到判定就被拒绝）。
//  3. 网关行的 status 是 5xx、有判定行、且判定行都是 ALLOW：upstream_error（放行之后转给了后端或承运商，它出错或超时）。
//  4. 网关行的 status 在 200 到 399 之间（判定行没有 DENY，有也都是 ALLOW）：ok。
//  5. 其余：other（没有匹配路由的 404、后端自己答的 4xx、5xx 但没有判定行、只有判定行而没有网关行、判定行的 result 不认得）。
func classOf(r logs.Request) string {
	ds := decisionLines(r)
	denied, noCaller := 0, 0
	allAllow := len(ds) > 0
	for _, d := range ds {
		if isDeny(d) {
			denied++
			if strings.EqualFold(d.Reason, reasonNoCaller) {
				noCaller++
			}
		}
		if !isAllow(d) {
			allAllow = false
		}
	}
	switch {
	case denied > 0 && denied == noCaller:
		return domain.ClassUnauthenticated
	case denied > 0:
		return domain.ClassBlocked
	case r.Gateway == nil:
		return domain.ClassOther
	case len(ds) == 0 && (r.Gateway.Status == 401 || r.Gateway.Status == 403):
		return domain.ClassUnauthenticated
	case r.Gateway.Status >= 500 && allAllow:
		return domain.ClassUpstreamError
	case r.Gateway.Status >= 200 && r.Gateway.Status < 400 && (len(ds) == 0 || allAllow):
		return domain.ClassOK
	}
	return domain.ClassOther
}

// forwardedOf：有没有转给后端或承运商。
//
//   - 有判定行的 result 是 DENY：no。判定拒绝时网关不转发（黑盒套件验过）。
//   - 判定行都是 ALLOW（至少一条），网关行有状态码：yes。
//   - 其余（只有判定行；只有网关行；判定行的 result 不认得）：unknown。
func forwardedOf(r logs.Request) string {
	ds := decisionLines(r)
	allAllow := len(ds) > 0
	for _, d := range ds {
		if isDeny(d) {
			return domain.ForwardedNo
		}
		if !isAllow(d) {
			allAllow = false
		}
	}
	if allAllow && r.Gateway != nil && r.Gateway.Status > 0 {
		return domain.ForwardedYes
	}
	return domain.ForwardedUnknown
}

// traceIDOf 取判定行里 traceparent（00-<trace id>-<span id>-<flags>）的 trace id。
func traceIDOf(r logs.Request) string {
	for _, d := range decisionLines(r) {
		if parts := strings.Split(d.Traceparent, "-"); len(parts) == 4 && len(parts[1]) == 32 {
			return parts[1]
		}
	}
	return ""
}

// durationOf：只有网关行有耗时。logd 不写 0，所以不到 1 毫秒的请求也没有；没有就是没有，不编。
func durationOf(r logs.Request) *int64 {
	if r.Gateway != nil && r.Gateway.DurationMS > 0 {
		v := r.Gateway.DurationMS
		return &v
	}
	return nil
}

func allLines(r logs.Request) []logs.Entry {
	var out []logs.Entry
	if r.Gateway != nil {
		out = append(out, *r.Gateway)
	}
	return append(out, r.Decisions...)
}

// matchesQ：q 是不分大小写的子串（不是正则，不是整词、没有通配符）。同时看调用方（subject）、租户、路径、后端、
// 判定编号、trace id（traceparent 里那一段，不是整个 traceparent）、账户、操作。这一条请求的任何一行有一个字段包含它就算。
func matchesQ(r logs.Request, q string) bool {
	q = strings.ToLower(q)
	has := func(v string) bool { return v != "" && strings.Contains(strings.ToLower(v), q) }
	if has(traceIDOf(r)) {
		return true
	}
	for _, e := range allLines(r) {
		if has(e.Subject) || has(e.Tenant) || has(e.Path) || has(e.Backend) || has(e.DecisionID) || has(e.Account) || has(e.OperationID) {
			return true
		}
	}
	return false
}

// rowStatus：网关行的 status；没有网关行时取最后一条判定行的。
func rowStatus(r logs.Request) int {
	if r.Gateway != nil {
		return r.Gateway.Status
	}
	if ds := decisionLines(r); len(ds) > 0 {
		return ds[len(ds)-1].Status
	}
	return 0
}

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
		if q.Status != 0 && rowStatus(r) != q.Status {
			return false
		}
		if q.Class != "" && classOf(r) != q.Class {
			return false
		}
		return q.Q == "" || matchesQ(r, q.Q)
	}
}
