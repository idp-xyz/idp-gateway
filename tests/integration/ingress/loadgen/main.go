// Command loadgen is the load generator of the ingress load test (tests/integration/ingress/load.py). Test-only: not built into any shipped binary.
// Standard library only.
//
//	loadgen -config <file.json>        tokens on stdin, one per line (never read from a file, never printed, never written anywhere);
//	                                   the result is one JSON document on stdout.
//
// Two ways to drive:
//
//	"mode":"rate"  open loop: request i is due at start+i/rate whatever the server does; a slow server shows up as latency and errors, not as a
//	               lower offered rate. Latency is measured from the due time (so a stalled generator is not hidden). "max_inflight" bounds the
//	               goroutines; requests due beyond it are counted as errors of kind "generator_cap" (and reported as such).
//	"mode":"conc"  closed loop: "concurrency" workers, each sends the next request as soon as the last one is answered.
//
// "kind":"http" (default) calls target with Authorization: Bearer <token> (token i % callers; "caller_pick" random or roundrobin).
// "kind":"limiter" talks to gateway-limiter's /v1/limit over mutual TLS the way the gateway does (subjects sub-<i>), to measure its decision
// latency without the rest of the pool.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"math/rand"
	"net"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

type Route struct {
	Name      string `json:"name"`
	Method    string `json:"method"`
	Path      string `json:"path"`
	Query     string `json:"query"`
	BodyBytes int    `json:"body_bytes"`
	Weight    int    `json:"weight"`
}

type Limiter struct {
	CA         string `json:"ca"`
	Cert       string `json:"cert"`
	Key        string `json:"key"`
	ServerName string `json:"server_name"`
	Backend    string `json:"backend"`
	Route      string `json:"route"`
}

type Config struct {
	Kind        string   `json:"kind"`
	Target      string   `json:"target"`
	Host        string   `json:"host"`
	Mode        string   `json:"mode"`
	Rate        float64  `json:"rate"`
	Concurrency int      `json:"concurrency"`
	DurationS   float64  `json:"duration_s"`
	WarmupS     float64  `json:"warmup_s"`
	Callers     int      `json:"callers"`
	CallerPick  string   `json:"caller_pick"`
	Routes      []Route  `json:"routes"`
	TimeoutMS   int      `json:"timeout_ms"`
	MaxInflight int      `json:"max_inflight"`
	NoAuth      bool     `json:"no_auth"`
	Seed        int64    `json:"seed"`
	Limiter     *Limiter `json:"limiter"`
	Label       string   `json:"label"`
	WarmConns   int      `json:"warm_conns"`
}

type sample struct {
	sec    int32
	status int16 // 0: no answer
	kind   string
	latUS  int32
	route  int16
	bytes  int32
}

func main() {
	cfgPath := flag.String("config", "", "config JSON file")
	flag.Parse()
	raw, err := os.ReadFile(*cfgPath)
	must(err)
	var c Config
	must(json.Unmarshal(raw, &c))
	if c.Kind == "" {
		c.Kind = "http"
	}
	if c.Mode == "" {
		c.Mode = "rate"
	}
	if c.TimeoutMS == 0 {
		c.TimeoutMS = 15000
	}
	if c.MaxInflight == 0 {
		c.MaxInflight = 20000
	}
	if c.CallerPick == "" {
		c.CallerPick = "random"
	}
	if len(c.Routes) == 0 && c.Kind == "http" {
		fail("no routes")
	}
	var tokens []string
	if c.Kind == "http" && !c.NoAuth {
		sc := bufio.NewScanner(os.Stdin)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			if t := strings.TrimSpace(sc.Text()); t != "" {
				tokens = append(tokens, t)
			}
		}
		if len(tokens) == 0 {
			fail("no tokens on stdin")
		}
	}
	if c.Callers <= 0 {
		c.Callers = len(tokens)
		if c.Kind == "limiter" || c.NoAuth {
			c.Callers = 1
		}
	}
	if c.Kind == "http" && !c.NoAuth && c.Callers > len(tokens) {
		c.Callers = len(tokens)
	}
	g := newGen(c, tokens)
	g.run()
}

func must(err error) {
	if err != nil {
		fail(err.Error())
	}
}

func fail(msg string) {
	fmt.Fprintln(os.Stderr, "loadgen:", msg)
	os.Exit(2)
}

type gen struct {
	c        Config
	tokens   []string
	client   *http.Client
	tr       *http.Transport
	bodies   map[int][]byte
	cum      []int
	cumTotal int
	inflight atomic.Int64
	maxInfl  atomic.Int64
	results  chan sample
	start    time.Time
	rngMu    sync.Mutex
	rng      *rand.Rand
	seq      atomic.Int64
	lagUS    []int32
	lagMu    sync.Mutex
	skipped  atomic.Int64
	scheme   string
}

