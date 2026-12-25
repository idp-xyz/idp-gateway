// Package wire 是限流服务的文件与管理接口共用的 JSON 形状：限额文件、封禁文件、接口权限文件（grants.go），和它们的单条写法。
// 文件适配器和 HTTP 适配器都用它，规则的字段只在这里有一份定义；解析与校验仍是 domain 的。
package wire

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"go.idp.xyz/idp-gateway/internal/ingresslimit/domain"
)

// Rule 是一条规则的 JSON。
type Rule struct {
	ID            string     `json:"id"`
	KeyDimensions []string   `json:"key_dimensions"`
	MaxRequests   int        `json:"max_requests"`
	WindowSeconds int        `json:"window_seconds"`
	Burst         int        `json:"burst,omitempty"`
	Match         *RuleMatch `json:"match,omitempty"`
	Replaces      []string   `json:"replaces,omitempty"`
}

// RuleMatch 是 match 对象。用指针区分「没写」和「写了空串」。
type RuleMatch struct {
	Backend *string `json:"backend,omitempty"`
	Subject *string `json:"subject,omitempty"`
	Tenant  *string `json:"tenant,omitempty"`
}

type limitsDocument struct {
	Version *string `json:"version"`
	Rules   *[]Rule `json:"rules"`
}

// Strict 解一个 JSON 文档：不认识的字段拒绝，后面不许有多余的内容。
func Strict(raw []byte, into any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errors.New("unexpected data after the document")
	}
	return nil
}

// ParseLimits 是限额文件唯一的解析：读文件、管理接口合并之后的整份校验，走的都是这一条。
func ParseLimits(raw []byte) (string, []domain.Rule, error) {
	var doc limitsDocument
	if err := Strict(raw, &doc); err != nil {
		return "", nil, err
	}
	if doc.Version == nil || *doc.Version == "" {
		return "", nil, errors.New("version is required")
	}
	if doc.Rules == nil {
		return "", nil, errors.New("rules is required")
	}
	rules := make([]domain.Rule, len(*doc.Rules))
	for i, r := range *doc.Rules {
		rule, err := r.ToDomain()
		if err != nil {
			return "", nil, err
		}
		rules[i] = rule
	}
	if err := domain.ValidateRules(rules); err != nil {
		return "", nil, err
	}
	return *doc.Version, rules, nil
}

// MarshalLimits 写出限额文件。规则都是已经过了 ValidateRules 的。
func MarshalLimits(version string, rules []domain.Rule) ([]byte, error) {
	docs := make([]Rule, len(rules))
	for i, rule := range rules {
		docs[i] = FromRule(rule)
	}
	encoded, err := json.MarshalIndent(limitsDocument{Version: &version, Rules: &docs}, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(encoded, '\n'), nil
}

// DecodeRule 严格解一条规则（管理接口的 rule 字段）。数字、维度、replaces 的校验是 domain 的，这里只管形状。
func DecodeRule(raw []byte) (domain.Rule, error) {
	var doc Rule
	if err := Strict(raw, &doc); err != nil {
		return domain.Rule{}, err
	}
	return doc.ToDomain()
}

// ToDomain 把 JSON 里的规则变成领域里的。match 里写了的项不许是空串：空串在领域里表示「不过滤」，
// 写个空串多半是漏填，宁可拒绝也不悄悄变成对所有请求生效。
func (r Rule) ToDomain() (domain.Rule, error) {
	var match domain.Match
	if r.Match != nil {
		for name, pair := range map[string]struct {
			value  *string
			target *string
		}{
			"backend": {r.Match.Backend, &match.Backend},
			"subject": {r.Match.Subject, &match.Subject},
			"tenant":  {r.Match.Tenant, &match.Tenant},
		} {
			if pair.value == nil {
				continue
			}
			if *pair.value == "" {
				return domain.Rule{}, fmt.Errorf("limit rule %q: match.%s must not be empty", r.ID, name)
			}
			*pair.target = *pair.value
		}
	}
	return domain.Rule{ID: r.ID, KeyDimensions: r.KeyDimensions, MaxRequests: r.MaxRequests,
		WindowSeconds: r.WindowSeconds, Burst: r.Burst, Match: match, Replaces: r.Replaces}, nil
}

// FromRule 是 ToDomain 的反向。
func FromRule(rule domain.Rule) Rule {
	out := Rule{ID: rule.ID, KeyDimensions: append([]string{}, rule.KeyDimensions...), MaxRequests: rule.MaxRequests,
		WindowSeconds: rule.WindowSeconds, Burst: rule.Burst, Replaces: append([]string(nil), rule.Replaces...)}
	if rule.Match != (domain.Match{}) {
		m := &RuleMatch{}
		if rule.Match.Backend != "" {
			m.Backend = &rule.Match.Backend
		}
		if rule.Match.Subject != "" {
			m.Subject = &rule.Match.Subject
		}
		if rule.Match.Tenant != "" {
			m.Tenant = &rule.Match.Tenant
		}
		out.Match = m
	}
	return out
}

// Block 是一项封禁的 JSON。时间都是 RFC 3339。
type Block struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Value     string `json:"value"`
	Backend   string `json:"backend,omitempty"`
	Reason    string `json:"reason"`
	By        string `json:"by"`
	At        string `json:"at"`
	ExpiresAt string `json:"expires_at,omitempty"`
}

