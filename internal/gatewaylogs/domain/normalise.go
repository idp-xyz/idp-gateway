package domain

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

// maxError 截断 error 字段：它是各服务自己写的错误文字，长度没人保证。
const maxError = 256

// Normalise 把一条 syslog 消息变成一行 Entry。留哪几种行、每种行留哪几个字段，是这里的一张白名单：
// 白名单之外的字段（网关行里的 src.addr、http.host，别的服务可能多加的任何东西）一个都不带。
// 不留的行返回 ErrDropped，原因在里面。g 记下守卫动过几次手。
//
// pools 是认的池；它不在里面的 tag 整行丢掉：回环上的 UDP 谁都能发，没有这一道，本机上任何进程
// 都能用一个新池名让这里建一个目录。
func Normalise(msg Message, pools map[string]bool, g *Guard) (Entry, error) {
	pool, source, err := SplitTag(msg.App)
	if err != nil {
		return Entry{}, err
	}
	if !pools[pool] {
		return Entry{}, ErrDropped{DropUnknownPool}
	}
	var entry Entry
	switch source {
	case SourceGateway:
		entry, err = gatewayLine(msg.Text, g)
	case SourceLimiter:
		entry, err = limiterLine(msg.Text, g)
	case SourceAuthz:
		entry, err = authzLine(msg.Text, g)
	}
	if err != nil {
		return Entry{}, err
	}
	entry.Pool, entry.Source = pool, source
	return entry, nil
}

// ---- 网关：`时间<TAB>级别<TAB>request k=v k=v …`，值里有空格时加引号（量到的第 4 条）----

func gatewayLine(text string, g *Guard) (Entry, error) {
	// 时间、级别、其余，各以制表符隔开；其余的开头是 "request "，后面是 k=v。别的行（启动、重载）是
	// "模块名<TAB>消息"，开头不是 "request "，不要。
	parts := strings.SplitN(text, "\t", 3)
	if len(parts) < 3 {
		return Entry{}, ErrDropped{DropNotWanted}
	}
	ts, level := parts[0], parts[1]
	rest, isRequest := strings.CutPrefix(parts[2], "request ")
	if !isRequest {
		return Entry{}, ErrDropped{DropNotWanted}
	}
	at, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return Entry{}, ErrDropped{DropMalformed}
	}
	fields, ok := splitFields(rest)
	if !ok {
		return Entry{}, ErrDropped{DropMalformed}
	}
	// 回读口上的请求是发布器每 100 毫秒来读一次的，不是调用方；留下来只会盖住真请求。
	if fields["listener"] == "read-back" {
		return Entry{}, ErrDropped{DropNotWanted}
	}
	e := Entry{Ts: at.UTC().Format(time.RFC3339Nano), Event: EventRequest, Level: level}
	e.Route = g.Text(fields["route"])
	e.Listener = g.Text(fields["listener"])
	e.Endpoint = g.Text(fields["endpoint"])
	e.Method = g.Text(fields["http.method"])
	e.Status, _ = strconv.Atoi(fields["http.status"])
	e.Path = g.Path(fields["http.path"])
	e.DurationMS = millis(fields["duration"])
	e.Error = clip(g.Text(fields["error"]))
	e.Reason = g.Text(fields["reason"])
	// subject_ref、tenant_ref 是入口加的字段；出站的网关行只有 tenant_ref。jwt.sub 是网关自己的字段，两者都有时取前者。
	e.Subject = g.Text(first(fields["subject_ref"], fields["jwt.sub"]))
	e.Tenant = g.Text(fields["tenant_ref"])
	e.LimitDecisionID = g.Text(fields["limit_decision_id"])
	e.AuthzDecisionID = g.Text(fields["authz_decision_id"])
	e.ProviderReferenceID = g.Text(fields["provider_reference_id"])
	e.ProviderRequestID = g.Text(fields["provider_request_id"])
	e.DecisionID = first(e.LimitDecisionID, e.AuthzDecisionID)
	return e, nil
}

// splitFields 读 `k=v k=v`：值要么到下一个空格，要么是带引号的一段（里面 \" 与 \\ 是转义）。
func splitFields(s string) (map[string]string, bool) {
	fields := map[string]string{}
	for i := 0; i < len(s); {
		if s[i] == ' ' {
			i++
			continue
		}
		eq := strings.IndexByte(s[i:], '=')
		if eq <= 0 {
			return nil, false
		}
		key := s[i : i+eq]
		if strings.ContainsAny(key, " \t") {
			return nil, false
		}
		i += eq + 1
		if i < len(s) && s[i] == '"' {
			var b strings.Builder
			i++
			closed := false
			for i < len(s) {
				c := s[i]
				if c == '\\' && i+1 < len(s) {
					switch s[i+1] {
					case 'n':
						b.WriteByte('\n')
					case 't':
						b.WriteByte('\t')
					default:
						b.WriteByte(s[i+1])
					}
					i += 2
					continue
				}
				if c == '"' {
					closed = true
					i++
					break
				}
				b.WriteByte(c)
				i++
			}
			if !closed {
				return nil, false
			}
			fields[key] = b.String()
			continue
		}
		end := strings.IndexByte(s[i:], ' ')
		if end < 0 {
			end = len(s) - i
		}
		fields[key] = s[i : i+end]
		i += end
	}
	return fields, true
}

