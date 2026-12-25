package filestore

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strconv"
	"sync"
	"time"

	"go.idp.xyz/idp-gateway/internal/ingresslimit/adapters/wire"
	"go.idp.xyz/idp-gateway/internal/ingresslimit/domain"
	"go.idp.xyz/idp-gateway/internal/ingresslimit/ports"
)

// maxGrantsBytes 是接口权限文件的上限：一项一百多个接口约十几 KB，够几百个客户。
const maxGrantsBytes = 8 << 20

// Grants 是落在文件里的接口权限表（ADR-0045）。读和换照封禁表，写照限额表：
//
//   - 文件是 0600，别人可读就读不成；启动时读不成就不启动。「谁也没有限制」是写着空列表的文件，不是没有文件：
//     文件丢了不能等于所有客户什么都能调；
//   - 运行中文件被换就整份重读，读不成沿用上一份，同一份坏文件只记一次；
//   - 写先核对 expected_version，再写盘，最后换内存：写不成就什么也没改。
type Grants struct {
	path   string
	logger *slog.Logger
	now    func() time.Time

	writing sync.Mutex

	mu        sync.Mutex
	inWrite   bool
	table     *domain.GrantTable
	version   string
	seen      os.FileInfo
	readAt    time.Time
	loadError *ports.LoadError
}

// LoadGrants 读接口权限文件，读不成就返回错误，调用方应当不启动。
func LoadGrants(path string, logger *slog.Logger) (*Grants, error) {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	g := &Grants{path: path, logger: logger, now: time.Now}
	version, table, info, err := readGrants(path)
	if err != nil {
		return nil, err
	}
	g.table, g.version, g.seen, g.readAt = table, version, info, g.now()
	return g, nil
}

func readGrants(path string) (string, *domain.GrantTable, os.FileInfo, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", nil, nil, fmt.Errorf("grants: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", nil, nil, fmt.Errorf("grants: %w", err)
	}
	if mode := info.Mode().Perm(); mode&0o077 != 0 {
		return "", nil, info, fmt.Errorf("grants %s: mode %04o is readable by others; want 0600 or stricter", path, mode)
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxGrantsBytes+1))
	if err != nil {
		return "", nil, info, fmt.Errorf("grants: %w", err)
	}
	if len(raw) > maxGrantsBytes {
		return "", nil, info, fmt.Errorf("grants %s: file is larger than %d bytes", path, maxGrantsBytes)
	}
	version, table, err := wire.ParseGrants(raw)
	if err != nil {
		return "", nil, info, fmt.Errorf("grants %s: %w", path, err)
	}
	return version, table, info, nil
}

// Current 实现 ports.Grants：文件变了就先重读，读不成沿用上一份。
func (g *Grants) Current() *domain.GrantTable {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refreshLocked()
	return g.table
}

func (g *Grants) refreshLocked() {
	if g.inWrite {
		return
	}
	info, err := os.Stat(g.path)
	if err != nil {
		if g.seen != nil {
			g.seen = nil
			g.fail("grants file cannot be seen; still using the last one that loaded", err)
		}
		return
	}
	if g.seen != nil && sameFile(g.seen, info) {
		return
	}
	version, table, read, err := readGrants(g.path)
	if err != nil {
		g.seen = info
		if read != nil {
			g.seen = read
		}
		g.fail("grants file did not load; still using the last one that loaded", err)
		return
	}
	g.table, g.version, g.seen, g.readAt, g.loadError = table, version, read, g.now(), nil
	g.logger.Info("grants file loaded again", "path", g.path, "grants", table.Len(), "version", version)
}

func (g *Grants) fail(message string, err error) {
	g.loadError = &ports.LoadError{At: g.now(), Error: err.Error()}
	g.logger.Error(message, "path", g.path, "error", err.Error(), "grants", g.table.Len())
}

