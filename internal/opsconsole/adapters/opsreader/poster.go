package opsreader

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

// Poster 是 ports.KeeperWriter：往看守操作员口的 POST。与 Reader 同一套证书和验服务端的办法，另有自己的超时：
// 回滚要等看守加载、换上去、回读，比读一次久得多（--rollback-timeout）。只发 POST，不跟重定向。
type Poster struct {
	pools map[string]target
}

var _ ports.KeeperWriter = (*Poster)(nil)

// NewPoster 为每个写了 keeper_ops 的池建客户端。
func NewPoster(pools []domain.Pool, certFile, keyFile, defaultCA string, timeout time.Duration) (*Poster, error) {
	p := &Poster{pools: map[string]target{}}
	for _, pool := range pools {
		t := pool.KeeperOps
		if t == nil {
			continue
		}
		ca := t.CA
		if ca == "" {
			ca = defaultCA
		}
		if certFile == "" || keyFile == "" || ca == "" {
			return nil, fmt.Errorf("pool %s has a keeper_ops port in the pool list: --client-cert, --client-key and a CA (the entry's ca, or --client-ca) are required", pool.Name)
		}
		tlsConfig, err := workloadtls.ClientConfig(certFile, keyFile, ca, t.ServerName)
		if err != nil {
			return nil, fmt.Errorf("pool %s: %w", pool.Name, err)
		}
		p.pools[pool.Name] = target{base: "https://" + t.Address, client: &http.Client{
			Timeout: timeout,
			Transport: &http.Transport{
				Proxy: nil, TLSClientConfig: tlsConfig, DisableKeepAlives: true,
				DialContext: (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
			},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}}
	}
	return p, nil
}

// Post 实现 ports.KeeperWriter。错误里不带地址：它会一路显示在页面上。
func (p *Poster) Post(ctx context.Context, pool, path string, body []byte) (ports.Reply, error) {
	t, ok := p.pools[pool]
	if !ok {
		return ports.Reply{}, errors.New("pool has no such port")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.base+path, bytes.NewReader(body))
	if err != nil {
		return ports.Reply{}, errors.New("request could not be built")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := t.client.Do(req)
	if err != nil {
		return ports.Reply{}, errors.New("port is not reachable")
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxReply))
	if err != nil {
		return ports.Reply{}, errors.New("reply could not be read")
	}
	return ports.Reply{Status: resp.StatusCode, Body: raw}, nil
}
