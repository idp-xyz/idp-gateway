package filestore

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/gatewaylogs/application"
	"go.idp.xyz/idp-gateway/internal/gatewaylogs/domain"
)

// 流量计数对着真的文件存储（ADR-0032 工作包 3）：假时钟、真的 Store、真的拼请求。一批随机的请求交错写进两个池，
// 计数文件里每个分钟、每个后端的数，要与另外两种数法一致：一页页翻 GET /v1/requests 用的那个读日志函数数出来的，
// 和直接读天文件、按判定编号合起来数出来的。

type fclock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fclock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}
func (c *fclock) Set(t time.Time) { c.mu.Lock(); c.t = t; c.mu.Unlock() }

var pools = []string{"ingress", "wanbexpress"}

// rig 是一个 logd：存储、计数引擎、假时钟。restart 是换一个新的引擎与存储（同一个目录）。
type rig struct {
	t     *testing.T
	dir   string
	clock *fclock
	store *Store
	eng   *application.Traffic
	logs  []string
	// maxCallers、maxBytes、retention 可以在 start 之前改。
	maxCallers int
	maxBytes   int64
	retention  int
	rng        *rand.Rand
	seq        int
}

func newRig(t *testing.T, start time.Time) *rig {
	t.Helper()
	r := &rig{t: t, dir: t.TempDir(), clock: &fclock{t: start}, maxCallers: 200, maxBytes: 1 << 30, retention: 14, rng: rand.New(rand.NewSource(7))}
	r.start()
	return r
}

func (r *rig) start() {
	r.t.Helper()
	store, err := New(Options{Dir: r.dir, RetentionDays: r.retention, MaxBytes: r.maxBytes, DirMode: 0o750, FileMode: 0o640})
	if err != nil {
		r.t.Fatal(err)
	}
	r.store = store
	r.eng, err = application.NewTraffic(application.TrafficConfig{Pools: pools, Files: NewFiles(store), Now: r.clock.Now, MaxCallers: r.maxCallers,
		Log: func(format string, a ...any) { r.logs = append(r.logs, fmt.Sprintf(format, a...)) }})
	if err != nil {
		r.t.Fatal(err)
	}
	r.eng.Load()
	if err := r.eng.Heartbeat(); err != nil {
		r.t.Fatal(err)
	}
	if err := r.eng.Reconcile(context.Background()); err != nil {
		r.t.Fatal(err)
	}
}

// crash 是进程没了：没有最后一次心跳，也没有关文件。
func (r *rig) crash() { _ = r.store.Close() }

func (r *rig) put(e domain.Entry) {
	r.t.Helper()
	if e.Ts == "" {
		e.Ts = r.clock.Now().UTC().Format(time.RFC3339Nano)
	}
	if err := r.store.Append(e, r.clock.Now()); err != nil {
		r.t.Fatal(err)
	}
}

// ---- 造请求 ----

func (r *rig) id() string { r.seq++; return fmt.Sprintf("dec-%05d", r.seq) }

func gwLine(pool, id string, status int, subject string, ms int64, authz bool) domain.Entry {
	e := domain.Entry{Pool: pool, Source: domain.SourceGateway, Event: domain.EventRequest, Status: status, Subject: subject, DurationMS: ms, DecisionID: id}
	if id != "" {
		if authz {
			e.AuthzDecisionID = id
		} else {
			e.LimitDecisionID = id
		}
	}
	return e
}

func limLine(id, result, reason, subject, backend string, status int) domain.Entry {
	return domain.Entry{Pool: "ingress", Source: domain.SourceLimiter, Event: domain.EventLimit, DecisionID: id, Result: result, Reason: reason, Subject: subject, Backend: backend, Status: status}
}

func authzLine(id, result, reason, account, provider string, status int) domain.Entry {
	return domain.Entry{Pool: "wanbexpress", Source: domain.SourceAuthz, Event: domain.EventAuthz, DecisionID: id, Result: result, Reason: reason, Account: account, ProviderID: provider, Subject: "svc", Status: status}
}

// routed 给网关行加上路由：静态配置里的名字带 default/，一个后端两种方法两条路由；没走到判定的 404 没有路由。
func routed(e domain.Entry, name string) domain.Entry {
	e.Route = "default/" + name + []string{"-get", "-head"}[int(e.DurationMS)%2]
	return e
}

