// Package sfopenapi 是 ports.CredentialSource 的一种实现：顺丰国际开放平台（SF International）的应用凭证
// （docs/adr/ADR-0014.md 的"推荐决策"第 2 条）。这家的开放接口每个请求要三样东西：appKey、短命的访问令牌、
// 长期有效的 AES 密钥（encodingAesKey）。本包向承运商的令牌端点取访问令牌，按凭证句柄隔离着缓存，过期之前换新，
// 同一个缓存键同时来的请求只向令牌端点发一次；放行时交出的认证头是
//
//	Sf-OpenApi appKey;访问令牌;AES密钥
//
// 它由另一个进程（受限的签名适配器）拆开，用来加密正文和签名；网关只把这一个响应头抄给上游。
//
// 取不到（连不上、超时、状态不是 200、承运商拒绝、答错），这次请求拿不到凭证：不用过期的令牌，也不用上一枚
// 顶上。承运商写明取了新令牌旧的就失效，所以一个 appKey 只许出现在一个句柄之下，两个缓存条目会互相作废。
//
// 令牌不等请求来了才取：KeepFresh 在启动时和之后大约每秒一次地看文件里的每一条，手里没有可交出的令牌
// （没取过，或到了 RefreshLead 的边界）就取一枚；不早于这个边界换新，因为新令牌一出旧的就失效。取失败后它对
// 这个键等 1、2、4 …… 秒，最多 60 秒，再试。请求仍然随时可以触发获取，同一个键始终只有一次在进行。
//
// 两个时限是分开的：向令牌端点的一次交换最多 ExchangeTimeout（承运商的沙箱闲一阵之后第一次应答很慢），
// 一个请求最多等 Config.Timeout。请求等不及时以类别 timeout 拒绝，那次交换照样进行，取到的令牌留给下一个请求。
//
// Lease 不为空时，本地缓存失效后先问租约协调器：已经有还能用的令牌就直接用，只有拿到 FETCH 才向承运商取一次，
// 并且要等协调器接受提交才放进本地缓存。协调器连不上、拒绝或答错时，这次请求失败关闭，绝不退回去单独取票。
//
// 取令牌的请求是 GET，应用密钥在查询串里，而 net/http 的错误（*url.Error）带着完整的地址。所以本包返回的错误
// 和写的日志里没有请求的地址和查询串、应用密钥、访问令牌、AES 密钥，也没有承运商应答的任何内容（包括
// apiErrorMsg），也没有错误的原文：只有一个类别。传输层失败时日志再加一个 cause，是固定的一个词。
//
// 应用密钥来自一个文件，规矩与 oauthclient 和 filestore 里的凭证文件相同：权限 0600 或更严；启动时读不成
// 就不启动；修改时间变了就整份重读；新文件读不成或校验不过，继续用上一份，并记一条不含秘密的错误。
// 换文件要写临时文件再改名。
package sfopenapi

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.idp.xyz/idp-gateway/internal/egressauthz/ports"
)

const (
	// Scheme 是交出的认证头的开头：值是 Scheme、一个空格，然后是 appKey;访问令牌;AES密钥。
	// 后端上"放行却没有凭证就拒绝"的规则按这个前缀认。
	Scheme = "Sf-OpenApi"

	// DefaultTimeout 是一个请求最多等一次获取多久。评审过的网关配置里 ExtAuthZ 等 PDP 最多 1 秒，
	// 这个等待要留在它之内。
	DefaultTimeout = 800 * time.Millisecond

	// ExchangeTimeout 是向令牌端点取一次令牌的超时，与哪个请求等它无关。Config.Timeout 比它长时用后者。
	ExchangeTimeout = 5 * time.Second

	// keepInterval 是 KeepFresh 看一遍的间隔；maxRetryDelay 是它在连续失败之后最长的等待。
	keepInterval  = time.Second
	maxRetryDelay = time.Minute

	// MaxRefreshLead 是提前换新的上限：承运商建议过期前 5 到 10 分钟换，取上限 10 分钟。
	MaxRefreshLead = 10 * time.Minute

	// maxBody 是令牌端点的应答正文最多读多少字节。超过就算答错。
	maxBody = 64 << 10

	// maxExpiresIn 是 expireIn 取用的上限（秒）。更大的值照样接受，只是按这个值算，免得乘出溢出。
	maxExpiresIn = 10 * 365 * 24 * 3600
)

