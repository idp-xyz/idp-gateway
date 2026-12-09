package application

import (
	"context"
	"fmt"
	"strconv"

	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
)

// MaxUsagePerRule 与限流服务的上限相同（50）；缺省 10 由限流服务给，这里不传就不带参数。
const MaxUsagePerRule = 50

// CallerNames 是此刻有效的名单。没有配 CallerSource 就是「没有名单」。
func (s *Service) CallerNames() domain.CallerList {
	if s.Callers == nil {
		return domain.CallerList{Status: domain.CallersNotConfigured, Callers: []domain.Caller{}}
	}
	return s.Callers.Callers()
}

// ErrNoLimiter 是选了出站池：出站池没有限流服务（它的额度在 gateway-authz 里）。
var ErrNoLimiter = fmt.Errorf("this pool has no limiter")

// ReadLimiterUsage 读入口池限流服务的用量（GET /v1/ops/limits/usage），原样转出。perRule 为 0 表示不带参数（限流服务缺省）。
// 出站池答 ErrNoLimiter；不存在的池是 ErrUnknownPool。
func (s *Service) ReadLimiterUsage(ctx context.Context, poolName string, perRule int) (Surfaced, error) {
	if poolName != "" {
		p, err := s.pool(poolName, "")
		if err != nil {
			return Surfaced{}, err
		}
		if p.Kind == domain.KindEgress {
			return Surfaced{}, ErrNoLimiter
		}
	}
	p, err := s.IngressPool(poolName)
	if err != nil {
		return Surfaced{}, err
	}
	path := "/v1/ops/limits/usage"
	if perRule > 0 {
		path += "?per_rule=" + strconv.Itoa(perRule)
	}
	return Surface(s.Limiter.Call(ctx, p.Name, "GET", path, nil)), nil
}
