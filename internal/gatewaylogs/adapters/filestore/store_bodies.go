package filestore

import (
	"errors"
	"io/fs"
	"os"

	"go.idp.xyz/idp-gateway/internal/gatewaylogs/ports"
)

// 头与正文文件的保留、腾地方、索引（ADR-0033 决策 1、9、10，工作包 3）。

// BodiesRemoved 是删掉的正文文件数：按年龄（过了保留天数）、按大小（目录到了上限）。logd 的周期计数行里有。
type BodiesRemoved struct{ ByAge, BySize uint64 }

// BodiesRemoved 是到现在为止这个存储删掉的正文文件数。
func (s *Store) BodiesRemoved() BodiesRemoved {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bodiesRemoved
}

func isBodiesFamily(kind string) bool { return kind == kindBodies || kind == kindBodiesIdx }

// retentionOf 是这一类文件保留几天。
func (s *Store) retentionOf(kind string) int {
	if isBodiesFamily(kind) && s.opts.BodiesRetentionDays != nil {
		return *s.opts.BodiesRetentionDays
	}
	return s.opts.RetentionDays
}

// bodiesReserve 是留给元数据行的：写头与正文的行只许把目录装到 上限 减 这一点。到了这里正文行先被丢（ErrFull，logd 记 over_cap），
// 元数据行还有地方；元数据行自己装不下时才删当天的正文文件（makeRoomFor 的第二步）。取上限的 5%。
func (s *Store) bodiesReserve() int64 { return s.opts.MaxBytes / 20 }

// oldestBodies 是满足 eligible 的、最旧的头与正文文件（日期相同取池名小的）。只找正文文件本身；没有正文文件的索引（孤儿）也算，
// 删它时只删它自己。
func (s *Store) oldestBodies(eligible func(key) bool) (key, bool) {
	var found key
	ok := false
	for k := range s.sizes {
		if !isBodiesFamily(k.kind) || k.day == "" || !eligible(k) {
			continue
		}
		if k.kind == kindBodiesIdx {
			if _, hasBodies := s.sizes[key{k.pool, k.day, kindBodies}]; hasBodies {
				continue // 跟着它的正文文件走
			}
		}
		if !ok || less(k, found) {
			found, ok = k, true
		}
	}
	return found, ok
}

// makeRoomFor 给 day 这一天的一行（need 字节）腾地方；返回装不装得下。forBodies 为真是头与正文行。
//
// 次序（头与正文先走，元数据行赢）：
//  1. 比 day 早的天的头与正文文件（和索引），最旧的先；
//  2. 元数据行、计数行：当天与更晚的头与正文文件（也是整个删，和索引一起），因为它们本来就是先走的那一类；
//     头与正文行不走这一步（它不删自己正在写的文件），装不下就丢这一行；
//  3. 元数据行、计数行：再不够才从最旧的一天起删天文件与计数文件，不删 day 那一天（原来的规矩）。
//
// 头与正文行只许装到 上限 减 bodiesReserve；元数据行装到整个上限。
func (s *Store) makeRoomFor(day string, need int64, forBodies bool) bool {
	limit := s.opts.MaxBytes
	if forBodies {
		limit -= s.bodiesReserve()
	}
	for s.total+need > limit {
		if k, ok := s.oldestBodies(func(c key) bool { return c.day < day }); ok {
			if s.remove(k, "size cap") != nil {
				return false
			}
			continue
		}
		if forBodies {
			return false
		}
		if k, ok := s.oldestBodies(func(key) bool { return true }); ok {
			if s.remove(k, "size cap") != nil {
				return false
			}
			continue
		}
		k, ok := s.oldest(day)
		if !ok {
			return false
		}
		if s.remove(k, "size cap") != nil {
			return false
		}
		s.dayEvicted++
	}
	return true
}

