package main

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// 往 gateway-logd 送 syslog 数据报（docker 的 syslog 日志驱动写的那种：tag 是 <池>.<服务>），
// 并让限流服务与 gateway-authz 真的判几次。限流服务与 gateway-authz 自己写的日志行（stdout 的 JSON）原样转给 gateway-logd，
// 与线上 docker 做的一样；真的网关不在，网关的 request 行由这里照网关的写法拼出来，带着判定编号，和真的判定连起来。

type syslogSender struct{ conn net.Conn }

func newSyslog(addr string) (*syslogSender, error) {
	c, err := net.Dial("udp", addr)
	if err != nil {
		return nil, err
	}
	return &syslogSender{conn: c}, nil
}

func (s *syslogSender) send(tag, text string) {
	_, _ = s.conn.Write([]byte("<30>1 " + time.Now().Format(time.RFC3339) + " host " + tag + " 1 " + tag + " - " + text))
}

type caller struct {
	limiterAddr string
	authzAddr   string
	limiterTLS  *tls.Config
	authzTLS    *tls.Config
}

func clientTLS(caPEM, certPEM, keyPEM []byte, serverName string) (*tls.Config, error) {
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(caPEM)
	return &tls.Config{Certificates: []tls.Certificate{pair}, RootCAs: roots, ServerName: serverName}, nil
}

func (c *caller) do(method, addr string, cfg *tls.Config, path string, headers map[string]string) (int, http.Header, error) {
	req, _ := http.NewRequest(method, "https://"+addr+path, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := (&http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil, TLSClientConfig: cfg, DisableKeepAlives: true}}).Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, resp.Header, nil
}

type call struct {
	Pool      string `json:"pool"`
	Subject   string `json:"subject"`
	Tenant    string `json:"tenant"`
	Backend   string `json:"backend"`
	Route     string `json:"route"`
	Operation string `json:"operation"`
	Method    string `json:"method"`
	Path      string `json:"path"`
	// Environment 只给出站的判定用，缺省 TEST。
	Environment string `json:"environment"`
	// Traceparent 只给出站的判定用：带上就是 ExtAuthZ 请求带着这个头，gateway-authz 的行会记它；不带就没有。
	Traceparent string `json:"traceparent"`
	Count       int    `json:"count"`
}

type callResult struct {
	Status     int    `json:"status"`
	DecisionID string `json:"decision_id"`
	Reason     string `json:"reason"`
}

// 一次入口的判定：限流服务（真的）答，网关行（照网关写法拼的）带着它的判定编号。
func (c *caller) ingress(s *syslogSender, k call) (callResult, error) {
	// 网关把原来的方法照样带给限流服务，接口权限（ADR-0045）按它判
	method, path := or(k.Method, "GET"), or(k.Path, "/v1/items")
	status, header, err := c.do(method, c.limiterAddr, c.limiterTLS, "/v1/limit", map[string]string{
		"X-Idp-Verified-Subject": k.Subject, "X-Idp-Verified-Tenant": k.Tenant, "X-Idp-Backend": k.Backend, "X-Idp-Route-Id": k.Route,
	})
	if err != nil {
		return callResult{}, err
	}
	res := callResult{Status: status, DecisionID: header.Get("X-Idp-Decision-Id"), Reason: header.Get("X-Idp-Reason")}
	s.send("ingress.agentgateway", fmt.Sprintf("%s\tinfo\trequest listener=l route=default/%s http.method=%s http.status=%d http.path=%q tenant_ref=%q subject_ref=%q limit_decision_id=%q duration=3ms",
		time.Now().UTC().Format(time.RFC3339Nano), k.Route, method, status, path, k.Tenant, k.Subject, res.DecisionID))
	return res, nil
}

// 一次出站的判定：gateway-authz（真的）答。
func (c *caller) egress(s *syslogSender, k call) (callResult, error) {
	op := or(k.Operation, "tracking.get")
	route, method, path := "carrier-get", "GET", "/p/tracking/1"
	if op == "order.cancel" {
		route, method, path = "carrier-cancel", "POST", "/p/cancel/1"
	}
	method = or(k.Method, method)
	headers := map[string]string{
		"x-idp-verified-subject": or(k.Subject, "svc"), "x-idp-verified-tenant": or(k.Tenant, "t1"), "x-idp-verified-env": "TEST",
		"x-idp-route-id": route, "x-idp-provider-id": "carrier", "x-idp-operation-id": op, "x-idp-environment": or(k.Environment, "TEST"),
		"x-idp-method": method, "x-idp-path": path,
	}
	if k.Traceparent != "" {
		headers["traceparent"] = k.Traceparent
	}
	status, header, err := c.do("GET", c.authzAddr, c.authzTLS, "/v1/extauthz/check", headers)
	if err != nil {
		return callResult{}, err
	}
	res := callResult{Status: status, DecisionID: header.Get("X-Idp-Decision-Id"), Reason: header.Get("X-Idp-Reason")}
	s.send(or(k.Pool, "wanbexpress")+".agentgateway", fmt.Sprintf("%s\tinfo\trequest listener=l route=default/%s http.method=%s http.status=%d http.path=%q tenant_ref=%q authz_decision_id=%q duration=7ms",
		time.Now().UTC().Format(time.RFC3339Nano), route, method, status, path, or(k.Tenant, "t1"), res.DecisionID))
	return res, nil
}

func or(v, d string) string {
	if strings.TrimSpace(v) == "" {
		return d
	}
	return v
}
