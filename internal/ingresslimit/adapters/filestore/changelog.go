package filestore

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"go.idp.xyz/idp-gateway/internal/ingresslimit/adapters/wire"
	"go.idp.xyz/idp-gateway/internal/ingresslimit/domain"
	"go.idp.xyz/idp-gateway/internal/ingresslimit/ports"
)

// ChangeLog 是 changes.jsonl：每次封禁、解封、改限额、改接口权限一行，只追加，0600。
// 它记「改了什么」；「谁」是控制台传来的操作者，限流服务不验证，也不凭它做任何判断（ADR-0031 决策 7）。
type ChangeLog struct {
	path string
	mu   sync.Mutex
}

// OpenChangeLog 建好（或确认）这个文件。建不成就返回错误，服务不该在写不了改动记录的目录里启动。
func OpenChangeLog(path string) (*ChangeLog, error) {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("changes log: %w", err)
	}
	defer file.Close()
	if err := file.Chmod(0o600); err != nil {
		return nil, fmt.Errorf("changes log: %w", err)
	}
	return &ChangeLog{path: path}, nil
}

type changeLine struct {
	Time      string `json:"time"`
	Operation string `json:"operation"`
	By        string `json:"by"`
	Reason    string `json:"reason"`
	Before    any    `json:"before"`
	After     any    `json:"after"`
	Version   string `json:"version,omitempty"`
	Persisted bool   `json:"persisted"`
}

// orNil：空指针放进 any 就不是 nil 了，写出来要是 null，不是一个空的对象。
func orNil(c *wire.GrantChange) any {
	if c == nil {
		return nil
	}
	return c
}

// Append 实现 ports.ChangeLog：一行一个 JSON，一次 write，写完刷盘。
func (c *ChangeLog) Append(record ports.ChangeRecord) error {
	before, after := encodeSubject(record.Before), encodeSubject(record.After)
	was, wasGrant := record.Before.(*domain.Grant)
	now, nowGrant := record.After.(*domain.Grant)
	if wasGrant || nowGrant {
		b, a := wire.GrantChanges(was, now)
		before, after = orNil(b), orNil(a)
	}
	line, err := json.Marshal(changeLine{
		Time: record.Time.UTC().Format(time.RFC3339Nano), Operation: record.Operation, By: record.By, Reason: record.Reason,
		Before: before, After: after, Version: record.Version, Persisted: record.Persisted,
	})
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	file, err := os.OpenFile(c.path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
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

// maxChangeTail 是读回时最多读文件末尾多少字节。文件只追加、会越来越长，而每次打开「改动记录」页都读一遍：
// 一条几百字节，4 MiB 够上万条，更早的在文件里，不经接口给。
// 控制台一次最多收 4 MiB（opsconsole 的 limiter 适配器），应答外面还有几个字，所以比它小一点。
const maxChangeTail = 4<<20 - 1<<10

// Recent 实现 ports.ChangeLog：读文件末尾的至多 limit 行，新的在前。读不懂的行略过（一行坏的不该让整页打不开）。
func (c *ChangeLog) Recent(limit int) ([]json.RawMessage, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	file, err := os.Open(c.path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	start := int64(0)
	if info.Size() > maxChangeTail {
		start = info.Size() - maxChangeTail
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
	out := []json.RawMessage{}
	for i := len(lines) - 1; i >= 0 && len(out) < limit; i-- {
		line := bytes.TrimSpace(lines[i])
		var object map[string]any
		if len(line) > 0 && json.Unmarshal(line, &object) == nil && object != nil {
			out = append(out, json.RawMessage(append([]byte(nil), line...)))
		}
	}
	return out, nil
}

func encodeSubject(value any) any {
	switch v := value.(type) {
	case nil:
		return nil
	case *domain.Rule:
		if v == nil {
			return nil
		}
		return wire.FromRule(*v)
	case domain.Rule:
		return wire.FromRule(v)
	case *domain.Block:
		if v == nil {
			return nil
		}
		return wire.FromBlock(*v)
	case domain.Block:
		return wire.FromBlock(v)
	}
	return value
}
