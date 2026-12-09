package main

import (
	"log/slog"

	"go.idp.xyz/idp-gateway/internal/opsconsole/adapters/files"
	"go.idp.xyz/idp-gateway/internal/opsconsole/adapters/opsreader"
	"go.idp.xyz/idp-gateway/internal/opsconsole/application"
	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
	"go.idp.xyz/idp-gateway/internal/opsconsole/ports"
)

// buildPoolRollback 为池清单里写了 keeper_ops 的池建回滚的客户端（docs/adr/ADR-0032.md 工作包 6）：出示控制台的操作员客户端证书，
// 与读的那个读者同一张，超时是 --rollback-timeout。
func buildPoolRollback(o options, pools []domain.Pool, journal ports.Journal, log *slog.Logger) (*application.PoolRollback, error) {
	timeout := o.rollbackTimeout
	if timeout <= 0 {
		timeout = defaultRollbackTimeout
	}
	poster, err := opsreader.NewPoster(pools, o.clientCert, o.clientKey, o.clientCA, timeout)
	if err != nil {
		return nil, err
	}
	return application.NewPoolRollback(pools, poster, journal, files.SystemClock{}, log), nil
}
