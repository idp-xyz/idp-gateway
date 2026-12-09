package main

import (
	"go.idp.xyz/idp-gateway/internal/opsconsole/adapters/opsreader"
	"go.idp.xyz/idp-gateway/internal/opsconsole/application"
	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
)

// buildPoolDetail 为池清单里写了 keeper_ops、fabric_status 的池建读者（docs/adr/ADR-0032.md 工作包 5）：
// 出示控制台的操作员客户端证书（--client-cert），按各口自己的 CA（条目里的 ca，没写用 --client-ca）和名字验服务端证书。
// 一个池都没写这两项时不需要证书，两个读者是空的，读口答「没有配」。
func buildPoolDetail(o options, pools []domain.Pool) (*application.PoolDetail, error) {
	keeperOps, err := opsreader.New(pools, func(p domain.Pool) *domain.OpsTarget { return p.KeeperOps },
		o.clientCert, o.clientKey, o.clientCA, o.timeout)
	if err != nil {
		return nil, err
	}
	fabric, err := opsreader.New(pools, func(p domain.Pool) *domain.OpsTarget { return p.FabricStatus },
		o.clientCert, o.clientKey, o.clientCA, o.timeout)
	if err != nil {
		return nil, err
	}
	return application.NewPoolDetail(pools, keeperOps, fabric), nil
}
