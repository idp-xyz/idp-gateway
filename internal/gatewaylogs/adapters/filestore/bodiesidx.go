package filestore

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"

	"go.idp.xyz/idp-gateway/internal/gatewaylogs/domain"
)

// <池>/<日>.bodies.idx：<日>.bodies.jsonl 的 req_id 索引（ADR-0033 决策 1、工作包 3）。
//
// 没有索引时，按 req_id 找一个请求要顺着读那一天的正文文件（一百万个请求的一天几个 GB，见 ADR 的「做出来了（工作包 3）」里量到的数）。
// 索引是正文文件的派生物：缺了、坏了、比正文文件短，都能从正文文件重算，读的人也永远可以退回顺着读，所以它不是数据，只是快路。
//
// 格式：每个正文行一条记录，定宽 63 字节，文本，按正文文件里行的先后（不按 req_id 排）：
//
//	<req_id，36 个字符> 空格 <行首的字节偏移，16 位小写十六进制> 空格 <这一行的字节数（含换行），8 位小写十六进制> 换行
//
// 记录是连着的：第一条的偏移是 0，每一条的偏移等于前一条的偏移加长度。所以最后一条的「偏移加长度」就是索引覆盖到正文文件的哪里，
// 整个文件是不是连着，一遍解析就知道。旧版 gateway-logd 认不得这个后缀（它只认 .jsonl），不读、不删、不数，只是留在那里。
const (
	idxExt    = ".bodies.idx"
	idxRecLen = 36 + 1 + 16 + 1 + 8 + 1
	idxIDLen  = 36
)

func idxRecord(id string, off int64, n int) []byte {
	if len(id) != idxIDLen || off < 0 || n <= 0 || int64(n) > 0xffffffff {
		return nil
	}
	b := make([]byte, 0, idxRecLen)
	b = append(b, id...)
	b = append(b, ' ')
	b = appendHex(b, uint64(off), 16)
	b = append(b, ' ')
	b = appendHex(b, uint64(n), 8)
	return append(b, '\n')
}

func appendHex(b []byte, v uint64, width int) []byte {
	s := strconv.FormatUint(v, 16)
	for i := len(s); i < width; i++ {
		b = append(b, '0')
	}
	return append(b, s...)
}

// parseIdxRecord 读一条记录（rec 恰好是 idxRecLen 个字节）。
func parseIdxRecord(rec []byte) (id string, off int64, n int, ok bool) {
	if len(rec) != idxRecLen || rec[idxIDLen] != ' ' || rec[idxIDLen+17] != ' ' || rec[idxRecLen-1] != '\n' {
		return "", 0, 0, false
	}
	o, err1 := strconv.ParseUint(string(rec[idxIDLen+1:idxIDLen+17]), 16, 63)
	l, err2 := strconv.ParseUint(string(rec[idxIDLen+18:idxRecLen-1]), 16, 32)
	if err1 != nil || err2 != nil || l == 0 {
		return "", 0, 0, false
	}
	return string(rec[:idxIDLen]), int64(o), int(l), true
}

// idxChain 顺着读索引文件，数连着的记录：返回连着的记录有几条、覆盖到正文文件的哪里（end）、文件是不是整个都是这样连着的（whole）。
// 遇到第一条断了（格式不对、偏移对不上、末尾有半条）就停；records 与 end 是断之前的。
func idxChain(f *os.File) (records int64, end int64, whole bool, err error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return 0, 0, false, err
	}
	r := bufio.NewReaderSize(f, 1<<20)
	buf := make([]byte, idxRecLen)
	for {
		_, err := io.ReadFull(r, buf)
		if errors.Is(err, io.EOF) {
			return records, end, true, nil
		}
		if err != nil {
			if errors.Is(err, io.ErrUnexpectedEOF) {
				return records, end, false, nil
			}
			return records, end, false, err
		}
		_, off, n, ok := parseIdxRecord(buf)
		if !ok || off != end {
			return records, end, false, nil
		}
		records++
		end = off + int64(n)
	}
}

// lineReqID 取一个正文行里的 req_id（行以 {"v":1,"req_id":"<36 个字符>" 开头）；认不出是空。
func lineReqID(line []byte) string {
	const key = `"req_id":"`
	head := line
	if len(head) > 96 {
		head = head[:96]
	}
	i := bytes.Index(head, []byte(key))
	if i < 0 || i+len(key)+idxIDLen+1 > len(head) || head[i+len(key)+idxIDLen] != '"' {
		return ""
	}
	return string(head[i+len(key) : i+len(key)+idxIDLen])
}