// millis 把网关写的耗时（3ms、1.5s、120µs）化成毫秒；读不懂时 0。
func millis(s string) int64 {
	if s == "" {
		return 0
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0
	}
	return d.Milliseconds()
}

func first(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func clip(s string) string {
	if len(s) <= maxError {
		return s
	}
	cut := maxError
	for cut > 0 && s[cut]&0xC0 == 0x80 { // 不切在一个多字节字符中间
		cut--
	}
	return s[:cut]
}

// ---- 限流服务：slog 的 JSON 行 ----
//
// 只解码下面写出来的字段：encoding/json 忽略没有声明的键，白名单就是这个结构体。

type limiterRecord struct {
	Time       string `json:"time"`
	Level      string `json:"level"`
	Msg        string `json:"msg"`
	DecisionID string `json:"decision_id"`
	Status     int    `json:"status"`
	Result     string `json:"result"`
	Reason     string `json:"reason"`
	RefusedBy  string `json:"refused_by"`
	Backend    string `json:"backend"`
	RouteID    string `json:"route_id"`
	Subject    string `json:"subject"`
	Tenant     string `json:"tenant"`
	Caller     string `json:"caller"`
}

func limiterLine(text string, g *Guard) (Entry, error) {
	var r limiterRecord
	if err := json.Unmarshal([]byte(text), &r); err != nil {
		return Entry{}, ErrDropped{DropNotWanted} // 启动那一行之类不一定是 JSON 对象；不是就不要
	}
	event := Event(r.Msg)
	if event != EventLimit && event != EventLimitRefused {
		return Entry{}, ErrDropped{DropNotWanted}
	}
	at, err := time.Parse(time.RFC3339Nano, r.Time)
	if err != nil {
		return Entry{}, ErrDropped{DropMalformed}
	}
	return Entry{
		Ts: at.UTC().Format(time.RFC3339Nano), Event: event, Level: strings.ToLower(r.Level),
		Status: r.Status, DecisionID: g.Text(r.DecisionID), Result: g.Text(r.Result), Reason: g.Text(r.Reason),
		RefusedBy: g.Text(r.RefusedBy), Backend: g.Text(r.Backend), Route: g.Text(r.RouteID),
		Subject: g.Text(r.Subject), Tenant: g.Text(r.Tenant), Caller: g.Text(r.Caller),
	}, nil
}

// ---- gateway-authz：slog 的 JSON 行 ----

type authzRecord struct {
	Time            string `json:"time"`
	Level           string `json:"level"`
	Msg             string `json:"msg"`
	Endpoint        string `json:"endpoint"`
	Caller          string `json:"caller"`
	Status          int    `json:"status"`
	Result          string `json:"result"`
	Reason          string `json:"reason"`
	DecisionID      string `json:"decision_id"`
	RouteID         string `json:"route_id"`
	ProviderID      string `json:"provider_id"`
	OperationID     string `json:"operation_id"`
	Environment     string `json:"environment"`
	Tenant          string `json:"tenant"`
	Subject         string `json:"subject"`
	Account         string `json:"account"`
	PolicyVersion   string `json:"policy_version"`
	RevocationEpoch uint64 `json:"revocation_epoch"`
	Traceparent     string `json:"traceparent"`
	Error           string `json:"error"`
}

func authzLine(text string, g *Guard) (Entry, error) {
	var r authzRecord
	if err := json.Unmarshal([]byte(text), &r); err != nil {
		return Entry{}, ErrDropped{DropNotWanted}
	}
	event := Event(r.Msg)
	if event != EventAuthz && event != EventAuthzRefused {
		return Entry{}, ErrDropped{DropNotWanted}
	}
	at, err := time.Parse(time.RFC3339Nano, r.Time)
	if err != nil {
		return Entry{}, ErrDropped{DropMalformed}
	}
	return Entry{
		Ts: at.UTC().Format(time.RFC3339Nano), Event: event, Level: strings.ToLower(r.Level),
		Status: r.Status, DecisionID: g.Text(r.DecisionID), Result: g.Text(r.Result), Reason: g.Text(r.Reason),
		Caller: g.Text(r.Caller), Endpoint: g.Text(r.Endpoint), Route: g.Text(r.RouteID),
		ProviderID: g.Text(r.ProviderID), OperationID: g.Text(r.OperationID), Environment: g.Text(r.Environment),
		Tenant: g.Text(r.Tenant), Subject: g.Text(r.Subject), Account: g.Text(r.Account),
		PolicyVersion: g.Text(r.PolicyVersion), RevocationEpoch: r.RevocationEpoch,
		Traceparent: g.Text(r.Traceparent), Error: clip(g.Text(r.Error)),
	}, nil
}
