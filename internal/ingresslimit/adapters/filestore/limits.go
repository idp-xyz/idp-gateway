// Package filestore 从文件读限额表和封禁表，文件被换掉就热重读；管理接口的写也落在这些文件上。
package filestore

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"regexp"
	"strconv"
	"sync"
	"time"

	"go.idp.xyz/idp-gateway/internal/ingresslimit/adapters/wire"
	"go.idp.xyz/idp-gateway/internal/ingresslimit/domain"
	"go.idp.xyz/idp-gateway/internal/ingresslimit/ports"
)

// maxLimitsBytes 是限额文件的上限。它在请求路径上被重读，不能把一份巨大的文件整个吞进来。
const maxLimitsBytes = 1 << 20

var reConsoleVersion = regexp.MustCompile(`^console-([0-9]{1,15})$`)

// Limits 是从文件读入的限额表。
//
// 文件里没有秘密，0644 和 0600 都可以。启动时读不成就返回错误；之后文件被换掉则整份重读，
// 新文件读不成就继续用上一份，并记一条错误。同一份坏文件只记一次。换文件要写临时文件再改名。
// 与出站的配额文件（egressauthz 的 filestore.RateLimits）是同一套做法。
//
// 管理接口（Upsert、Remove）改的是同一个文件：写前占旁边的锁文件、读磁盘上最新的一份（可能有人在 layout 里换过）、
// 核对 expected_version、合并、整份过读文件用的同一个解析和校验，过了才写临时文件改名。限额没有「收紧先生效」一说：
// 一次改动可能一条规则调紧、另一条调松，所以统一是先写盘、再换内存，写不成就什么也没改。
type Limits struct {
	path   string
	logger *slog.Logger
	now    func() time.Time

	// writing 让改动一个一个来；mu 只护内存里的状态，写文件时不占着它，判定路径不会被磁盘拖住。
	writing sync.Mutex

	mu        sync.Mutex
	inWrite   bool
	seen      os.FileInfo
	table     *domain.Table
	version   string
	readAt    time.Time
	loadError *ports.LoadError
}

// Load 读限额文件。格式是 {"version","rules":[...]}，不认识的字段拒绝。
func Load(path string, logger *slog.Logger) (*Limits, error) {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	l := &Limits{path: path, logger: logger, now: time.Now}
	table, info, version, err := l.read()
	if err != nil {
		return nil, err
	}
	l.table, l.seen, l.version, l.readAt = table, info, version, l.now()
	return l, nil
}

// Check 只读一遍文件、用服务启动时同一个解析和校验，不运行任何东西。返回 version 与规则条数。
func Check(path string) (string, int, error) {
	l := &Limits{path: path}
	table, _, version, err := l.read()
	if err != nil {
		return "", 0, err
	}
	return version, table.Len(), nil
}

// Len 是最近一次读成的规则条数，供启动日志使用。
func (l *Limits) Len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.table.Len()
}

// Version 是最近一次读成的文件的 version。
func (l *Limits) Version() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.version
}

// Current 实现 ports.Limits：文件变了就先重读，重读失败时沿用上一份。
func (l *Limits) Current() *domain.Table {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.refreshLocked()
	return l.table
}

// refreshLocked 在 mu 里调用。管理接口正在写时不看文件：改名一完成它就会把新表换进内存，
// 这里抢先读到半路的文件只会白读一次。
func (l *Limits) refreshLocked() {
	if l.inWrite {
		return
	}
	info, err := os.Stat(l.path)
	if err != nil {
		if l.seen != nil {
			l.seen = nil
			l.logger.Error("limits file cannot be seen; still using the last one that loaded",
				"path", l.path, "error", err.Error(), "rules", l.table.Len())
			l.loadError = &ports.LoadError{At: l.now(), Error: err.Error()}
		}
		return
	}
	if l.seen != nil && sameFile(l.seen, info) {
		return
	}
	table, read, version, err := l.read()
	if err != nil {
		l.seen = info
		l.loadError = &ports.LoadError{At: l.now(), Error: err.Error()}
		l.logger.Error("limits file did not load; still using the last one that loaded",
			"path", l.path, "error", err.Error(), "rules", l.table.Len())
		return
	}
	l.table, l.seen, l.version, l.readAt, l.loadError = table, read, version, l.now(), nil
	l.logger.Info("limits file loaded again", "path", l.path, "rules", table.Len(), "version", version)
}

// View 实现 ports.LimitsStore：此刻生效的整张表。先看一眼文件，别人换过的就是新的。
func (l *Limits) View() ports.LimitsView {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.refreshLocked()
	view := ports.LimitsView{Version: l.version, ReadAt: l.readAt, Buckets: l.table.Buckets(), Rules: l.table.Rules()}
	if l.loadError != nil {
		copied := *l.loadError
		view.LoadError = &copied
	}
	return view
}

// read 读一遍文件。返回的 FileInfo 属于实际读到的那个文件。
func (l *Limits) read() (*domain.Table, os.FileInfo, string, error) {
	file, err := os.Open(l.path)
	if err != nil {
		return nil, nil, "", fmt.Errorf("limits: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, nil, "", fmt.Errorf("limits: %w", err)
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxLimitsBytes+1))
	if err != nil {
		return nil, nil, "", fmt.Errorf("limits: %w", err)
	}
	if int64(len(raw)) > maxLimitsBytes {
		return nil, nil, "", fmt.Errorf("limits %s: file is larger than %d bytes", l.path, maxLimitsBytes)
	}
	table, version, err := compile(raw)
	if err != nil {
		return nil, nil, "", fmt.Errorf("limits %s: %w", l.path, err)
	}
	return table, info, version, nil
}

