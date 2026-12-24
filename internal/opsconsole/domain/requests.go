package domain

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
)

// 请求查询的边界（ADR-0031 决策 9c：时间和条数上限）。日志留 14 天；一天一百万行的扫描量到 0.1 到 0.2 秒，
// 7 天的上限让一次最坏的查询在秒的量级，又够覆盖「上周三出了什么事」。
const (
	DefaultRequestRange = time.Hour
	MaxRequestRange     = 7 * 24 * time.Hour
	DefaultRequestRows  = 50
	MaxRequestRows      = 200
	maxFilterBytes      = 256
	// MaxSearchBytes 是一个框搜的长度上限。
	MaxSearchBytes = 128
	// MaxScanLines 是一次请求最多解码多少行日志（ADR-0032 工作包 2）：带 class 或 q 的查询要把范围里的每一行都解码，
	// 一天一百万行整天解码约 3 秒，这个上限约 1.5 秒；读够了就停下，应答里说明，并给出接着读的游标。
	MaxScanLines = 500_000
)

// 请求的结果类别（ADR-0032 决策 6）。判定见 cmd/gateway-console/rows.go，说明写在 contracts/console/openapi.yaml。
const (
	ClassOK              = "ok"
	ClassBlocked         = "blocked"
	ClassUpstreamError   = "upstream_error"
	ClassUnauthenticated = "unauthenticated"
	ClassOther           = "other"
)

// Classes 是全部类别；契约里的枚举与它相同。
var Classes = []string{ClassOK, ClassBlocked, ClassUpstreamError, ClassUnauthenticated, ClassOther}

// 是否转给了后端或承运商。
const (
	ForwardedYes     = "yes"
	ForwardedNo      = "no"
	ForwardedUnknown = "unknown"
)

// LogQuery 是一次请求查询，已经过边界检查。
type LogQuery struct {
	Pool         string
	Since, Until time.Time
	Subject      string
	Backend      string
	// Route 是路由的名字（发布里的写法）；NoRoute 为真时只要没有匹配到路由的。两个不能一起给。
	Route      string
	NoRoute    bool
	DecisionID string
	Status     int
	// Limit 是一页几条（page_size）。
	Limit int
	// Class 不空时只要这一类的请求（见 Classes）。
	Class string
	// Q 是一个框搜：与调用方、租户、路径、后端、判定编号、trace id、账户、操作里任何一个包含（不分大小写的子串）。
	Q string
	// Cursor 是上一页给的 next_cursor。给了就接着那一页往更早的读，since 与 until 取游标里的。
	Cursor string
	// Resume 是 Bound 解开的游标。
	Resume *PageResume
	// ScanLimit 是这一次最多解码多少行；0 是 MaxScanLines。只有测试改它。
	ScanLimit int
}

// PageResume 是游标里的位置：哪一天的文件、行首的字节偏移，和那一行的 ts。位置的含义属于读日志的一侧。
type PageResume struct {
	Day string `json:"d"`
	Off int64  `json:"o"`
	Ts  string `json:"t"`
}

// RequestRow 是一次请求：网关的一行（可能没有）和与它同一个 decision_id 的判定行。
type RequestRow struct {
	// Gateway 是网关的那一行；为 nil 是「只有判定行，没有对应的网关行」（网关没有写、还没写、或者在范围之外）。
	Gateway   map[string]any   `json:"gateway"`
	Decisions []map[string]any `json:"decisions"`
	// At 是这条请求的时刻：网关行的 ts，没有网关行时是判定行里最早的那个。
	At string `json:"at"`
	// Class 是结果类别（Classes）；Forwarded 是有没有转给后端或承运商（yes、no、unknown）；
	// DurationMS 是总耗时：只有网关行有，没有就是 null；TraceID 是判定行里 traceparent 的 trace id，没有就是 null。
	Class      string  `json:"class"`
	Forwarded  string  `json:"forwarded"`
	DurationMS *int64  `json:"duration_ms"`
	TraceID    *string `json:"trace_id"`
}

// RequestResult 是查询的结果。Truncated 为真是命中的比给出的多，更早的被略去了。
type RequestResult struct {
	Requests    []RequestRow `json:"requests"`
	Truncated   bool         `json:"truncated"`
	MissingDays []string     `json:"missing_days"`
	// NextCursor 不空：还有更早的，或者这一次没读完（ScanLimitReached）。没有就是没有更早的了。
	NextCursor string `json:"next_cursor,omitempty"`
	// ScanLimitReached 为真：读够了 MaxScanLines 行就停下了，所以这一页可能不满；用 NextCursor 接着读。
	ScanLimitReached bool `json:"scan_limit_reached"`
	// ScannedLines 是这一次解码了多少行日志。
	ScannedLines int `json:"scanned_lines"`
	// Next 是读日志的一侧给的接着读的位置；Service 把它编成 NextCursor。
	Next *PageResume `json:"-"`
}

