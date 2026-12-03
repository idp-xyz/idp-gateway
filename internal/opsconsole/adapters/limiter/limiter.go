// Package limiter 调入口池限流服务的管理接口（/v1/ops/…）：双向 TLS，出示控制台的证书。
package limiter

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
	"go.idp.xyz/idp-gateway/internal/opsconsole/ports"
	"go.idp.xyz/idp-gateway/internal/platform/workloadtls"
)

const maxReply = 4 << 20

// Client 是 ports.Limiter，一个池一个 http.Client（服务器名与 CA 按池）。
type Client struct {
	pools map[string]target
}

type target struct {
	base   string
	client *http.Client
}

var _ ports.Limiter = (*Client)(nil)

// New 为每个入口池建客户端。证书与私钥在这里读入，之后换文件由 workloadtls 在新握手时重读。
func New(pools []domain.Pool, certFile, keyFile, defaultCA string, timeout time.Duration) (*Client, error) {
	c := &Client{pools: map[string]target{}}
	for _, p := range pools {
		if p.Limiter == nil {
			continue
		}
		ca := p.Limiter.CA
		if ca == "" {
			ca = defaultCA
		}
		tlsConfig, err := workloadtls.ClientConfig(certFile, keyFile, ca, p.Limiter.ServerName)
		if err != nil {
			return nil, fmt.Errorf("pool %s: %w", p.Name, err)
		}
		c.pools[p.Name] = target{base: p.Limiter.AdminURL, client: &http.Client{
			Timeout: timeout,
			Transport: &http.Transport{
				Proxy: nil, TLSClientConfig: tlsConfig, DisableKeepAlives: true,
				DialContext: (&net.Dialer{Timeout: timeout}).DialContext,
			},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}}
	}
	return c, nil
}

// Call 实现 ports.Limiter。
func (c *Client) Call(ctx context.Context, pool, method, path string, body []byte) (ports.Reply, error) {
	t, ok := c.pools[pool]
	if !ok {
		return ports.Reply{}, errors.New("pool has no limiter")
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, t.base+path, reader)
	if err != nil {
		return ports.Reply{}, errors.New("limiter request could not be built")
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := t.client.Do(req)
	if err != nil {
		return ports.Reply{}, errors.New("limiter admin API is not reachable")
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxReply))
	if err != nil {
		return ports.Reply{}, errors.New("limiter reply could not be read")
	}
	return ports.Reply{Status: resp.StatusCode, Body: raw}, nil
}
