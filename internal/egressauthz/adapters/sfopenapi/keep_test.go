package sfopenapi

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// 后台保鲜（KeepFresh）和"请求等多久""交换做多久"两个时限。拨时钟的用例直接调 keepOnce（循环的一遍），不靠睡。

func one(endpoint string) string { return fileOf(entryJSON(blueHandle, blueApp(endpoint))) }

// keep 起 KeepFresh，每 2 毫秒看一遍；返回的函数让它停下并等它返回。
func keep(t *testing.T, c *Client) (stop func()) {
	t.Helper()
	c.keepEvery = 2 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); c.KeepFresh(ctx) }()
	stop = func() {
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("ctx 取消之后 KeepFresh 没有返回")
		}
	}
	t.Cleanup(func() { stop(); c.Close() })
	return stop
}

// state 是 handle 此刻的缓存状态：手里有没有能交出的令牌、有没有进行中的获取、KeepFresh 连续失败了几次。
func (f *fixture) state(handle string) (usable, flying bool, failures int) {
	f.c.mu.Lock()
	e := f.c.entries[handle]
	f.c.mu.Unlock()
	f.c.cmu.Lock()
	defer f.c.cmu.Unlock()
	s := f.c.slots[e.key()]
	if s == nil {
		return false, false, 0
	}
	return !s.token.IsZero() && f.c.usable(s), s.flight != nil, s.failures
}

func (f *fixture) ready(handle string) bool {
	usable, flying, _ := f.state(handle)
	return usable && !flying
}

// blocking 让令牌端点收到请求后等 release 关上才答。
func blocking(t *testing.T, ep *tokenEndpoint) (release func()) {
	gate := make(chan struct{})
	release = sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	ep.set(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-gate:
			io.WriteString(w, answer("7200", "slow-token"))
		case <-r.Context().Done():
		}
	})
	return release
}

func TestTheTokenIsThereBeforeAnyRequest(t *testing.T) {
	ep := newEndpoint(t)
	f := newFixture(t, two(ep.tokenURL()))
	keep(t, f.c)
	waitFor(t, func() bool { return f.ready(blueHandle) && f.ready(greenHandle) })
	for _, handle := range []string{blueHandle, greenHandle} {
		if got, err := f.get(handle); err != nil || !releasedShape.MatchString(got) {
			t.Fatalf("%q %v", got, err)
		}
	}
	time.Sleep(20 * time.Millisecond) // 再过几遍：手里有令牌就不再取
	if ep.count() != 2 {
		t.Fatalf("令牌端点被问了 %d 次", ep.count())
	}
}

func TestASlowExchangeOutlivesTheWaitingRequest(t *testing.T) {
	ep := newEndpoint(t)
	release := blocking(t, ep)
	f := newFixture(t, one(ep.tokenURL()), withTimeout(30*time.Millisecond))
	if f.c.exchange != ExchangeTimeout {
		t.Fatalf("交换的超时 %v", f.c.exchange)
	}
	for range 2 {
		if _, err := f.get(blueHandle); err == nil || err.Error() != failed(blueHandle, "timeout") {
			t.Fatalf("%v", err)
		}
	}
	if f.lines("sf openapi token not ready") != 1 || f.lines("sf openapi token not fetched") != 0 {
		t.Fatalf("日志：%s", f.logs.String())
	}
	noSecrets(t, f.logs.String(), "等不及的请求", ep.URL)
	release()
	waitFor(t, func() bool { return f.ready(blueHandle) })
	if got, err := f.get(blueHandle); err != nil || !strings.Contains(got, ";slow-token;") || ep.count() != 1 {
		t.Fatalf("%q %v，端点被问了 %d 次", got, err, ep.count())
	}
}

func TestATimeoutLongerThanExchangeTimeoutIsAlsoTheExchangeTimeout(t *testing.T) {
	f := newFixture(t, one("http://127.0.0.1:1"), withTimeout(8*time.Second))
	if f.c.exchange != 8*time.Second || f.c.http.Timeout != 8*time.Second {
		t.Fatalf("%v %v", f.c.exchange, f.c.http.Timeout)
	}
}

// pass 走循环的一遍，等它开始的获取结束。
func (f *fixture) pass() {
	f.c.keepOnce()
	f.c.flights.Wait()
}

func TestTheTokenIsRenewedAtTheBoundaryWithoutARequest(t *testing.T) {
	ep := newEndpoint(t)
	f := newFixture(t, one(ep.tokenURL()))
	f.pass()
	f.clock.Advance(7200*time.Second - 10*time.Minute - time.Second)
	f.pass()
	if ep.count() != 1 {
		t.Fatalf("边界之前就换了：%d", ep.count())
	}
	f.clock.Advance(time.Second)
	f.pass()
	if got, err := f.get(blueHandle); err != nil || !strings.Contains(got, blueAppKey+"-2;") || ep.count() != 2 {
		t.Fatalf("%q %v %d", got, err, ep.count())
	}
}

