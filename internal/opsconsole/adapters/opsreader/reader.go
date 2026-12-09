// Package opsreader 读池里的两个只读口：看守的操作员口（发布列表与路由）和 Fabric 适配器的状态口。
// 双向 TLS，出示控制台的操作员客户端证书；按每个池自己的 CA 与名字验服务端证书。只发 GET。
package opsreader

import (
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

// Reader 是 ports.OpsReader，一个池一个 http.Client。
type Reader struct {
	pools map[string]target
}

type target struct {
	base   string
	client *http.Client
}

var _ ports.OpsReader = (*Reader)(nil)

// New 为每个 pick 给出口的池建客户端。证书与私钥在这里读入，之后换文件由 workloadtls 在新握手时重读。
// 池没有写 CA 时用 defaultCA；两个都没有就是配置错，在这里报。
func New(pools []domain.Pool, pick func(domain.Pool) *domain.OpsTarget, certFile, keyFile, defaultCA string, timeout time.Duration) (*Reader, error) {
	r := &Reader{pools: map[string]target{}}
	for _, p := range pools {
		t := pick(p)
		if t == nil {
			continue
		}
		ca := t.CA
		if ca == "" {
			ca = defaultCA
		}
		if certFile == "" || keyFile == "" || ca == "" {
			return nil, fmt.Errorf("pool %s has a read-only port in the pool list: --client-cert, --client-key and a CA (the entry's ca, or --client-ca) are required", p.Name)
		}
		tlsConfig, err := workloadtls.ClientConfig(certFile, keyFile, ca, t.ServerName)
		if err != nil {
			return nil, fmt.Errorf("pool %s: %w", p.Name, err)
		}
		r.pools[p.Name] = target{base: "https://" + t.Address, client: &http.Client{
			Timeout: timeout,
			Transport: &http.Transport{
				Proxy: nil, TLSClientConfig: tlsConfig, DisableKeepAlives: true,
				DialContext: (&net.Dialer{Timeout: timeout}).DialContext,
			},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}}
	}
	return r, nil
}

// Get 实现 ports.OpsReader。错误里不带地址：它会一路显示在页面上。
func (r *Reader) Get(ctx context.Context, pool, path string) (ports.Reply, error) {
	t, ok := r.pools[pool]
	if !ok {
		return ports.Reply{}, errors.New("pool has no such port")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, t.base+path, nil)
	if err != nil {
		return ports.Reply{}, errors.New("request could not be built")
	}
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
