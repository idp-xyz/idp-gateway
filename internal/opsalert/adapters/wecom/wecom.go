// Package wecom 把一条 markdown 消息发给企业微信的群机器人（文档：https://developer.work.weixin.qq.com/document/path/91770，
// 「消息推送配置说明」，2025-08-07 的版本）。
//
// 收信地址里的 key 就是密钥：拿到它的人能往群里发任何东西。它不进日志、不进错误、不进命令行参数，只在发的那一刻从文件里读。
package wecom

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"go.idp.xyz/idp-gateway/internal/opsalert/ports"
)

const (
	host    = "qyapi.weixin.qq.com"
	path    = "/cgi-bin/webhook/send"
	timeout = 10 * time.Second
)

// Webhook 是核对过的收信地址。打印它只会得到一个占位。
type Webhook struct{ address string }

func (Webhook) String() string   { return "<webhook>" }
func (Webhook) GoString() string { return "<webhook>" }

// ParseWebhook 只收企业微信群机器人的地址；另收本机回环上的 http 地址，给演练的替身用。别的一律拒绝：
// 填错地址就把网关的情况发到了别处。错误里没有地址。
func ParseWebhook(raw string) (Webhook, error) {
	raw = strings.TrimSpace(raw)
	wrong := errors.New("the webhook file must hold one line: https://" + host + path + "?key=…")
	if raw == "" || strings.ContainsAny(raw, "\r\n\t ") {
		return Webhook{}, wrong
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Fragment != "" || u.Path != path || u.Query().Get("key") == "" {
		return Webhook{}, wrong
	}
	if u.Scheme == "https" && u.Host == host {
		return Webhook{raw}, nil
	}
	if ip := net.ParseIP(u.Hostname()); u.Scheme == "http" && ip != nil && ip.IsLoopback() {
		return Webhook{raw}, nil
	}
	return Webhook{}, wrong
}

// Sender 发消息。Webhook 每次发之前取一次：换了机器人不用重启。
type Sender struct {
	Webhook func() (Webhook, error)
	client  *http.Client
}

var _ ports.Sender = (*Sender)(nil)

// New 构造 Sender。不走代理环境变量，不跟着跳转走：地址里有密钥，只交给写明的那个主机。
func New(webhook func() (Webhook, error)) *Sender {
	return &Sender{Webhook: webhook, client: &http.Client{
		Timeout:       timeout,
		Transport:     &http.Transport{Proxy: nil, TLSHandshakeTimeout: timeout, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Send 实现 ports.Sender。应答不是 200、读不懂、或者 errcode 不是 0，都是没发成。
func (s *Sender) Send(ctx context.Context, markdown string) error {
	hook, err := s.Webhook()
	if err != nil {
		return err
	}
	var body bytes.Buffer
	enc := json.NewEncoder(&body)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(map[string]any{"msgtype": "markdown", "markdown": map[string]string{"content": markdown}}); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, hook.address, &body)
	if err != nil {
		return errors.New("the webhook address cannot be used") // 原来的错误里有地址
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := s.client.Do(req)
	if err != nil {
		return fmt.Errorf("the webhook could not be reached: %s", hook.scrub(err))
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("the webhook answered HTTP %d", res.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if err != nil {
		return fmt.Errorf("the webhook's answer could not be read: %s", hook.scrub(err))
	}
	var answer struct {
		ErrCode *int `json:"errcode"`
	}
	if json.Unmarshal(raw, &answer) != nil || answer.ErrCode == nil {
		return errors.New("the webhook's answer has no errcode")
	}
	if *answer.ErrCode != 0 {
		// 只写号码：errmsg 是对方给的文字，里面可能有这台机器的地址。
		return fmt.Errorf("the webhook refused the message: errcode %d", *answer.ErrCode)
	}
	return nil
}

// scrub 给出错误的原因，不带地址：url.Error 的文字里有整个 URL，取它里面那一层；再把 key 换掉，以防别的层也写了它。
func (w Webhook) scrub(err error) string {
	var inner *url.Error
	for errors.As(err, &inner) {
		err = inner.Err
	}
	if err == nil {
		return "unknown error"
	}
	said := strings.ReplaceAll(err.Error(), w.address, "<webhook>")
	if u, parseErr := url.Parse(w.address); parseErr == nil {
		for _, secret := range []string{u.RawQuery, u.Query().Get("key")} {
			if secret != "" {
				said = strings.ReplaceAll(said, secret, "<key>")
			}
		}
	}
	return said
}