func TestTheLoopBacksOffAfterFailures(t *testing.T) {
	ep := newEndpoint(t)
	down := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }
	ep.set(down)
	f := newFixture(t, one(ep.tokenURL()))
	f.pass()
	calls := 1
	// expect 要求循环在上一次失败 wait 之后才再试，早一毫秒都不试。
	expect := func(wait time.Duration) {
		t.Helper()
		f.clock.Advance(wait - time.Millisecond)
		f.pass()
		if ep.count() != calls {
			t.Fatalf("不到 %v 就又试了", wait)
		}
		f.clock.Advance(time.Millisecond)
		f.pass()
		calls++
		if ep.count() != calls {
			t.Fatalf("过了 %v 没有再试（%d 次，应为 %d）", wait, ep.count(), calls)
		}
	}
	for _, seconds := range []int{1, 2, 4, 8, 16, 32, 60, 60} {
		expect(time.Duration(seconds) * time.Second)
	}
	// 请求照旧随时可以触发获取，而且不把等待加档。
	for range 3 {
		if _, err := f.get(blueHandle); err == nil {
			t.Fatal("放行了")
		}
		calls++
	}
	if _, _, failures := f.state(blueHandle); ep.count() != calls || failures != 9 {
		t.Fatalf("%d 次，失败 %d", ep.count(), failures)
	}
	// 换了键：马上试，从 1 秒重新算。
	rotated := blueApp(ep.tokenURL())
	rotated.KeyVersion = "v2"
	write(t, f.path, fileOf(entryJSON(blueHandle, rotated)), 0o600)
	f.pass()
	calls++
	expect(time.Second)
	// 成功之后清零。
	ep.set(nil)
	f.clock.Advance(time.Minute)
	f.pass()
	calls++
	if usable, _, failures := f.state(blueHandle); !usable || failures != 0 || ep.count() != calls {
		t.Fatalf("%v %d %d", usable, failures, ep.count())
	}
	ep.set(down)
	f.clock.Advance(2 * time.Hour)
	f.pass()
	calls++
	expect(time.Second)
}

func TestOneExchangeForTheLoopAndConcurrentRequests(t *testing.T) {
	ep := newEndpoint(t)
	release := blocking(t, ep)
	f := newFixture(t, one(ep.tokenURL()))
	keep(t, f.c)
	waitFor(t, func() bool { return ep.count() == 1 })
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got, err := f.get(blueHandle); err != nil || !strings.Contains(got, ";slow-token;") {
				t.Errorf("%q %v", got, err)
			}
		}()
	}
	time.Sleep(20 * time.Millisecond)
	release()
	wg.Wait()
	if ep.count() != 1 {
		t.Fatalf("端点被问了 %d 次", ep.count())
	}
}

func TestTheLoopPicksUpAReplacedFile(t *testing.T) {
	ep := newEndpoint(t)
	f := newFixture(t, one(ep.tokenURL()))
	keep(t, f.c)
	waitFor(t, func() bool { return f.ready(blueHandle) })
	rotated := blueApp(ep.tokenURL())
	rotated.KeyVersion = "v2"
	write(t, f.path, fileOf(entryJSON(blueHandle, rotated), entryJSON(greenHandle, greenApp(ep.tokenURL()))), 0o600)
	waitFor(t, func() bool { return ep.count() == 3 }) // 蓝的新键和绿的，没有一个请求
	waitFor(t, func() bool { return f.c.Holds(greenHandle) && f.ready(blueHandle) && f.ready(greenHandle) })
	if _, err := f.get(greenHandle); err != nil || ep.count() != 3 {
		t.Fatalf("%v %d", err, ep.count())
	}
}

func TestStoppingDoesNotWaitForAnExchange(t *testing.T) {
	ep := newEndpoint(t)
	blocking(t, ep)
	f := newFixture(t, two(ep.tokenURL()))
	stop := keep(t, f.c)
	waitFor(t, func() bool { return ep.count() == 2 })
	begun := time.Now()
	stop()
	f.c.Close()
	if time.Since(begun) > time.Second {
		t.Fatalf("停下用了 %v", time.Since(begun))
	}
	if _, err := f.get(blueHandle); err == nil || ep.count() != 2 {
		t.Fatalf("Close 之后还在取：%v %d", err, ep.count())
	}
}

// localLease 是进程内的协调器替身（本上下文不能导入 sflease），和客户端用同一个可以拨的时钟：
// 有还能用的令牌答 VALID，没人拿锁发 FETCH，别人拿着锁答 WAIT。
type localLease struct {
	now func() time.Time

	mu      sync.Mutex
	lockTTL time.Duration
	holder  string
	until   time.Time
	fence   uint64
	token   CommitRequest
	commits int
}

