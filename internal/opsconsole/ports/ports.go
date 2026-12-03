// Package ports 是运维控制台对外部的要求。控制台的包不导入别的限界上下文，所以读日志（gatewaylogs）
// 和调撤销者口（egressauthz）这两件由 cmd/gateway-console 装配成这里的接口。
package ports

import (
	"context"
	"time"

	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
)

// KeySource 给出此刻有效的 JWKS。实现负责文件变了就重读、读坏了沿用上一份。
type KeySource interface{ Keys() domain.KeySet }

// RoleSource 给出此刻有效的名单。
type RoleSource interface{ Roles() domain.Roles }

// Reply 是下游的一次应答。Status 是下游的状态码，Body 是它的 JSON 正文原样。
type Reply struct {
	Status int
	Body   []byte
}

// Limiter 是某个入口池的限流服务管理接口。err 非 nil 表示没有拿到应答（连不上、TLS 不对、超时）。
type Limiter interface {
	Call(ctx context.Context, pool, method, path string, body []byte) (Reply, error)
}

// Revoker 是某个出站池的 gateway-authz 撤销与封禁。操作之外的参数都在参数里，没有配置时返回 ErrNotConfigured。
type Revoker interface {
	List(ctx context.Context, pool string) (Reply, error)
	ListBans(ctx context.Context, pool string) (Reply, error)
	Revoke(ctx context.Context, pool, account, reason string) (Reply, error)
	Restore(ctx context.Context, pool, account string) (Reply, error)
	Ban(ctx context.Context, pool, operation, reason string) (Reply, error)
	Unban(ctx context.Context, pool, operation string) (Reply, error)
}

// Keeper 读看守的指标文本。
type Keeper interface {
	Metrics(ctx context.Context, pool domain.Pool) ([]byte, error)
}

// Certificate 是一张证书的公开部分。
type Certificate struct {
	File     string `json:"file"`
	Subject  string `json:"subject"`
	NotAfter string `json:"not_after"`
	DaysLeft int    `json:"days_left"`
	Error    string `json:"error,omitempty"`
}

// Certs 读池的 pki 目录里的 *.crt。
type Certs interface {
	Certificates(dir string, now time.Time) ([]Certificate, error)
}

// Logs 查某个池的请求日志。
type Logs interface {
	Search(ctx context.Context, pool domain.Pool, query domain.LogQuery) (domain.RequestResult, error)
}

// Journal 是控制台自己的审计文件（追加、读）。限流服务的改动记录不在这里：那个文件是 0600、属池的账号，
// 控制台经管理口的 GET /v1/ops/changes 读它（Limiter 接口）。
type Journal interface {
	Append(record domain.AuditRecord) error
	// Recent 读文件的最后 limit 行，新的在前；行是原样的 JSON 对象。
	Recent(path string, limit int) ([]map[string]any, error)
	// ConsoleAuditPath 是控制台自己审计文件的路径。
	ConsoleAuditPath() string
}

// Clock 取现在。
type Clock interface{ Now() time.Time }
