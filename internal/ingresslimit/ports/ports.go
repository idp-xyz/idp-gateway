// Package ports 是限流服务向外要的东西：此刻该用的限额表、封禁表和接口权限表，以及管理接口要的几样存储。
package ports

import (
	"encoding/json"
	"errors"
	"time"

	"go.idp.xyz/idp-gateway/internal/ingresslimit/domain"
)

// Limits 给出此刻该用的限额表。实现自己决定什么时候重读；换表之后新表的桶是满的。
type Limits interface {
	Current() *domain.Table
}

// Blocks 给出此刻该用的封禁表。每个请求都问它一次，所以实现要便宜；
// 它自己决定什么时候重读磁盘，读不成沿用上一份。
type Blocks interface {
	Current() *domain.BlockTable
}

// Grants 给出此刻该用的接口权限表（ADR-0045）。和 Blocks 一样每个请求都问，读不成沿用上一份。
type Grants interface {
	Current() *domain.GrantTable
}

// 管理接口的存储会返回的错误。适配器用 errors.Is 认。
var (
	// ErrNotFound 是要删的封禁项或规则不存在。
	ErrNotFound = errors.New("not found")
	// ErrDuplicate 是同一个对象已经有一项没到期的封禁。
	ErrDuplicate = errors.New("already blocked")
	// ErrVersionConflict 是 expected_version 与此刻的 version 对不上。
	ErrVersionConflict = errors.New("version conflict")
	// ErrInvalid 是改完之后的整份表（或这一项）过不了校验；改动没有发生。
	ErrInvalid = errors.New("invalid")
	// ErrNotPersisted 只用于收紧：封禁已经在内存里生效，没有写成文件，重启之后会丢。
	ErrNotPersisted = errors.New("in effect but not persisted")
	// ErrNotWritten 是放宽或改限额没有写成文件，所以什么也没有改。
	ErrNotWritten = errors.New("not written")
	// ErrUnreadable 是磁盘上的文件读不成，无法在它上面合并，改动没有发生。
	ErrUnreadable = errors.New("state file unreadable")
)

// VersionConflict 带着此刻的 version 一起返回，控制台据此重读重来。
type VersionConflict struct{ Current string }

func (e *VersionConflict) Error() string        { return "version conflict: current version is " + e.Current }
func (e *VersionConflict) Is(target error) bool { return target == ErrVersionConflict }

// LoadError 是限额文件上一次读不成的原因。
type LoadError struct {
	At    time.Time
	Error string
}

// LimitsView 是此刻生效的整张限额表和它的来历。
type LimitsView struct {
	Version   string
	ReadAt    time.Time
	LoadError *LoadError
	Buckets   int
	Rules     []domain.Rule
}

// LimitsChange 是一次改限额的结果。
type LimitsChange struct {
	PreviousVersion string
	Version         string
	// Before 为 nil 表示新加的规则；After 为 nil 表示删掉的规则。
	Before, After *domain.Rule
}

// LimitsStore 是按规则改限额的存储：写之前合并磁盘上的最新一份，核对 expected_version，
// 整份过与读文件同一个校验才写；校验不过文件不动。
type LimitsStore interface {
	View() LimitsView
	Upsert(rule domain.Rule, expectedVersion string) (LimitsChange, error)
	Remove(id, expectedVersion string) (LimitsChange, error)
}

// BlockStore 是封禁表的存储。Add 是收紧：先在内存里生效再落盘，落盘失败时返回的项仍然生效，错误是 ErrNotPersisted。
// Remove 是放宽：先落盘，写不成就什么也不改。
type BlockStore interface {
	List() []domain.Block
	Add(entry domain.Block) (domain.Block, error)
	Remove(id string) (domain.Block, error)
}

// GrantsView 是此刻生效的整张接口权限表和它的来历。
type GrantsView struct {
	Version   string
	ReadAt    time.Time
	LoadError *LoadError
	Entries   []domain.Grant
}

// GrantChange 是一次改接口权限的结果。Before 为 nil 是新加的，After 为 nil 是删掉的。
type GrantChange struct {
	PreviousVersion string
	Version         string
	Before, After   *domain.Grant
}

// GrantStore 是接口权限的存储。一次改动可能一些接口开、另一些关，所以和限额一样先写盘、再换内存：写不成就什么也没改。
type GrantStore interface {
	View() GrantsView
	Set(grant domain.Grant, expectedVersion string) (GrantChange, error)
	Remove(key domain.GrantKey, expectedVersion string) (GrantChange, error)
}

// ChangeRecord 是 changes.jsonl 的一行：做了什么、前后各是什么、谁做的、为什么。
// Before 与 After 是 domain.Rule、domain.Block、domain.Grant 或 nil。
type ChangeRecord struct {
	Time      time.Time
	Operation string
	By        string
	Reason    string
	Before    any
	After     any
	// Version 是改限额或接口权限之后的 version，封禁没有。
	Version string
	// Persisted 为 false 表示改动在内存里生效了，没有写成文件。
	Persisted bool
}

// ChangeLog 追加改动记录，也读回最近的几行（管理接口的 GET /v1/ops/changes：控制台读不了 0600 的文件，从接口读）。
type ChangeLog interface {
	Append(record ChangeRecord) error
	// Recent 返回最近的至多 limit 行，新的在前；每一行是文件里的一个 JSON 对象，原样。文件还没有内容是空。
	Recent(limit int) ([]json.RawMessage, error)
}
