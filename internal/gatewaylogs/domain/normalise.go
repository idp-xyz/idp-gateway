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
	entry, _, err := NormaliseWithBodies(msg, pools, g, NormaliseOptions{})
	return entry, err
}

// NormaliseWithBodies 与 Normalise 一样，另外在网关行带着 req_id 时给出 bodies 文件的一行（ADR-0033）；
// 没有的话那一项是 nil。元数据行（Entry）与没有新字段时逐字相同，只多一个 req_id。
func NormaliseWithBodies(msg Message, pools map[string]bool, g *Guard, opts NormaliseOptions) (Entry, *BodiesRecord, error) {
	pool, source, err := SplitTag(msg.App)
	if err != nil {
		return Entry{}, nil, err
	}
	if !pools[pool] {
		return Entry{}, nil, ErrDropped{DropUnknownPool}
	}
	var entry Entry
	var bodies *BodiesRecord
	switch source {
	case SourceGateway:
		entry, bodies, err = gatewayLine(msg.Text, g, opts)
	case SourceLimiter:
		entry, err = limiterLine(msg.Text, g)
	case SourceAuthz:
		entry, err = authzLine(msg.Text, g)
	}
	if err != nil {
		return Entry{}, nil, err
	}
	entry.Pool, entry.Source = pool, source
	return entry, bodies, nil
}

// ---- 网关：`时间<TAB>级别<TAB>request k=v k=v …`，值里有空格时加引号（量到的第 4 条）----

func gatewayLine(text string, g *Guard, opts NormaliseOptions) (Entry, *BodiesRecord, error) {
	// 时间、级别、其余，各以制表符隔开；其余的开头是 "request "，后面是 k=v。别的行（启动、重载）是
	// "模块名<TAB>消息"，开头不是 "request "，不要。
	parts := strings.SplitN(text, "\t", 3)
	if len(parts) < 3 {
		return Entry{}, nil, ErrDropped{DropNotWanted}
	}
	ts, level := parts[0], parts[1]
	rest, isRequest := strings.CutPrefix(parts[2], "request ")
	if !isRequest {
		return Entry{}, nil, ErrDropped{DropNotWanted}
	}
	at, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return Entry{}, nil, ErrDropped{DropMalformed}
	}
	raws, ok := scanFields(rest)
	if !ok {
		return Entry{}, nil, ErrDropped{DropMalformed}
	}
	if marked(raws) {
		// 这个请求另有一份经 OTLP 来的记录（ADR-0033 工作包 4）：这一份是标准输出的副本，留着就写两遍。
		return Entry{}, nil, ErrDropped{DropOTLPCopy}
	}
	return entryFromFields(at, level, raws, g, opts)
}

// entryFromFields 是网关一个请求的字段变成元数据行与头正文记录：标准输出的行和 OTLP 的记录共用这一处，
// 所以两条通道写下的东西种类相同（统计与控制台读到的没有区别）。
func entryFromFields(at time.Time, level string, raws map[string]rawField, g *Guard, opts NormaliseOptions) (Entry, *BodiesRecord, error) {
	fields := decodedFields(raws)
	// 回读口上的请求是发布器每 100 毫秒来读一次的，不是调用方；留下来只会盖住真请求。
	if fields["listener"] == "read-back" {
		return Entry{}, nil, ErrDropped{DropReadBack}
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
	e.RequestID = g.Text(fields["request_id"])
	e.DecisionID = first(e.LimitDecisionID, e.AuthzDecisionID)
	reqID, bodies := bodiesFrom(raws, e.Ts, g, opts)
	e.ReqID = reqID
	return e, bodies, nil
}

// scanFields 读 `k=v k=v`：值要么到下一个空格，要么是带引号的一段（里面 \" 与 \\ 是转义，别的转义这里不解，
// 留给用它的字段按各自的写法解：raw 是引号里面原样的文字）。
func scanFields(s string) (map[string]rawField, bool) {
	fields := map[string]rawField{}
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
			i++
			start := i
			closed := false
			for i < len(s) {
				c := s[i]
				if c == '\\' && i+1 < len(s) {
					i += 2
					continue
				}
				if c == '"' {
					closed = true
					break
				}
				i++
			}
			if !closed {
				return nil, false
			}
			fields[key] = rawField{raw: s[start:i], quoted: true}
			i++
			continue
		}
		end := strings.IndexByte(s[i:], ' ')
		if end < 0 {
			end = len(s) - i
		}
		fields[key] = rawField{raw: s[i : i+end]}
		i += end
	}
	return fields, true
}

// decodedFields 是旧字段的读法，与这次改动之前的 splitFields 逐字相同：引号里 \n、\t 解成换行与制表，
// 别的反斜杠只留后面那个字符。新字段（头与正文）不走这里，它们用 rawField.text 读 Rust 的转义。
func decodedFields(raws map[string]rawField) map[string]string {
	fields := make(map[string]string, len(raws))
	for k, f := range raws {
		if !f.quoted || f.plain {
			fields[k] = f.raw
			continue
		}
		var b strings.Builder
		for i := 0; i < len(f.raw); i++ {
			c := f.raw[i]
			if c == '\\' && i+1 < len(f.raw) {
				switch f.raw[i+1] {
				case 'n':
					b.WriteByte('\n')
				case 't':
					b.WriteByte('\t')
				default:
					b.WriteByte(f.raw[i+1])
				}
				i++
				continue
			}
			b.WriteByte(c)
		}
		fields[k] = b.String()
	}
	return fields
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
