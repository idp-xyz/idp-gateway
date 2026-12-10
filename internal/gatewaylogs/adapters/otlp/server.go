// Package otlp 是 gateway-logd 的 OTLP/HTTP 接收端（ADR-0033 工作包 4）：网关 1.7.0 的 accessLog.otlp 向它 POST
// application/x-protobuf（只有这一种；protocol: json 被配置校验拒绝）。
//
// 它与 UDP 的 syslog 口的差别，以及为什么有这些检查：
//   - 网关在池的网络命名空间里，够不着宿主机的 127.0.0.1（容器的回环是它自己的），所以这个口听在宿主机上对池的网络可达的私有地址
//     （docker0 的 172.17.0.1 一类），不是回环。别的容器也够得着它，所以路径里带每个池一个令牌：/otlp/<池>/<令牌>；
//     令牌不对、池不在 --pools 里一律 404（不泄露哪一个错）。令牌文件只有 logd 的账号读得到。
//   - 一个请求最大多少、同时几个、读多久都有上限；超了立刻答（413、503 加 Retry-After），不排队，不让内存涨。
//   - 读不懂的输入答 400，不 panic（domain.DecodeOTLP 的 fuzz 测试）。
package otlp

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"go.idp.xyz/idp-gateway/internal/gatewaylogs/domain"
)

// Ingester 是接收端要的两样（application.Ingest）。
type Ingester interface {
	HandleOTLP(pool string, records []domain.OTLPRecord) int
	OTLPRequest(reason string)
}

// Config 是接收端的参数。没有默认值的由调用的人给。
type Config struct {
	Tokens        map[string]string // 池 → 令牌
	MaxRequest    int64             // 一个请求的字节上限（网关按条数攒批次，一批几百条，所以这是个很大的数，不是内存的上限）
	MaxRecord     int64             // 一条记录的字节上限：内存的上限是 MaxConcurrent 乘它（接收端一条一条读，不缓冲整个请求）
	MaxValue      int               // 一个字符串值的字节上限（正文）
	MaxConcurrent int               // 同时在读的请求数
	MaxConns      int               // 同时的连接数
	ReadTimeout   time.Duration
}

var tokenShape = regexp.MustCompile(`^[A-Za-z0-9_-]{16,128}$`)

// LoadTokens 读令牌文件：每行 `池 令牌`，# 开头与空行跳过。
func LoadTokens(path string) (map[string]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for n, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 2 || domain.ValidatePool(f[0]) != nil || !tokenShape.MatchString(f[1]) {
			return nil, fmt.Errorf("%s line %d: want `<pool> <token of 16 to 128 characters of A-Z a-z 0-9 _ ->`", path, n+1)
		}
		if _, dup := out[f[0]]; dup {
			return nil, fmt.Errorf("%s line %d: pool %s twice", path, n+1, f[0])
		}
		out[f[0]] = f[1]
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s: no pool", path)
	}
	return out, nil
}

// CheckListen 只收回环或私有地址（池的网络够得着的那种），不收通配和公网地址：这个口不对外。
func CheckListen(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	if ip == nil || ip.IsUnspecified() || !(ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()) {
		return fmt.Errorf("--otlp-listen %q: write an IP address of this host that is loopback or private (the pool's docker network gateway, e.g. 172.17.0.1:4318); no wildcard, no public address", addr)
	}
	return nil
}

// Server 是接收端。
type Server struct {
	cfg  Config
	ing  Ingester
	sem  chan struct{}
	http *http.Server
}

// New 构造；Serve 在给定的监听上跑到 ctx 取消。
func New(cfg Config, ing Ingester) (*Server, error) {
	if len(cfg.Tokens) == 0 || cfg.MaxRequest <= 0 || cfg.MaxRecord <= 0 || cfg.MaxValue <= 0 || cfg.MaxConcurrent <= 0 || cfg.MaxConns <= 0 || cfg.ReadTimeout <= 0 {
		return nil, errors.New("otlp: tokens, limits and the read timeout are all required")
	}
	s := &Server{cfg: cfg, ing: ing, sem: make(chan struct{}, cfg.MaxConcurrent)}
	s.http = &http.Server{
		Handler:           http.HandlerFunc(s.handle),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       cfg.ReadTimeout,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	return s, nil
}

// Serve 在 ln 上收，直到 ctx 取消。
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	ln = &limitListener{Listener: ln, slots: make(chan struct{}, s.cfg.MaxConns)}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = s.http.Shutdown(shutdown)
	}()
	if err := s.http.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func (s *Server) reject(w http.ResponseWriter, code int, reason string) {
	s.ing.OTLPRequest(reason)
	if code == http.StatusServiceUnavailable {
		w.Header().Set("Retry-After", "1")
	}
	http.Error(w, reason, code)
}

