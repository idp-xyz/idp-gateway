package filestore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"go.idp.xyz/idp-gateway/internal/gatewaylogs/domain"
	"go.idp.xyz/idp-gateway/internal/gatewaylogs/ports"
)

// 计数文件与存活标记（ADR-0032 工作包 3）。
//
//	<目录>/<池>/<日期>.stats.jsonl   一行一个分钟格子或一小时的调用方表，序号 n 连续（domain.StatsLine）
//	<目录>/_logd/alive.json          存活标记：隔几秒更新一次（domain.Alive）
//	<目录>/_logd/pending.json        还没定下来的分钟与小时，截至算出它的那一刻（domain.Pending）
//
// 计数是天文件的派生物，不是另一份事实：缺了、坏了，都能从天文件重算（application/stats.go）。

const (
	AliveFile   = "alive.json"
	PendingFile = "pending.json"
	// maxAuxBytes 是读 AuxDir 里一个文件最多读多少：它们是几 KB 到几百 KB 的东西，更大的不是 logd 写的。
	maxAuxBytes = 8 << 20
	// maxStatsBytes 是读一个计数文件最多读多少。
	maxStatsBytes = 256 << 20
)

// ParseStats 读一个计数文件的内容。day 是文件的日期（yyyy-mm-dd），格子的时刻要在这一天里。
func ParseStats(data []byte, day string) domain.StatsDay {
	d := domain.StatsDay{Exists: true}
	damage := func(format string, a ...any) {
		if !d.Damaged {
			d.Damaged, d.Why = true, fmt.Sprintf(format, a...)
		}
	}
	rest := data
	var expect int64 = 1
	for lineNo := 1; len(rest) > 0; lineNo++ {
		nl := bytes.IndexByte(rest, '\n')
		if nl < 0 {
			damage("line %d has no end (a write was cut short)", lineNo)
			break
		}
		raw := rest[:nl]
		rest = rest[nl+1:]
		if len(bytes.TrimSpace(raw)) == 0 {
			damage("line %d is empty", lineNo)
			continue
		}
		var l domain.StatsLine
		if err := json.Unmarshal(raw, &l); err != nil {
			damage("line %d is not understood", lineNo)
			continue
		}
		var layout string
		switch l.Kind {
		case domain.StatsMinute:
			layout = domain.MinuteLayout
		case domain.StatsHour:
			layout = domain.HourLayout
		default:
			damage("line %d has kind %q", lineNo, l.Kind)
			continue
		}
		if _, err := time.Parse(layout, l.At); err != nil || !strings.HasPrefix(l.At, day) {
			damage("line %d has a time that does not belong in the file of %s", lineNo, day)
			continue
		}
		if l.Seq != expect {
			damage("line %d has sequence number %d, expected %d", lineNo, l.Seq, expect)
		}
		expect = l.Seq + 1
		if l.Seq > d.LastSeq {
			d.LastSeq = l.Seq
		}
		d.Lines = append(d.Lines, l)
	}
	return d
}

// ReadStats 读 dir 下某池某天（yyyy-mm-dd）的计数文件。文件不在不是错误（Exists 为假）。
func ReadStats(dir, pool, day string) (domain.StatsDay, error) {
	if err := domain.ValidatePool(pool); err != nil {
		return domain.StatsDay{}, err
	}
	t, err := time.Parse(dayLayout, day)
	if err != nil {
		return domain.StatsDay{}, err
	}
	f, err := os.Open(StatsFile(dir, pool, t))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return domain.StatsDay{}, nil
		}
		return domain.StatsDay{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return domain.StatsDay{}, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxStatsBytes {
		return domain.StatsDay{}, fmt.Errorf("filestore: %s is not a stats file this version reads", f.Name())
	}
	data := make([]byte, info.Size())
	if _, err := f.ReadAt(data, 0); err != nil && info.Size() > 0 {
		return domain.StatsDay{}, err
	}
	return ParseStats(data, day), nil
}

// ReadAux 读 AuxDir 里的一个 JSON 文件。文件不在时返回 fs.ErrNotExist。
func ReadAux(dir, name string, into any) error {
	path := filepath.Join(dir, AuxDir, name)
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > maxAuxBytes {
		return fmt.Errorf("filestore: %s is not a file this version reads", name)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, into)
}