// RefreshLead 返回寿命为 lifetime 的令牌在它到期前多久起不再交出：10 分钟和总寿命的十分之一，取较小的。
// 寿命 2 小时的令牌提前 10 分钟换。
//
// 这是实现取的值，不是业务要求：ADR-0014 只说"提前多少换新，实现时取值"，承运商建议 5 到 10 分钟。
func RefreshLead(lifetime time.Duration) time.Duration {
	return min(MaxRefreshLead, lifetime/10)
}

// 取一次令牌的结果的类别。它们写进日志，也是错误信息里唯一说得出的事。
const (
	resultOK          = "ok"
	resultTimeout     = "timeout"
	resultUnreachable = "unreachable"
	resultBadAnswer   = "bad_answer"
	// 状态不是 200 时，类别是 "status N"；承运商的信封里 apiResultCode 不是 0 时，类别是 "code N"。
)

// Config 是 Load 的参数。
type Config struct {
	// Path 是应用凭证文件。
	Path string
	// Timeout 是一个请求最多等一次获取多久；零值用 DefaultTimeout。向令牌端点的交换本身用
	// ExchangeTimeout 和它两者中较长的。
	Timeout time.Duration
	// PlainHTTPHost 不为空时，令牌端点的主机名与它相等（不分大小写）的 http 地址也接受。
	// 给承运商没有 TLS 的沙箱用；空串表示没有这个例外。除此之外 http 只在主机是回环地址字面量时接受。
	PlainHTTPHost string
	// Reserved 不为 nil 时，它说已经被别的凭证来源占着的句柄：文件里有这样的句柄就整份拒绝。
	Reserved func(handle string) bool
	// Logger 为 nil 时不记日志。
	Logger *slog.Logger
	// Now 是时钟；零值用 time.Now。测试用它，不靠真的等。
	Now func() time.Time
	// Lease 不为 nil 时，本地缓存失效后先问它。问不到就失败关闭，不向承运商取票。
	// 为 nil 时行为与没有这个字段时相同。
	Lease LeaseCoordinator
	// HolderID 是本进程在协调器上的名字。Lease 不为 nil 且这里为空时，启动时生成 16 字节的随机十六进制。
	HolderID string
}

// Client 实现 ports.CredentialSource。
type Client struct {
	path          string
	timeout       time.Duration // 请求最多等多久
	exchange      time.Duration // 一次交换最多多久
	keepEvery     time.Duration
	plainHTTPHost string
	reserved      func(handle string) bool
	logger        *slog.Logger
	now           func() time.Time
	http          *http.Client

	// mu 管文件的重读。
	mu      sync.Mutex
	seen    os.FileInfo // 上一次看到的文件，读成没读成都记；nil 表示上一次看时它不在。
	entries map[string]*entry
	// held 是 entries 的另一份指针：Holds 读它，不拿 mu，理由同 filestore.DeveloperTokens。
	held atomic.Pointer[map[string]*entry]

	// cmu 管缓存。它只在改缓存的几行里拿着，不会拿着它去发请求或读文件。
	cmu    sync.Mutex
	slots  map[cacheKey]*slot
	closed bool // Close 之后不再开始新的获取

	// base 是每次获取的根上下文，Close 取消它；flights 数着进行中的获取。
	base    context.Context
	abort   context.CancelFunc
	flights sync.WaitGroup

	// lease 为 nil 时，取令牌的路径与加上协调器之前相同。
	lease    LeaseCoordinator
	holderID string
}

// slot 是一个缓存键下的状态：手里有的访问令牌，和正在进行的那一次获取。
// 缓存里只有访问令牌；认证头在交出的那一刻由文件里此刻的条目和这枚令牌拼成。
type slot struct {
	token    ports.Secret
	lifetime time.Duration
	expires  time.Time
	flight   *flight
	// failures 和 retryAt 只管 KeepFresh：连续失败了几次，在什么时刻之前它不再试。
	failures int
	retryAt  time.Time
}

// flight 是一次向令牌端点的获取。同一个键同时来的请求等它。
type flight struct {
	done       chan struct{}
	token      ports.Secret
	err        error
	background bool        // 由 KeepFresh 开始
	late       atomic.Bool // 已经记过"有请求没等到它"
}

