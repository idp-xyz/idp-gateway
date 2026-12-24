// Package onboard 连本机的代建程序（ADR-0044）：一个 unix 套接字，一条连接一件事，一行 JSON 去、一行 JSON 回。
package onboard

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"time"
)

const maxAnswer = 256 << 10

// Client 是 ports.Onboarder。
type Client struct {
	path    string
	timeout time.Duration
}

// New 给出连 path 的客户端。
func New(path string, timeout time.Duration) *Client { return &Client{path: path, timeout: timeout} }

// Ask 问一次。错误里不带应答的内容：里面可能有客户端密钥。
func (c *Client) Ask(ctx context.Context, request []byte) ([]byte, error) {
	conn, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "unix", c.path)
	if err != nil {
		return nil, errors.New("the onboarding helper cannot be reached")
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(c.timeout))
	if _, err := conn.Write(append(bytes.TrimSpace(request), '\n')); err != nil {
		return nil, errors.New("the onboarding helper did not take the request")
	}
	raw, err := io.ReadAll(io.LimitReader(conn, maxAnswer))
	if err != nil || !bytes.HasSuffix(raw, []byte("\n")) {
		return nil, errors.New("the onboarding helper did not answer")
	}
	return raw, nil
}
