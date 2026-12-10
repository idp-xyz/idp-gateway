// Package filestore 把日志行存成 <目录>/<池>/<日期>.jsonl：一个池一个目录，一天一个文件，一行一条 JSON，不压缩。
// 日期是 UTC 的。旧的按保留天数删，目录总量按上限从最旧的一天删起。
package filestore

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"go.idp.xyz/idp-gateway/internal/gatewaylogs/domain"
	"go.idp.xyz/idp-gateway/internal/gatewaylogs/ports"
)

const (
	dayLayout = "2006-01-02"
	fileExt   = ".jsonl"
	// statsExt 是计数文件的后缀：<池>/<日期>.stats.jsonl，与天文件放在一起、同样的保留期、算进同一个大小上限。
	statsExt = ".stats.jsonl"
	// AuxDir 是目录下放存活标记与未定下的计数的子目录；它不是池（名字以下划线开头，过不了池名的检查）。
	AuxDir = "_logd"
	// bodiesExt 是头与正文文件的后缀：<池>/<日期>.bodies.jsonl（ADR-0033），与天文件放在一起，算进同一个大小上限。
	bodiesExt = ".bodies.jsonl"
	// kindStats 是 key.kind 里计数文件的记号；空是天文件；AuxDir 里的文件用文件名当记号。
	kindStats  = "stats"
	kindBodies = "bodies"
	// kindBodiesIdx 是 <日>.bodies.idx（bodiesidx.go）：正文文件的 req_id 索引，跟着正文文件走（同样的保留期，同时删，算进同一个上限）。
	kindBodiesIdx = "bodiesidx"
)

// Options 是一个存储的参数。没有默认值：每一项都由调用的人给，不在这里替他定。
type Options struct {
	Dir string
	// RetentionDays：天文件的天数比今天早多于这么多天就删（0 表示只留今天）。
	RetentionDays int
	// BodiesRetentionDays：头与正文文件（和它们的索引）的保留天数；nil 是与 RetentionDays 一样；不能比 RetentionDays 长
	// （正文没有元数据行就没有用）。过了它的正文文件删掉，天文件留着（控制台那时写「已过期」）。
	BodiesRetentionDays *int
	// MaxBytes：目录里所有 .jsonl 加起来的上限，必须大于 0。
	MaxBytes int64
	// DirMode、FileMode：新建的池目录和天文件的权限。控制台若是另一个账号，要读得到，就要把它们放宽到组可读，
	// 并让目录的属组是控制台的账号；这里不替它决定。
	DirMode, FileMode fs.FileMode
	// Removed 不为 nil 时，每删一个天文件调一次：why 是 "retention" 或 "size cap"。从写入路径里腾地方删的也在内，
	// 不然磁盘满了的时候没有人知道是哪一天的日志没了。它在存储的锁里被调，不要在里面再调存储。
	Removed func(pool, day, why string)
}

// key 认一个文件：天文件是 {池, 日期, ""}，计数文件是 {池, 日期, "stats"}，AuxDir 里的文件是 {AuxDir, "", 文件名}。
type key struct{ pool, day, kind string }

type handle struct {
	file *os.File
}

// Store 实现 ports.Store。
type Store struct {
	opts Options

	mu    sync.Mutex
	sizes map[key]int64
	total int64
	open  map[key]*handle
	// idx 是打开着的正文文件的索引状态（store_bodies.go）；bodiesRemoved 是按年龄、按大小删掉的正文文件数。
	idx           map[key]*idxState
	bodiesRemoved BodiesRemoved
	dayEvicted    int // 这一轮因为大小上限删掉的天文件与计数文件（Sweep 报告用）
}

var _ ports.Store = (*Store)(nil)

// New 打开（必要时建）目录，并数一遍里面已有的天文件。
func New(opts Options) (*Store, error) {
	switch {
	case opts.Dir == "":
		return nil, errors.New("filestore: a directory is required")
	case opts.RetentionDays < 0:
		return nil, errors.New("filestore: the retention cannot be negative")
	case opts.MaxBytes <= 0:
		return nil, errors.New("filestore: the size cap must be greater than zero")
	case opts.BodiesRetentionDays != nil && (*opts.BodiesRetentionDays < 0 || *opts.BodiesRetentionDays > opts.RetentionDays):
		return nil, fmt.Errorf("filestore: the bodies retention (%d days) must be between 0 and the log retention (%d days): bodies without their request line are of no use", *opts.BodiesRetentionDays, opts.RetentionDays)
	case opts.DirMode&0o700 != 0o700 || opts.FileMode&0o600 != 0o600:
		return nil, errors.New("filestore: the owner must be able to read and write the directory and the files")
	}
	if err := os.MkdirAll(opts.Dir, opts.DirMode); err != nil {
		return nil, err
	}
	s := &Store{opts: opts, open: map[key]*handle{}, idx: map[key]*idxState{}}
	if err := s.rescan(); err != nil {
		return nil, err
	}
	return s, nil
}

