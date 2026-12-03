// Package keeper 读看守的指标。回环上的 HTTP，没有认证，不要任何权限。
package keeper

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"time"

	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
	"go.idp.xyz/idp-gateway/internal/opsconsole/ports"
)

const maxMetricsBytes = 1 << 20

// Reader 是 ports.Keeper。
type Reader struct{ client *http.Client }

var _ ports.Keeper = (*Reader)(nil)

// New 构造 Reader。不用环境里的代理：指标在回环上，经代理走只会出错。不跟随重定向。
func New(timeout time.Duration) *Reader {
	return &Reader{client: &http.Client{
		Timeout:       timeout,
		Transport:     &http.Transport{Proxy: nil, DialContext: (&net.Dialer{Timeout: timeout}).DialContext, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Metrics 实现 ports.Keeper。错误里不带地址：它会出现在总览的应答里。
func (r *Reader) Metrics(ctx context.Context, pool domain.Pool) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pool.KeeperMetricsURL, nil)
	if err != nil {
		return nil, errors.New("keeper metrics address is not usable")
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, errors.New("keeper metrics are not reachable")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("keeper metrics answered with an error status")
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxMetricsBytes))
}
