package files

import (
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"sync"
	"time"

	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
)

// maxCallersFileBytes 是名单文件的大小上限：MaxCallers 条、每条至多约 0.5 KiB，留余量。超过的整份拒绝，不截断。
const maxCallersFileBytes = 4 << 20

// CallerFile 是 ports.CallerSource：读 --callers-file，按签名（inode、大小、修改时间）变了才重读；
// 读不成沿用上一份，并把「读不成、用的是某时的那一份」留在状态里。没有路径就是「没有名单」。
// 与角色名单不同，启动时读不成不挡启动：名单只影响名字的显示，不影响谁能做什么。
type CallerFile struct {
	path string
	log  *slog.Logger
	now  func() time.Time

	mu       sync.Mutex
	sig      signature
	haveSig  bool
	list     domain.CallerList
	lastGood bool
}

// OpenCallers 打开名单。path 为空表示没有配；读一次，读不成不报错（状态里说）。
func OpenCallers(path string, log *slog.Logger) *CallerFile {
	f := &CallerFile{path: path, log: log, now: time.Now}
	if path == "" {
		f.list = domain.CallerList{Status: domain.CallersNotConfigured, Callers: []domain.Caller{}}
		return f
	}
	f.list = domain.CallerList{Callers: []domain.Caller{}}
	f.refreshLocked()
	return f
}

// Callers 返回此刻有效的名单与状态。
func (f *CallerFile) Callers() domain.CallerList {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.path != "" {
		f.refreshLocked()
	}
	out := f.list
	out.Callers = append([]domain.Caller{}, f.list.Callers...) // 空也是 []，不是 null
	return out
}

func (f *CallerFile) refreshLocked() {
	info, err := os.Lstat(f.path)
	if err == nil && f.haveSig && sigOf(info) == f.sig {
		return
	}
	var (
		generated time.Time
		callers   []domain.Caller
	)
	if err == nil {
		generated, callers, err = f.read(info)
	}
	if err != nil {
		reason := reasonOf(err)
		if f.log != nil && f.list.Error != reason { // 同一个坏状态不重复记
			f.log.Warn("callers file not reloaded, keeping the previous one", "error", reason)
		}
		f.list.Error, f.list.ErrorAt = reason, f.now()
		f.list.Status = domain.CallersUnreadable
		if f.lastGood {
			f.list.Status = domain.CallersStale
		}
		if info != nil {
			// 记下这个坏文件的签名：它不变就不再重读。文件不存在时没有签名，每次重试。
			f.sig, f.haveSig = sigOf(info), true
		}
		return
	}
	f.sig, f.haveSig, f.lastGood = sigOf(info), true, true
	f.list = domain.CallerList{Status: domain.CallersOK, GeneratedAt: generated, LoadedAt: f.now(), Callers: callers}
}

func (f *CallerFile) read(info os.FileInfo) (time.Time, []domain.Caller, error) {
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return time.Time{}, nil, errors.New("must be a regular file, not a symlink")
	}
	if info.Mode().Perm()&0o022 != 0 {
		return time.Time{}, nil, errors.New("must not be writable by group or others")
	}
	if info.Size() > maxCallersFileBytes {
		return time.Time{}, nil, errors.New("file is too large")
	}
	file, err := os.Open(f.path)
	if err != nil {
		return time.Time{}, nil, err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, maxCallersFileBytes+1))
	if err != nil {
		return time.Time{}, nil, err
	}
	if len(raw) > maxCallersFileBytes {
		return time.Time{}, nil, errors.New("file is too large")
	}
	return domain.ParseCallers(raw)
}

// reasonOf 给读不成的原因，不带路径：系统错误换成固定的话，我们自己的校验错误原样。
func reasonOf(err error) string {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "the file does not exist"
	case errors.Is(err, fs.ErrPermission):
		return "the file cannot be read (permission)"
	}
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		return "the file cannot be read"
	}
	return err.Error()
}