// rescan 按磁盘上的样子重算每个天文件的大小和总量。
func (s *Store) rescan() error {
	sizes := map[key]int64{}
	var total int64
	pools, err := os.ReadDir(s.opts.Dir)
	if err != nil {
		return err
	}
	for _, p := range pools {
		if p.IsDir() && p.Name() == AuxDir {
			files, err := os.ReadDir(filepath.Join(s.opts.Dir, AuxDir))
			if err != nil {
				return err
			}
			for _, f := range files {
				info, err := f.Info()
				if err != nil || !f.Type().IsRegular() || strings.HasPrefix(f.Name(), ".") {
					continue
				}
				sizes[key{AuxDir, "", f.Name()}] = info.Size()
				total += info.Size()
			}
			continue
		}
		if !p.IsDir() || domain.ValidatePool(p.Name()) != nil {
			continue
		}
		days, err := os.ReadDir(filepath.Join(s.opts.Dir, p.Name()))
		if err != nil {
			return err
		}
		for _, d := range days {
			day, kind, ok := fileOf(d.Name())
			if !ok || !d.Type().IsRegular() {
				continue
			}
			info, err := d.Info()
			if err != nil {
				continue // 刚被删了
			}
			sizes[key{p.Name(), day, kind}] = info.Size()
			total += info.Size()
		}
	}
	s.sizes, s.total = sizes, total
	return nil
}

// fileOf 认池目录里的一个文件名：天文件还是计数文件，哪一天。
func fileOf(name string) (day, kind string, ok bool) {
	if base, found := strings.CutSuffix(name, idxExt); found {
		if _, err := time.Parse(dayLayout, base); err == nil {
			return base, kindBodiesIdx, true
		}
		return "", "", false
	}
	if base, found := strings.CutSuffix(name, bodiesExt); found {
		if _, err := time.Parse(dayLayout, base); err == nil {
			return base, kindBodies, true
		}
		return "", "", false
	}
	if base, found := strings.CutSuffix(name, statsExt); found {
		if _, err := time.Parse(dayLayout, base); err == nil {
			return base, kindStats, true
		}
		return "", "", false
	}
	day, ok = dayOf(name)
	return day, "", ok
}

func dayOf(name string) (string, bool) {
	base, ok := strings.CutSuffix(name, fileExt)
	if !ok {
		return "", false
	}
	if _, err := time.Parse(dayLayout, base); err != nil {
		return "", false
	}
	return base, true
}

func (s *Store) path(k key) string {
	switch {
	case k.pool == AuxDir:
		return filepath.Join(s.opts.Dir, AuxDir, k.kind)
	case k.kind == kindStats:
		return filepath.Join(s.opts.Dir, k.pool, k.day+statsExt)
	case k.kind == kindBodies:
		return filepath.Join(s.opts.Dir, k.pool, k.day+bodiesExt)
	case k.kind == kindBodiesIdx:
		return filepath.Join(s.opts.Dir, k.pool, k.day+idxExt)
	}
	return filepath.Join(s.opts.Dir, k.pool, k.day+fileExt)
}

// StatsFile 是某池某天的计数文件路径。
func StatsFile(dir, pool string, day time.Time) string {
	return filepath.Join(dir, pool, day.UTC().Format(dayLayout)+statsExt)
}

// BodiesFile 是某池某天的头与正文文件路径。
func BodiesFile(dir, pool string, day time.Time) string {
	return filepath.Join(dir, pool, day.UTC().Format(dayLayout)+bodiesExt)
}

// DayFile 是某池某天的文件路径（查询用同一个规矩找它）。
func DayFile(dir, pool string, day time.Time) string {
	return filepath.Join(dir, pool, day.UTC().Format(dayLayout)+fileExt)
}

// Append 见 ports.Store。
func (s *Store) Append(entry domain.Entry, at time.Time) error {
	line, err := jsonLine(entry)
	if err != nil {
		return err
	}
	return s.append(key{entry.Pool, at.UTC().Format(dayLayout), ""}, line)
}

// AppendBodies 见 ports.Store。正文行写成之后，在索引里追加一条记录（store_bodies.go）。
func (s *Store) AppendBodies(pool string, rec domain.BodiesRecord, at time.Time) error {
	line, err := rec.MarshalLine()
	if err != nil {
		return err
	}
	return s.appendBodies(key{pool, at.UTC().Format(dayLayout), kindBodies}, rec.ReqID, line)
}

// append 把一行（元数据行、计数行）写进 k 的文件。大小上限是整个目录的：腾地方、记账都在这一处，天文件与头正文文件没有两套。
// 腾地方的次序见 makeRoomFor：头与正文先走，元数据行赢。
func (s *Store) append(k key, line []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.makeRoomFor(k.day, int64(len(line)), false) {
		return ports.ErrFull
	}
	h, err := s.handleFor(k)
	if err != nil {
		return err
	}
	n, err := h.file.Write(line)
	// 写了一半也要把已写的算进去，不然总量会比磁盘上的小。
	s.sizes[k] += int64(n)
	s.total += int64(n)
	if err != nil {
		s.closeHandle(k)
		return err
	}
	return nil
}

