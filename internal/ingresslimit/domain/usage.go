package domain

import (
	"strings"
	"time"

	"go.idp.xyz/idp-gateway/internal/platform/tokenbucket"
)

// Usage 的两个上限：缺省与最多。
const (
	DefaultUsagePerRule = 10
	MaxUsagePerRule     = tokenbucket.MaxUsagePerRule
)

// BucketUsage 是一个桶的水位。Key 是按维度拆开的键（backend、subject、tenant、route 里这条规则用到的那些）。
type BucketUsage struct {
	Key           map[string]string
	Remaining     float64
	Capacity      float64
	SecondsToFull float64
}

// RuleUsage 是一条规则的用量。
type RuleUsage struct {
	RuleID        string
	MaxRequests   int
	WindowSeconds int
	Burst         int
	KeyDimensions []string
	Buckets       int
	Nearest       []BucketUsage
}

// Usage 给每条规则此刻最接近上限的至多 perRule 个桶。只读：不改任何桶。
func (t *Table) Usage(now time.Time, perRule int) []RuleUsage {
	if t == nil {
		return nil
	}
	raw := t.buckets.Usage(now, perRule)
	out := make([]RuleUsage, len(t.rules))
	for i, rule := range t.rules {
		u := RuleUsage{RuleID: rule.ID, MaxRequests: rule.MaxRequests, WindowSeconds: rule.WindowSeconds, Burst: rule.Burst,
			KeyDimensions: append([]string(nil), rule.KeyDimensions...), Buckets: raw[i].Buckets, Nearest: []BucketUsage{}}
		for _, level := range raw[i].Nearest {
			u.Nearest = append(u.Nearest, BucketUsage{Key: splitKey(level.Key), Remaining: level.Remaining,
				Capacity: level.Capacity, SecondsToFull: level.SecondsToFull})
		}
		out[i] = u
	}
	return out
}

// splitKey 把 keyFor 拼的「规则 id NUL (维度名 NUL 值 NUL)…」拆成维度名到值。
func splitKey(key string) map[string]string {
	parts := strings.Split(key, "\x00")
	out := map[string]string{}
	for i := 1; i+1 < len(parts); i += 2 {
		out[parts[i]] = parts[i+1]
	}
	return out
}