// oneRequest 写一条随机的请求（它的行按各种先后到 logd）。
func (r *rig) oneRequest() {
	rng := r.rng
	subj := fmt.Sprintf("caller-%02d", rng.Intn(12))
	backend := []string{"orders", "items", "billing"}[rng.Intn(3)]
	ms := []int64{0, 1, 2, 3, 5, 6, 40, 50, 51, 180, 900, 1001, 4000, 20000}[rng.Intn(14)]
	id := r.id()
	order := func(a, b domain.Entry) {
		if rng.Intn(3) == 0 {
			r.put(b)
			r.put(a)
		} else {
			r.put(a)
			r.put(b)
		}
	}
	switch k := rng.Intn(14); {
	case k < 5:
		order(limLine(id, "ALLOW", "WITHIN_LIMITS", subj, backend, 200), routed(gwLine("ingress", id, 200, subj, ms, false), backend))
	case k == 5:
		order(limLine(id, "DENY", "RATE_LIMITED", subj, backend, 429), routed(gwLine("ingress", id, 429, subj, ms, false), backend))
	case k == 6:
		order(limLine(id, "DENY", "CALLER_BLOCKED", subj, backend, 403), gwLine("ingress", id, 403, subj, ms, false))
	case k == 7:
		order(limLine(id, "DENY", "UNAUTHENTICATED", "", backend, 401), gwLine("ingress", id, 401, "", ms, false))
	case k == 8:
		order(limLine(id, "ALLOW", "WITHIN_LIMITS", subj, backend, 200), routed(gwLine("ingress", id, 502, subj, ms, false), backend))
	case k == 9:
		r.put(routed(gwLine("ingress", "", 401, "", 2, false), backend)) // 没走到判定的 401：路由有，后端说不出
	case k == 10:
		r.put(gwLine("ingress", "", 404, "", 1, false))
	case k == 11:
		r.put(limLine(id, "ALLOW", "WITHIN_LIMITS", subj, backend, 200)) // 只有判定行
	case k == 12:
		acct := fmt.Sprintf("acct-%d", rng.Intn(3))
		order(authzLine(id, "ALLOW", "ACTIVE_ACCOUNT_GRANT", acct, "carrier", 200), routed(gwLine("wanbexpress", id, 200, "", ms, true), "carrier"))
	default:
		order(authzLine(id, "DENY", "OPERATION_BANNED", "acct-9", "carrier", 403), gwLine("wanbexpress", id, 403, "", ms, true))
	}
}

// run 让时间走 d：每秒可能来一条请求；每 5 秒一次心跳，每 30 秒一次落盘。
func (r *rig) run(d time.Duration, perSecond float64) {
	r.t.Helper()
	for end := r.clock.Now().Add(d); r.clock.Now().Before(end); {
		r.clock.Set(r.clock.Now().Add(time.Second))
		for n := 0; n < int(perSecond); n++ {
			r.oneRequest()
		}
		if frac := perSecond - float64(int(perSecond)); r.rng.Float64() < frac {
			r.oneRequest()
		}
		now := r.clock.Now()
		if now.Unix()%5 == 0 {
			if err := r.eng.Heartbeat(); err != nil {
				r.t.Fatal(err)
			}
		}
		if now.Unix()%30 == 0 {
			if err := r.eng.Refresh(context.Background()); err != nil {
				r.t.Fatal(err)
			}
		}
	}
}

// idle 是时间走了 d 而一个请求也没有（进程一直在跑：心跳照常）。
func (r *rig) idle(d time.Duration) { r.run(d, 0) }

// ---- 读计数 ----

type cell struct {
	listened int64
	byBack   map[string]domain.Agg // 后端（"" 是没有判定）
}

// persisted 读所有已落盘的分钟：池 -> 分钟 -> 格子。同一个格子写了两次，后写的算数。
func persisted(t *testing.T, dir, pool string) (map[string]*cell, map[string]domain.StatsLine) {
	t.Helper()
	days, err := os.ReadDir(filepath.Join(dir, pool))
	if err != nil {
		t.Fatal(err)
	}
	cells := map[string]*cell{}
	hours := map[string]domain.StatsLine{}
	for _, d := range days {
		day, kind, ok := fileOf(d.Name())
		if !ok || kind != kindStats {
			continue
		}
		sd, err := ReadStats(dir, pool, day)
		if err != nil || sd.Damaged {
			t.Fatalf("%s %s: %v damaged=%v %s", pool, day, err, sd.Damaged, sd.Why)
		}
		for _, l := range sd.Lines {
			if l.Kind == domain.StatsHour {
				hours[l.At] = l
				continue
			}
			c := &cell{listened: l.Listened, byBack: map[string]domain.Agg{}}
			for _, b := range l.Backends {
				c.byBack[b.Backend] = b.Agg
			}
			cells[l.At] = c
		}
	}
	return cells, hours
}

