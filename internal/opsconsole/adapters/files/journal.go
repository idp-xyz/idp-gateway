package files

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
	"go.idp.xyz/idp-gateway/internal/opsconsole/ports"
)

// maxTail 是读一个 JSONL 的末尾最多读多少字节。改动记录很小（一条几百字节），4 MiB 够上万条；
// 有上限，是因为这个文件会越长越大，而每次打开改动记录页都要读它。
const maxTail = 4 << 20

// Journal 是 console-audit.jsonl（只追加，0600）加上对限流服务 changes.jsonl 的只读。
type Journal struct {
	path string
	mu   sync.Mutex
}

var _ ports.Journal = (*Journal)(nil)

// OpenJournal 建好（或确认）审计文件，权限收到 0600。建不成就不该启动：写不下审计的控制台不该去改东西。
func OpenJournal(path string) (*Journal, error) {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("console audit: %w", err)
	}
	defer file.Close()
	if err := file.Chmod(0o600); err != nil {
		return nil, fmt.Errorf("console audit: %w", err)
	}
	return &Journal{path: path}, nil
}

// ConsoleAuditPath 实现 ports.Journal。
func (j *Journal) ConsoleAuditPath() string { return j.path }

// Append 一行一个 JSON，一次 write，写完刷盘。
func (j *Journal) Append(record domain.AuditRecord) error {
	line, err := json.Marshal(record)
	if err != nil {
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	file, err := os.OpenFile(j.path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(append(line, '\n'))
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	return err
}

// Recent 读文件末尾的至多 limit 个 JSON 对象，新的在前。文件不存在是空（限流服务还没有改动过）。
// 读不懂的行略过：这是别人写的文件，一行坏的不该让整页打不开。
func (j *Journal) Recent(path string, limit int) ([]map[string]any, error) {
	file, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	start := int64(0)
	if info.Size() > maxTail {
		start = info.Size() - maxTail
	}
	if _, err := file.Seek(start, io.SeekStart); err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(file)
	if err != nil {
		return nil, err
	}
	lines := bytes.Split(raw, []byte("\n"))
	if start > 0 && len(lines) > 0 {
		lines = lines[1:] // 第一段多半是被截断的半行
	}
	var out []map[string]any
	for i := len(lines) - 1; i >= 0 && len(out) < limit; i-- {
		if len(bytes.TrimSpace(lines[i])) == 0 {
			continue
		}
		var row map[string]any
		if json.Unmarshal(lines[i], &row) == nil && row != nil {
			out = append(out, row)
		}
	}
	return out, nil
}

// SystemClock 是 ports.Clock。
type SystemClock struct{}

// Now 实现 ports.Clock。
func (SystemClock) Now() time.Time { return time.Now() }
