package application

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"go.idp.xyz/idp-gateway/internal/ingresslimit/domain"
	"go.idp.xyz/idp-gateway/internal/ingresslimit/ports"
)

// 改动记录里的操作名。
const (
	OpAddBlock    = "add_block"
	OpRemoveBlock = "remove_block"
	OpUpsertRule  = "upsert_rule"
	OpRemoveRule  = "remove_rule"
	OpSetGrant    = "set_grant"
	OpRemoveGrant = "remove_grant"
)

// ErrBadRequest 是请求本身不合格（缺理由、值的形状不对），没有碰任何存储。
var ErrBadRequest = errors.New("bad request")

// ErrAuditNotWritten：改动已经做了，改动记录没写成。它与存储的错误分开，因为调用方要知道「做了，但没有记」。
var ErrAuditNotWritten = errors.New("change is in effect but the changes log was not written")

// ErrNoGrants：这个限流服务没有配接口权限的文件。
var ErrNoGrants = errors.New("grants are not configured")

// Admin 是管理接口背后的用例：封禁、解封、按规则改限额、改接口权限。每次写都要 by 和 reason，并追加一行改动记录。
// 它不认识 HTTP，也不知道操作者是不是真人：by 是控制台传来的字符串。
type Admin struct {
	limits ports.LimitsStore
	blocks ports.BlockStore
	grants ports.GrantStore
	log    ports.ChangeLog
	now    func() time.Time
	newID  func() string
}

// NewAdmin 构造 Admin。grants 可以是 nil：没有配接口权限的文件，那几个用例都是 ErrNoGrants。
func NewAdmin(limits ports.LimitsStore, blocks ports.BlockStore, grants ports.GrantStore, log ports.ChangeLog) *Admin {
	return &Admin{limits: limits, blocks: blocks, grants: grants, log: log, now: time.Now, newID: randomBlockID}
}

func randomBlockID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return "blk-" + hex.EncodeToString(b[:])
}

// BlockView 是读口里的一项：封禁加上「此刻是否已到期」。
type BlockView struct {
	domain.Block
	Expired bool
}

// MaxChanges 是改动记录一次最多给多少行。
const MaxChanges = 200

// Changes 读最近的 limit 行改动记录，新的在前。limit 要在 1 到 MaxChanges 之间。
func (a *Admin) Changes(limit int) ([]json.RawMessage, error) {
	if limit < 1 || limit > MaxChanges {
		return nil, fmt.Errorf("%w: limit must be 1 to %d", ErrBadRequest, MaxChanges)
	}
	rows, err := a.log.Recent(limit)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ports.ErrUnreadable, err)
	}
	return rows, nil
}

// Blocks 列出封禁表，含已到期的（它们不再生效，但操作员看得到）。
func (a *Admin) Blocks() []BlockView {
	now := a.now()
	entries := a.blocks.List()
	out := make([]BlockView, len(entries))
	for i, entry := range entries {
		out[i] = BlockView{Block: entry, Expired: entry.Expired(now)}
	}
	return out
}

// AddBlockInput 是加一项封禁要的东西。Backend 与 ExpiresAt 可空。
type AddBlockInput struct {
	Kind, Value, Backend string
	ExpiresAt            time.Time
	By, Reason           string
}

// AddBlock 加一项封禁。返回的项在返回时已经在内存里生效：下一个判定就会命中它。
// 错误是 ports.ErrNotPersisted 时项仍然生效（只是重启会丢），调用方要如实告诉操作员。
func (a *Admin) AddBlock(in AddBlockInput) (domain.Block, error) {
	now := a.now()
	entry := domain.Block{ID: a.newID(), Kind: in.Kind, Value: in.Value, Backend: in.Backend,
		Reason: in.Reason, By: in.By, At: now, ExpiresAt: in.ExpiresAt}
	if err := domain.ValidateBlock(entry); err != nil {
		return domain.Block{}, fmt.Errorf("%w: %v", ErrBadRequest, err)
	}
	if !in.ExpiresAt.IsZero() && !in.ExpiresAt.After(now) {
		return domain.Block{}, fmt.Errorf("%w: expires_at is already past", ErrBadRequest)
	}
	// 收紧：就算改动记录写不成，封禁也不撤回，所以不先问记录。
	stored, err := a.blocks.Add(entry)
	if err != nil && !errors.Is(err, ports.ErrNotPersisted) {
		return stored, err
	}
	persisted := err == nil
	if logErr := a.log.Append(ports.ChangeRecord{Time: now, Operation: OpAddBlock, By: in.By, Reason: in.Reason,
		After: stored, Persisted: persisted}); logErr != nil {
		return stored, joinAudit(err, logErr)
	}
	return stored, err
}

// RemoveBlock 解封。放宽先落盘，写不成就什么也不改。
func (a *Admin) RemoveBlock(id, by, reason string) (domain.Block, error) {
	if err := domain.ValidateAudit(by, reason); err != nil {
		return domain.Block{}, fmt.Errorf("%w: %v", ErrBadRequest, err)
	}
	removed, err := a.blocks.Remove(id)
	if err != nil {
		return domain.Block{}, err
	}
	if logErr := a.log.Append(ports.ChangeRecord{Time: a.now(), Operation: OpRemoveBlock, By: by, Reason: reason,
		Before: removed, Persisted: true}); logErr != nil {
		return removed, joinAudit(nil, logErr)
	}
	return removed, nil
}

