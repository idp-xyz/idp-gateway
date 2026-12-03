package domain

// Request 是一次请求在日志里的几行：网关的 request 行，和与它同一个 decision_id 的限流服务或 gateway-authz 的判定行。
// 入口的网关行带 limit_decision_id、出站的带 authz_decision_id，Normalise 都放进了 DecisionID。
type Request struct {
	// Gateway 为 nil 表示只找到了判定行：网关那一行不在这批里（别的时间、别的筛选，或者那时 logd 没在听）。
	Gateway   *Entry
	Decisions []Entry
}

// Join 把一批行（按时间先后）按 decision_id 合起来，返回的先后是每组最早一行的先后。
// 没有 decision_id 的网关行（比如令牌没验过就被拒的 401）自成一组。
func Join(entries []Entry) []Request {
	var out []Request
	at := map[string]int{}
	for i := range entries {
		e := entries[i]
		if e.DecisionID != "" {
			if n, ok := at[e.DecisionID]; ok {
				attach(&out[n], e)
				continue
			}
			at[e.DecisionID] = len(out)
		}
		var r Request
		attach(&r, e)
		out = append(out, r)
	}
	return out
}

func attach(r *Request, e Entry) {
	if e.Source == SourceGateway {
		if r.Gateway == nil {
			r.Gateway = &e
			return
		}
	}
	r.Decisions = append(r.Decisions, e)
}