// Load 读应用凭证文件。文件的格式见 docs/adr/ADR-0014.md。启动时读不成返回错误。
func Load(cfg Config) (*Client, error) {
	c := &Client{path: cfg.Path, timeout: cfg.Timeout, plainHTTPHost: cfg.PlainHTTPHost, reserved: cfg.Reserved,
		logger: cfg.Logger, now: cfg.Now, slots: map[cacheKey]*slot{}, keepEvery: keepInterval}
	if c.timeout <= 0 {
		c.timeout = DefaultTimeout
	}
	c.exchange = max(ExchangeTimeout, c.timeout)
	c.base, c.abort = context.WithCancel(context.Background())
	if c.logger == nil {
		c.logger = slog.New(slog.DiscardHandler)
	}
	if c.now == nil {
		c.now = time.Now
	}
	if cfg.Lease != nil {
		c.lease = cfg.Lease
		c.holderID = cfg.HolderID
		if c.holderID == "" {
			id, err := newHolderID()
			if err != nil {
				return nil, err
			}
			c.holderID = id
		} else if !validHolderID(c.holderID) {
			return nil, errors.New("sf openapi lease holder id must be 1 to 128 visible ASCII characters")
		}
	}
	c.http = &http.Client{
		Transport: &http.Transport{
			Proxy:               nil, // 环境变量里的代理不能插到应用密钥的路上
			TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
			ForceAttemptHTTP2:   true,
			MaxIdleConns:        16,
			IdleConnTimeout:     60 * time.Second,
			TLSHandshakeTimeout: c.exchange,
		},
		// 不跟随重定向：3xx 算状态不是 200，应用密钥不会被带到别处去。
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Timeout:       c.exchange,
	}
	entries, info, err := c.read()
	if err != nil {
		return nil, err
	}
	c.entries, c.seen = entries, info
	c.held.Store(&entries)
	return c, nil
}

// Len 返回此刻持有的凭证数量，供启动日志使用。
func (c *Client) Len() int { return len(c.current()) }

// Holds 报告这个凭证句柄是不是在最近一次读成的那份文件里。它不看文件有没有变，也不重读：
// 别的凭证来源用它来拒绝重复的句柄。
func (c *Client) Holds(handle string) bool {
	table := c.held.Load()
	if table == nil {
		return false
	}
	_, ok := (*table)[handle]
	return ok
}

// AuthorizationHeader 实现 ports.CredentialSource。返回的值是 "Sf-OpenApi " 加 appKey、分号、访问令牌、
// 分号、AES 密钥。
func (c *Client) AuthorizationHeader(ctx context.Context, bindingRef, accountID string) (ports.Secret, error) {
	handle := ports.Handle(bindingRef, accountID)
	e, ok := c.current()[handle]
	if !ok {
		return ports.Secret{}, fmt.Errorf("%w: %s", ports.ErrCredentialNotHeld, handle)
	}
	key := e.key()

	c.cmu.Lock()
	s := c.slots[key]
	if s == nil {
		s = &slot{}
		c.slots[key] = s
	}
	if !s.token.IsZero() && c.usable(s) {
		token := s.token
		c.cmu.Unlock()
		return header(e, token), nil
	}
	// 手里的令牌过期了，或到了该换新的时候：不再交出它。
	f := s.flight
	if f == nil {
		f = c.startFlight(e, s, false)
	}
	c.cmu.Unlock()

	begun := time.Now()
	timer := time.NewTimer(c.timeout)
	defer timer.Stop()
	select {
	case <-f.done:
	case <-timer.C:
		select {
		case <-f.done: // 两个同时到，以结果为准
		default:
			// 这个请求不再等；那次获取继续，结果给后面的请求。一次获取只记一条。
			if f.late.CompareAndSwap(false, true) {
				c.logger.Warn("sf openapi token not ready for a request", "handle", handle, "result", resultTimeout,
					"waited_ms", time.Since(begun).Milliseconds())
			}
			return ports.Secret{}, failure(handle, resultTimeout)
		}
	case <-ctx.Done():
		return ports.Secret{}, fmt.Errorf("sf openapi token for %s: %w", handle, ctx.Err())
	}
	if f.err != nil {
		return ports.Secret{}, f.err
	}
	return header(e, f.token), nil
}

