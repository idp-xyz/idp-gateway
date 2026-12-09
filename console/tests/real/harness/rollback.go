package main

// 池回滚的架子（ADR-0032 工作包 6）。真的看守要一整个 docker 池，不在这里起；它的 POST /v1/ops/rollback 在架子里是
// 同一个处理器（opsapi），后面接的是真的应用层代码（application.Publisher.RollbackExpecting，与 gateway-control rollback --to
// 同一段）、真的历史适配器（写发布历史）、真的配置目录适配器（directory：锁、换文件、池的记录），只有两样是模拟的：
// 离线加载（Staging）和读网关（ReadBack）——它们按配置文件的内容算摘要，等于一个「文件放上去就生效」的网关。
// 所以架子里能证明：控制台到看守口的整条路（TLS、身份、操作员、Origin、理由、expect_current、互斥）、历史里记下的那一条 rollback、
// 控制台的审计；证明不了的（真的网关加载、回读、换文件之后网关的行为）由 tests/integration/compose 的回滚用例证明。
//
// 只有入口池（人发布的那个）有回滚；万邦池由 Fabric 发布，看守不开这个开关，控制台也不会发给它。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"time"

	"go.idp.xyz/idp-gateway/internal/gatewayconfig/adapters/directory"
	"go.idp.xyz/idp-gateway/internal/gatewayconfig/adapters/history"
	"go.idp.xyz/idp-gateway/internal/gatewayconfig/adapters/opsapi"
	"go.idp.xyz/idp-gateway/internal/gatewayconfig/application"
	gdomain "go.idp.xyz/idp-gateway/internal/gatewayconfig/domain"
)

const simulatedConfig = "config.yaml"

// simulatedGateway 是 Staging 与 ReadBack：摘要就是文件内容的 SHA-256。
type simulatedGateway struct{ dir string }

func (s simulatedGateway) observe(content []byte) gdomain.Observation {
	sum := sha256.Sum256(content)
	return gdomain.Observation{Digest: hex.EncodeToString(sum[:]), Synchronized: true, StorageMode: gdomain.StorageReadOnly, Version: "simulated", Revision: "simulated"}
}

func (s simulatedGateway) Load(_ context.Context, snapshot gdomain.Snapshot) (gdomain.Observation, error) {
	return s.observe(snapshot.Content()), nil
}

func (s simulatedGateway) Observe(context.Context) (gdomain.Observation, error) {
	content, err := os.ReadFile(filepath.Join(s.dir, simulatedConfig))
	if err != nil {
		return gdomain.Observation{}, err
	}
	return s.observe(content), nil
}

// rollbackRoller 为一个池造回滚用的函数：池的配置目录是 root/opsports/pool-<池名>，开头放着历史里最后一条 ACTIVE 的那份快照。
func (o *opsPorts) rollbackRoller(pool, historyDir string) (opsapi.Roller, error) {
	dir := filepath.Join(o.h.root, "opsports", "pool-"+pool)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	past, err := history.New(historyDir, pool)
	if err != nil {
		return nil, err
	}
	releases, err := past.List(context.Background())
	if err != nil {
		return nil, err
	}
	last, ok := gdomain.LastActive(releases)
	if !ok {
		return nil, os.ErrNotExist
	}
	snapshot, err := past.Snapshot(context.Background(), last.Snapshot)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, simulatedConfig), snapshot.Content(), 0o644); err != nil {
		return nil, err
	}
	gateway := simulatedGateway{dir: dir}
	timing := application.Timing{Settle: 20 * time.Millisecond, Timeout: 3 * time.Second, Interval: 10 * time.Millisecond}
	return func(ctx context.Context, request opsapi.RollbackRequest) (application.Result, error) {
		delivery, err := directory.New(dir, simulatedConfig)
		if err != nil {
			return application.Result{}, err
		}
		publisher, err := application.New(gateway, delivery, gateway, timing)
		if err != nil {
			return application.Result{}, err
		}
		store, err := history.New(historyDir, pool)
		if err != nil {
			return application.Result{}, err
		}
		publisher.WithHistory(store, application.ReleaseMeta{
			Command: application.CommandRollback, Note: request.Note,
			By: gdomain.Initiator{Workload: "spiffe://idp.test/gateway-control/publisher", Account: "keeper (harness)"},
		})
		return publisher.RollbackExpecting(ctx, request.To, request.ExpectCurrent)
	}, nil
}