// removeBodies 删一个正文文件和它的索引。
func (s *Store) removeBodies(k key, why string) error {
	ik := key{k.pool, k.day, kindBodiesIdx}
	s.closeHandle(k)
	s.closeIdx(k)
	for _, d := range []key{k, ik} {
		if err := os.Remove(s.path(d)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		s.total -= s.sizes[d]
		delete(s.sizes, d)
	}
	if k.kind == kindBodies {
		if why == "retention" {
			s.bodiesRemoved.ByAge++
		} else {
			s.bodiesRemoved.BySize++
		}
	}
	if s.opts.Removed != nil && k.kind == kindBodies {
		s.opts.Removed(k.pool, k.day+".bodies", why)
	}
	return nil
}

// ---- 索引 ----

// idxState 是一个打开着的正文文件的索引。end：索引连到正文文件的哪里；size：索引文件的字节数；broken：这一轮写不了索引
// （太落后、对不上），正文行照写，索引留给 reindex 补（读的人没有索引时顺着读）。
type idxState struct {
	f      *os.File
	end    int64
	size   int64
	broken bool
}

// catchUpMax：打开时索引落后正文文件不超过这么多字节就当场补上，更多的留给 reindex（它一块一块读，不拦写）。
const catchUpMax = 64 << 20

func (s *Store) closeIdx(k key) {
	bk := key{k.pool, k.day, kindBodies}
	if st, ok := s.idx[bk]; ok {
		if st.f != nil {
			_ = st.f.Close()
		}
		delete(s.idx, bk)
	}
}

// openIdx 打开（必要时建）k（正文文件）的索引并核对：从头解析连着的记录，断了就截到连着的那一段，再核对最后一条记录指的那一行
// 真有这个 req_id；然后把落后的部分补上。bodiesSize 是正文文件现在的字节数。调用时持有锁。
func (s *Store) openIdx(k key, bodiesSize int64) (*idxState, error) {
	ik := key{k.pool, k.day, kindBodiesIdx}
	path := s.path(ik)
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return nil, errors.New("filestore: the index is not a regular file")
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, s.opts.FileMode)
	if err != nil {
		return nil, err
	}
	if err := f.Chmod(s.opts.FileMode); err != nil {
		_ = f.Close()
		return nil, err
	}
	st := &idxState{f: f}
	if err := s.validateIdx(k, st, bodiesSize); err != nil {
		_ = f.Close()
		return nil, err
	}
	s.account(ik, st.size)
	return st, nil
}

// validateIdx 把 st 弄成「连着、不超过正文文件、最后一条对得上」的样子（不是就截断重来），再按落后多少补上或标 broken。
func (s *Store) validateIdx(k key, st *idxState, bodiesSize int64) error {
	records, end, _, err := idxChain(st.f)
	if err != nil {
		return err
	}
	size := records * idxRecLen
	good := end <= bodiesSize
	if good && records > 0 {
		good = s.lastRecordMatches(k, st.f, records, end)
	}
	if !good {
		records, end, size = 0, 0, 0
	}
	fi, err := st.f.Stat()
	if err != nil {
		return err
	}
	if fi.Size() != size {
		if err := st.f.Truncate(size); err != nil {
			return err
		}
	}
	st.end, st.size = end, size
	if bodiesSize-end <= catchUpMax {
		return s.catchUp(k, st, bodiesSize)
	}
	st.broken = true
	return nil
}

// lastRecordMatches：索引最后一条记录指的那一行，在正文文件里真的是这个 req_id。
func (s *Store) lastRecordMatches(k key, idx *os.File, records, end int64) bool {
	rec := make([]byte, idxRecLen)
	if _, err := idx.ReadAt(rec, (records-1)*idxRecLen); err != nil {
		return false
	}
	id, off, n, ok := parseIdxRecord(rec)
	if !ok || off+int64(n) != end {
		return false
	}
	bodies, err := os.Open(s.path(k))
	if err != nil {
		return false
	}
	defer bodies.Close()
	head := make([]byte, 128)
	m, _ := bodies.ReadAt(head, off)
	return lineReqID(head[:m]) == id
}

// catchUp 把正文文件 [st.end, bodiesSize) 里的整行补进索引。认不出 req_id 的行让它标 broken（reindex 也到不了它后面，读的人顺着读）。
func (s *Store) catchUp(k key, st *idxState, bodiesSize int64) error {
	if st.end >= bodiesSize {
		return nil
	}
	bodies, err := os.Open(s.path(k))
	if err != nil {
		return err
	}
	defer bodies.Close()
	end, size, err := extendIdx(bodies, st.f, st.end, st.size, bodiesSize, catchUpMax)
	st.end, st.size = end, size
	if errors.Is(err, errBadBodiesLine) {
		st.broken = true
		return nil
	}
	return err
}

// account 把 k 这个文件的大小记成 size（总量跟着变）。
func (s *Store) account(k key, size int64) {
	s.total += size - s.sizes[k]
	s.sizes[k] = size
}

// appendBodies 写一行头与正文和它的索引记录。头与正文行只许装到上限减保留；装不下是 ErrFull。
func (s *Store) appendBodies(k key, reqID string, line []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.makeRoomFor(k.day, int64(len(line))+idxRecLen, true) {
		return ports.ErrFull
	}
	h, err := s.handleFor(k)
	if err != nil {
		return err
	}
	for other, o := range s.idx { // 同一个池更早的天：日期只往前走，它们的索引句柄用不着了
		if other.pool == k.pool && other.day != k.day {
			if o.f != nil {
				_ = o.f.Close()
			}
			delete(s.idx, other)
		}
	}
	st := s.idx[k]
	if st == nil {
		if st, err = s.openIdx(k, s.sizes[k]); err != nil {
			st = &idxState{broken: true} // 索引开不了不拦正文：读的人顺着读
		}
		s.idx[k] = st
	}
	offset := s.sizes[k]
	n, err := h.file.Write(line)
	s.sizes[k] += int64(n)
	s.total += int64(n)
	if err != nil {
		s.closeHandle(k)
		st.broken = true
		return err
	}
	if st.broken || st.f == nil {
		return nil
	}
	rec := idxRecord(reqID, offset, len(line))
	if rec == nil || st.end != offset {
		st.broken = true // 对不上：留给 reindex
		return nil
	}
	m, werr := st.f.WriteAt(rec, st.size)
	st.size += int64(m)
	s.account(key{k.pool, k.day, kindBodiesIdx}, st.size)
	if werr != nil || m != len(rec) {
		st.broken = true
		return nil
	}
	st.end = offset + int64(len(line))
	return nil
}