// startFlight 为 s 开始一次获取。调用时要拿着 cmu，而且 s.flight 是 nil。Close 之后返回一个已经失败的 flight。
func (c *Client) startFlight(e *entry, s *slot, background bool) *flight {
	f := &flight{done: make(chan struct{}), background: background}
	if c.closed {
		f.err = failure(e.handle, resultUnreachable)
		close(f.done)
		return f
	}
	s.flight = f
	prevLifetime := s.lifetime
	c.flights.Add(1)
	go func() {
		defer c.flights.Done()
		c.fetch(e, s, f, prevLifetime)
	}()
	return f
}

// KeepFresh 不等请求就把令牌取好：立即看一遍文件里的每一条，之后大约每秒一遍（所以换掉的文件会被读到），
// 直到 ctx 取消。它不等进行中的获取；要连它们一起收掉，之后调用 Close。
func (c *Client) KeepFresh(ctx context.Context) {
	ticker := time.NewTicker(c.keepEvery)
	defer ticker.Stop()
	for ctx.Err() == nil {
		c.keepOnce()
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
}

// keepOnce 给每一个手里没有可交出的令牌、没有进行中的获取、也不在失败后的等待里的键开始一次获取。
// 整个过程拿着 mu：这样开始的获取用的一定是此刻这张表里的条目，不会在换文件的同时用旧的应用密钥
// 去取一枚、把新取的作废。
func (c *Client) keepOnce() {
	c.mu.Lock()
	defer c.mu.Unlock()
	entries := c.reloadLocked()
	c.cmu.Lock()
	defer c.cmu.Unlock()
	for _, e := range entries {
		key := e.key()
		s := c.slots[key]
		if s == nil {
			s = &slot{}
			c.slots[key] = s
		}
		if s.flight != nil || (!s.token.IsZero() && c.usable(s)) || c.now().Before(s.retryAt) {
			continue
		}
		c.startFlight(e, s, true)
	}
}

// Close 中止进行中的获取并等它们结束（配了协调器时，它们放开自己的锁）。之后不再开始新的。
func (c *Client) Close() {
	c.cmu.Lock()
	c.closed = true
	c.cmu.Unlock()
	c.abort()
	c.flights.Wait()
}

// retryDelay 是连续失败 failures 次之后的等待：1、2、4 …… 秒，最多 maxRetryDelay。
func retryDelay(failures int) time.Duration {
	return min(time.Second<<min(max(failures-1, 0), 6), maxRetryDelay)
}

// header 拼出交给网关的认证头：Scheme、空格、appKey、分号、访问令牌、分号、AES 密钥。
// appKey 和 AES 密钥取自文件里的条目，令牌取自缓存；三样都不含分号和空白（文件和应答的校验保证）。
func header(e *entry, token ports.Secret) ports.Secret {
	return ports.NewSecret(Scheme + " " + e.appKey + ";" + token.Reveal() + ";" + e.aesKey.Reveal())
}

// usable 报告缓存里的令牌此刻能不能交出：剩下的寿命要多于 RefreshLead。调用时要拿着 cmu。
func (c *Client) usable(s *slot) bool {
	return s.expires.Sub(c.now()) > RefreshLead(s.lifetime)
}

// fetch 向令牌端点取一次令牌，把结果交给等着的各路请求。它不受发起它的那个请求的 ctx 管：
// 那个请求走了，别的等着的请求和以后的请求仍然要结果。它受 exchange 和 Close 管。
// 配了协调器时，只有协调器回答 FETCH 才调用 c.request；其余失败都是 lease_unavailable。
func (c *Client) fetch(e *entry, s *slot, f *flight, prevLifetime time.Duration) {
	started := c.now()
	begun := time.Now()
	var token ports.Secret
	var lifetime time.Duration
	var expires time.Time
	var expiresIn int64
	var result, cause string
	var err error
	if c.lease == nil {
		token, expiresIn, result, cause, err = c.request(e)
		if err == nil {
			lifetime = time.Duration(min(expiresIn, maxExpiresIn)) * time.Second
			// 寿命从请求发出的时刻算起：令牌端点在收到请求之后才签发，所以这样算只会偏早，不会偏晚。
			expires = started.Add(lifetime)
		}
	} else {
		token, lifetime, expires, result, cause, err = c.fetchCoordinated(e, started, prevLifetime)
		if err == nil {
			expiresIn = int64(lifetime / time.Second)
		}
	}
	elapsed := time.Since(begun)

	attrs := []any{"handle", e.handle, "result", result, "elapsed_ms", elapsed.Milliseconds()}
	if err == nil {
		c.logger.Info("sf openapi token fetched", append(attrs, "expires_in", expiresIn)...)
	} else {
		// 答错、状态不是 200、承运商拒绝都不是传输层失败，cause 为空，不写这个字段。
		if cause != "" {
			attrs = append(attrs, "cause", cause)
		}
		c.logger.Warn("sf openapi token not fetched", attrs...)
	}

	c.cmu.Lock()
	s.flight = nil
	if err == nil {
		s.token, s.lifetime, s.expires = token, lifetime, expires
		s.failures, s.retryAt = 0, time.Time{}
	} else {
		// KeepFresh 开始的获取失败一次，等待加一档；请求触发的失败不加档，免得请求一多就一下子退到最长。
		if f.background || s.failures == 0 {
			s.failures++
		}
		s.retryAt = c.now().Add(retryDelay(s.failures))
		// 取不到时手里没有可用的令牌：就算上一枚还没到期，也不拿它顶上。
		// 协调器提交失败时同样清空，不留下没人协调的那一枚。
		s.token, s.lifetime, s.expires = ports.Secret{}, 0, time.Time{}
	}
	f.token, f.err = token, err
	c.cmu.Unlock()
	close(f.done)
}

// request 向令牌端点发一次 GET。返回的 result 是类别，cause 是传输层失败的种类（不是这类失败时为空），
// 错误里只有类别。
//
// 请求的地址带着应用密钥（查询串）。http.Client.Do 和读正文返回的错误带着完整的地址，所以不往外传：
// 类别仍只分超时和连不上。cause 另说是哪一种，见 exchangeCause。地址造不出来时 cause 是 other。
func (c *Client) request(e *entry) (token ports.Secret, expiresIn int64, result, cause string, err error) {
	query := url.Values{"appKey": {e.appKey}, "appSecret": {e.appSecret.Reveal()}}
	ctx, cancel := context.WithTimeout(c.base, c.exchange)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, e.tokenEndpoint+"?"+query.Encode(), nil)
	if err != nil {
		return ports.Secret{}, 0, resultUnreachable, "other", failure(e.handle, resultUnreachable)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		cause = exchangeCause(err)
		if timedOut(err) {
			return ports.Secret{}, 0, resultTimeout, cause, failure(e.handle, resultTimeout)
		}
		return ports.Secret{}, 0, resultUnreachable, cause, failure(e.handle, resultUnreachable)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		result = "status " + strconv.Itoa(resp.StatusCode)
		return ports.Secret{}, 0, result, "", failure(e.handle, result)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		cause = exchangeCause(err)
		if errors.Is(err, context.DeadlineExceeded) {
			return ports.Secret{}, 0, resultTimeout, cause, failure(e.handle, resultTimeout)
		}
		return ports.Secret{}, 0, resultUnreachable, cause, failure(e.handle, resultUnreachable)
	}
	if len(body) > maxBody {
		return ports.Secret{}, 0, resultBadAnswer, "", failure(e.handle, resultBadAnswer)
	}
	token, expiresIn, result, ok := parseAnswer(body)
	if !ok {
		return ports.Secret{}, 0, result, "", failure(e.handle, result)
	}
	return token, expiresIn, resultOK, "", nil
}

