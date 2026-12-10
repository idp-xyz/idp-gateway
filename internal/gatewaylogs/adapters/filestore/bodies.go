package filestore

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"time"

	"go.idp.xyz/idp-gateway/internal/gatewaylogs/domain"
)

// 读 <池>/<日>.bodies.jsonl 里一个请求的那一行（ADR-0033 决策 1）。只读，不写；写它的是 gateway-logd。
//
// 找法：按元数据行里的时间定哪一天，再从头顺着读那一天的文件，每行先做子串预筛（这一行里有没有这个 req_id）再解码。
// 工作是有界的：读到文件尾就停（一次只读一个文件，不把整个文件读进内存，一行最多留 MaxBodiesLine 个字节），
// ctx 取消就停。带正文的一天很大时这一遍是秒的量级（ADR-0033 量到的第 28 条）；要快要靠 req_id 的索引（工作包 3）。

const (
	// MaxBodiesLine 是愿意解码的一行最长多少字节。契约里一个正文最多 2000 个字符（工作包 4 放开到 2 MiB 一个方向），
	// 加头与转义，几十 KB 到几 MiB；更长的不是 logd 写出来的。
	MaxBodiesLine = 16 << 20
	bodiesChunk   = 64 << 10
)

// 找不到的几种情形，调用方分别回答（控制台的页面对它们各写一句话）。
var (
	ErrBodiesFileMissing = errors.New("filestore: no bodies file for that day")           // 这几天都没有这个文件：过期了删掉，或者从没写过
	ErrBodiesNotFound    = errors.New("filestore: the request is not in the bodies file") // 文件在，里面没有这一行：logd 停着、数据报丢了
	ErrBodiesUnreadable  = errors.New("filestore: the bodies file cannot be read")        // 读不了：权限、写坏了、一行太长
)

// FindBodies 找 pool 里 req_id 的那一行。ts 是这个请求的元数据行里的 ts。
//
// 天：文件落在哪一天按 logd 收到的时间，不按行里的 ts（page.go 的说明），所以 ts 那天的文件最可能，
// 零点前后一点点的请求可能落在下一天（收到得晚）或前一天（两台机器的钟）。按这个次序各找一遍，找到就停。
func FindBodies(ctx context.Context, dir, pool string, ts time.Time, reqID string) (domain.BodiesLine, error) {
	if err := domain.ValidatePool(pool); err != nil {
		return domain.BodiesLine{}, err
	}
	if !domain.ValidReqID(reqID) {
		return domain.BodiesLine{}, errors.New("filestore: bad req_id")
	}
	day := ts.UTC().Truncate(24 * time.Hour)
	existed := false
	var firstErr error
	for _, d := range []time.Time{day, day.AddDate(0, 0, 1), day.AddDate(0, 0, -1)} {
		line, err := findIn(ctx, BodiesFile(dir, pool, d), reqID)
		switch {
		case err == nil:
			return line, nil
		case errors.Is(err, fs.ErrNotExist):
			continue
		case errors.Is(err, ErrBodiesNotFound):
			existed = true
		default:
			if ctx.Err() != nil {
				return domain.BodiesLine{}, ctx.Err()
			}
			existed = true
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	if firstErr != nil {
		return domain.BodiesLine{}, firstErr
	}
	if existed {
		return domain.BodiesLine{}, ErrBodiesNotFound
	}
	return domain.BodiesLine{}, ErrBodiesFileMissing
}

func findIn(ctx context.Context, path, reqID string) (domain.BodiesLine, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return domain.BodiesLine{}, err
		}
		return domain.BodiesLine{}, fmt.Errorf("%w: open", ErrBodiesUnreadable)
	}
	defer f.Close()
	if line, err, done := findViaIndex(ctx, path, f, reqID); done {
		return line, err
	}
	return scanFrom(ctx, f, 0, reqID)
}

// scanFrom 从 offset 起顺着读，按 req_id 找一行。
func scanFrom(ctx context.Context, f *os.File, offset int64, reqID string) (domain.BodiesLine, error) {
	needle := []byte(`"` + reqID + `"`)
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return domain.BodiesLine{}, fmt.Errorf("%w: seek", ErrBodiesUnreadable)
	}
	rd := bufio.NewReaderSize(f, bodiesChunk)
	var acc []byte
	n := 0
	for {
		if n++; n&0x3FF == 0 && ctx.Err() != nil {
			return domain.BodiesLine{}, ctx.Err()
		}
		line, tooLong, seen, err := readLine(rd, &acc, needle)
		if tooLong && seen {
			return domain.BodiesLine{}, fmt.Errorf("%w: the line is longer than %d bytes", ErrBodiesUnreadable, MaxBodiesLine)
		}
		if !tooLong && len(line) > 0 && bytes.Contains(line, needle) {
			got, derr := domain.DecodeBodiesLine(line)
			if derr != nil {
				// 子串对上了但不是这一行（别的字段里恰好有同样的字），或者这一行写坏了：不是这个请求的，接着找；
				// 只有 req_id 对得上又读不懂才算坏。文件尾没有换行的那一段是写到一半的行，不算坏。
				if err == nil && bytes.Contains(line, []byte(`"req_id":`+string(needle))) {
					return domain.BodiesLine{}, fmt.Errorf("%w: %v", ErrBodiesUnreadable, derr)
				}
			} else if got.ReqID == reqID {
				return got, nil
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return domain.BodiesLine{}, ErrBodiesNotFound
			}
			return domain.BodiesLine{}, fmt.Errorf("%w: read", ErrBodiesUnreadable)
		}
	}
}

// readLine 读一行（不含换行）。超过 MaxBodiesLine 的行只留头一段（tooLong 为真），其余读掉丢掉，不占内存；
// 丢掉的部分里有没有 needle 也查（跨块的也算），因为 req_id 在行里的位置不是约定的。seen 说的就是这个。
// 返回的切片只到下一次调用之前有效。
func readLine(rd *bufio.Reader, acc *[]byte, needle []byte) (line []byte, tooLong, seen bool, err error) {
	*acc = (*acc)[:0]
	var tail []byte
	keep := func(chunk []byte) {
		if !tooLong && len(*acc)+len(chunk) <= MaxBodiesLine {
			*acc = append(*acc, chunk...)
			return
		}
		if !tooLong {
			tooLong = true
			seen = bytes.Contains(*acc, needle)
		}
		if !seen {
			window := append(tail, chunk...)
			seen = bytes.Contains(window, needle)
			if n := len(needle) - 1; len(window) > n {
				tail = append(tail[:0], window[len(window)-n:]...)
			} else {
				tail = window
			}
		}
	}
	for {
		chunk, e := rd.ReadSlice('\n')
		switch {
		case e == nil:
			chunk = chunk[:len(chunk)-1]
			if len(*acc) == 0 && !tooLong {
				return chunk, false, false, nil
			}
			keep(chunk)
			return *acc, tooLong, seen, nil
		case errors.Is(e, bufio.ErrBufferFull):
			keep(chunk)
		default: // 文件尾：没有换行的最后一段也是一行（写到一半的最后一行读不懂，上面按坏行处理）
			keep(chunk)
			return *acc, tooLong, seen, e
		}
	}
}
