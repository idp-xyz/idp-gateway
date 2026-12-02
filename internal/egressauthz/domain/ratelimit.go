package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"go.idp.xyz/idp-gateway/internal/platform/tokenbucket"
)

// 配额维度。key 里必须有 provider_account：出站配额按 Provider 账户分开，
// 这和 contracts/gateway/policies/traffic-policy.schema.json 对 EGRESS 的要求一致。
const (
	dimensionProvider        = "provider"
	dimensionProviderAccount = "provider_account"
	dimensionTenant          = "tenant"
	dimensionOperation       = "operation"
	dimensionService         = "service"
)

// quotaBucketCap 是进程内令牌桶的个数上限，取共享令牌桶的上限。
const quotaBucketCap = tokenbucket.KeyCap

// QuotaRule 是一条配额。ProviderID、OperationID 为空表示不按这一项过滤。
// Burst 为 0 表示不单独给出，容量仍是 MaxRequests；给出时容量就是 Burst。
// 补充速率始终是 MaxRequests/WindowSeconds。
type QuotaRule struct {
	ID            string
	ProviderID    string
	OperationID   string
	KeyDimensions []string
	MaxRequests   int
	WindowSeconds int
	// Burst 可选。0 表示缺省，容量等于 MaxRequests。给出时必须满足 1 <= Burst <= MaxRequests，
	// 桶的容量取 Burst。补充速率始终是 MaxRequests/WindowSeconds，不随 Burst 改变。
	Burst int
}

// RateLimitSubject 是一次出站调用里参与配额键的身份。账户是判定选定的那个，不是调用方随口申请的。
type RateLimitSubject struct {
	ProviderID  string
	AccountID   string
	TenantID    string
	OperationID string
	ServiceID   string
}

// ValidateQuotaRules 拒绝重复的 id、缺少 provider_account、不认识或重复的维度，以及越界的数字。
// 空列表是合法的：没有任何配额，请求都放行。
func ValidateQuotaRules(rules []QuotaRule) error {
	seen := make(map[string]struct{}, len(rules))
	for _, rule := range rules {
		if err := tokenbucket.CheckID(seen, rule.ID); err != nil {
			return err
		}
		if err := rule.spec().Validate(); err != nil {
			return err
		}
		if err := validateDimensions(rule); err != nil {
			return err
		}
	}
	return nil
}

// spec 是这条规则里桶的三个数，机制在 internal/platform/tokenbucket。
func (r QuotaRule) spec() tokenbucket.Spec {
	return tokenbucket.Spec{ID: r.ID, MaxRequests: r.MaxRequests, WindowSeconds: r.WindowSeconds, Burst: r.Burst}
}

func validateDimensions(rule QuotaRule) error {
	if len(rule.KeyDimensions) == 0 {
		return fmt.Errorf("quota rule %q: key_dimensions must include provider_account", rule.ID)
	}
	seen := make(map[string]struct{}, len(rule.KeyDimensions))
	hasAccount := false
	for _, name := range rule.KeyDimensions {
		if !knownDimension(name) {
			return fmt.Errorf("quota rule %q: unknown key dimension %q", rule.ID, name)
		}
		if _, ok := seen[name]; ok {
			return fmt.Errorf("quota rule %q: key dimension %q is duplicated", rule.ID, name)
		}
		seen[name] = struct{}{}
		if name == dimensionProviderAccount {
			hasAccount = true
		}
	}
	if !hasAccount {
		return fmt.Errorf("quota rule %q: key_dimensions must include provider_account", rule.ID)
	}
	return nil
}

func knownDimension(name string) bool {
	switch name {
	case dimensionProvider, dimensionProviderAccount, dimensionTenant, dimensionOperation, dimensionService:
		return true
	default:
		return false
	}
}

// QuotaTable 是一组出站配额规则，加上共享令牌桶里的桶。规则在构造之后不变。
// 补充速率、容量、「先查完再一起扣」和多条拒绝时取最长等待的语义见 tokenbucket.Table。
type QuotaTable struct {
	rules   []compiledRule
	buckets *tokenbucket.Table
}

type compiledRule struct {
	id            string
	providerID    string
	operationID   string
	dimensions    []string
	capacityCount int
	maxRequests   int
	windowSeconds int
}