// Limits 是此刻生效的整张限额表。
func (a *Admin) Limits() ports.LimitsView { return a.limits.View() }

// UpsertRule 加或换一条规则。expectedVersion 对不上返回 ports.ErrVersionConflict；
// 合并之后的整份过不了校验返回 ports.ErrInvalid，文件没有动。
func (a *Admin) UpsertRule(rule domain.Rule, expectedVersion, by, reason string) (ports.LimitsChange, error) {
	if err := a.checkVersioned(expectedVersion, by, reason); err != nil {
		return ports.LimitsChange{}, err
	}
	change, err := a.limits.Upsert(rule, expectedVersion)
	if err != nil {
		return ports.LimitsChange{}, err
	}
	return change, a.logLimits(OpUpsertRule, by, reason, change)
}

// RemoveRule 删一条规则。
func (a *Admin) RemoveRule(id, expectedVersion, by, reason string) (ports.LimitsChange, error) {
	if err := a.checkVersioned(expectedVersion, by, reason); err != nil {
		return ports.LimitsChange{}, err
	}
	change, err := a.limits.Remove(id, expectedVersion)
	if err != nil {
		return ports.LimitsChange{}, err
	}
	return change, a.logLimits(OpRemoveRule, by, reason, change)
}

func (a *Admin) checkVersioned(expectedVersion, by, reason string) error {
	if expectedVersion == "" {
		return fmt.Errorf("%w: expected_version is required", ErrBadRequest)
	}
	if err := domain.ValidateAudit(by, reason); err != nil {
		return fmt.Errorf("%w: %v", ErrBadRequest, err)
	}
	return nil
}

func (a *Admin) logLimits(operation, by, reason string, change ports.LimitsChange) error {
	if err := a.log.Append(ports.ChangeRecord{Time: a.now(), Operation: operation, By: by, Reason: reason,
		Before: change.Before, After: change.After, Version: change.Version, Persisted: true}); err != nil {
		return joinAudit(nil, err)
	}
	return nil
}

// Grants 是此刻生效的整张接口权限表。
func (a *Admin) Grants() (ports.GrantsView, error) {
	if a.grants == nil {
		return ports.GrantsView{}, ErrNoGrants
	}
	return a.grants.View(), nil
}

// SetGrantInput 是设一项接口权限要的东西：这一项原来有就整个换掉。
type SetGrantInput struct {
	Kind, Value, Backend string
	Routes               map[string][]string
	ExpectedVersion      string
	By, Reason           string
}

// SetGrant 设一项接口权限，从下一个请求起生效。expectedVersion 对不上返回 ports.ErrVersionConflict。
func (a *Admin) SetGrant(in SetGrantInput) (ports.GrantChange, error) {
	if a.grants == nil {
		return ports.GrantChange{}, ErrNoGrants
	}
	if in.Routes == nil {
		return ports.GrantChange{}, fmt.Errorf("%w: routes is required; to allow nothing it is {}", ErrBadRequest)
	}
	if err := a.checkVersioned(in.ExpectedVersion, in.By, in.Reason); err != nil {
		return ports.GrantChange{}, err
	}
	grant := domain.Grant{Kind: in.Kind, Value: in.Value, Backend: in.Backend, Routes: in.Routes, Reason: in.Reason, By: in.By, At: a.now()}
	if err := domain.ValidateGrant(grant); err != nil {
		return ports.GrantChange{}, fmt.Errorf("%w: %v", ErrBadRequest, err)
	}
	change, err := a.grants.Set(grant, in.ExpectedVersion)
	if err != nil {
		return ports.GrantChange{}, err
	}
	return change, a.logGrant(OpSetGrant, in.By, in.Reason, change)
}

// RemoveGrant 删一项接口权限：这个对象改照公司的或应用的默认，都没有就是不限制。
func (a *Admin) RemoveGrant(key domain.GrantKey, expectedVersion, by, reason string) (ports.GrantChange, error) {
	if a.grants == nil {
		return ports.GrantChange{}, ErrNoGrants
	}
	if err := a.checkVersioned(expectedVersion, by, reason); err != nil {
		return ports.GrantChange{}, err
	}
	if err := domain.ValidateGrantKey(key); err != nil {
		return ports.GrantChange{}, fmt.Errorf("%w: %v", ErrBadRequest, err)
	}
	change, err := a.grants.Remove(key, expectedVersion)
	if err != nil {
		return ports.GrantChange{}, err
	}
	return change, a.logGrant(OpRemoveGrant, by, reason, change)
}

func (a *Admin) logGrant(operation, by, reason string, change ports.GrantChange) error {
	if err := a.log.Append(ports.ChangeRecord{Time: a.now(), Operation: operation, By: by, Reason: reason,
		Before: change.Before, After: change.After, Version: change.Version, Persisted: true}); err != nil {
		return joinAudit(nil, err)
	}
	return nil
}

func joinAudit(cause, logErr error) error {
	if cause == nil {
		return fmt.Errorf("%w: %v", ErrAuditNotWritten, logErr)
	}
	return errors.Join(cause, fmt.Errorf("%w: %v", ErrAuditNotWritten, logErr))
}