func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	pool, ok := s.authorise(r.URL.Path)
	if !ok {
		s.reject(w, http.StatusNotFound, "unknown_pool")
		return
	}
	if r.Method != http.MethodPost {
		s.reject(w, http.StatusMethodNotAllowed, "unsupported")
		return
	}
	if ct := strings.ToLower(strings.TrimSpace(strings.SplitN(r.Header.Get("Content-Type"), ";", 2)[0])); ct != "application/x-protobuf" {
		s.reject(w, http.StatusUnsupportedMediaType, "unsupported")
		return
	}
	if enc := r.Header.Get("Content-Encoding"); enc != "" && !strings.EqualFold(enc, "identity") {
		s.reject(w, http.StatusUnsupportedMediaType, "unsupported")
		return
	}
	if r.ContentLength > s.cfg.MaxRequest {
		s.reject(w, http.StatusRequestEntityTooLarge, "too_large")
		return
	}
	// 先占名额再读正文：内存的上限是 MaxConcurrent 乘 MaxRequest，不是连接数乘 MaxRequest。
	select {
	case s.sem <- struct{}{}:
		defer func() { <-s.sem }()
	default:
		s.reject(w, http.StatusServiceUnavailable, "overloaded")
		return
	}
	total := r.ContentLength
	body := http.MaxBytesReader(w, r.Body, s.cfg.MaxRequest)
	// 一条一条读、一条一条写：内存里最多一条记录。读到一半坏了，前面已经写下的留着（每条是各自完整的）。
	err := domain.DecodeOTLPStream(body, total, s.cfg.MaxRecord, s.cfg.MaxValue, func(rec domain.OTLPRecord) error {
		s.ing.HandleOTLP(pool, []domain.OTLPRecord{rec})
		return nil
	})
	var tooBig *http.MaxBytesError
	switch {
	case err == nil:
	case errors.Is(err, domain.ErrOTLPRecordTooLarge) || errors.As(err, &tooBig):
		s.reject(w, http.StatusRequestEntityTooLarge, "too_large")
		return
	case errors.Is(err, domain.ErrOTLPMalformed):
		s.reject(w, http.StatusBadRequest, "bad_request")
		return
	default:
		s.reject(w, http.StatusRequestTimeout, "timeout")
		return
	}
	s.ing.OTLPRequest("")
	w.Header().Set("Content-Type", "application/x-protobuf")
	w.WriteHeader(http.StatusOK) // ExportLogsServiceResponse 是空的消息
}

// authorise：路径是 /otlp/<池>/<令牌>。
func (s *Server) authorise(path string) (string, bool) {
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(parts) != 3 || parts[0] != "otlp" {
		return "", false
	}
	want, ok := s.cfg.Tokens[parts[1]]
	if !ok {
		// 比一次假的，免得「池不存在」比「令牌不对」快。
		subtle.ConstantTimeCompare([]byte(parts[2]), []byte(strings.Repeat("x", 32)))
		return "", false
	}
	if subtle.ConstantTimeCompare([]byte(parts[2]), []byte(want)) != 1 {
		return "", false
	}
	return parts[1], true
}

// limitListener 限制同时的连接数：满了就不再 Accept，新连接排在内核的队列里。
type limitListener struct {
	net.Listener
	slots chan struct{}
}

func (l *limitListener) Accept() (net.Conn, error) {
	l.slots <- struct{}{}
	c, err := l.Listener.Accept()
	if err != nil {
		<-l.slots
		return nil, err
	}
	return &limitConn{Conn: c, release: func() { <-l.slots }}, nil
}

type limitConn struct {
	net.Conn
	release func()
	once    sync.Once
}

func (c *limitConn) Close() error {
	c.once.Do(c.release)
	return c.Conn.Close()
}