// refCell 是参照的一格：不经过 domain.Agg，直接用分类函数一条条数（计数的实现数错了，这里不会跟着错）。
type refCell struct {
	n, e5, fwd int64
	classes    [5]int64
}

func (c *refCell) add(r domain.Request) {
	c.n++
	for i, name := range []string{"ok", "blocked", "upstream_error", "unauthenticated", "other"} {
		if domain.ClassOf(r) == name {
			c.classes[i]++
		}
	}
	if r.Gateway != nil && r.Gateway.Status >= 500 {
		c.e5++
	}
	if domain.ForwardedOf(r) == "yes" {
		c.fwd++
	}
}

// walkRequests 数的是 GET /v1/requests 数的：用游标一页页翻读日志的 Page，每条请求按锚的分钟算。
func walkRequests(t *testing.T, dir, pool string, since, until time.Time) map[string]map[string]*refCell {
	t.Helper()
	q := PageQuery{Pool: pool, Since: since, Until: until, Limit: 37, MaxLines: 1 << 40}
	out := map[string]map[string]*refCell{}
	for i := 0; ; i++ {
		if i > 100000 {
			t.Fatal("the cursor never ends")
		}
		res, err := Page(context.Background(), dir, q)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range res.Rows {
			m := domain.MinuteOf(row.AnchorTs)
			if out[m] == nil {
				out[m] = map[string]*refCell{}
			}
			b := domain.BackendOf(row.Request)
			if out[m][b] == nil {
				out[m][b] = &refCell{}
			}
			out[m][b].add(row.Request)
		}
		if res.Next == nil {
			return out
		}
		pos := *res.Next
		q.Before, q.BeforeTs = &pos, res.NextTs
	}
}

// walkRoutes 与 walkRequests 同一个翻法，按锚的小时与路由数。只要 [since, until) 里的整小时。
func walkRoutes(t *testing.T, dir, pool string, since, until time.Time) map[string]map[string]*refCell {
	t.Helper()
	q := PageQuery{Pool: pool, Since: since, Until: until, Limit: 200, MaxLines: 1 << 40}
	out := map[string]map[string]*refCell{}
	for {
		res, err := Page(context.Background(), dir, q)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range res.Rows {
			h, route := domain.HourOf(row.AnchorTs), ""
			for _, e := range row.Request.AllLines() {
				if e.Route != "" {
					route = strings.TrimPrefix(e.Route, "default/")
				}
			}
			if out[h] == nil {
				out[h] = map[string]*refCell{}
			}
			if out[h][route] == nil {
				out[h][route] = &refCell{}
			}
			out[h][route].add(row.Request)
		}
		if res.Next == nil {
			return out
		}
		pos := *res.Next
		q.Before, q.BeforeTs = &pos, res.NextTs
	}
}

// joinFile 直接读天文件、按判定编号合起来（domain.Join），再数：不经过 Page。
func joinFile(t *testing.T, dir, pool string) map[string]map[string]*refCell {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(dir, pool, "*.jsonl"))
	var all []domain.Entry
	sort.Strings(files)
	for _, f := range files {
		if strings.HasSuffix(f, statsExt) {
			continue
		}
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			var e domain.Entry
			if err := json.Unmarshal([]byte(line), &e); err != nil {
				t.Fatal(err)
			}
			all = append(all, e)
		}
	}
	out := map[string]map[string]*refCell{}
	for _, req := range domain.Join(all) {
		var anchor string
		if req.Gateway != nil {
			anchor = req.Gateway.Ts
		} else {
			ds := req.DecisionLines()
			anchor = ds[len(ds)-1].Ts
		}
		at, _ := time.Parse(time.RFC3339Nano, anchor)
		m := domain.MinuteOf(at)
		if out[m] == nil {
			out[m] = map[string]*refCell{}
		}
		b := domain.BackendOf(req)
		if out[m][b] == nil {
			out[m][b] = &refCell{}
		}
		out[m][b].add(req)
	}
	return out
}

func aggEqual(a, b domain.Agg) bool {
	norm := func(x domain.Agg) domain.Agg {
		if len(x.Reasons) == 0 {
			x.Reasons = nil
		}
		if x.Forwarded() == 0 {
			x.Hist = nil
		}
		return x
	}
	return reflect.DeepEqual(norm(a), norm(b))
}

