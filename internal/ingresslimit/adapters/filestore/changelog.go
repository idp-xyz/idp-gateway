package filestore

import (
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"time"

	"go.idp.xyz/idp-gateway/internal/ingresslimit/adapters/wire"
	"go.idp.xyz/idp-gateway/internal/ingresslimit/domain"
	"go.idp.xyz/idp-gateway/internal/ingresslimit/ports"
)

// ChangeLog 是 changes.jsonl：每次封禁、解封、改限额一行，只追加，0600。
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

// Append 实现 ports.ChangeLog：一行一个 JSON，一次 write，写完刷盘。
func (c *ChangeLog) Append(record ports.ChangeRecord) error {
	line, err := json.Marshal(changeLine{
		Time: record.Time.UTC().Format(time.RFC3339Nano), Operation: record.Operation, By: record.By, Reason: record.Reason,
		Before: encodeSubject(record.Before), After: encodeSubject(record.After), Version: record.Version, Persisted: record.Persisted,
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