// compile 是限额文档唯一的「解析加校验加编译」：读文件和管理接口写之前都走它。
func compile(raw []byte) (*domain.Table, string, error) {
	version, rules, err := wire.ParseLimits(raw)
	if err != nil {
		return nil, "", err
	}
	table, err := domain.NewTable(rules)
	if err != nil {
		return nil, "", err
	}
	return table, version, nil
}

// Upsert 实现 ports.LimitsStore：同 id 的规则原地换掉，没有就加到最后。
func (l *Limits) Upsert(rule domain.Rule, expectedVersion string) (ports.LimitsChange, error) {
	return l.change(expectedVersion, func(rules []domain.Rule) ([]domain.Rule, *domain.Rule, *domain.Rule, error) {
		next := append([]domain.Rule(nil), rules...)
		after := rule
		for i := range next {
			if next[i].ID == rule.ID {
				before := next[i]
				next[i] = rule
				return next, &before, &after, nil
			}
		}
		return append(next, rule), nil, &after, nil
	})
}

// Remove 实现 ports.LimitsStore。删掉一条正被别的规则取代的共用规则会让整份表过不了校验，被拒绝。
func (l *Limits) Remove(id, expectedVersion string) (ports.LimitsChange, error) {
	return l.change(expectedVersion, func(rules []domain.Rule) ([]domain.Rule, *domain.Rule, *domain.Rule, error) {
		for i := range rules {
			if rules[i].ID == id {
				before := rules[i]
				next := append(append([]domain.Rule(nil), rules[:i]...), rules[i+1:]...)
				return next, &before, nil, nil
			}
		}
		return nil, nil, nil, fmt.Errorf("rule %q: %w", id, ports.ErrNotFound)
	})
}

func (l *Limits) change(expected string,
	mutate func([]domain.Rule) ([]domain.Rule, *domain.Rule, *domain.Rule, error)) (ports.LimitsChange, error) {
	l.writing.Lock()
	defer l.writing.Unlock()
	l.setInWrite(true)
	defer l.setInWrite(false)

	release, err := hold(l.path)
	if err != nil {
		return ports.LimitsChange{}, fmt.Errorf("%w: %v", ports.ErrNotWritten, err)
	}
	defer release()

	// 以磁盘上此刻的文件为准，不是内存：layout 可能刚换过，内存还没看到。
	raw, err := os.ReadFile(l.path)
	if err != nil {
		return ports.LimitsChange{}, fmt.Errorf("%w: %v", ports.ErrUnreadable, err)
	}
	if len(raw) > maxLimitsBytes {
		return ports.LimitsChange{}, fmt.Errorf("%w: file is larger than %d bytes", ports.ErrUnreadable, maxLimitsBytes)
	}
	version, rules, err := wire.ParseLimits(raw)
	if err != nil {
		return ports.LimitsChange{}, fmt.Errorf("%w: %v", ports.ErrUnreadable, err)
	}
	if expected != version { // control:no-version-check
		return ports.LimitsChange{}, &ports.VersionConflict{Current: version}
	}
	next, before, after, err := mutate(rules)
	if err != nil {
		return ports.LimitsChange{}, err
	}
	nextVersion := nextConsoleVersion(version)
	encoded, err := wire.MarshalLimits(nextVersion, next)
	if err != nil {
		return ports.LimitsChange{}, err
	}
	// 与读文件同一个解析和校验：写出去的字节再读一遍。过不了就拒绝，文件一个字不动。
	table, _, err := compile(encoded)
	if err != nil {
		return ports.LimitsChange{}, fmt.Errorf("%w: %v", ports.ErrInvalid, err)
	}
	mode := os.FileMode(0o644)
	if info, statErr := os.Stat(l.path); statErr == nil {
		mode = info.Mode().Perm()
	}
	if err := writeAtomic(l.path, encoded, mode); err != nil {
		return ports.LimitsChange{}, fmt.Errorf("%w: %v", ports.ErrNotWritten, err)
	}
	info, statErr := os.Stat(l.path)
	l.mu.Lock()
	l.table, l.version, l.readAt, l.loadError = table, nextVersion, l.now(), nil
	if statErr == nil {
		l.seen = info
	} else {
		l.seen = nil
	}
	l.mu.Unlock()
	l.logger.Info("limits changed through the admin API", "version", nextVersion, "previous_version", version, "rules", table.Len())
	return ports.LimitsChange{PreviousVersion: version, Version: nextVersion, Before: before, After: after}, nil
}

func (l *Limits) setInWrite(on bool) {
	l.mu.Lock()
	l.inWrite = on
	l.mu.Unlock()
}

// nextConsoleVersion：console-<n> 之后是 console-<n+1>；文件原来是别的写法（layout 放进来的）就从 console-1 起。
// 前缀 console- 是 install.sh layout 认「控制台改过」的记号。
func nextConsoleVersion(previous string) string {
	if m := reConsoleVersion.FindStringSubmatch(previous); m != nil {
		if n, err := strconv.ParseUint(m[1], 10, 64); err == nil {
			return "console-" + strconv.FormatUint(n+1, 10)
		}
	}
	return "console-1"
}