func matches(a domain.Agg, r refCell) bool {
	return a.N == r.n && a.Classes == r.classes && a.Gateway5xx == r.e5 && a.Forwarded() == r.fwd
}

// compare：已落盘的分钟（只要边界 edge 之前的）与参照一致；参照里有请求的分钟都在，计数文件里没有请求的分钟是「在听」的记录。
func compare(t *testing.T, name string, cells map[string]*cell, ref map[string]map[string]*refCell, before time.Time) (minutes, requests int) {
	t.Helper()
	limit := domain.MinuteOf(before)
	for m, backs := range ref {
		if m >= limit {
			continue
		}
		c := cells[m]
		if c == nil {
			t.Errorf("%s: minute %s has %d requests in the log but no cell", name, m, len(backs))
			continue
		}
		if len(c.byBack) != len(backs) {
			t.Errorf("%s: minute %s: backends %v, want %v", name, m, keys(c.byBack), keysP(backs))
		}
		for b, want := range backs {
			got, ok := c.byBack[b]
			if !ok || !matches(got, *want) {
				t.Errorf("%s: minute %s backend %q:\n got %+v\nwant %+v", name, m, b, got, *want)
			}
			requests += int(want.n)
		}
		minutes++
	}
	for m, c := range cells {
		if m < limit && len(c.byBack) > 0 && ref[m] == nil {
			t.Errorf("%s: minute %s has a cell with requests the log does not have", name, m)
		}
	}
	return
}

func keys(m map[string]domain.Agg) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
func keysP(m map[string]*refCell) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

var base = time.Date(2026, 12, 10, 22, 0, 0, 0, time.UTC)

func TestCountsAgreeWithTheRequestReaderAndWithTheLogFile(t *testing.T) {
	r := newRig(t, base)
	r.run(3*time.Hour, 0.8) // 22:00 到 01:00，跨过一天
	r.idle(10 * time.Minute)
	if err := r.eng.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	edge := r.clock.Now().Add(-application.DefaultSettleLag).Truncate(time.Minute)
	total := 0
	for _, pool := range pools {
		cells, _ := persisted(t, r.dir, pool)
		page := walkRequests(t, r.dir, pool, base.Add(-time.Hour), edge.Add(time.Hour))
		minutes, n := compare(t, pool+" vs requests reader", cells, page, edge)
		if minutes < 100 || n < 200 {
			t.Errorf("%s: only %d minutes and %d requests compared", pool, minutes, n)
		}
		total += n
		compare(t, pool+" vs the log file joined by decision id", cells, joinFile(t, r.dir, pool), edge)
	}
	t.Logf("compared %d requests over two pools", total)
	// 小时的路由表：每条路由的数与一页页翻出来的一样，加起来就是那一小时的请求数
	for _, pool := range pools {
		_, hours := persisted(t, r.dir, pool)
		want := walkRoutes(t, r.dir, pool, base, edge.Truncate(time.Hour))
		for h, routes := range want {
			line := hours[h]
			if len(line.Routes) != len(routes) || line.RoutesOther != nil || !line.HasRoutes() {
				t.Errorf("%s %s: %d routes in the file, %d in the log", pool, h, len(line.Routes), len(routes))
			}
			for _, got := range line.Routes {
				if ref := routes[got.Route]; ref == nil || !matches(got.Agg, *ref) || got.Reasons != nil {
					t.Errorf("%s %s route %q: got %+v want %+v", pool, h, got.Route, got.Agg, ref)
				}
				if strings.HasPrefix(got.Route, "default/") || (got.Route != "" && got.Backend != "" && !strings.HasPrefix(got.Route, got.Backend)) {
					t.Errorf("%s %s: route %q of backend %q", pool, h, got.Route, got.Backend)
				}
			}
		}
		if len(want) < 3 {
			t.Errorf("%s: only %d hours of routes compared", pool, len(want))
		}
	}
	// 每个分钟都在听：三小时里没有请求的分钟也有格子，听了整整一分钟
	cells, _ := persisted(t, r.dir, "ingress")
	for m := base; m.Before(base.Add(3 * time.Hour)); m = m.Add(time.Minute) {
		c := cells[domain.MinuteOf(m)]
		if c == nil {
			t.Fatalf("minute %s has no cell although logd was listening", domain.MinuteOf(m))
		}
		if c.listened != domain.StatsMinuteMS {
			t.Fatalf("minute %s listened %d ms", domain.MinuteOf(m), c.listened)
		}
	}
	if len(r.logs) != 0 {
		t.Errorf("unexpected diagnostics: %v", r.logs)
	}
}