// ErrBadQuery：查询参数不合边界。
var ErrBadQuery = errors.New("bad query")

// Bound 把没给的补成默认值，并检查边界：时间范围不得超过 MaxRequestRange、Since 不晚于 Until、条数 1 到 200、
// 筛选值不超长不带控制字符。Until 晚于 now 时按 now 算。
func (q LogQuery) Bound(now time.Time) (LogQuery, error) {
	q.Q = strings.TrimSpace(q.Q)
	if q.Cursor != "" {
		c, err := decodeCursor(q.Cursor)
		if err != nil {
			return q, errors.New("bad query: cursor")
		}
		if (!q.Since.IsZero() && !q.Since.Equal(c.Since)) || (!q.Until.IsZero() && !q.Until.Equal(c.Until)) {
			return q, errors.New("bad query: the cursor was made for another time range")
		}
		q.Since, q.Until, q.Resume = c.Since, c.Until, &PageResume{Day: c.Day, Off: c.Off, Ts: c.Ts}
		if c.Off < 0 {
			return q, errors.New("bad query: cursor")
		}
		if _, err := time.Parse("2006-01-02", c.Day); err != nil {
			return q, errors.New("bad query: cursor")
		}
		if c.Filters != q.fingerprint() {
			return q, errors.New("bad query: the cursor was made for other filters")
		}
	}
	if q.Until.IsZero() || q.Until.After(now) {
		q.Until = now
	}
	if q.Since.IsZero() {
		q.Since = q.Until.Add(-DefaultRequestRange)
	}
	if !q.Since.Before(q.Until) || q.Until.Sub(q.Since) > MaxRequestRange {
		return q, errors.New("bad query: the time range must be positive and at most 7 days")
	}
	if q.Limit == 0 {
		q.Limit = DefaultRequestRows
	}
	if q.Limit < 1 || q.Limit > MaxRequestRows {
		return q, errors.New("bad query: limit must be 1 to 200")
	}
	if q.Status < 0 || q.Status > 599 {
		return q, errors.New("bad query: status")
	}
	if q.Route != "" && q.NoRoute {
		return q, errors.New("bad query: route and no_route exclude each other")
	}
	if q.Class != "" && !validClass(q.Class) {
		return q, errors.New("bad query: class must be one of " + strings.Join(Classes, ", "))
	}
	if len(q.Q) > MaxSearchBytes {
		return q, errors.New("bad query: q is longer than 128 bytes")
	}
	if q.ScanLimit == 0 || q.ScanLimit > MaxScanLines {
		q.ScanLimit = MaxScanLines
	}
	for _, v := range []string{q.Subject, q.Backend, q.Route, q.DecisionID, q.Q} {
		if len(v) > maxFilterBytes {
			return q, errors.New("bad query: a filter value is too long")
		}
		for _, r := range v {
			if r < 0x20 || r == 0x7f {
				return q, errors.New("bad query: a filter value has control characters")
			}
		}
	}
	return q, nil
}

func validClass(c string) bool {
	for _, k := range Classes {
		if k == c {
			return true
		}
	}
	return false
}

// fingerprint 是除游标以外的条件（含已定下的时间范围）的摘要：游标只能配着做它的那个查询用。
// Bound 里 Until 取 now 之前不能算，所以有游标时先比，没有游标时由 Cursor 方法在 Bound 之后算。
func (q LogQuery) fingerprint() string {
	h := sha256.New()
	for _, part := range []string{q.Pool, q.Subject, q.Backend, q.DecisionID, strconv.Itoa(q.Status), q.Class, strings.ToLower(q.Q)} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	// 后加的条件只在给了的时候写进去：升级前发出去的游标还能用。
	if q.Route != "" || q.NoRoute {
		h.Write([]byte("route\x00" + q.Route))
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

type cursorBody struct {
	V       int       `json:"v"`
	Day     string    `json:"d"`
	Off     int64     `json:"o"`
	Ts      string    `json:"t"`
	Since   time.Time `json:"s"`
	Until   time.Time `json:"u"`
	Filters string    `json:"f"`
}

// EncodeCursor 把读日志的一侧给的位置编成不透明的串：位置加上这个查询的时间范围与条件，下一页用它。
func (q LogQuery) EncodeCursor(next PageResume) string {
	raw, _ := json.Marshal(cursorBody{V: 1, Day: next.Day, Off: next.Off, Ts: next.Ts, Since: q.Since.UTC(), Until: q.Until.UTC(), Filters: q.fingerprint()})
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeCursor(s string) (cursorBody, error) {
	var c cursorBody
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || len(s) > 512 {
		return c, errors.New("cursor")
	}
	if err := json.Unmarshal(raw, &c); err != nil || c.V != 1 {
		return c, errors.New("cursor")
	}
	return c, nil
}