// extendIdx 从正文文件的 from 处起往后读整行，给每一行追加一条记录到 idx（idx 现在有 idxSize 个字节，连到正文文件的 from），
// 最多读到 until，并且至多 maxBytes 个字节（到了就停，调用的人下一轮接着来）。没有换行的半行不记（它还没写完）。
// 返回新的 end（连到哪里）和 idx 文件现在的字节数。认不出 req_id 的行让链在这里断掉：返回 errBadBodiesLine。
func extendIdx(bodies, idx *os.File, from, idxSize, until, maxBytes int64) (end, newIdxSize int64, err error) {
	end, newIdxSize = from, idxSize
	r := bufio.NewReaderSize(io.NewSectionReader(bodies, from, until-from), 1<<20)
	var out []byte
	flush := func() error {
		if len(out) == 0 {
			return nil
		}
		n, err := idx.WriteAt(out, newIdxSize)
		newIdxSize += int64(n)
		out = out[:0]
		return err
	}
	for end-from < maxBytes {
		head, length, complete, rerr := readLineMeta(r)
		if !complete {
			break // 文件尾没有换行的半行，或者读到头了
		}
		id := lineReqID(head)
		if id == "" || length > 0xffffffff {
			if ferr := flush(); ferr != nil {
				return end, newIdxSize, ferr
			}
			return end, newIdxSize, errBadBodiesLine
		}
		out = append(out, idxRecord(id, end, int(length))...)
		end += length
		if len(out) >= 1<<20 {
			if ferr := flush(); ferr != nil {
				return end, newIdxSize, ferr
			}
		}
		if rerr != nil {
			break
		}
	}
	return end, newIdxSize, flush()
}

var errBadBodiesLine = errors.New("filestore: a line in the bodies file has no req_id")

// readLineMeta 读一整行（再长也读完，不留在内存里）：返回行的头 128 个字节、行的字节数（含换行）、是不是以换行结束。
func readLineMeta(r *bufio.Reader) (head []byte, length int64, complete bool, err error) {
	for {
		chunk, e := r.ReadSlice('\n')
		if len(head) < 128 {
			room := 128 - len(head)
			if room > len(chunk) {
				room = len(chunk)
			}
			head = append(head, chunk[:room]...)
		}
		length += int64(len(chunk))
		switch {
		case e == nil:
			return head, length, true, nil
		case errors.Is(e, bufio.ErrBufferFull):
			continue
		default:
			return head, length, false, e
		}
	}
}

// findViaIndex 用索引找 reqID 的那一行。done 为假：索引用不了（没有、坏了、指的行对不上），调用的人顺着读整个文件。
// 绝不返回别的请求的正文：索引给的偏移处的行要整行解码、req_id 要对上才算；对不上就当没有索引。
//
// 找到：读那一行，核对。没找到：要先确认索引是连着的、没有超过正文文件，再顺着读索引没覆盖到的末尾（正在写的那几行）；
// 都对才说「不在」，不然退回顺着读（索引坏了的时候说「丢了」是错的）。
func findViaIndex(ctx context.Context, bodiesPath string, bodies *os.File, reqID string) (line domain.BodiesLine, err error, done bool) {
	idx, e := os.Open(strings.TrimSuffix(bodiesPath, bodiesExt) + idxExt)
	if e != nil {
		return domain.BodiesLine{}, nil, false
	}
	defer idx.Close()
	info, e := idx.Stat()
	if e != nil {
		return domain.BodiesLine{}, nil, false
	}
	nrec := info.Size() / idxRecLen
	const chunkRecords = 1 << 16
	buf := make([]byte, chunkRecords*idxRecLen)
	needle := []byte(reqID)
	for base := int64(0); base < nrec; base += chunkRecords {
		if ctx.Err() != nil {
			return domain.BodiesLine{}, ctx.Err(), true
		}
		n := nrec - base
		if n > chunkRecords {
			n = chunkRecords
		}
		chunk := buf[:n*idxRecLen]
		if _, e := idx.ReadAt(chunk, base*idxRecLen); e != nil {
			return domain.BodiesLine{}, nil, false
		}
		for from := 0; from < len(chunk); {
			p := bytes.Index(chunk[from:], needle)
			if p < 0 {
				break
			}
			p += from
			if p%idxRecLen != 0 { // 在记录的中间（偏移里不会有 36 个字符的 uuid，但不信）：往后找
				from = p + 1
				continue
			}
			id, off, ln, ok := parseIdxRecord(chunk[p : p+idxRecLen])
			if !ok || id != reqID {
				return domain.BodiesLine{}, nil, false
			}
			if ln > MaxBodiesLine {
				return domain.BodiesLine{}, nil, false
			}
			raw := make([]byte, ln)
			if m, e := bodies.ReadAt(raw, off); m != ln || (e != nil && !errors.Is(e, io.EOF)) {
				return domain.BodiesLine{}, nil, false
			}
			got, derr := domain.DecodeBodiesLine(bytes.TrimSuffix(raw, []byte("\n")))
			if derr != nil || got.ReqID != reqID {
				return domain.BodiesLine{}, nil, false
			}
			return got, nil, true
		}
	}
	// 索引里没有。它连着吗，盖到哪里？
	records, end, whole, e := idxChain(idx)
	if e != nil {
		return domain.BodiesLine{}, nil, false
	}
	if !whole && info.Size()-records*idxRecLen >= idxRecLen {
		return domain.BodiesLine{}, nil, false // 中间断了
	}
	bi, e := bodies.Stat()
	if e != nil || end > bi.Size() {
		return domain.BodiesLine{}, nil, false
	}
	got, e := scanFrom(ctx, bodies, end, reqID)
	return got, e, true
}