func newGen(c Config, tokens []string) *gen {
	g := &gen{c: c, tokens: tokens, bodies: map[int][]byte{}, results: make(chan sample, 1<<17), rng: rand.New(rand.NewSource(c.Seed + 1)), scheme: "http"}
	total := 0
	for i, r := range c.Routes {
		w := r.Weight
		if w <= 0 {
			w = 1
		}
		total += w
		g.cum = append(g.cum, total)
		if r.BodyBytes > 0 {
			b := make([]byte, 0, r.BodyBytes)
			b = append(b, `{"d":"`...)
			for len(b) < r.BodyBytes-2 {
				b = append(b, 'x')
			}
			b = append(b, `"}`...)
			g.bodies[i] = b
		}
	}
	g.cumTotal = total
	dialer := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
	tr := &http.Transport{DialContext: dialer.DialContext, MaxIdleConns: c.MaxInflight, MaxIdleConnsPerHost: c.MaxInflight, IdleConnTimeout: 90 * time.Second,
		DisableCompression: true, ForceAttemptHTTP2: false, TLSNextProto: map[string]func(string, *tls.Conn) http.RoundTripper{}}
	if c.Kind == "limiter" {
		l := c.Limiter
		ca, err := os.ReadFile(l.CA)
		must(err)
		pool := x509.NewCertPool()
		pool.AppendCertsFromPEM(ca)
		cert, err := tls.LoadX509KeyPair(l.Cert, l.Key)
		must(err)
		tr.TLSClientConfig = &tls.Config{RootCAs: pool, Certificates: []tls.Certificate{cert}, ServerName: l.ServerName, MinVersion: tls.VersionTLS12}
		g.scheme = "https"
	}
	g.tr = tr
	g.client = &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return g
}

func (g *gen) pickRoute() int {
	if len(g.c.Routes) <= 1 {
		return 0
	}
	g.rngMu.Lock()
	x := g.rng.Intn(g.cumTotal)
	g.rngMu.Unlock()
	return sort.SearchInts(g.cum, x+1)
}

func (g *gen) pickCaller(n int64) int {
	if g.c.CallerPick == "roundrobin" {
		return int(n % int64(g.c.Callers))
	}
	g.rngMu.Lock()
	x := g.rng.Intn(g.c.Callers)
	g.rngMu.Unlock()
	return x
}

func classify(err error) string {
	var ne net.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()):
		return "timeout"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "conn_refused"
	case errors.Is(err, syscall.ECONNRESET):
		return "conn_reset"
	case errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF):
		return "eof"
	case errors.Is(err, syscall.EPIPE):
		return "broken_pipe"
	}
	msg := err.Error()
	if len(msg) > 90 {
		msg = msg[:90]
	}
	return "other: " + msg
}

// one sends one request. due is when it should have been sent (open loop) or now (closed loop).
func (g *gen) one(due time.Time, n int64) {
	ri := g.pickRoute()
	var req *http.Request
	var err error
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(g.c.TimeoutMS)*time.Millisecond)
	defer cancel()
	if g.c.Kind == "limiter" {
		caller := g.pickCaller(n)
		req, err = http.NewRequestWithContext(ctx, "GET", g.scheme+"://"+g.c.Target+"/v1/limit", nil)
		if err == nil {
			l := g.c.Limiter
			req.Host = l.ServerName
			req.Header.Set("X-Idp-Verified-Subject", "sub-"+strconv.Itoa(caller))
			req.Header.Set("X-Idp-Verified-Tenant", "tenant-load")
			req.Header.Set("X-Idp-Backend", l.Backend)
			req.Header.Set("X-Idp-Route-Id", l.Route)
		}
	} else {
		r := g.c.Routes[ri]
		url := g.scheme + "://" + g.c.Target + r.Path
		if r.Query != "" {
			url += "?" + r.Query
		}
		var body io.Reader
		if b := g.bodies[ri]; b != nil {
			body = bytes.NewReader(b)
		}
		req, err = http.NewRequestWithContext(ctx, r.Method, url, body)
		if err == nil {
			if g.c.Host != "" {
				req.Host = g.c.Host
			}
			if body != nil {
				req.Header.Set("Content-Type", "application/json")
			}
			if !g.c.NoAuth {
				req.Header.Set("Authorization", "Bearer "+g.tokens[g.pickCaller(n)])
			}
		}
	}
	s := sample{route: int16(ri), sec: int32(due.Sub(g.start) / time.Second)}
	if err != nil {
		s.kind = "bad_request"
		g.results <- s
		return
	}
	resp, err := g.client.Do(req)
	if err != nil {
		s.kind = classify(err)
	} else {
		nb, rerr := io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		s.status, s.bytes = int16(resp.StatusCode), int32(nb)
		if rerr != nil {
			s.status, s.kind = 0, "body_"+classify(rerr)
		}
	}
	d := time.Since(due)
	s.latUS = int32(d / time.Microsecond)
	g.results <- s
}

