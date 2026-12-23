package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
)

// 池的种类。出站池有 gateway-authz 的撤销与封禁，入口池有限流服务的封禁与限额。
const (
	KindEgress  = "egress"
	KindIngress = "ingress"
)

var poolName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// Pool 是池清单里的一个池。只放控制台要用到的：每一项都是一个读或改的去处。
type Pool struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
	// KeeperMetricsURL 是看守的指标，回环上的 http。
	KeeperMetricsURL string `json:"keeper_metrics_url"`
	// PKIDir 是池的 pki 目录，只读其中的 *.crt（公开部分）。
	PKIDir string `json:"pki_dir"`
	// LogRoot 是 gateway-logd 的 --dir：按 <LogRoot>/<池名>/<日>.jsonl 找文件，与 filestore.Scan 的约定一致。
	LogRoot string `json:"log_root"`
	// RecordBodies 是池清单里对「这个池记不记请求头与正文」的说法（ADR-0033 工作包 3；site.env 的 RECORD_BODIES，ops.sh 写进来，
	// 网关一边由 install.sh 用同一个键写进规格）。不写是记。false 时控制台对没有 req_id 的请求说「这个池没有开这项记录」，不去找文件；
	// 有 req_id 的请求（关掉之前记下的）照常去取。这只是控制台对开关的了解，网关那一边的开关在路由编译器里。
	RecordBodies *bool `json:"record_bodies,omitempty"`
	// TestBackends 是这个池后面只用来测试的应用（site.env 的 TEST_BACKENDS，ops.sh 写进来）：页面在它们的名字旁边写「测试用」，
	// 别的什么也不改，流量、限流、告警照算。只有入口池有。
	TestBackends []string `json:"test_backends,omitempty"`
	// Limiter 只有入口池有。
	Limiter *LimiterTarget `json:"limiter,omitempty"`
	// Authz 只有出站池有，没有时用命令行里的 --authz 与 --authz-name。
	Authz *AuthzTarget `json:"authz,omitempty"`
	// KeeperOps 是看守的操作员口（发布列表、路由）；FabricStatus 是 Fabric 适配器的状态口，只有 Fabric 发布的出站池有。
	// 都可以不写，不写就是「没有配」（pooldetail.go）。
	KeeperOps    *OpsTarget `json:"keeper_ops,omitempty"`
	FabricStatus *OpsTarget `json:"fabric_status,omitempty"`
}

// LimiterTarget 是限流服务的管理接口。
type LimiterTarget struct {
	AdminURL   string `json:"admin_url"`    // https://127.0.0.1:9446
	ServerName string `json:"server_name"`  // 验服务端证书用的名字
	CA         string `json:"ca,omitempty"` // 签发这个池限流服务证书的 CA（PEM 文件，池的 CA）；不写则用 --client-ca
}

// AuthzTarget 是 gateway-authz 的操作员口（--ops-listen）。
type AuthzTarget struct {
	Address    string `json:"address"`
	ServerName string `json:"server_name"`
	// CA 是签发这个池 gateway-authz 服务端证书的 CA（PEM 文件，池的 CA；每个池一张）；不写则用 --tls-ca。
	CA string `json:"ca,omitempty"`
}

// ParsePools 严格读池清单（一个 JSON 数组）并检查：名字合法且不重复，种类是两种之一，入口池必须有 limiter。
func ParsePools(raw []byte) ([]Pool, error) {
	var pools []Pool
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&pools); err != nil {
		return nil, fmt.Errorf("pools: %w", err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("pools: unexpected data after the document")
	}
	if len(pools) == 0 {
		return nil, errors.New("pools: at least one pool is required")
	}
	seen := map[string]bool{}
	for _, p := range pools {
		if !poolName.MatchString(p.Name) {
			return nil, fmt.Errorf("pools: bad pool name %q", p.Name)
		}
		if seen[p.Name] {
			return nil, fmt.Errorf("pools: %q is listed twice", p.Name)
		}
		seen[p.Name] = true
		switch p.Kind {
		case KindIngress:
			l := p.Limiter
			if l == nil || !strings.HasPrefix(l.AdminURL, "https://") || l.ServerName == "" {
				return nil, fmt.Errorf("pools: ingress pool %q needs limiter.admin_url (https) and server_name", p.Name)
			}
			if p.Authz != nil {
				return nil, fmt.Errorf("pools: ingress pool %q must not have authz", p.Name)
			}
		case KindEgress:
			if p.Limiter != nil {
				return nil, fmt.Errorf("pools: egress pool %q must not have limiter", p.Name)
			}
			if p.Authz != nil && (p.Authz.Address == "" || p.Authz.ServerName == "") {
				return nil, fmt.Errorf("pools: egress pool %q: authz needs address and server_name", p.Name)
			}
		default:
			return nil, fmt.Errorf("pools: pool %q: kind must be egress or ingress", p.Name)
		}
		if err := p.checkTestBackends(); err != nil {
			return nil, err
		}
		if err := p.checkOps(); err != nil {
			return nil, err
		}
		if p.KeeperMetricsURL != "" && !strings.HasPrefix(p.KeeperMetricsURL, "http://") {
			return nil, fmt.Errorf("pools: pool %q: keeper_metrics_url must be http://…", p.Name)
		}
	}
	return pools, nil
}

func (p Pool) checkTestBackends() error {
	if len(p.TestBackends) > 0 && p.Kind != KindIngress {
		return fmt.Errorf("pools: egress pool %q must not have test_backends", p.Name)
	}
	for i, b := range p.TestBackends {
		if b == "" || slices.Contains(p.TestBackends[:i], b) {
			return fmt.Errorf("pools: pool %q: test_backends has an empty or repeated name %q", p.Name, b)
		}
	}
	return nil
}

// IsTestBackend：清单写着这个后端只用来测试。
func (p Pool) IsTestBackend(backend string) bool { return slices.Contains(p.TestBackends, backend) }

// RecordsBodies：这个池的清单写着记（不写也是记）。
func (p Pool) RecordsBodies() bool { return p.RecordBodies == nil || *p.RecordBodies }
