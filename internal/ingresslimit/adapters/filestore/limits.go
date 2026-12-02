// Package filestore 从文件读限额表，文件被换掉就热重读。
package filestore

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"

	"go.idp.xyz/idp-gateway/internal/ingresslimit/domain"
)

// maxLimitsBytes 是限额文件的上限。它在请求路径上被重读，不能把一份巨大的文件整个吞进来。
const maxLimitsBytes = 1 << 20

// Limits 是从文件读入的限额表。
//
// 文件里没有秘密，0644 和 0600 都可以。启动时读不成就返回错误；之后文件被换掉则整份重读，
// 新文件读不成就继续用上一份，并记一条错误。同一份坏文件只记一次。换文件要写临时文件再改名。
// 与出站的配额文件（egressauthz 的 filestore.RateLimits）是同一套做法。
type Limits struct {
	path   string
	logger *slog.Logger

	mu      sync.Mutex
	seen    os.FileInfo
	table   *domain.Table
	version string
}

// Load 读限额文件。格式是 {"version","rules":[...]}，不认识的字段拒绝。
func Load(path string, logger *slog.Logger) (*Limits, error) {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	l := &Limits{path: path, logger: logger}
	table, info, version, err := l.read()
	if err != nil {
		return nil, err
	}
	l.table, l.seen, l.version = table, info, version
	return l, nil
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

	info, err := os.Stat(l.path)
	if err != nil {
		if l.seen != nil {
			l.seen = nil
			l.logger.Error("limits file cannot be seen; still using the last one that loaded",
				"path", l.path, "error", err.Error(), "rules", l.table.Len())
		}
		return l.table
	}
	if l.seen != nil && sameFile(l.seen, info) {
		return l.table
	}
	table, read, version, err := l.read()
	if err != nil {
		l.seen = info
		l.logger.Error("limits file did not load; still using the last one that loaded",
			"path", l.path, "error", err.Error(), "rules", l.table.Len())
		return l.table
	}
	l.table, l.seen, l.version = table, read, version
	l.logger.Info("limits file loaded again", "path", l.path, "rules", table.Len(), "version", version)
	return l.table
}

// sameFile 报告两次 Stat 看到的是不是同一个文件内容：改名换入会换 inode，原地改写会变修改时间或大小。
func sameFile(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.ModTime().Equal(b.ModTime()) && a.Size() == b.Size()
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
	version, rules, err := parse(raw)
	if err != nil {
		return nil, nil, "", fmt.Errorf("limits %s: %w", l.path, err)
	}
	table, err := domain.NewTable(rules)
	if err != nil {
		return nil, nil, "", fmt.Errorf("limits %s: %w", l.path, err)
	}
	return table, info, version, nil
}

type document struct {
	Version *string `json:"version"`
	Rules   *[]rule `json:"rules"`
}

type rule struct {
	ID            string     `json:"id"`
	KeyDimensions []string   `json:"key_dimensions"`
	MaxRequests   int        `json:"max_requests"`
	WindowSeconds int        `json:"window_seconds"`
	Burst         int        `json:"burst"`
	Match         *ruleMatch `json:"match"`
}

type ruleMatch struct {
	Backend *string `json:"backend"`
	Subject *string `json:"subject"`
	Tenant  *string `json:"tenant"`
}

func parse(raw []byte) (string, []domain.Rule, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var doc document
	if err := decoder.Decode(&doc); err != nil {
		return "", nil, err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return "", nil, errors.New("unexpected data after the limits document")
	}
	if doc.Version == nil || *doc.Version == "" {
		return "", nil, errors.New("version is required")
	}
	if doc.Rules == nil {
		return "", nil, errors.New("rules is required")
	}
	rules := make([]domain.Rule, len(*doc.Rules))
	for i, r := range *doc.Rules {
		match, err := r.Match.toDomain(r.ID)
		if err != nil {
			return "", nil, err
		}
		rules[i] = domain.Rule{ID: r.ID, KeyDimensions: r.KeyDimensions, MaxRequests: r.MaxRequests,
			WindowSeconds: r.WindowSeconds, Burst: r.Burst, Match: match}
	}
	if err := domain.ValidateRules(rules); err != nil {
		return "", nil, err
	}
	return *doc.Version, rules, nil
}

// toDomain 把 match 对象变成领域里的 Match。写了的项不许是空串：空串在领域里表示「不过滤」，
// 文件里写个空串多半是漏填，宁可拒绝也不悄悄变成对所有请求生效。
func (m *ruleMatch) toDomain(ruleID string) (domain.Match, error) {
	if m == nil {
		return domain.Match{}, nil
	}
	var out domain.Match
	for name, pair := range map[string]struct {
		value  *string
		target *string
	}{
		"backend": {m.Backend, &out.Backend},
		"subject": {m.Subject, &out.Subject},
		"tenant":  {m.Tenant, &out.Tenant},
	} {
		if pair.value == nil {
			continue
		}
		if *pair.value == "" {
			return domain.Match{}, fmt.Errorf("limit rule %q: match.%s must not be empty", ruleID, name)
		}
		*pair.target = *pair.value
	}
	return out, nil
}