func (l *localLease) Acquire(_ context.Context, r AcquireRequest) (AcquireResult, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lockTTL = r.LockTTL
	switch {
	case !l.token.Token.IsZero() && l.token.ExpiresAt.Sub(l.now()) > r.RefreshLead:
		return AcquireResult{State: LeaseValid, Token: l.token.Token, ExpiresAt: l.token.ExpiresAt, Lifetime: l.token.Lifetime}, nil
	case l.holder == "" || !l.until.After(l.now()):
		l.fence++
		l.holder, l.until = r.HolderID, l.now().Add(r.LockTTL)
		return AcquireResult{State: LeaseFetch, FenceToken: l.fence}, nil
	default:
		return AcquireResult{State: LeaseWait, RetryAfterMs: 5}, nil
	}
}

func (l *localLease) Commit(_ context.Context, r CommitRequest) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.token, l.holder = r, ""
	l.commits++
	return nil
}

func (l *localLease) Release(context.Context, ReleaseRequest) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.holder = ""
	return nil
}

// 两个副本各跑各的循环：承运商的交换比请求肯等的时间长，每一轮仍只向承运商取一次，两个副本拿同一枚。
func TestTwoReplicasKeepOneTokenPerRefresh(t *testing.T) {
	ep := newEndpoint(t)
	ep.set(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond) // 比下面请求肯等的长
		io.WriteString(w, answer("7200", "token-"+string(rune('0'+ep.count()))))
	})
	clock := newClock()
	lease := &localLease{now: clock.Now}
	replica := func(holder string) *fixture {
		f := newFixture(t, one(ep.tokenURL()), withLease(lease, holder), withTimeout(30*time.Millisecond),
			func(cfg *Config) { cfg.Now = clock.Now })
		keep(t, f.c)
		return f
	}
	a, b := replica("replica-a"), replica("replica-b")
	for round, advance := range []time.Duration{0, 7200*time.Second - 10*time.Minute} {
		clock.Advance(advance)
		waitFor(t, func() bool { return a.ready(blueHandle) && b.ready(blueHandle) })
		first, err1 := a.get(blueHandle)
		second, err2 := b.get(blueHandle)
		want := ";token-" + string(rune('1'+round)) + ";"
		if err1 != nil || err2 != nil || first != second || !strings.Contains(first, want) || ep.count() != round+1 {
			t.Fatalf("第 %d 轮：%q %v / %q %v，端点 %d 次", round+1, first, err1, second, err2, ep.count())
		}
	}
	lease.mu.Lock()
	defer lease.mu.Unlock()
	if lease.lockTTL != ExchangeTimeout+leaseCommitTimeout {
		t.Fatalf("锁的 TTL %v", lease.lockTTL)
	}
}

// 真的协调器：持锁的那一份交换很慢时，另一份等到它提交，不自己再向承运商取。
func TestTwoReplicasAgainstTheCoordinatorShareASlowExchange(t *testing.T) {
	ep := newEndpoint(t)
	ep.set(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(700 * time.Millisecond)
		io.WriteString(w, answer("7200", "shared-token"))
	})
	_, lease := startCoordinator(t)
	replica := func(holder string) *fixture {
		f := newFixture(t, one(ep.tokenURL()), withLease(lease, holder), withTimeout(30*time.Millisecond), withRealClock())
		keep(t, f.c)
		return f
	}
	a, b := replica("replica-a"), replica("replica-b")
	waitFor(t, func() bool { return a.ready(blueHandle) && b.ready(blueHandle) })
	first, err1 := a.get(blueHandle)
	second, err2 := b.get(blueHandle)
	if err1 != nil || err2 != nil || first != second || ep.count() != 1 ||
		a.lines("sf openapi token not fetched")+b.lines("sf openapi token not fetched") != 0 {
		t.Fatalf("%q %v / %q %v，端点 %d 次", first, err1, second, err2, ep.count())
	}
}

// 停下时还在进行的那次交换被中止，锁当场放开，别的副本不用等它到期。
func TestCloseReleasesTheLease(t *testing.T) {
	ep := newEndpoint(t)
	blocking(t, ep)
	lease := &localLease{now: time.Now}
	f := newFixture(t, one(ep.tokenURL()), withLease(lease, "replica-a"), withRealClock())
	stop := keep(t, f.c)
	waitFor(t, func() bool { return ep.count() == 1 })
	stop()
	f.c.Close()
	got, err := lease.Acquire(context.Background(), AcquireRequest{HolderID: "replica-b", LockTTL: time.Second})
	if err != nil || got.State != LeaseFetch {
		t.Fatalf("%v %v", got.State, err)
	}
}
