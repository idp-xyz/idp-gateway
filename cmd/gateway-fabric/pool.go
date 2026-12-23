package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"go.idp.xyz/idp-gateway/internal/fabricpub/adapters/policyapplier"
	"go.idp.xyz/idp-gateway/internal/fabricpub/domain"
	"go.idp.xyz/idp-gateway/internal/fabricpub/ports"
	"go.idp.xyz/idp-gateway/internal/platform/workloadtls"
	rdomain "go.idp.xyz/idp-gateway/internal/routecompile/domain"
)

// poolInput 是 --pool-base（出站另有 --bindings）读出来的东西。ingress 不为空就是入口池，另两项空着。
type poolInput struct {
	name         string
	readbackPort int
	egress       domain.PoolBase
	bindings     []domain.Binding
	ingress      *domain.IngressBase
}

// loadPool 按 --pool-base 自己写的 traffic_class 读：给的参数与它对不上就不启动。
func loadPool(o options) (poolInput, error) {
	raw, err := os.ReadFile(o.poolBase)
	if err != nil {
		return poolInput{}, err
	}
	var head struct {
		TrafficClass string `json:"traffic_class"`
		Pool         struct {
			ReadbackPort int `json:"readback_port"`
		} `json:"pool"`
	}
	_ = json.Unmarshal(raw, &head) // 读不成 JSON 时下面的解析会说清楚
	if head.TrafficClass == "INGRESS" {
		if !o.ingress {
			return poolInput{}, errors.New("--pool-base is an ingress pool: it takes no --bindings, --authz-policy-file, --authz, --authz-name or --authz-ca")
		}
		if o.targetID != "" {
			return poolInput{}, errors.New("--pool-base is an ingress pool: it takes no --target-id. Every publication names its target, and a backend belongs to the target that published it last (docs/adr/ADR-0039.md)")
		}
		base, err := domain.ParseIngressBase(raw)
		if err != nil {
			return poolInput{}, fmt.Errorf("--pool-base: %w", err)
		}
		// 池和后端由编译器核：现在就编一遍，规格不合规则的话不等到头一次发布才说。
		spec, err := rdomain.ParseIngressSpec(raw)
		if err != nil {
			return poolInput{}, fmt.Errorf("--pool-base: %s", oneLine(err.Error()))
		}
		if _, err := rdomain.CompileIngress(spec); err != nil {
			return poolInput{}, fmt.Errorf("--pool-base: %s", oneLine(err.Error()))
		}
		return poolInput{name: base.Name, readbackPort: head.Pool.ReadbackPort, ingress: &base}, nil
	}
	if o.ingress {
		missing := "--bindings, --authz-policy-file, --authz, --authz-name"
		if o.targetID == "" {
			missing = "--target-id, " + missing
		}
		return poolInput{}, errors.New("missing required flags: " + missing + " (--pool-base is not an ingress pool: an egress pool takes publications for the one target named by --target-id)")
	}
	base, err := domain.ParsePoolBase(raw)
	if err != nil {
		return poolInput{}, fmt.Errorf("--pool-base: %w", err)
	}
	if !strings.HasPrefix(base.Pool.Name, "egress-") {
		return poolInput{}, errors.New("--pool-base must be an egress or an ingress pool; AI is not served by this process")
	}
	bindingRaw, err := os.ReadFile(o.bindings)
	if err != nil {
		return poolInput{}, err
	}
	bindings, err := domain.ParseBindings(bindingRaw)
	if err != nil {
		return poolInput{}, fmt.Errorf("--bindings: %w", err)
	}
	return poolInput{name: base.Pool.Name, readbackPort: base.Pool.ReadbackPort, egress: base, bindings: bindings}, nil
}

func buildPolicies(o options, logger *slog.Logger) (ports.PolicyApplier, error) {
	if o.ingress {
		return noPolicies{}, nil
	}
	authzCA := o.authzCA
	if authzCA == "" {
		authzCA = o.publisherCA
	}
	authzTLS, err := workloadtls.ClientConfigWithLogger(o.publisherCert, o.publisherKey, authzCA, o.authzName, logger)
	if err != nil {
		return nil, err
	}
	return policyapplier.New(policyapplier.Config{Path: o.authzPolicy, AuthzURL: o.authz, ServerName: o.authzName, TLS: authzTLS})
}

// noPolicies 给入口池用：入口没有 gateway-authz，发布只有网关配置这一样东西，没有第二份要与它同代。
type noPolicies struct{}

func (noPolicies) Apply(context.Context, []byte, string) ([]byte, error) { return nil, nil }
func (noPolicies) Restore(context.Context, []byte) error                 { return nil }
