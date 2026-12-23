// Package ports 是告警程序要的几个外部能力。
package ports

import (
	"context"
	"time"

	"go.idp.xyz/idp-gateway/internal/opsalert/domain"
)

// Source 读控制台写的状态文件。
type Source interface {
	Read() (domain.Report, error)
}

// Store 存取告警程序自己的状态。文件不存在时 Load 给一份空的，不算错。
type Store interface {
	Load() (domain.State, error)
	Save(domain.State) error
}

// Sender 发一条消息。错误里不许有收信地址：它就是密钥。
type Sender interface {
	Send(ctx context.Context, markdown string) error
}

// Clock 是此刻。
type Clock interface {
	Now() time.Time
}