func (g *gen) run() {
	c := g.c
	duration := time.Duration(c.DurationS * float64(time.Second))
	if c.WarmConns > 0 { // connections opened before the clock starts: their requests are not counted
		g.start = time.Now()
		warmResults := g.results
		g.results = make(chan sample, c.WarmConns+1)
		var ww sync.WaitGroup
		for i := 0; i < c.WarmConns; i++ {
			ww.Add(1)
			go func(i int) { defer ww.Done(); g.one(time.Now(), int64(i)) }(i)
		}
		ww.Wait()
		g.results = warmResults
	}
	agg := make(chan *aggregate, 1)
	go collect(g.results, agg, int(c.DurationS)+1)
	var wg sync.WaitGroup
	g.start = time.Now()
	if c.Mode == "conc" {
		stop := g.start.Add(duration)
		for w := 0; w < c.Concurrency; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for time.Now().Before(stop) {
					g.inflight.Add(1)
					g.bumpMax()
					g.one(time.Now(), g.seq.Add(1))
					g.inflight.Add(-1)
				}
			}()
		}
	} else {
		interval := float64(time.Second) / c.Rate
		var sent int64
		for {
			now := time.Now()
			el := now.Sub(g.start)
			if el >= duration {
				break
			}
			due := int64(float64(el)/interval) + 1
			for sent < due && sent < int64(c.Rate*c.DurationS) {
				at := g.start.Add(time.Duration(float64(sent) * interval))
				lag := now.Sub(at)
				g.lagMu.Lock()
				g.lagUS = append(g.lagUS, int32(lag/time.Microsecond))
				g.lagMu.Unlock()
				if g.inflight.Load() >= int64(c.MaxInflight) {
					g.skipped.Add(1)
					g.results <- sample{sec: int32(at.Sub(g.start) / time.Second), kind: "generator_cap", route: -1}
				} else {
					g.inflight.Add(1)
					g.bumpMax()
					n := sent
					wg.Add(1)
					go func() { defer wg.Done(); g.one(at, n); g.inflight.Add(-1) }()
				}
				sent++
			}
			time.Sleep(200 * time.Microsecond)
		}
	}
	wg.Wait()
	elapsed := time.Since(g.start)
	close(g.results)
	a := <-agg
	g.tr.CloseIdleConnections()
	out := a.report(c, elapsed, g)
	enc := json.NewEncoder(os.Stdout)
	must(enc.Encode(out))
}

func (g *gen) bumpMax() {
	n := g.inflight.Load()
	for {
		m := g.maxInfl.Load()
		if n <= m || g.maxInfl.CompareAndSwap(m, n) {
			return
		}
	}
}

// ---- aggregation
type second struct {
	n      int
	status map[int16]int
	errs   map[string]int
	lat    []int32
	latOK  []int32
	ok     int
	bytes  int64
}

type aggregate struct {
	secs     []*second
	all      []int32
	allOK    []int32
	status   map[int16]int
	errs     map[string]int
	byRoute  map[int16]map[string]int
	routeLat map[int16][]int32
	statLat  map[int16][]int32
	bytes    int64
	n        int
}

func collect(in <-chan sample, out chan<- *aggregate, hint int) {
	a := &aggregate{status: map[int16]int{}, errs: map[string]int{}, byRoute: map[int16]map[string]int{}, routeLat: map[int16][]int32{}, statLat: map[int16][]int32{}}
	for s := range in {
		for int(s.sec) >= len(a.secs) {
			a.secs = append(a.secs, &second{status: map[int16]int{}, errs: map[string]int{}})
		}
		sec := a.secs[s.sec]
		sec.n++
		a.n++
		key := ""
		if s.status != 0 {
			sec.status[s.status]++
			a.status[s.status]++
			sec.lat = append(sec.lat, s.latUS)
			a.routeLat[s.route] = append(a.routeLat[s.route], s.latUS)
			a.statLat[s.status] = append(a.statLat[s.status], s.latUS)
			a.all = append(a.all, s.latUS)
			sec.bytes += int64(s.bytes)
			a.bytes += int64(s.bytes)
			key = strconv.Itoa(int(s.status))
			if s.status/100 == 2 {
				sec.ok++
				sec.latOK = append(sec.latOK, s.latUS)
				a.allOK = append(a.allOK, s.latUS)
			}
		} else {
			sec.errs[s.kind]++
			a.errs[s.kind]++
			key = "error"
		}
		m := a.byRoute[s.route]
		if m == nil {
			m = map[string]int{}
			a.byRoute[s.route] = m
		}
		m[key]++
	}
	out <- a
}