// 一分钟没有请求也要有「在听」的记录；logd 没在听的分钟没有格子。
func TestAMinuteWithNoRequestsIsStillWritten(t *testing.T) {
	r := newRig(t, base)
	r.run(10*time.Minute, 0) // 没有任何请求
	r.idle(8 * time.Minute)
	if err := r.eng.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	cells, _ := persisted(t, r.dir, "ingress")
	for m := base; m.Before(base.Add(10 * time.Minute)); m = m.Add(time.Minute) {
		c := cells[domain.MinuteOf(m)]
		if c == nil || len(c.byBack) != 0 {
			t.Fatalf("minute %s: %+v, want an empty cell", m.Format(time.RFC3339), c)
		}
	}
}

// 重启：已落盘的分钟不变；没落盘的分钟重启后算出来与不重启时相同；停着的那几分钟没有格子。
func TestRestartKeepsSettledMinutesRecomputesTheRestAndLeavesAGap(t *testing.T) {
	control := newRig(t, base) // 不重启的参照：同一批请求
	r := newRig(t, base)
	feed := func(rg *rig, d time.Duration) {
		rg.rng = rand.New(rand.NewSource(rg.clock.Now().Unix()))
		rg.run(d, 0.7)
	}
	// 先一起走 40 分钟
	for _, rg := range []*rig{control, r} {
		feed(rg, 40*time.Minute)
	}
	before, _ := os.ReadFile(StatsFile(r.dir, "ingress", base))
	r.crash()
	// 重启之前的 4 分钟：logd 没有在听，没有任何行；之后进程回来，又走 30 分钟。参照这 4 分钟也没有行。
	gapFrom := r.clock.Now()
	control.idle(4 * time.Minute) // 参照一直在跑：这 4 分钟它在听，只是没有请求
	r.clock.Set(gapFrom.Add(4 * time.Minute))
	r.start()
	for _, rg := range []*rig{control, r} {
		feed(rg, 30*time.Minute)
	}
	for _, rg := range []*rig{control, r} {
		rg.idle(10 * time.Minute)
		if err := rg.eng.Refresh(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	// 已落盘的部分不变
	after, _ := os.ReadFile(StatsFile(r.dir, "ingress", base))
	if !strings.HasPrefix(string(after), string(before)) {
		t.Fatal("the settled part of the stats file changed after the restart")
	}
	// 两边的计数相同；重启的那一边在停着的那 4 分钟里没有格子，别处都有，别的数一样
	for _, pool := range pools {
		a, _ := persisted(t, control.dir, pool)
		b, _ := persisted(t, r.dir, pool)
		gap := 0
		for m := base; ; m = m.Add(time.Minute) {
			if !m.Before(r.clock.Now().Add(-application.DefaultSettleLag).Truncate(time.Minute)) {
				break
			}
			key := domain.MinuteOf(m)
			inGap := !m.Before(gapFrom.Truncate(time.Minute)) && m.Before(gapFrom.Add(4*time.Minute).Truncate(time.Minute))
			if inGap {
				gap++
				if b[key] != nil {
					t.Errorf("%s: minute %s is in the gap and has a cell", pool, key)
				}
				continue
			}
			ca, cb := a[key], b[key]
			if ca == nil || cb == nil {
				t.Fatalf("%s: minute %s: control %v restarted %v", pool, key, ca != nil, cb != nil)
			}
			if !reflect.DeepEqual(keys(ca.byBack), keys(cb.byBack)) {
				t.Fatalf("%s: minute %s: backends differ", pool, key)
			}
			for back := range ca.byBack {
				if !aggEqual(ca.byBack[back], cb.byBack[back]) {
					t.Fatalf("%s: minute %s backend %q differs after the restart:\n control   %+v\n restarted %+v", pool, key, back, ca.byBack[back], cb.byBack[back])
				}
			}
		}
		if gap < 2 {
			t.Errorf("%s: the gap is %d minutes", pool, gap)
		}
	}
}

// 重启后补算没落盘的分钟：崩溃前的「在听」毫秒从存活标记里接上。
func TestListenedMinutesSurviveACrash(t *testing.T) {
	r := newRig(t, base)
	r.run(10*time.Minute+30*time.Second, 0.5)
	r.crash()
	r.start()
	r.run(2*time.Minute, 0.5)
	r.idle(10 * time.Minute)
	if err := r.eng.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	cells, _ := persisted(t, r.dir, "ingress")
	// 崩溃前 10 分钟里的每一分钟听满了，没落盘的那几分钟也是（接上了存活标记里的毫秒）
	for m := base.Add(time.Minute); m.Before(base.Add(10 * time.Minute)); m = m.Add(time.Minute) {
		if c := cells[domain.MinuteOf(m)]; c == nil || c.listened != domain.StatsMinuteMS {
			t.Fatalf("minute %s: %+v", domain.MinuteOf(m), c)
		}
	}
}

// 计数文件删了、写坏了一行：启动后重建出同样的数。
func TestAMissingOrDamagedStatsFileIsRebuiltFromTheLog(t *testing.T) {
	r := newRig(t, time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)) // 一天之内，最后几个分钟与被弄坏的文件在同一天
	r.run(2*time.Hour, 0.03)                                       // 不到一半的分钟有请求：有「在听」的记录而没有请求的分钟也要看得出来
	r.run(4*time.Minute, 0.6)                                      // 最后几个分钟一定有请求：重建漏掉最后一个分钟要看得出来
	r.idle(6*time.Minute + time.Second)
	if err := r.eng.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.crash()
	path := StatsFile(r.dir, "ingress", mustDay("2026-12-10"))
	good, _ := os.ReadFile(path)
	want, wantHours := persisted(t, r.dir, "ingress")
	check := func(name string) {
		t.Helper()
		got, gotHours := persisted(t, r.dir, "ingress")
		for m, c := range want {
			if len(c.byBack) == 0 {
				continue
			}
			g := got[m]
			if g == nil {
				t.Fatalf("%s: minute %s is missing after the rebuild", name, m)
			}
			if !reflect.DeepEqual(keys(c.byBack), keys(g.byBack)) {
				t.Fatalf("%s: minute %s backends differ", name, m)
			}
			for b := range c.byBack {
				if !aggEqual(c.byBack[b], g.byBack[b]) {
					t.Fatalf("%s: minute %s backend %q differs", name, m, b)
				}
			}
		}
		for m, g := range got {
			if len(g.byBack) > 0 && (want[m] == nil || len(want[m].byBack) == 0) {
				t.Fatalf("%s: minute %s appeared out of nowhere", name, m)
			}
		}
		for h, l := range wantHours {
			if !reflect.DeepEqual(l.Callers, gotHours[h].Callers) || !reflect.DeepEqual(l.Other, gotHours[h].Other) || !reflect.DeepEqual(l.Routes, gotHours[h].Routes) {
				t.Fatalf("%s: hour %s differs after the rebuild", name, h)
			}
		}
		sd, _ := ReadStats(r.dir, "ingress", "2026-12-10")
		if sd.Damaged {
			t.Fatalf("%s: still damaged: %s", name, sd.Why)
		}
	}
	// 1. 文件没了：沿着日志重建。「在听」的记录丢了，没有请求的分钟没有格子，有请求的分钟听了多久不知道（-1）。
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	r.start()
	check("deleted")
	sd, _ := ReadStats(r.dir, "ingress", "2026-12-10")
	unknown := 0
	for _, l := range sd.Lines {
		if l.Kind != domain.StatsMinute {
			continue
		}
		// 最近那十几分钟的「在听」毫秒还在存活标记里，接得上；更早的丢了
		if l.Listened == -1 {
			unknown++
		} else if l.At < domain.MinuteOf(r.clock.Now().Add(-30*time.Minute)) {
			t.Fatalf("a rebuilt minute %s says listened=%d, want -1 (not known)", l.At, l.Listened)
		}
	}
	if unknown < 30 {
		t.Fatalf("only %d rebuilt minutes say the listening is not known", unknown)
	}
	r.crash()
	// 2. 写坏一行（中间一行被改成不是 JSON）：整天重建，读得懂的行里没有请求的「在听」记录保留下来。
	if err := os.WriteFile(path, good, 0o640); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(string(good), "\n"), "\n")
	lines[len(lines)/2] = `{"n":` + "garbage"
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	r.start()
	check("garbled line")
	if !hasLog(r.logs, "damaged") {
		t.Errorf("no diagnostic about the damaged file: %v", r.logs)
	}
	sd, _ = ReadStats(r.dir, "ingress", "2026-12-10")
	silentKept := 0
	for _, l := range sd.Lines {
		if l.Kind == domain.StatsMinute && len(l.Backends) == 0 && l.Listened == domain.StatsMinuteMS {
			silentKept++
		}
	}
	if silentKept == 0 {
		t.Error("the listening records of silent minutes were not kept in the rebuild")
	}
	r.crash()
	// 3. 少了一行（序号接不上）、末尾写了一半：同样重建
	lines = strings.Split(strings.TrimRight(string(good), "\n"), "\n")
	cut := append(append([]string{}, lines[:5]...), lines[6:]...)
	if err := os.WriteFile(path, []byte(strings.Join(cut, "\n")+"\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	r.start()
	check("a line missing")
	r.crash()
	if err := os.WriteFile(path, []byte(string(good)+`{"n":9999,"k":"m","t":"2026-12-10T23`), 0o640); err != nil {
		t.Fatal(err)
	}
	r.start()
	check("a torn last line")
	r.crash()
	// 4. 不会按路由数的版本写的文件（小时格子有调用方表、没有路由表）：起来时重建一次，再起来就不重建了
	lines = strings.Split(strings.TrimRight(string(good), "\n"), "\n")
	stripped := 0
	for i, raw := range lines {
		var l domain.StatsLine
		if err := json.Unmarshal([]byte(raw), &l); err != nil {
			t.Fatal(err)
		}
		if l.Kind == domain.StatsHour {
			l.Routes, l.RoutesOther, l.RoutesMerged = nil, nil, 0
			stripped++
		}
		b, _ := json.Marshal(l)
		lines[i] = string(b)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o640); err != nil || stripped == 0 {
		t.Fatal(err, stripped)
	}
	r.logs = nil
	r.start()
	check("written before routes were counted")
	if !hasLog(r.logs, "per route") {
		t.Errorf("no diagnostic about the old file: %v", r.logs)
	}
	r.crash()
	r.logs = nil
	r.start()
	if len(r.logs) != 0 {
		t.Errorf("rebuilt again although nothing was missing: %v", r.logs)
	}
}

func hasLog(logs []string, sub string) bool {
	for _, l := range logs {
		if strings.Contains(l, sub) {
			return true
		}
	}
	return false
}

// 计数文件与天文件一起到期，一起算进目录的大小上限。
func TestStatsFilesExpireAndCountAgainstTheCap(t *testing.T) {
	r := newRig(t, base)
	r.retention = 2
	r.crash()
	r.clock.Set(time.Date(2026, 12, 10, 23, 30, 0, 0, time.UTC))
	r.start()
	r.run(90*time.Minute, 0.3) // 12-10 的 23:30 到 12-11 的 01:00
	r.idle(10 * time.Minute)
	_ = r.eng.Refresh(context.Background())
	for _, d := range []string{"2026-12-10", "2026-12-11"} {
		if _, err := os.Stat(StatsFile(r.dir, "ingress", mustDay(d))); err != nil {
			t.Fatalf("%s: %v", d, err)
		}
	}
	// 过了保留期：三天之后，12-10 的天文件与计数文件一起走
	r.clock.Set(time.Date(2026, 12, 13, 1, 0, 0, 0, time.UTC))
	if _, err := r.store.Sweep(r.clock.Now()); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{DayFile(r.dir, "ingress", mustDay("2026-12-10")), StatsFile(r.dir, "ingress", mustDay("2026-12-10"))} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s survived the retention", p)
		}
	}
	for _, p := range []string{DayFile(r.dir, "ingress", mustDay("2026-12-11")), StatsFile(r.dir, "ingress", mustDay("2026-12-11"))} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s should still be there: %v", p, err)
		}
	}
	// 大小上限：计数文件算进总量。总量等于磁盘上天文件、计数文件与 _logd 里文件的字节数之和
	var disk int64
	_ = filepath.Walk(r.dir, func(path string, info os.FileInfo, err error) error {
		if err == nil && info.Mode().IsRegular() && !strings.HasPrefix(info.Name(), ".") {
			disk += info.Size()
		}
		return nil
	})
	if got := r.store.Total(); got != disk {
		t.Errorf("the store counts %d bytes, the disk has %d", got, disk)
	}
	if r.store.StatsBytes() == 0 {
		t.Error("stats files are not counted")
	}
}

