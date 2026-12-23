// Package domain 是告警的规则（docs/adr/ADR-0037.md）：一件事什么时候该告诉人、什么时候算过去了、用什么话说。
// 它不读文件、不发请求；此刻是几点由调用方给。
package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Severity 与控制台的两级相同：要处理、要留意。
type Severity string

const (
	SeverityAction Severity = "action"
	SeverityWatch  Severity = "watch"
)

func (s Severity) rank() int {
	switch s {
	case SeverityAction:
		return 2
	case SeverityWatch:
		return 1
	}
	return 0
}

// Item 是控制台「需要处理」里的一项，形状与 GET /v1/overview 的 attention 里的一项相同。
type Item struct {
	Kind              string         `json:"kind"`
	Pool              string         `json:"pool"`
	Severity          Severity       `json:"severity"`
	Since             string         `json:"since,omitempty"`
	SinceIsLowerBound bool           `json:"since_is_lower_bound,omitempty"`
	Facts             map[string]any `json:"facts,omitempty"`
}

// Key 认出「同一件事」。同一个池同一种情况只有一项；不属于哪一个池的（日志收集）用它影响的池来分。
func (i Item) Key() string {
	if i.Pool != "" {
		return i.Kind + "|" + i.Pool
	}
	return i.Kind + "|" + strings.Join(textsOf(i.Facts["pools"]), ",")
}

// Parts 是一项里各自能单独变坏的东西：出错的后端、没在跑的服务、快到期的证书。
// 后来又多了一个，要再说一次，不能因为「这一种已经说过了」就不出声。
func (i Item) Parts() []string {
	var out []string
	switch i.Kind {
	case "backend_errors":
		out = fieldsOf(i.Facts["backends"], "backend")
	case "certificate_expiring":
		out = fieldsOf(i.Facts["certificates"], "file")
	case "tended_service_down":
		out = textsOf(i.Facts["services"])
	}
	sort.Strings(out)
	return out
}

// Report 是控制台写的状态文件：什么时候写的、看着哪些池、现在有哪些「需要处理」。
type Report struct {
	V         int       `json:"v"`
	WrittenAt time.Time `json:"written_at"`
	Pools     []string  `json:"pools"`
	Items     []Item    `json:"attention"`
}

// ReportVersion 是状态文件的格式号。
const ReportVersion = 1

// ParseReport 读状态文件。认不得的格式号、没有时刻、没有种类或级别认不得的项都是错：读不懂的状态当作没有状态，不当作「一切正常」。
func ParseReport(raw []byte) (Report, error) {
	var r Report
	if err := json.Unmarshal(raw, &r); err != nil {
		return Report{}, errors.New("not the JSON this program reads")
	}
	if r.V != ReportVersion {
		return Report{}, fmt.Errorf("format version %d, this program reads version %d", r.V, ReportVersion)
	}
	if r.WrittenAt.IsZero() {
		return Report{}, errors.New("written_at is missing")
	}
	for n, i := range r.Items {
		if i.Kind == "" || i.Severity.rank() == 0 {
			return Report{}, fmt.Errorf("attention[%d] has no kind or an unknown severity", n)
		}
	}
	return r, nil
}

// textsOf 取一个字符串数组；别的形状是空。
func textsOf(v any) []string {
	list, _ := v.([]any)
	var out []string
	for _, x := range list {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// fieldsOf 取一个对象数组里每一项的某个字符串字段。
func fieldsOf(v any, field string) []string {
	var out []string
	for _, m := range objectsOf(v) {
		if s, ok := m[field].(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func objectsOf(v any) []map[string]any {
	list, _ := v.([]any)
	var out []map[string]any
	for _, x := range list {
		if m, ok := x.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}
