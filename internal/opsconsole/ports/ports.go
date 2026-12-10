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

// Bodies 读一个请求的请求头与正文（ADR-0033）：gateway-logd 写的 <池>/<日>.bodies.jsonl。找不到的几种情形是
// domain.ErrBodiesFileMissing、ErrBodiesNotInFile、ErrBodiesUnreadable。
type Bodies interface {
	Find(ctx context.Context, key domain.BodiesKey) (domain.StoredBodies, error)
}

// Stats 读 gateway-logd 落盘的流量计数与存活标记（ADR-0032 工作包 3）。读的是文件，没有网络口。
type Stats interface {
	// Read 读一个池在 [from, to) 里的分钟格子与覆盖这段的小时表，另有这个池的存活标记与数据到哪里。
	// 一个文件也没有不是错误：读到的格子是空的。
	Read(ctx context.Context, pool domain.Pool, from, to time.Time) (domain.PoolStats, error)
	// HistogramEdgesMS 是延迟直方图的档位上界。
	HistogramEdgesMS() []int64
	// Alive 读日志目录里的存活标记。没有这个文件是 Present 为假，不是错误；读不了（权限、写坏了）才是错误。
	Alive(root string) (domain.AliveInfo, error)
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

// KeeperWriter 是看守操作员口上的写（docs/adr/ADR-0032.md 决策 11，工作包 6）：只有回滚一个路径。
// err 非 nil 表示没有拿到应答（连不上、TLS 不对、超时）：回滚做没做成不知道。
type KeeperWriter interface {
	Post(ctx context.Context, pool, path string, body []byte) (Reply, error)
}