// View 实现 ports.GrantStore：此刻生效的整张表。
func (g *Grants) View() ports.GrantsView {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refreshLocked()
	view := ports.GrantsView{Version: g.version, ReadAt: g.readAt, Entries: g.table.Entries()}
	if g.loadError != nil {
		copied := *g.loadError
		view.LoadError = &copied
	}
	return view
}

// Set 实现 ports.GrantStore：同一个对象在同一个应用上的那一项整个换掉，没有就加上。
func (g *Grants) Set(grant domain.Grant, expectedVersion string) (ports.GrantChange, error) {
	return g.change(grant.Key(), &grant, expectedVersion)
}

// Remove 实现 ports.GrantStore。
func (g *Grants) Remove(key domain.GrantKey, expectedVersion string) (ports.GrantChange, error) {
	return g.change(key, nil, expectedVersion)
}

func (g *Grants) change(key domain.GrantKey, after *domain.Grant, expected string) (ports.GrantChange, error) {
	g.writing.Lock()
	defer g.writing.Unlock()
	g.setInWrite(true)
	defer g.setInWrite(false)

	release, err := hold(g.path)
	if err != nil {
		return ports.GrantChange{}, fmt.Errorf("%w: %v", ports.ErrNotWritten, err)
	}
	defer release()

	// 以磁盘上此刻的文件为准，不是内存：有人可能刚换过。
	version, disk, _, err := readGrants(g.path)
	if err != nil {
		return ports.GrantChange{}, fmt.Errorf("%w: %v", ports.ErrUnreadable, err)
	}
	if expected != version {
		return ports.GrantChange{}, &ports.VersionConflict{Current: version}
	}
	change := ports.GrantChange{PreviousVersion: version, Version: nextGrantsVersion(version), After: after}
	entries := disk.Entries()
	at := -1
	for i := range entries {
		if entries[i].Key() == key {
			was := entries[i]
			change.Before, at = &was, i
		}
	}
	switch {
	case after != nil && at >= 0:
		entries[at] = *after
	case after != nil:
		entries = append(entries, *after)
	case at >= 0:
		entries = append(entries[:at], entries[at+1:]...)
	default:
		return ports.GrantChange{}, fmt.Errorf("grant %s %q on %q: %w", key.Kind, key.Value, key.Backend, ports.ErrNotFound)
	}
	table, err := domain.NewGrantTable(entries)
	if err != nil {
		return ports.GrantChange{}, fmt.Errorf("%w: %v", ports.ErrInvalid, err)
	}
	encoded, err := wire.MarshalGrants(change.Version, table.Entries())
	if err == nil && len(encoded) > maxGrantsBytes {
		// 写下去就再也读不回来：重启会起不来
		err = errors.New("the file would be too large")
	}
	if err != nil {
		return ports.GrantChange{}, fmt.Errorf("%w: %v", ports.ErrInvalid, err)
	}
	if err := writeAtomic(g.path, encoded, 0o600); err != nil {
		return ports.GrantChange{}, fmt.Errorf("%w: %v", ports.ErrNotWritten, err)
	}
	info, statErr := os.Stat(g.path)
	g.mu.Lock()
	g.table, g.version, g.readAt, g.loadError, g.seen = table, change.Version, g.now(), nil, nil
	if statErr == nil {
		g.seen = info
	}
	g.mu.Unlock()
	g.logger.Info("grants changed through the admin API", "version", change.Version, "previous_version", version, "grants", table.Len())
	return change, nil
}

func (g *Grants) setInWrite(on bool) {
	g.mu.Lock()
	g.inWrite = on
	g.mu.Unlock()
}

// nextGrantsVersion：文件的版本是数字，一次改动加一；人手写成别的，就从 1 起（与原来的不同就够了）。
func nextGrantsVersion(previous string) string {
	n, err := strconv.ParseUint(previous, 10, 63)
	if err != nil {
		return "1"
	}
	return strconv.FormatUint(n+1, 10)
}
