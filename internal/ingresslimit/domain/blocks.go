package domain

import (
	"errors"
	"fmt"
	"regexp"
	"time"
	"unicode"
	"unicode/utf8"
)

// 封禁表项的种类。subject 封一个调用方（令牌里的 sub，Gatekeeper 客户端 id）；
// tenant 封一个租户名下的所有调用方。出站池没有这个概念（ADR-0031 决策 5）。
const (
	BlockSubject = "subject"
	BlockTenant  = "tenant"
)

// 审计字段的上限。理由是人写的一句话，操作者是控制台传来的登录名（sub）。
const (
	MaxReasonBytes = 512
	MaxByBytes     = 256
)

var reBlockID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// Block 是封禁表里的一项。Backend 非空时只封这个后端上的请求；ExpiresAt 为零值表示不到期（决策 3：默认不到期，
// 自动到期会悄悄把被封的调用方放回来）。到期的项不再生效，但留在表里直到被删，操作员看得到它曾经在。
type Block struct {
	ID        string
	Kind      string
	Value     string
	Backend   string
	Reason    string
	By        string
	At        time.Time
	ExpiresAt time.Time
}

// Expired 报告 now 时这一项是否已经到期。到期那一刻起不再生效。
func (b Block) Expired(now time.Time) bool {
	return !b.ExpiresAt.IsZero() && !now.Before(b.ExpiresAt)
}

// Matches 报告这一项管不管这次请求（不看到期）。没有租户的请求不会被租户封禁命中。
func (b Block) Matches(req Request) bool {
	if b.Backend != "" && b.Backend != req.Backend {
		return false
	}
	switch b.Kind {
	case BlockSubject:
		return req.Subject == b.Value
	case BlockTenant:
		return req.Tenant != "" && req.Tenant == b.Value
	}
	return false
}

// SameTarget 报告两项封的是不是同一个对象（种类、值、后端都相同）。
func (b Block) SameTarget(other Block) bool {
	return b.Kind == other.Kind && b.Value == other.Value && b.Backend == other.Backend
}

// ValidateBlock 守住一项封禁的形状。值的形状与限流判定里同一个值的形状相同：封禁写进去的字符串，
// 必须是 Decide 里可能出现的那一种，否则它永远不会命中，却让人以为封住了。
func ValidateBlock(b Block) error {
	if !reBlockID.MatchString(b.ID) {
		return errors.New("block id is missing or malformed")
	}
	switch b.Kind {
	case BlockSubject:
		if !reSubject.MatchString(b.Value) {
			return errors.New("block value is not a well-formed subject")
		}
	case BlockTenant:
		if b.Value == "" || !plainTenant(b.Value) {
			return errors.New("block value is not a well-formed tenant")
		}
	default:
		return fmt.Errorf("block kind must be %q or %q", BlockSubject, BlockTenant)
	}
	if b.Backend != "" && !reBackend.MatchString(b.Backend) {
		return errors.New("block backend is malformed")
	}
	if err := ValidateAudit(b.By, b.Reason); err != nil {
		return err
	}
	if b.At.IsZero() {
		return errors.New("block time is missing")
	}
	if !b.ExpiresAt.IsZero() && !b.ExpiresAt.After(b.At) {
		return errors.New("block expires_at must be after the time it was made")
	}
	return nil
}

// ValidateAudit 检查每次改动都要带的「谁」和「为什么」：非空、有长度上限、没有控制字符。
// 理由进日志和改动记录，不许带换行去伪造下一行。
func ValidateAudit(by, reason string) error {
	if err := plainLine(by, MaxByBytes); err != nil {
		return fmt.Errorf("by: %w", err)
	}
	if err := plainLine(reason, MaxReasonBytes); err != nil {
		return fmt.Errorf("reason: %w", err)
	}
	return nil
}

func plainLine(s string, limit int) error {
	switch {
	case s == "":
		return errors.New("is required")
	case len(s) > limit:
		return fmt.Errorf("is longer than %d bytes", limit)
	case !utf8.ValidString(s):
		return errors.New("is not valid UTF-8")
	}
	blank := true
	for _, r := range s {
		if unicode.IsControl(r) {
			return errors.New("has a control character")
		}
		if !unicode.IsSpace(r) {
			blank = false
		}
	}
	if blank {
		return errors.New("is required")
	}
	return nil
}

// BlockTable 是一组封禁，构造之后不变；换表就是换一个新的。
type BlockTable struct {
	entries []Block
}

// NewBlockTable 校验每一项、拒绝重复的 id 和重复的对象（同一个对象两项，到期时间哪个算数没有答案）。
func NewBlockTable(entries []Block) (*BlockTable, error) {
	seen := make(map[string]struct{}, len(entries))
	for i, entry := range entries {
		if err := ValidateBlock(entry); err != nil {
			return nil, fmt.Errorf("block %q: %w", entry.ID, err)
		}
		if _, ok := seen[entry.ID]; ok {
			return nil, fmt.Errorf("block %q is duplicated", entry.ID)
		}
		seen[entry.ID] = struct{}{}
		for _, earlier := range entries[:i] {
			if earlier.SameTarget(entry) && !earlier.Expired(entry.At) {
				return nil, fmt.Errorf("block %q blocks the same target as %q", entry.ID, earlier.ID)
			}
		}
	}
	return &BlockTable{entries: append([]Block(nil), entries...)}, nil
}

// Entries 是全部表项的副本，含已到期的。
func (t *BlockTable) Entries() []Block {
	if t == nil {
		return nil
	}
	return append([]Block(nil), t.entries...)
}

// Len 是表项数，含已到期的。
func (t *BlockTable) Len() int {
	if t == nil {
		return 0
	}
	return len(t.entries)
}

// Find 返回 now 时第一个管得到这次请求、且没有到期的封禁。
func (t *BlockTable) Find(now time.Time, req Request) (Block, bool) {
	if t == nil {
		return Block{}, false
	}
	for _, entry := range t.entries {
		if !entry.Expired(now) && entry.Matches(req) {
			return entry, true
		}
	}
	return Block{}, false
}