// LogDays 是某池有天文件的日期，从早到晚。
func LogDays(dir, pool string) ([]string, error) {
	if err := domain.ValidatePool(pool); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(filepath.Join(dir, pool))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var days []string
	for _, e := range entries {
		if day, kind, ok := fileOf(e.Name()); ok && kind == "" && e.Type().IsRegular() {
			days = append(days, day)
		}
	}
	sort.Strings(days)
	return days, nil
}

// LastLine 是某池最新一天的天文件里最后一行的时刻（行里的 ts）。没有就是 false。
func LastLine(dir, pool string) (time.Time, bool) {
	days, err := LogDays(dir, pool)
	for i := len(days) - 1; err == nil && i >= 0; i-- {
		t, _ := time.Parse(dayLayout, days[i])
		if at, ok := lastLineOf(DayFile(dir, pool, t)); ok {
			return at, true
		}
	}
	return time.Time{}, false
}

// lastLineOf 读一个天文件的最后一行（从尾往回，读得懂的第一行）的 ts。
func lastLineOf(path string) (time.Time, bool) {
	f, err := os.Open(path)
	if err != nil {
		return time.Time{}, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return time.Time{}, false
	}
	var found time.Time
	_ = reverseLines(f, info.Size(), func(_ int64, line []byte) bool {
		var e domain.Entry
		if json.Unmarshal(line, &e) != nil {
			return false
		}
		if at, err := e.Time(); err == nil {
			found = at
			return true
		}
		return false
	})
	return found, !found.IsZero()
}

// ---- Store：写计数文件与存活标记。它们和天文件一起算进目录的大小，一起到期 ----

func encodeStats(lines []domain.StatsLine) ([]byte, error) {
	var buf bytes.Buffer
	for _, l := range lines {
		raw, err := json.Marshal(l)
		if err != nil {
			return nil, err
		}
		buf.Write(raw)
		buf.WriteByte('\n')
	}
	return buf.Bytes(), nil
}

// AppendStats 把几行追加到某池某天的计数文件。lines 的序号由调用的人排好。写不下（目录到了上限、腾不出）返回 ports.ErrFull。
func (s *Store) AppendStats(pool, day string, lines []domain.StatsLine) error {
	if err := domain.ValidatePool(pool); err != nil {
		return err
	}
	t, err := time.Parse(dayLayout, day)
	if err != nil {
		return err
	}
	data, err := encodeStats(lines)
	if err != nil || len(data) == 0 {
		return err
	}
	k := key{pool, day, kindStats}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.makeRoom(k, int64(len(data))); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(s.opts.Dir, pool), s.opts.DirMode); err != nil {
		return err
	}
	path := StatsFile(s.opts.Dir, pool, t)
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("filestore: %s is not a regular file", path)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, s.opts.FileMode)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := f.Chmod(s.opts.FileMode); err != nil {
		return err
	}
	n, err := f.Write(data)
	s.sizes[k] += int64(n)
	s.total += int64(n)
	return err
}

// ReplaceStats 用 lines 换掉某池某天的计数文件（先写临时文件再改名，读的人看到的不是旧的就是新的）。
func (s *Store) ReplaceStats(pool, day string, lines []domain.StatsLine) error {
	if err := domain.ValidatePool(pool); err != nil {
		return err
	}
	t, err := time.Parse(dayLayout, day)
	if err != nil {
		return err
	}
	data, err := encodeStats(lines)
	if err != nil {
		return err
	}
	k := key{pool, day, kindStats}
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.sizes[k]
	if need := int64(len(data)) - old; need > 0 {
		if err := s.makeRoom(k, need); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Join(s.opts.Dir, pool), s.opts.DirMode); err != nil {
		return err
	}
	if err := s.replaceFile(StatsFile(s.opts.Dir, pool, t), data); err != nil {
		return err
	}
	s.total += int64(len(data)) - old
	s.sizes[k] = int64(len(data))
	return nil
}

// DropStats 删某池某天的计数文件（没有也不是错）。
func (s *Store) DropStats(pool, day string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := key{pool, day, kindStats}
	if _, ok := s.sizes[k]; !ok {
		return nil
	}
	return s.remove(k, "rebuild")
}

