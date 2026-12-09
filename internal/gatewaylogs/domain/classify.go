package domain

import "strings"

// 一条请求的几个由日志算出来的东西：结果类别、有没有转给后端、总耗时、trace id。
//
// 这段代码是共享的：控制台的请求查询（cmd/gateway-console/rows.go）、gateway-logd 的流量计数（application/stats.go）
// 用的是同一份，所以总览上的数、请求页类别按钮上的条数、请求列表里一条条数出来的，是同一个数。
// 规则的例子在 contracts/console/request-rules.json，两边的测试都跑它。类别与转发的字面值也是契约里的枚举。

// 请求的结果类别（ADR-0032 决策 6）。
const (
	ClassOK              = "ok"
	ClassBlocked         = "blocked"
	ClassUpstreamError   = "upstream_error"
	ClassUnauthenticated = "unauthenticated"
	ClassOther           = "other"
)

// Classes 是全部类别，先后固定：计数文件里五类的计数按这个先后写成数组。
var Classes = []string{ClassOK, ClassBlocked, ClassUpstreamError, ClassUnauthenticated, ClassOther}

// 是否转给了后端或承运商。
const (
	ForwardedYes     = "yes"
	ForwardedNo      = "no"
	ForwardedUnknown = "unknown"
)

// DecisionLines 是这条请求里限流服务或 gateway-authz 的行（网关行不算：同一个编号的第二条网关行放在 Decisions 里，
// 但它不是判定）。
func (r Request) DecisionLines() []Entry {
	var out []Entry
	for _, d := range r.Decisions {
		if d.Source != SourceGateway {
			out = append(out, d)
		}
	}
	return out
}

func isDeny(d Entry) bool  { return strings.EqualFold(d.Result, "DENY") }
func isAllow(d Entry) bool { return strings.EqualFold(d.Result, "ALLOW") }

// ReasonNoCaller 是限流服务在令牌里找不到调用方时写的原因（internal/ingresslimit/application ReasonUnauthenticated）。
const ReasonNoCaller = "UNAUTHENTICATED"

// ClassOf 给一条请求定类别。依据只有：网关行的 status、有没有判定行、判定行的 result 与 reason。顺序有意义，先中先得：
//
//  1. 有判定行的 result 是 DENY：令牌里没有调用方（reason 是 UNAUTHENTICATED，且所有拒绝都是这个）算 unauthenticated，
//     其余算 blocked（被限流、被封禁、出站被授权拒绝，以及网关的身份没通过判定服务）。
//  2. 没有判定行、网关行的 status 是 401 或 403：unauthenticated（没走到判定就被拒绝）。
//  3. 网关行的 status 是 5xx、有判定行、且判定行都是 ALLOW：upstream_error（放行之后转给了后端或承运商，它出错或超时）。
//  4. 网关行的 status 在 200 到 399 之间（判定行没有 DENY，有也都是 ALLOW）：ok。
//  5. 其余：other（没有匹配路由的 404、后端自己答的 4xx、5xx 但没有判定行、只有判定行而没有网关行、判定行的 result 不认得）。
func ClassOf(r Request) string {
	ds := r.DecisionLines()
	denied, noCaller := 0, 0
	allAllow := len(ds) > 0
	for _, d := range ds {
		if isDeny(d) {
			denied++
			if strings.EqualFold(d.Reason, ReasonNoCaller) {
				noCaller++
			}
		}
		if !isAllow(d) {
			allAllow = false
		}
	}
	switch {
	case denied > 0 && denied == noCaller:
		return ClassUnauthenticated
	case denied > 0:
		return ClassBlocked
	case r.Gateway == nil:
		return ClassOther
	case len(ds) == 0 && (r.Gateway.Status == 401 || r.Gateway.Status == 403):
		return ClassUnauthenticated
	case r.Gateway.Status >= 500 && allAllow:
		return ClassUpstreamError
	case r.Gateway.Status >= 200 && r.Gateway.Status < 400 && (len(ds) == 0 || allAllow):
		return ClassOK
	}
	return ClassOther
}

// ForwardedOf：有没有转给后端或承运商。
//
//   - 有判定行的 result 是 DENY：no。判定拒绝时网关不转发（黑盒套件验过）。
//   - 判定行都是 ALLOW（至少一条），网关行有状态码：yes。
//   - 其余（只有判定行；只有网关行；判定行的 result 不认得）：unknown。
func ForwardedOf(r Request) string {
	ds := r.DecisionLines()
	allAllow := len(ds) > 0
	for _, d := range ds {
		if isDeny(d) {
			return ForwardedNo
		}
		if !isAllow(d) {
			allAllow = false
		}
	}
	if allAllow && r.Gateway != nil && r.Gateway.Status > 0 {
		return ForwardedYes
	}
	return ForwardedUnknown
}

// TraceIDOf 取判定行里 traceparent（00-<trace id>-<span id>-<flags>）的 trace id。
func TraceIDOf(r Request) string {
	for _, d := range r.DecisionLines() {
		if parts := strings.Split(d.Traceparent, "-"); len(parts) == 4 && len(parts[1]) == 32 {
			return parts[1]
		}
	}
	return ""
}

// DurationOf：只有网关行有耗时。logd 不写 0，所以不到 1 毫秒的请求也没有；没有就是没有，不编。
func DurationOf(r Request) *int64 {
	if r.Gateway != nil && r.Gateway.DurationMS > 0 {
		v := r.Gateway.DurationMS
		return &v
	}
	return nil
}

// AllLines 是这条请求的所有行：网关行在前。
func (r Request) AllLines() []Entry {
	var out []Entry
	if r.Gateway != nil {
		out = append(out, *r.Gateway)
	}
	return append(out, r.Decisions...)
}

// RowStatus：网关行的 status；没有网关行时取最后一条判定行的。
func RowStatus(r Request) int {
	if r.Gateway != nil {
		return r.Gateway.Status
	}
	if ds := r.DecisionLines(); len(ds) > 0 {
		return ds[len(ds)-1].Status
	}
	return 0
}