func pct(sorted []int32, p float64) float64 {
	if len(sorted) == 0 {
		return -1
	}
	i := int(p*float64(len(sorted))+0.9999999) - 1
	if i < 0 {
		i = 0
	}
	if i >= len(sorted) {
		i = len(sorted) - 1
	}
	return float64(sorted[i]) / 1000
}

func summarize(v []int32) map[string]any {
	sort.Slice(v, func(i, j int) bool { return v[i] < v[j] })
	var sum int64
	for _, x := range v {
		sum += int64(x)
	}
	mean := -1.0
	if len(v) > 0 {
		mean = float64(sum) / float64(len(v)) / 1000
	}
	return map[string]any{"n": len(v), "p50": pct(v, .5), "p90": pct(v, .9), "p99": pct(v, .99), "p999": pct(v, .999), "max": pct(v, 1), "mean": mean}
}

func strKeys(m map[int16]int) map[string]int {
	o := map[string]int{}
	for k, v := range m {
		o[strconv.Itoa(int(k))] = v
	}
	return o
}

func (a *aggregate) report(c Config, elapsed time.Duration, g *gen) map[string]any {
	var per []map[string]any
	var warmLat, warmOK []int32
	warmStatus, warmErrs := map[int16]int{}, map[string]int{}
	warmN, warmBytes := 0, int64(0)
	for i, s := range a.secs {
		errsN := 0
		for _, v := range s.errs {
			errsN += v
		}
		per = append(per, map[string]any{"t": i, "completed": s.n, "ok": s.ok, "no_answer": errsN, "status": strKeys(s.status), "errors": s.errs,
			"p50_ms": pct(sorted(s.lat), .5), "p99_ms": pct(sorted(s.lat), .99), "max_ms": pct(sorted(s.lat), 1)})
		if float64(i) < c.WarmupS {
			continue
		}
		warmLat = append(warmLat, s.lat...)
		warmOK = append(warmOK, s.latOK...)
		warmN += s.n
		warmBytes += s.bytes
		for k, v := range s.status {
			warmStatus[k] += v
		}
		for k, v := range s.errs {
			warmErrs[k] += v
		}
	}
	measured := c.DurationS - math.Ceil(c.WarmupS)
	noAnswer := 0
	for _, v := range warmErrs {
		noAnswer += v
	}
	ok := 0
	for k, v := range warmStatus {
		if k/100 == 2 {
			ok += v
		}
	}
	routes := map[string]any{}
	for ri, m := range a.byRoute {
		name := "(generator)"
		if ri >= 0 && int(ri) < len(c.Routes) {
			name = c.Routes[ri].Name
		}
		routes[name] = map[string]any{"counts": m, "latency_ms_answered": summarize(a.routeLat[ri])}
	}
	latByStatus := map[string]any{}
	for st, v := range a.statLat {
		latByStatus[strconv.Itoa(int(st))] = summarize(v)
	}
	g.lagMu.Lock()
	lag := summarize(g.lagUS)
	g.lagMu.Unlock()
	return map[string]any{
		"label": c.Label, "mode": c.Mode, "kind": c.Kind, "offered_rate": c.Rate, "concurrency": c.Concurrency, "duration_s": c.DurationS, "warmup_s": c.WarmupS,
		"callers": c.Callers, "elapsed_s": elapsed.Seconds(),
		"totals": map[string]any{"completed": warmN, "ok_2xx": ok, "no_answer": noAnswer, "achieved_rate_per_s": float64(warmN) / measured, "ok_rate_per_s": float64(ok) / measured,
			"status": strKeys(warmStatus), "errors": warmErrs, "response_bytes": warmBytes},
		"latency_ms_answered":  summarize(warmLat),
		"latency_ms_2xx":       summarize(warmOK),
		"by_route":             routes,
		"latency_ms_by_status": latByStatus,
		"per_second":           per,
		"generator":            map[string]any{"max_in_flight": g.maxInfl.Load(), "skipped_due_to_cap": g.skipped.Load(), "scheduler_lag_ms": lag},
	}
}

func sorted(v []int32) []int32 {
	c := append([]int32(nil), v...)
	sort.Slice(c, func(i, j int) bool { return c[i] < c[j] })
	return c
}