func failure(handle, result string) error {
	return fmt.Errorf("sf openapi token for %s not obtained: %s", handle, result)
}

// parseAnswer 查令牌端点的应答：一个 JSON 对象，后面没有别的内容；apiResultCode 是整数，不是 0 就是承运商
// 拒绝了（类别 "code N"，apiErrorMsg 是承运商写的文字，不读也不记）；apiResultData 是对象，里面 accessToken 是
// 非空、可见 ASCII、不含分号的字符串，expireIn 是正整数。信封和 apiResultData 里别的成员不管。
// 别的一律算答错。ok 为 false 时 result 是类别。
func parseAnswer(body []byte) (token ports.Secret, expiresIn int64, result string, ok bool) {
	// 解成 map 而不是结构体：成员名要一字不差（encoding/json 解结构体时不分大小写）。
	envelope, ok := decodeObject(body)
	if !ok {
		return ports.Secret{}, 0, resultBadAnswer, false
	}
	rawCode, present := envelope["apiResultCode"]
	if !present {
		return ports.Secret{}, 0, resultBadAnswer, false
	}
	code, err := strconv.ParseInt(string(rawCode), 10, 64) // 带引号的字符串、小数、指数写法都解不成整数
	if err != nil {
		return ports.Secret{}, 0, resultBadAnswer, false
	}
	if code != 0 {
		return ports.Secret{}, 0, "code " + strconv.FormatInt(code, 10), false
	}
	rawData, present := envelope["apiResultData"]
	if !present {
		return ports.Secret{}, 0, resultBadAnswer, false
	}
	data, ok := decodeObject(rawData)
	if !ok {
		return ports.Secret{}, 0, resultBadAnswer, false
	}
	rawToken, present := data["accessToken"]
	rawExpires, expiresPresent := data["expireIn"]
	if !present || !expiresPresent {
		return ports.Secret{}, 0, resultBadAnswer, false
	}
	var accessToken *string
	if err := json.Unmarshal(rawToken, &accessToken); err != nil || accessToken == nil {
		return ports.Secret{}, 0, resultBadAnswer, false
	}
	if !visibleASCII(*accessToken) || strings.Contains(*accessToken, ";") {
		return ports.Secret{}, 0, resultBadAnswer, false
	}
	seconds, err := strconv.ParseInt(string(rawExpires), 10, 64)
	if err != nil || seconds <= 0 {
		return ports.Secret{}, 0, resultBadAnswer, false
	}
	return ports.NewSecret(*accessToken), seconds, resultOK, true
}