func TestTheSizeCapEvictsStatsFilesWithTheirDay(t *testing.T) {
	r := newRig(t, time.Date(2026, 12, 10, 23, 30, 0, 0, time.UTC))
	r.run(90*time.Minute, 0.3) // 12-10 的 23:30 到 12-11 的 01:00
	r.idle(10 * time.Minute)
	_ = r.eng.Refresh(context.Background())
	r.crash()
	total := r.store.Total()
	oldLog, oldStats := DayFile(r.dir, "ingress", mustDay("2026-12-10")), StatsFile(r.dir, "ingress", mustDay("2026-12-10"))
	otherLog := DayFile(r.dir, "wanbexpress", mustDay("2026-12-10"))
	info, err := os.Stat(oldLog)
	if err != nil {
		t.Fatal(err)
	}
	// 上限比现有的小一点：先走最旧一天的天文件，不够就接着走它的计数文件，再往后才轮到别的池同一天的；今天的不动
	r.maxBytes = total - info.Size() - 50
	r.start()
	if _, err := r.store.Sweep(r.clock.Now()); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{oldLog, oldStats} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s survived the size cap", filepath.Base(p))
		}
	}
	if _, err := os.Stat(otherLog); err != nil {
		t.Errorf("the other pool's log of the same day went too early: %v", err)
	}
	if r.store.Total() > r.maxBytes {
		t.Errorf("total %d is over the cap %d", r.store.Total(), r.maxBytes)
	}
}

