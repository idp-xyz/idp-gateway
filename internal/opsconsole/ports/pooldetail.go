package ports

import "context"

// OpsReader 读一个池的某个只读口（看守的操作员口，或 Fabric 适配器的状态口）：GET path，path 带查询串。
// err 非 nil 表示没有拿到应答（连不上、TLS 不对、超时）；池没有配这个口时返回 ErrNotConfigured 之外的错也无妨，
// 应用层先查池清单，没配的池不会走到这里。
type OpsReader interface {
	Get(ctx context.Context, pool, path string) (Reply, error)
}
