package domain

import (
	"errors"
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
)

// LogQuery 是一次请求查询，已经过边界检查。
type LogQuery struct {
	Pool         string
	Since, Until time.Time
	Subject      string
	Backend      string
	DecisionID   string
	Status       int
	Limit        int
}

// RequestRow 是一次请求：网关的一行（可能没有）和与它同一个 decision_id 的判定行。
type RequestRow struct {
	Gateway   map[string]any   `json:"gateway"`
	Decisions []map[string]any `json:"decisions"`
}

// RequestResult 是查询的结果。Truncated 为真是命中的比给出的多，更早的被略去了。
type RequestResult struct {
	Requests    []RequestRow `json:"requests"`
	Truncated   bool         `json:"truncated"`
	MissingDays []string     `json:"missing_days"`
}

// ErrBadQuery：查询参数不合边界。
var ErrBadQuery = errors.New("bad query")

// Bound 把没给的补成默认值，并检查边界：时间范围不得超过 MaxRequestRange、Since 不晚于 Until、条数 1 到 200、
// 筛选值不超长不带控制字符。Until 晚于 now 时按 now 算。
func (q LogQuery) Bound(now time.Time) (LogQuery, error) {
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
	for _, v := range []string{q.Subject, q.Backend, q.DecisionID} {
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