func mustDay(s string) time.Time {
	d, err := time.Parse("2006-01-02", s)
	if err != nil {
		panic(err)
	}
	return d
}

// 调用方超过上限：留下前 N 个，其余并进「其它」，并了几个记下；总数不变。
func TestCallersOverTheCapGoIntoOther(t *testing.T) {
	r := newRig(t, base)
	r.maxCallers = 5
	r.crash()
	r.start()
	// 12 个调用方，第 i 个调用 i+1 次；其中一个全被拦下
	for i := 0; i < 12; i++ {
		for n := 0; n <= i; n++ {
			id := r.id()
			subj := fmt.Sprintf("c%02d", i)
			if i == 3 {
				r.put(limLine(id, "DENY", "RATE_LIMITED", subj, "orders", 429))
				r.put(gwLine("ingress", id, 429, subj, 1, false))
			} else {
				r.put(limLine(id, "ALLOW", "WITHIN_LIMITS", subj, "orders", 200))
				r.put(gwLine("ingress", id, 200, subj, 4, false))
			}
			r.clock.Set(r.clock.Now().Add(time.Millisecond))
		}
	}
	r.clock.Set(base.Add(2 * time.Hour))
	_ = r.eng.Heartbeat()
	if err := r.eng.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, hours := persisted(t, r.dir, "ingress")
	h := hours["2026-12-10T22"]
	if len(h.Callers) != 5 || h.Other == nil || h.Merged != 7 {
		t.Fatalf("callers %d other %+v merged %d", len(h.Callers), h.Other, h.Merged)
	}
	// 前 5 个是 c11、c10、c09、c08、c07
	for i, want := range []string{"c11", "c10", "c09", "c08", "c07"} {
		if h.Callers[i].ID != want || h.Callers[i].N != int64(12-i) {
			t.Errorf("caller %d: %+v, want %s with %d", i, h.Callers[i], want, 12-i)
		}
	}
	// 其它：c00 到 c06 共 1+2+…+7 = 28 条，其中 c03 的 4 条被拦下
	if h.Other.N != 28 || h.Other.Denied != 4 {
		t.Errorf("other %+v, want 28 requests and 4 denied", *h.Other)
	}
	var sum int64
	for _, c := range h.Callers {
		sum += c.N
	}
	if sum+h.Other.N != 78 {
		t.Errorf("callers add up to %d, want 78", sum+h.Other.N)
	}
}

// 心跳断了很久（进程被挂起、整机休眠）：中间那段不算「在听」，不会把一段没人收 UDP 的时间记成有数据。
func TestAStalledProcessIsNotCountedAsListening(t *testing.T) {
	r := newRig(t, base)
	r.run(5*time.Minute, 0.2)
	r.clock.Set(r.clock.Now().Add(20 * time.Minute)) // 挂起了 20 分钟，没有心跳
	r.run(3*time.Minute, 0.2)
	r.idle(8 * time.Minute)
	cells, _ := persisted(t, r.dir, "ingress")
	if cells[domain.MinuteOf(base.Add(2*time.Minute))] == nil {
		t.Fatal("a minute before the stall has no cell")
	}
	for m := base.Add(6 * time.Minute); m.Before(base.Add(24 * time.Minute)); m = m.Add(time.Minute) {
		if c := cells[domain.MinuteOf(m)]; c != nil {
			t.Fatalf("minute %s was inside the stall and has a cell: %+v", domain.MinuteOf(m), c)
		}
	}
	if cells[domain.MinuteOf(base.Add(27*time.Minute))] == nil {
		t.Fatal("a minute after the stall has no cell")
	}
}