// decodeObject 把 raw 解成一个 JSON 对象：它必须是对象（null、数组、字符串都不行），后面不能再有别的内容。
func decodeObject(raw []byte) (map[string]json.RawMessage, bool) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	var object map[string]json.RawMessage
	if err := decoder.Decode(&object); err != nil || object == nil {
		return nil, false
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, false
	}
	return object, true
}

// current 返回此刻该用的那张表：文件变了就先重读，并把缓存里不再对得上的条目丢掉。
func (c *Client) current() map[string]*entry {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reloadLocked()
}

// reloadLocked 是 current 的正文；调用时要拿着 mu。
func (c *Client) reloadLocked() map[string]*entry {

	info, err := os.Stat(c.path)
	if err != nil {
		if c.seen != nil {
			c.seen = nil
			c.logger.Error("sf openapi apps file cannot be seen; still using the last one that loaded",
				"path", c.path, "error", err.Error(), "entries", len(c.entries))
		}
		return c.entries
	}
	if c.seen != nil && sameFile(c.seen, info) {
		return c.entries
	}
	entries, read, err := c.read()
	if err != nil {
		// 记下看到的是哪一份：它再被换掉之前不重读，也不再记。
		c.seen = info
		c.logger.Error("sf openapi apps file did not load; still using the last one that loaded",
			"path", c.path, "error", err.Error(), "entries", len(c.entries))
		return c.entries
	}
	c.entries, c.seen = entries, read
	c.held.Store(&entries)
	c.prune(entries)
	c.logger.Info("sf openapi apps file loaded again", "path", c.path, "entries", len(entries))
	return c.entries
}

// prune 丢掉键不在新表里的缓存条目：不再出现的句柄，和句柄的端点、appKey、密钥版本、应用密钥有任何一个
// 变了的。正在进行的获取不被打断，它的结果落在已经被丢掉的条目上，不会被别的请求用到。
func (c *Client) prune(entries map[string]*entry) {
	live := make(map[cacheKey]bool, len(entries))
	for _, e := range entries {
		live[e.key()] = true
	}
	c.cmu.Lock()
	defer c.cmu.Unlock()
	for key := range c.slots {
		if !live[key] {
			delete(c.slots, key)
		}
	}
}

// sameFile 报告两次看到的是不是同一份没有动过的文件。
func sameFile(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.ModTime().Equal(b.ModTime()) && a.Size() == b.Size()
}