// jsonLine 是一行落盘的样子：紧凑的 JSON，键的先后是 domain.Entry 里字段的先后，末尾一个换行。
// 查询的子串预筛靠这个写法（query.go 的 needles）。
func jsonLine(e domain.Entry) ([]byte, error) {
	line, err := json.Marshal(e)
	if err != nil {
		return nil, err
	}
	return append(line, '\n'), nil
}

// less：日期早的先；日期相同池名小的先；再相同天文件先于计数文件。
func less(a, b key) bool {
	if a.day != b.day {
		return a.day < b.day
	}
	if a.pool != b.pool {
		return a.pool < b.pool
	}
	return a.kind < b.kind
}

// oldest 是日期最早的文件（日期相同取池名小的，再取天文件在计数文件之前），不含 keepDay 那一天。
// 计数文件和同一天的天文件一起走：天文件先删，下一轮就轮到它的计数文件。
func (s *Store) oldest(keepDay string) (key, bool) {
	var found key
	ok := false
	for k := range s.sizes {
		if k.day == "" || k.day >= keepDay || isBodiesFamily(k.kind) { // AuxDir 里的文件没有日期，不按日期删；头与正文走另一条路（makeRoomFor）
			continue
		}
		if !ok || less(k, found) {
			found, ok = k, true
		}
	}
	return found, ok
}

func (s *Store) remove(k key, why string) error {
	if k.kind == kindBodies {
		return s.removeBodies(k, why)
	}
	s.closeHandle(k)
	if err := os.Remove(s.path(k)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	s.total -= s.sizes[k]
	delete(s.sizes, k)
	if s.opts.Removed != nil {
		day := k.day
		switch k.kind {
		case kindStats:
			day += ".stats"
		case kindBodies:
			day += ".bodies"
		}
		s.opts.Removed(k.pool, day, why)
	}
	return nil
}

func (s *Store) closeHandle(k key) {
	if h, ok := s.open[k]; ok {
		_ = h.file.Close()
		delete(s.open, k)
	}
}

// handleFor 打开 k 这一天的文件。同一个池更早的天的文件句柄这时关掉：日期只往前走，用不着它们了。
func (s *Store) handleFor(k key) (*handle, error) {
	if h, ok := s.open[k]; ok {
		return h, nil
	}
	dir := filepath.Join(s.opts.Dir, k.pool)
	if err := os.MkdirAll(dir, s.opts.DirMode); err != nil {
		return nil, err
	}
	path := s.path(k)
	// 不跟符号链接：这个目录是 logd 的，里面出现链接就是有人动过。
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return nil, fmt.Errorf("filestore: %s is not a regular file", path)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, s.opts.FileMode)
	if err != nil {
		return nil, err
	}
	if err := file.Chmod(s.opts.FileMode); err != nil {
		_ = file.Close()
		return nil, err
	}
	for other := range s.open {
		if other.pool == k.pool && other.day != k.day {
			s.closeHandle(other)
		}
	}
	h := &handle{file: file}
	s.open[k] = h
	if _, known := s.sizes[k]; !known {
		s.sizes[k] = 0
	}
	return h, nil
}

// Sweep 见 ports.Store。先按磁盘重算大小（别的东西动过目录也算数），再删过期的，最后按上限删。
func (s *Store) Sweep(now time.Time) (ports.Swept, error) {
	s.mu.Lock()
	s.dayEvicted = 0
	s.mu.Unlock()
	swept, err := s.sweepLocked(now)
	if err == nil {
		s.reindexAll() // 没有锁：一块一块读，不拦写
	}
	return swept, err
}

func (s *Store) sweepLocked(now time.Time) (ports.Swept, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var swept ports.Swept
	if err := s.rescan(); err != nil {
		return swept, err
	}
	today := now.UTC().Truncate(24 * time.Hour)
	var firstErr error
	var expired []key
	for k := range s.sizes {
		if k.day == "" {
			continue
		}
		day, _ := time.Parse(dayLayout, k.day)
		if int(today.Sub(day).Hours()/24) > s.retentionOf(k.kind) {
			expired = append(expired, k)
		}
	}
	sort.Slice(expired, func(a, b int) bool { return less(expired[a], expired[b]) })
	for _, k := range expired {
		if _, gone := s.sizes[k]; !gone {
			continue // 正文文件走的时候它的索引一起走了
		}
		if err := s.remove(k, "retention"); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if k.kind == kindBodies || k.kind == kindBodiesIdx {
			swept.BodiesExpired++
		} else {
			swept.Expired++
		}
	}
	before := s.bodiesRemoved.BySize
	s.makeRoomFor(today.Format(dayLayout), 0, false)
	swept.BodiesEvicted = int(s.bodiesRemoved.BySize - before)
	swept.Evicted = s.dayEvicted
	s.dayEvicted = 0
	return swept, firstErr
}

// Close 见 ports.Store。
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var first error
	for k, h := range s.open {
		if err := h.file.Close(); err != nil && first == nil {
			first = err
		}
		delete(s.open, k)
	}
	return first
}

// Total 是目录里 .jsonl 此刻的总字节数（按 logd 自己记的）。
func (s *Store) Total() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.total
}
