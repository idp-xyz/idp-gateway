// Package domain 是 gateway-logd 的规则（docs/adr/ADR-0031.md 决策 4）：一行 docker 送来的 syslog 数据报，
// 哪些留、留哪些字段、怎么规范成一行 JSON，以及落盘前再守一次的两条：路径里不许有查询串，令牌不许进文件。
//
// 日志不是审计证据，只是查问题用的。所以宁可丢掉一行不认识的，也不把不认识的原样落盘。
package domain

import (
	"errors"
	"regexp"
	"time"
)

// Source 是一行从哪个服务来的。值就是 compose 的服务名，也是 syslog tag 的后半段。
type Source string

const (
	SourceGateway Source = "agentgateway"
	SourceLimiter Source = "gateway-limiter"
	SourceAuthz   Source = "gateway-authz"
)

// Sources 是认的三个来源。别的 tag 整行丢掉。
var Sources = []Source{SourceGateway, SourceLimiter, SourceAuthz}

// Event 是一行记的是什么。网关只有 request；限流服务与 gateway-authz 的行名固定在它们各自的代码里
// （internal/ingresslimit/adapters/httpapi、internal/egressauthz/adapters/httpapi 的 LogAttrs 调用）。
type Event string

const (
	EventRequest      Event = "request"
	EventLimit        Event = "ingress limit"
	EventLimitRefused Event = "ingress limit refused"
	EventAuthz        Event = "egress authorization"
	EventAuthzRefused Event = "egress authorization refused"
)

// Entry 是落盘的一行。字段的先后就是 JSON 里的先后：查询靠子串预筛，键的写法与先后因此是契约，
// 不要随手改。除 Ts、Pool、Source、Event 外都可以空着。
type Entry struct {
	Ts     string `json:"ts"` // 生产者自己写的时间，UTC，RFC 3339 带小数；落在哪一天的文件按 logd 收到的时间，不按它
	Pool   string `json:"pool"`
	Source Source `json:"source"`
	Event  Event  `json:"event"`
	Level  string `json:"level,omitempty"`

	Status     int    `json:"status,omitempty"`
	DecisionID string `json:"decision_id,omitempty"` // 与对方那一行连起来的钥匙：网关行取 limit_decision_id 或 authz_decision_id
	Subject    string `json:"subject,omitempty"`
	Tenant     string `json:"tenant,omitempty"`
	Backend    string `json:"backend,omitempty"`
	Route      string `json:"route,omitempty"`
	Endpoint   string `json:"endpoint,omitempty"`
	Method     string `json:"method,omitempty"`
	Path       string `json:"path,omitempty"` // 不含查询串
	DurationMS int64  `json:"duration_ms,omitempty"`
	Result     string `json:"result,omitempty"`
	Reason     string `json:"reason,omitempty"`
	RefusedBy  string `json:"refused_by,omitempty"`
	Error      string `json:"error,omitempty"`
	Caller     string `json:"caller,omitempty"`
	Listener   string `json:"listener,omitempty"`

	LimitDecisionID     string `json:"limit_decision_id,omitempty"`
	AuthzDecisionID     string `json:"authz_decision_id,omitempty"`
	ProviderReferenceID string `json:"provider_reference_id,omitempty"`
	ProviderRequestID   string `json:"provider_request_id,omitempty"`

	ProviderID      string `json:"provider_id,omitempty"`
	OperationID     string `json:"operation_id,omitempty"`
	Environment     string `json:"environment,omitempty"`
	Account         string `json:"account,omitempty"`
	PolicyVersion   string `json:"policy_version,omitempty"`
	RevocationEpoch uint64 `json:"revocation_epoch,omitempty"`
	Traceparent     string `json:"traceparent,omitempty"`
	ReqID           string `json:"req_id,omitempty"` // ADR-0033：这个请求在 <池>/<日>.bodies.jsonl 里的编号；没有记头与正文的行没有它
	// RequestID 是入口的 front 给这个请求的编号，应答里也还给了调用方（ADR-0038）：对方报来的就是它。只有开了 caller_errors 的入口池有。
	RequestID string `json:"request_id,omitempty"`
}

// Time 是 Ts 解出来的时间；写不成时间的行在规范化时就丢了，所以落盘的行总是解得出。
func (e Entry) Time() (time.Time, error) { return time.Parse(time.RFC3339Nano, e.Ts) }

// Dropped 是一行没有被留下的原因。同一批原因也是 logd 的计数项。
type Dropped string

const (
	DropMalformed     Dropped = "malformed"    // 不是 RFC 5424，或者内容读不懂
	DropUnknownTag    Dropped = "unknown_tag"  // tag 不是 <池>.<服务>，或服务不是那三个
	DropUnknownPool   Dropped = "unknown_pool" // 池不在 --pools 里
	DropNotWanted     Dropped = "not_wanted"   // 认得来源，但不是要留的那几种行（启动、重读）
	DropOverCap       Dropped = "over_cap"     // 目录已满，当天的文件也腾不出地方
	DropWriteError    Dropped = "write_error"  // 写盘失败
	DropMessageTooBig Dropped = "message_too_big"
	// DropLineSplit：一行日志超过 docker syslog 驱动一条消息的 16384 字节，被它切成几个数据报（ADR-0033 第 21 条）。
	// 被切的第一段与后面的各段都算（第一段是不收尾的半行，后面的不是 request 行），这一行没有留下。
	DropLineSplit Dropped = "line_split"
	// DropOTLPCopy：标准输出里那份「同一个请求另有 OTLP 记录」的副本（行里有 log_via="otlp"），不写，免得一个请求两行。
	DropOTLPCopy Dropped = "otlp_copy"
	// DropReadBack：回读口上看守读配置的请求（listener=read-back）。网关配置里的 filter 已经不让它们进访问日志（ADR-0033 装机之后发现的那一节），
	// 这是第二道防线：还在用旧配置的池里它们仍会来，单独计数，不再算进 not_wanted 或 line_split，所以那两个数又只说真问题。
	DropReadBack Dropped = "read_back"
)

// ErrDropped 带着原因。Normalise 返回它时那一行不落盘。
type ErrDropped struct{ Why Dropped }

func (e ErrDropped) Error() string { return "gatewaylogs: line not kept: " + string(e.Why) }

// IsDropped 取出原因。
func IsDropped(err error) (Dropped, bool) {
	var d ErrDropped
	if errors.As(err, &d) {
		return d.Why, true
	}
	return "", false
}

var poolName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// ValidatePool 检查池的名字：它进文件路径，所以只许字母、数字、下划线、连字符，不许点和斜杠。
func ValidatePool(pool string) error {
	if !poolName.MatchString(pool) {
		return errors.New("a pool name is 1 to 64 characters from letters, digits, '_' and '-', starting with a letter or digit")
	}
	return nil
}