// WriteAux 把 v 写成 AuxDir 里的一个 JSON 文件（先临时文件再改名）。这类文件小，覆盖写，算进目录总量但不受上限拦：
// 存活标记写不下，等于 logd 看起来死了。
func (s *Store) WriteAux(name string, v any) error {
	if name == "" || strings.ContainsAny(name, "/\\") || strings.HasPrefix(name, ".") {
		return fmt.Errorf("filestore: bad file name %q", name)
	}
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	dir := filepath.Join(s.opts.Dir, AuxDir)
	if err := os.MkdirAll(dir, s.opts.DirMode); err != nil {
		return err
	}
	if err := s.replaceFile(filepath.Join(dir, name), data); err != nil {
		return err
	}
	k := key{AuxDir, "", name}
	s.total += int64(len(data)) - s.sizes[k]
	s.sizes[k] = int64(len(data))
	return nil
}

// replaceFile 写临时文件、改名。目录是 logd 的，临时文件以点开头，rescan 不数它。
func (s *Store) replaceFile(path string, data []byte) error {
	tmp := filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".tmp")
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, s.opts.FileMode)
	if err != nil {
		return err
	}
	if err := f.Chmod(s.opts.FileMode); err != nil {
		f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// makeRoom：再放 need 个字节装不下时，从最旧的一天删起（不删 k 那一天和更晚的）；还是装不下就是满了。
func (s *Store) makeRoom(k key, need int64) error {
	if s.total+need <= s.opts.MaxBytes {
		return nil
	}
	s.evict(k.day, need)
	if s.total+need > s.opts.MaxBytes {
		return ports.ErrFull
	}
	return nil
}

// StatsBytes 是目录里计数文件与 AuxDir 文件此刻的总字节数（按 logd 自己记的）。
func (s *Store) StatsBytes() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int64
	for k, v := range s.sizes {
		if k.kind != "" {
			n += v
		}
	}
	return n
}

// Files 把一个 Store 接成 ports.StatsFiles：写走 Store（算进大小上限），读与拼请求走同一个目录。
type Files struct{ *Store }

var _ ports.StatsFiles = Files{}

// NewFiles 是 Files。
func NewFiles(s *Store) Files { return Files{s} }

// Each 见 ports.StatsFiles。
func (f Files) Each(ctx context.Context, pool string, since, until time.Time, fn func(time.Time, domain.Request)) error {
	_, err := Page(ctx, f.opts.Dir, PageQuery{Pool: pool, Since: since, Until: until, Limit: 1, MaxLines: 1<<62 - 1,
		Sink: func(r PageRow) { fn(r.AnchorTs, r.Request) }})
	return err
}

// LogDays 见 ports.StatsFiles。
func (f Files) LogDays(pool string) ([]string, error) { return LogDays(f.opts.Dir, pool) }

// LastLine 见 ports.StatsFiles。
func (f Files) LastLine(pool string) (time.Time, bool) { return LastLine(f.opts.Dir, pool) }

// LastLineOfDay 见 ports.StatsFiles。
func (f Files) LastLineOfDay(pool, day string) (time.Time, bool) {
	t, err := time.Parse(dayLayout, day)
	if err != nil {
		return time.Time{}, false
	}
	return lastLineOf(DayFile(f.opts.Dir, pool, t))
}

// ReadStats 见 ports.StatsFiles。
func (f Files) ReadStats(pool, day string) (domain.StatsDay, error) {
	return ReadStats(f.opts.Dir, pool, day)
}

// ReadAux 见 ports.StatsFiles。
func (f Files) ReadAux(name string, into any) error { return ReadAux(f.opts.Dir, name, into) }

// LatestStatsDay 是某池最新一天的计数文件的日期；一个也没有时 ok 为假。
func LatestStatsDay(dir, pool string) (string, bool) {
	entries, err := os.ReadDir(filepath.Join(dir, pool))
	if err != nil {
		return "", false
	}
	latest := ""
	for _, e := range entries {
		if day, kind, ok := fileOf(e.Name()); ok && kind == kindStats && e.Type().IsRegular() && day > latest {
			latest = day
		}
	}
	return latest, latest != ""
}