// ---- 补索引（Sweep 里，不持有锁地一块一块读） ----

const reindexChunk = 64 << 20

// reindexAll 给没有索引、索引坏了或落后的正文文件补上索引：开头和每次 Sweep 一遍。每次只在锁里读一块（reindexChunk），
// 块与块之间放开锁，写不会被一个大文件拦住；还在写的那个文件追上它的末尾时，清掉 broken，接着正常追加。
func (s *Store) reindexAll() {
	s.mu.Lock()
	var todo []key
	for k := range s.sizes {
		if k.kind == kindBodies && s.idxNeedsWork(k) {
			todo = append(todo, k)
		}
	}
	s.mu.Unlock()
	for _, k := range todo {
		s.reindex(k)
	}
}

// idxNeedsWork：索引不在、不是整条记录的倍数、最后一条没有连到正文文件的末尾，或者这一轮标了 broken。
func (s *Store) idxNeedsWork(k key) bool {
	if st, ok := s.idx[k]; ok {
		return st.broken || st.end < s.sizes[k]
	}
	ik := key{k.pool, k.day, kindBodiesIdx}
	size, ok := s.sizes[ik]
	if !ok || size%idxRecLen != 0 {
		return true
	}
	if size == 0 {
		return s.sizes[k] > 0
	}
	f, err := os.Open(s.path(ik))
	if err != nil {
		return true
	}
	defer f.Close()
	rec := make([]byte, idxRecLen)
	if _, err := f.ReadAt(rec, size-idxRecLen); err != nil {
		return true
	}
	_, off, n, ok := parseIdxRecord(rec)
	return !ok || off+int64(n) != s.sizes[k]
}

func (s *Store) reindex(k key) {
	var local *idxState
	defer func() {
		if local != nil && local.f != nil {
			_ = local.f.Close()
		}
	}()
	for {
		s.mu.Lock()
		size, alive := s.sizes[k]
		if !alive {
			s.mu.Unlock()
			return
		}
		st := s.idx[k]
		if st == nil {
			if local == nil {
				var err error
				if local, err = s.openIdxRaw(k, size); err != nil {
					s.mu.Unlock()
					return
				}
				s.account(key{k.pool, k.day, kindBodiesIdx}, local.size)
			}
			st = local
		}
		if st.end >= size {
			if st.end == size && st.f != nil {
				st.broken = false
			}
			s.mu.Unlock()
			return
		}
		bodies, err := os.Open(s.path(k))
		if err != nil {
			s.mu.Unlock()
			return
		}
		end, isize, err := extendIdx(bodies, st.f, st.end, st.size, size, reindexChunk)
		_ = bodies.Close()
		st.end, st.size = end, isize
		s.account(key{k.pool, k.day, kindBodiesIdx}, st.size)
		s.mu.Unlock()
		if err != nil {
			return // 认不出 req_id 的行：停在那里，读的人对剩下的顺着读
		}
	}
}

// openIdxRaw 与 openIdx 一样打开并核对，但不补（reindex 自己一块一块补）。
func (s *Store) openIdxRaw(k key, bodiesSize int64) (*idxState, error) {
	ik := key{k.pool, k.day, kindBodiesIdx}
	f, err := os.OpenFile(s.path(ik), os.O_CREATE|os.O_RDWR, s.opts.FileMode)
	if err != nil {
		return nil, err
	}
	if err := f.Chmod(s.opts.FileMode); err != nil {
		_ = f.Close()
		return nil, err
	}
	st := &idxState{f: f}
	records, end, _, err := idxChain(f)
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	size := records * idxRecLen
	good := end <= bodiesSize
	if good && records > 0 {
		good = s.lastRecordMatches(k, f, records, end)
	}
	if !good {
		records, end, size = 0, 0, 0
	}
	if fi, err := f.Stat(); err != nil || fi.Size() != size {
		if err := f.Truncate(size); err != nil {
			_ = f.Close()
			return nil, err
		}
	}
	st.end, st.size = end, size
	return st, nil
}