type blocksDocument struct {
	Entries *[]Block `json:"entries"`
}

// FromBlock 把领域里的封禁写成 JSON 形状。
func FromBlock(b domain.Block) Block {
	out := Block{ID: b.ID, Kind: b.Kind, Value: b.Value, Backend: b.Backend, Reason: b.Reason, By: b.By,
		At: b.At.UTC().Format(time.RFC3339Nano)}
	// 纳秒精度：到期时间写成整秒再读回来（重启之后）会比操作员要的早到期最多一秒。
	if !b.ExpiresAt.IsZero() {
		out.ExpiresAt = b.ExpiresAt.UTC().Format(time.RFC3339Nano)
	}
	return out
}

// ToDomain 把 JSON 里的封禁变成领域里的。
func (b Block) ToDomain() (domain.Block, error) {
	at, err := time.Parse(time.RFC3339, b.At)
	if err != nil {
		return domain.Block{}, fmt.Errorf("block %q: at: %w", b.ID, err)
	}
	out := domain.Block{ID: b.ID, Kind: b.Kind, Value: b.Value, Backend: b.Backend, Reason: b.Reason, By: b.By, At: at}
	if b.ExpiresAt != "" {
		out.ExpiresAt, err = time.Parse(time.RFC3339, b.ExpiresAt)
		if err != nil {
			return domain.Block{}, fmt.Errorf("block %q: expires_at: %w", b.ID, err)
		}
	}
	return out, nil
}

// ParseBlocks 解封禁文件：{"entries":[...]}。没有封禁是一份写着空列表的文件，不是没有文件。
func ParseBlocks(raw []byte) ([]domain.Block, error) {
	var doc blocksDocument
	if err := Strict(raw, &doc); err != nil {
		return nil, err
	}
	if doc.Entries == nil {
		return nil, errors.New(`"entries" is required; with nothing blocked it is []`)
	}
	out := make([]domain.Block, len(*doc.Entries))
	for i, entry := range *doc.Entries {
		block, err := entry.ToDomain()
		if err != nil {
			return nil, err
		}
		out[i] = block
	}
	return out, nil
}

// MarshalBlocks 写出封禁文件，没有表项时写 []，不写 null。
func MarshalBlocks(entries []domain.Block) ([]byte, error) {
	docs := make([]Block, len(entries))
	for i, entry := range entries {
		docs[i] = FromBlock(entry)
	}
	encoded, err := json.MarshalIndent(blocksDocument{Entries: &docs}, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(encoded, '\n'), nil
}
