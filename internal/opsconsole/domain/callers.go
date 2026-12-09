package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"time"
	"unicode"
	"unicode/utf8"
)

// 名单文件（ADR-0032 决策 7）：主体（客户端 id）到名字、租户名、内部或外部。
// 它由接入脚本的 export-callers 导出，控制台只读。
const (
	CallerKindInternal = "internal"
	CallerKindExternal = "external"

	// MaxCallers 是名单的条数上限；MaxCallerText 是名字与租户名的字节上限。
	MaxCallers    = 5000
	MaxCallerText = 128
)

// 名单状态。
const (
	CallersNotConfigured = "not_configured" // 没有给 --callers-file
	CallersOK            = "ok"             // 最近一次读成了，用的就是它
	CallersStale         = "stale"          // 最近一次读不成，沿用上一份（LoadedAt 是那一份读成的时间）
	CallersUnreadable    = "unreadable"     // 读不成，也没有上一份：没有名单可用
)

// 与限流服务的主体形状相同：日志里的 subject 只有这种字符。
var reCallerSubject = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._~-]{0,127}$`)

// Caller 是名单里的一项。
type Caller struct {
	Subject    string `json:"subject"`
	Name       string `json:"name"`
	TenantName string `json:"tenant_name"`
	Kind       string `json:"kind"`
}

// CallerList 是此刻有效的名单和它的状态。
type CallerList struct {
	Status string
	// GeneratedAt 是名单自己写的生成时间（文件里的 generated_at）；没有名单可用时为零值。
	GeneratedAt time.Time
	// LoadedAt 是控制台读成这一份的时间。
	LoadedAt time.Time
	// Error 与 ErrorAt 是最近一次读不成的原因与时间（Status 为 stale 或 unreadable 时有）。原因里没有路径。
	Error   string
	ErrorAt time.Time
	Callers []Caller
}

// ParseCallers 严格读名单：不认识的字段、重复的主体、超长或带控制字符的文字、超过 MaxCallers 条、
// 不是 1 的 version、不是 RFC 3339 的 generated_at、kind 不是 internal 或 external，都拒绝。
func ParseCallers(raw []byte) (time.Time, []Caller, error) {
	var doc struct {
		Version     *int      `json:"version"`
		GeneratedAt *string   `json:"generated_at"`
		Callers     *[]Caller `json:"callers"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&doc); err != nil {
		return time.Time{}, nil, fmt.Errorf("callers: %w", err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return time.Time{}, nil, errors.New("callers: unexpected data after the document")
	}
	if doc.Version == nil || *doc.Version != 1 {
		return time.Time{}, nil, errors.New("callers: version must be 1")
	}
	if doc.GeneratedAt == nil {
		return time.Time{}, nil, errors.New("callers: generated_at is required")
	}
	generated, err := time.Parse(time.RFC3339, *doc.GeneratedAt)
	if err != nil {
		return time.Time{}, nil, errors.New("callers: generated_at is not RFC 3339")
	}
	if doc.Callers == nil {
		return time.Time{}, nil, errors.New("callers: callers is required (an empty list is fine)")
	}
	list := *doc.Callers
	if len(list) > MaxCallers {
		return time.Time{}, nil, fmt.Errorf("callers: more than %d entries", MaxCallers)
	}
	seen := make(map[string]struct{}, len(list))
	for i, c := range list {
		switch {
		case !reCallerSubject.MatchString(c.Subject):
			return time.Time{}, nil, fmt.Errorf("callers[%d]: subject is missing or malformed", i)
		case c.Kind != CallerKindInternal && c.Kind != CallerKindExternal:
			return time.Time{}, nil, fmt.Errorf("callers[%d]: kind must be internal or external", i)
		case !plainText(c.Name, 1):
			return time.Time{}, nil, fmt.Errorf("callers[%d]: name is empty, too long or has control characters", i)
		case !plainText(c.TenantName, 0):
			return time.Time{}, nil, fmt.Errorf("callers[%d]: tenant_name is too long or has control characters", i)
		}
		if _, dup := seen[c.Subject]; dup {
			return time.Time{}, nil, fmt.Errorf("callers[%d]: subject %q appears twice", i, c.Subject)
		}
		seen[c.Subject] = struct{}{}
	}
	if list == nil {
		list = []Caller{}
	}
	return generated, list, nil
}

func plainText(s string, minBytes int) bool {
	if len(s) < minBytes || len(s) > MaxCallerText || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}