// NewQuotaTable 校验并编译规则。规则切片之后再改，不影响这张表。
func NewQuotaTable(rules []QuotaRule) (*QuotaTable, error) {
	if err := ValidateQuotaRules(rules); err != nil {
		return nil, err
	}
	compiled := make([]compiledRule, len(rules))
	specs := make([]tokenbucket.Spec, len(rules))
	for i, rule := range rules {
		dimensions := make([]string, len(rule.KeyDimensions))
		copy(dimensions, rule.KeyDimensions)
		specs[i] = rule.spec()
		compiled[i] = compiledRule{
			id:            rule.ID,
			providerID:    rule.ProviderID,
			operationID:   rule.OperationID,
			dimensions:    dimensions,
			capacityCount: specs[i].Capacity(),
			maxRequests:   rule.MaxRequests,
			windowSeconds: rule.WindowSeconds,
		}
	}
	buckets, err := tokenbucket.NewTable(specs)
	if err != nil {
		return nil, err
	}
	return &QuotaTable{rules: compiled, buckets: buckets}, nil
}

// bucketCount 是此刻的桶数，只给测试看键上限。
func (t *QuotaTable) bucketCount() int { return t.buckets.Len() }

// QuotaCharge 是一条规则对这次调用要扣的配额。Key 是内部键的 SHA-256，64 位小写十六进制。
// 内部键用 NUL 分隔，不能放进 JSON；这里只留指纹。Capacity 在规则写了 Burst 时取 Burst，否则取 MaxRequests。
type QuotaCharge struct {
	Key           string
	MaxRequests   int
	WindowSeconds int
	Capacity      int
}

// Charges 列出 subject 命中的规则，不创建桶，也不扣令牌。没有命中时返回空切片：
// 调用方零次远程调用，直接放行。
func (t *QuotaTable) Charges(subject RateLimitSubject) []QuotaCharge {
	if t == nil || len(t.rules) == 0 {
		return nil
	}
	out := make([]QuotaCharge, 0, len(t.rules))
	for i := range t.rules {
		rule := &t.rules[i]
		if !rule.matches(subject) {
			continue
		}
		sum := sha256.Sum256([]byte(rule.key(subject)))
		out = append(out, QuotaCharge{
			Key:           hex.EncodeToString(sum[:]),
			MaxRequests:   rule.maxRequests,
			WindowSeconds: rule.windowSeconds,
			Capacity:      rule.capacityCount,
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// Allow 报告 now 这一刻 subject 是否还有配额。拒绝时 retryAfterSeconds 至少为 1。
// 没有任何规则匹配时放行，也不创建桶。
func (t *QuotaTable) Allow(now time.Time, subject RateLimitSubject) (allowed bool, retryAfterSeconds int) {
	if t == nil || len(t.rules) == 0 {
		return true, 0
	}
	hits := make([]tokenbucket.Hit, 0, len(t.rules))
	for i := range t.rules {
		rule := &t.rules[i]
		if rule.matches(subject) {
			hits = append(hits, tokenbucket.Hit{Rule: i, Key: rule.key(subject)})
		}
	}
	return t.buckets.Charge(now, hits)
}

func (r *compiledRule) matches(subject RateLimitSubject) bool {
	if r.providerID != "" && r.providerID != subject.ProviderID {
		return false
	}
	return r.operationID == "" || r.operationID == subject.OperationID
}

func (r *compiledRule) key(subject RateLimitSubject) string {
	var b strings.Builder
	b.WriteString(r.id)
	b.WriteByte(0)
	for _, name := range r.dimensions {
		b.WriteString(name)
		b.WriteByte(0)
		b.WriteString(dimensionValue(name, subject))
		b.WriteByte(0)
	}
	return b.String()
}

func dimensionValue(name string, subject RateLimitSubject) string {
	switch name {
	case dimensionProvider:
		return subject.ProviderID
	case dimensionProviderAccount:
		return subject.AccountID
	case dimensionTenant:
		return subject.TenantID
	case dimensionOperation:
		return subject.OperationID
	case dimensionService:
		return subject.ServiceID
	default:
		return ""
	}
}
