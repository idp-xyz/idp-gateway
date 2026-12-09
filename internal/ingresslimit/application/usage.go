package application

import (
	"fmt"

	"go.idp.xyz/idp-gateway/internal/ingresslimit/domain"
	"go.idp.xyz/idp-gateway/internal/ingresslimit/ports"
)

// UsageView 是用量读口的内容：限额表的 version 与每条规则最接近上限的桶。
type UsageView struct {
	Version string
	Rules   []domain.RuleUsage
}

// Usage 读用量，不改任何桶。perRule 在 1 到 domain.MaxUsagePerRule 之间（缺省 domain.DefaultUsagePerRule 由读口给）。
// 限额存储同时是 ports.Limits（给得出此刻的表）才能读用量；不是就是内部错误。
func (a *Admin) Usage(perRule int) (UsageView, error) {
	if perRule < 1 || perRule > domain.MaxUsagePerRule {
		return UsageView{}, fmt.Errorf("%w: per_rule must be 1 to %d", ErrBadRequest, domain.MaxUsagePerRule)
	}
	source, ok := a.limits.(ports.Limits)
	if !ok {
		return UsageView{}, fmt.Errorf("limits store cannot give the live table")
	}
	view := a.limits.View()
	table := source.Current()
	return UsageView{Version: view.Version, Rules: table.Usage(a.now(), perRule)}, nil
}
