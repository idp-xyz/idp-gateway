package application

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"sort"
	"sync"
	"time"

	"go.idp.xyz/idp-gateway/internal/gatewaylogs/domain"
	"go.idp.xyz/idp-gateway/internal/gatewaylogs/ports"
)

// 流量计数（ADR-0032 工作包 3）。计数是天文件的派生物，不是另一份事实：
//
//   - 一条请求是什么、属于哪一类、有没有转给后端、耗时，由读日志的那一份代码定（ports.StatsFiles.Each，就是 GET /v1/requests
//     用的拼请求的代码）和 domain/classify.go；这里只数。总览上的数、请求页类别按钮上的条数、请求列表里一条条数出来的，因此是同一个数。
//   - 一个分钟格子在这一分钟的请求「定下来」之后才落盘：一条请求要等它的判定行和网关行凑齐（窗口 5 分钟），再加 1 分钟的余量，
//     所以一分钟结束 SettleLag（6 分钟）之后才定下。更近的分钟不落盘，每隔一阵算一份「截至现在」的放进 pending.json，读的一方
//     把它们标成还会变。
//   - 算的办法只有一个：从日志文件里扫一个时间范围。实时的落盘、未定下来的、重启之后补算的、计数文件缺了坏了之后的重建，走的是同一个函数，
//     所以「重启前没落盘的分钟重启后算出来与不重启时相同」不靠两套代码碰巧一致。
//   - 「这一分钟我在听」：每隔几秒记一次心跳，把心跳之间的时间记到所在的分钟上（listened，毫秒）。一个分钟格子在 logd 在听的分钟里
//     总会落盘，哪怕一条请求也没有；logd 没在听的分钟没有格子，读的一方把它当作「没有数据」，而不是 0。

// 默认值。
const (
	// DefaultSettleLag 是一分钟结束之后多久才算定下来：拼请求的窗口（decisionBefore，5 分钟）加 1 分钟余量。
	DefaultSettleLag = 6 * time.Minute
	// DefaultMaxCallers 是一小时里每个池留多少个调用方，其余并进「其它」。量到的文件大小见 ADR-0032「做出来了」工作包 3。
	DefaultMaxCallers = 200
	// DefaultMaxRoutes 是一小时里每个池留多少条路由，其余并进「其它」。路由来自配置，不是调用方写得出来的，所以比调用方宽：
	// 这个上限只防一份写坏了的配置把计数文件撑大。
	DefaultMaxRoutes = 2000
	// AliveStaleAfter 是读存活标记的一方（控制台）几分钟没更新就算 logd 没在跑的建议值，写在这里是为了契约里有个出处。
	AliveStaleAfter = 2 * time.Minute
	// FullMinuteMS 是一整分钟。
	FullMinuteMS = int64(60_000)
)

// TrafficConfig 是计数引擎的参数。
type TrafficConfig struct {
	Pools []string
	Files ports.StatsFiles
	Now   func() time.Time
	// LastLines 给出每个池最后一行是什么时候收到的（Ingest.LastLines）。可以是 nil。
	LastLines func() map[string]time.Time
	// SettleLag、MaxCallers、MaxRoutes 不给就是默认值。
	SettleLag  time.Duration
	MaxCallers int
	MaxRoutes  int
	// MaxHeartbeatGap：两次心跳隔得比这还久，中间那段不算「在听」（进程被挂起、整机休眠过：UDP 在那段时间里没有人收）。
	// 不给就是 30 秒（Run 里按心跳间隔放大）。
	MaxHeartbeatGap time.Duration
	// Log 写一行诊断（标准错误）。可以是 nil。
	Log func(format string, a ...any)
}

// Traffic 是流量计数引擎。
type Traffic struct {
	cfg TrafficConfig

	mu       sync.Mutex
	started  time.Time
	lastTick time.Time
	listened map[string]int64     // 分钟 -> 在听的毫秒；落盘之后的分钟被清掉
	lastInit map[string]time.Time // 起来时从日志尾读到的每个池最后一行
	// persisted 是每个池落盘到哪里（这个时刻之前的分钟都定下来了、写进了计数文件）；零值是还没对过账。
	persisted map[string]time.Time
	seq       map[string]int64 // "池/日期" -> 计数文件里最后一个序号
	lastErr   string
}

// NewTraffic 构造一个。
func NewTraffic(cfg TrafficConfig) (*Traffic, error) {
	if cfg.Files == nil || cfg.Now == nil || len(cfg.Pools) == 0 {
		return nil, errors.New("gatewaylogs: stats need files, a clock and at least one pool")
	}
	if cfg.SettleLag <= 0 {
		cfg.SettleLag = DefaultSettleLag
	}
	if cfg.MaxCallers <= 0 {
		cfg.MaxCallers = DefaultMaxCallers
	}
	if cfg.MaxRoutes <= 0 {
		cfg.MaxRoutes = DefaultMaxRoutes
	}
	if cfg.MaxHeartbeatGap <= 0 {
		cfg.MaxHeartbeatGap = 30 * time.Second
	}
	now := cfg.Now()
	return &Traffic{cfg: cfg, started: now, lastTick: now, listened: map[string]int64{}, lastInit: map[string]time.Time{},
		persisted: map[string]time.Time{}, seq: map[string]int64{}}, nil
}

func (s *Traffic) logf(format string, a ...any) {
	if s.cfg.Log != nil {
		s.cfg.Log(format, a...)
	}
}

func floorMinute(t time.Time) time.Time { return t.UTC().Truncate(time.Minute) }
func floorHour(t time.Time) time.Time   { return t.UTC().Truncate(time.Hour) }
func floorDay(t time.Time) time.Time    { return t.UTC().Truncate(24 * time.Hour) }

// ---- 存活与「在听」 ----

// Load 读上一个进程留下的存活标记：还没落盘的那几分钟「在听」了多久，接着往上加。起来时调一次，在第一次心跳之前。
func (s *Traffic) Load() {
	var prev domain.Alive
	if err := s.cfg.Files.ReadAux(aliveName, &prev); err == nil && prev.V == domain.StatsVersion {
		s.mu.Lock()
		for m, ms := range prev.Listened {
			if _, err := time.Parse(domain.MinuteLayout, m); err == nil && ms > 0 && ms <= domain.StatsMinuteMS {
				s.listened[m] = ms
			}
		}
		s.mu.Unlock()
	}
	for _, p := range s.cfg.Pools {
		if t, ok := s.cfg.Files.LastLine(p); ok {
			s.mu.Lock()
			s.lastInit[p] = t
			s.mu.Unlock()
		}
	}
}

const (
	aliveName   = "alive.json"
	pendingName = "pending.json"
)

// markListened 把 [from, to) 记成在听，按分钟拆开。
func (s *Traffic) markListened(from, to time.Time) {
	for from.Before(to) {
		end := floorMinute(from).Add(time.Minute)
		if end.After(to) {
			end = to
		}
		m := domain.MinuteOf(from)
		s.listened[m] += end.Sub(from).Milliseconds()
		if s.listened[m] > domain.StatsMinuteMS {
			s.listened[m] = domain.StatsMinuteMS
		}
		from = end
	}
}

// Heartbeat 记一次心跳：从上一次心跳到现在算「在听」，写存活标记。进程退出时再调一次，记到退出的那一刻。
func (s *Traffic) Heartbeat() error {
	now := s.cfg.Now()
	s.mu.Lock()
	if now.After(s.lastTick) {
		if now.Sub(s.lastTick) <= s.cfg.MaxHeartbeatGap {
			s.markListened(s.lastTick, now)
		}
		s.lastTick = now
	}
	alive := domain.Alive{V: domain.StatsVersion, At: now.UTC().Format(time.RFC3339Nano), Started: s.started.UTC().Format(time.RFC3339Nano),
		PID: os.Getpid(), LastLine: map[string]string{}, Listened: map[string]int64{}}
	// 还没落盘的分钟：最早没落盘的那个池之前的都不再要了。
	floor := ""
	for _, p := range s.cfg.Pools {
		t := s.persisted[p]
		if f := domain.MinuteOf(t); floor == "" || f < floor {
			floor = f
		}
	}
	for m, ms := range s.listened {
		if floor == "" || m >= floor {
			alive.Listened[m] = ms
		}
	}
	last := make(map[string]time.Time, len(s.lastInit))
	for p, t := range s.lastInit {
		last[p] = t
	}
	s.mu.Unlock()
	if s.cfg.LastLines != nil {
		for p, t := range s.cfg.LastLines() {
			if t.After(last[p]) {
				last[p] = t
			}
		}
	}
	for p, t := range last {
		alive.LastLine[p] = t.UTC().Format(time.RFC3339Nano)
	}
	return s.cfg.Files.WriteAux(aliveName, alive)
}

// ---- 算 ----

// minuteAcc 是一个分钟里各后端的计数。
type minuteAcc map[string]*domain.BackendAgg

// hourAcc 是一个小时里各调用方、各路由的计数。
type hourAcc struct {
	callers map[string]*domain.CallerAgg
	routes  map[string]*domain.RouteAgg
}

// computed 是一次扫描的结果。
type computed struct {
	minutes map[time.Time]minuteAcc
	hours   map[time.Time]*hourAcc
}

// compute 扫 [scanFrom, to)：锚落在 [from, to) 的请求数进分钟格子；锚所在的小时在 hours 里的数进调用方表与路由表。
// 所有的计数都在这一个函数里，实时、补算和重建都用它。
func (s *Traffic) compute(ctx context.Context, pool string, scanFrom, from, to time.Time, hours map[time.Time]bool) (computed, error) {
	out := computed{minutes: map[time.Time]minuteAcc{}, hours: map[time.Time]*hourAcc{}}
	if !scanFrom.Before(to) {
		return out, nil
	}
	for h := range hours {
		out.hours[h] = &hourAcc{callers: map[string]*domain.CallerAgg{}, routes: map[string]*domain.RouteAgg{}}
	}
	err := s.cfg.Files.Each(ctx, pool, scanFrom, to, func(anchor time.Time, r domain.Request) {
		if !anchor.Before(from) {
			m := floorMinute(anchor)
			acc := out.minutes[m]
			if acc == nil {
				acc = minuteAcc{}
				out.minutes[m] = acc
			}
			b := domain.BackendOf(r)
			agg := acc[b]
			if agg == nil {
				agg = &domain.BackendAgg{Backend: b, NoBackend: b == ""}
				acc[b] = agg
			}
			agg.Add(r)
		}
		if h := out.hours[floorHour(anchor)]; h != nil {
			domain.AddCaller(h.callers, r)
			domain.AddRoute(h.routes, r)
		}
	})
	return out, err
}

// minuteLine 把一个分钟的计数做成一行。没有请求且没有「在听」记录的分钟没有行（返回 false）：那是没有数据，不是 0。
func (s *Traffic) minuteLine(m time.Time, acc minuteAcc, listened int64) (domain.StatsLine, bool) {
	if listened <= 0 && len(acc) == 0 {
		return domain.StatsLine{}, false
	}
	if listened <= 0 {
		listened = -1 // 有请求，但没有「在听」的记录（从日志重建）：不知道
	}
	line := domain.StatsLine{Kind: domain.StatsMinute, At: domain.MinuteOf(m), Listened: listened}
	for _, b := range acc {
		line.Backends = append(line.Backends, *b)
	}
	domain.SortBackends(line.Backends)
	return line, true
}

func (s *Traffic) hourLine(h time.Time, acc *hourAcc) (domain.StatsLine, bool) {
	if acc == nil || len(acc.callers) == 0 {
		return domain.StatsLine{}, false
	}
	line := domain.StatsLine{Kind: domain.StatsHour, At: domain.HourOf(h)}
	line.Callers, line.Other, line.Merged = domain.CapCallers(acc.callers, s.cfg.MaxCallers)
	line.Routes, line.RoutesOther, line.RoutesMerged = domain.CapRoutes(acc.routes, s.cfg.MaxRoutes)
	return line, true
}

func (s *Traffic) listenedOf(m time.Time) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listened[domain.MinuteOf(m)]
}

// hoursEnding 是 (from, to] 里结束的整小时的开始时刻。
func hoursEnding(from, to time.Time) []time.Time {
	var out []time.Time
	for h := floorHour(from); !h.After(to); h = h.Add(time.Hour) {
		if end := h.Add(time.Hour); end.After(from) && !end.After(to) {
			out = append(out, h)
		}
	}
	return out
}

// persist 把 [from, to) 的分钟与在这段里结束的小时落盘。按天拆开（一个文件一天）。成功才返回 nil。
func (s *Traffic) persist(ctx context.Context, pool string, from, to time.Time) error {
	for from.Before(to) {
		end := floorDay(from).Add(24 * time.Hour)
		if end.After(to) {
			end = to
		}
		if err := s.persistWithinDay(ctx, pool, from, end); err != nil {
			return err
		}
		from = end
	}
	return nil
}

func (s *Traffic) persistWithinDay(ctx context.Context, pool string, from, to time.Time) error {
	hours := map[time.Time]bool{}
	scanFrom := from
	for _, h := range hoursEnding(from, to) {
		hours[h] = true
		if h.Before(scanFrom) {
			scanFrom = h
		}
	}
	c, err := s.compute(ctx, pool, scanFrom, from, to, hours)
	if err != nil {
		return err
	}
	var lines []domain.StatsLine
	// 小时在前，分钟在后：中途断了，丢的是分钟，下次补算时分钟的下一个起点还在原处，小时随之重算（后写的算数）。
	var hs []time.Time
	for h := range hours {
		hs = append(hs, h)
	}
	sort.Slice(hs, func(i, j int) bool { return hs[i].Before(hs[j]) })
	for _, h := range hs {
		if l, ok := s.hourLine(h, c.hours[h]); ok {
			lines = append(lines, l)
		}
	}
	for m := floorMinute(from); m.Before(to); m = m.Add(time.Minute) {
		if l, ok := s.minuteLine(m, c.minutes[m], s.listenedOf(m)); ok {
			lines = append(lines, l)
		}
	}
	// 小时的行属于小时开始的那一天（可能是前一天：0 点的那个小时结束时，前一天的 23 点）。
	byDay := map[string][]domain.StatsLine{}
	var days []string
	for _, l := range lines {
		day := l.At[:10]
		if _, ok := byDay[day]; !ok {
			days = append(days, day)
		}
		byDay[day] = append(byDay[day], l)
	}
	sort.Strings(days)
	for _, day := range days {
		if err := s.appendDay(pool, day, byDay[day]); err != nil {
			return err
		}
	}
	return nil
}

// appendDay 给 lines 排上序号，追加到某池某天的计数文件。序号接着文件里最后一个。
func (s *Traffic) appendDay(pool, day string, lines []domain.StatsLine) error {
	k := pool + "/" + day
	s.mu.Lock()
	last, known := s.seq[k]
	s.mu.Unlock()
	if !known {
		sd, err := s.cfg.Files.ReadStats(pool, day)
		if err != nil {
			return err
		}
		last = sd.LastSeq
	}
	for i := range lines {
		last++
		lines[i].Seq = last
	}
	if err := s.cfg.Files.AppendStats(pool, day, lines); err != nil {
		return err
	}
	s.mu.Lock()
	s.seq[k] = last
	s.mu.Unlock()
	return nil
}

// edge 是此刻定下来的分钟的终点：这个时刻之前（含）结束的分钟都定下来了。
func (s *Traffic) edge(now time.Time) time.Time { return floorMinute(now.Add(-s.cfg.SettleLag)) }

// Refresh 做一轮：把新定下来的分钟落盘，再把还没定下来的算一份放进 pending.json。隔几十秒调一次。Reconcile 要先做完。
func (s *Traffic) Refresh(ctx context.Context) error {
	now := s.cfg.Now()
	edge := s.edge(now)
	var firstErr error
	note := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	for _, p := range s.cfg.Pools {
		s.mu.Lock()
		from := s.persisted[p]
		s.mu.Unlock()
		if from.IsZero() || !from.Before(edge) {
			continue
		}
		if err := s.persist(ctx, p, from, edge); err != nil {
			note(fmt.Errorf("%s: persisting %s to %s: %w", p, from.Format(time.RFC3339), edge.Format(time.RFC3339), err))
			continue
		}
		s.mu.Lock()
		s.persisted[p] = edge
		for m := range s.listened {
			if m < domain.MinuteOf(edge.Add(-time.Hour)) {
				delete(s.listened, m)
			}
		}
		s.mu.Unlock()
	}
	note(s.writePending(ctx, now, edge))
	return firstErr
}

// writePending 算还没定下来的分钟（edge 到现在）和还没结束的小时，写进 pending.json。
func (s *Traffic) writePending(ctx context.Context, now, edge time.Time) error {
	end := floorMinute(now).Add(time.Minute)
	pending := domain.Pending{V: domain.StatsVersion, ComputedAt: now.UTC().Format(time.RFC3339Nano), SettledUntil: edge.UTC().Format(time.RFC3339), Pools: map[string]domain.PendingPool{}}
	hours := map[time.Time]bool{}
	for h := floorHour(edge); h.Before(end); h = h.Add(time.Hour) {
		hours[h] = true
	}
	var firstErr error
	for _, p := range s.cfg.Pools {
		s.mu.Lock()
		from := s.persisted[p]
		s.mu.Unlock()
		if from.IsZero() { // 还没对完账：先不报，读的一方看到的是没有数据
			continue
		}
		c, err := s.compute(ctx, p, floorHour(edge), from, end, hours)
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("%s: pending: %w", p, err)
			}
			continue
		}
		var pp domain.PendingPool
		for m := floorMinute(from); m.Before(end); m = m.Add(time.Minute) {
			if l, ok := s.minuteLine(m, c.minutes[m], s.listenedOf(m)); ok {
				pp.Minutes = append(pp.Minutes, l)
			}
		}
		var hs []time.Time
		for h := range hours {
			hs = append(hs, h)
		}
		sort.Slice(hs, func(i, j int) bool { return hs[i].Before(hs[j]) })
		for _, h := range hs {
			if l, ok := s.hourLine(h, c.hours[h]); ok {
				pp.Hours = append(pp.Hours, l)
			}
		}
		pending.Pools[p] = pp
	}
	if err := s.cfg.Files.WriteAux(pendingName, pending); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

// ---- 起来时对账与重建 ----

// Reconcile 起来时做一次（在后台，不挡收日志）：每个池、每个有天文件的日子——
//
//   - 计数文件不在，或有读不懂的行、序号接不上，或有小时格子没有按路由数（旧版本写的）：整天从日志重建（rebuildDay）；
//   - 否则，从文件里最后一个分钟之后补算到 SettleLag 之前（重启前没落盘的那几分钟）。
//
// 补算不到的、或者出了错的，persisted 停在那里，Refresh 接着试。
func (s *Traffic) Reconcile(ctx context.Context) error {
	now := s.cfg.Now()
	edge := s.edge(now)
	var firstErr error
	for _, p := range s.cfg.Pools {
		through := edge
		days, err := s.cfg.Files.LogDays(p)
		if err != nil {
			firstErr = err
			continue
		}
		for _, day := range days {
			if err := ctx.Err(); err != nil {
				return err
			}
			dayStart, _ := time.Parse("2006-01-02", day)
			if !dayStart.Before(edge) {
				continue
			}
			if err := s.reconcileDay(ctx, p, day, dayStart, edge); err != nil {
				s.logf("stats: %s %s: %v", p, day, err)
				if firstErr == nil {
					firstErr = err
				}
				if dayStart.Before(through) {
					through = dayStart
				}
			}
		}
		s.mu.Lock()
		s.persisted[p] = through
		s.mu.Unlock()
	}
	return firstErr
}

func (s *Traffic) reconcileDay(ctx context.Context, pool, day string, dayStart, edge time.Time) error {
	sd, err := s.cfg.Files.ReadStats(pool, day)
	if err != nil {
		return err
	}
	old := slices.ContainsFunc(sd.Lines, func(l domain.StatsLine) bool { return !l.HasRoutes() })
	if !sd.Exists || sd.Damaged || old {
		if old && !sd.Damaged {
			s.logf("stats: %s %s: written before requests were counted per route; rebuilding the day from the log", pool, day)
		} else if sd.Damaged {
			s.logf("stats: %s %s: the stats file is damaged (%s); rebuilding the day from the log", pool, day, sd.Why)
		} else {
			s.logf("stats: %s %s: no stats file; building it from the log", pool, day)
		}
		return s.rebuildDay(ctx, pool, day, dayStart, edge, sd)
	}
	s.mu.Lock()
	s.seq[pool+"/"+day] = sd.LastSeq
	s.mu.Unlock()
	from := dayStart
	for _, l := range sd.Lines {
		if l.Kind != domain.StatsMinute {
			continue
		}
		if t, err := time.Parse(domain.MinuteLayout, l.At); err == nil && t.Add(time.Minute).After(from) {
			from = t.Add(time.Minute)
		}
	}
	to := dayStart.Add(24 * time.Hour)
	if to.After(edge) {
		to = edge
	}
	if !from.Before(to) {
		return nil
	}
	// 这一天最后一行早于 from：范围里没有行，不用读整个文件。
	if last, ok := s.cfg.Files.LastLineOfDay(pool, day); ok && last.Before(from) {
		return nil
	}
	return s.persist(ctx, pool, from, to)
}

// rebuildDay 从日志重建某池某天的计数文件：一遍扫完，分钟与小时一起出。旧文件里读得懂的行里，没有请求的分钟
// （「在听」的记录，日志里没有）和有请求的分钟的「在听」毫秒保留下来；新的分钟没有记录时「在听」是 -1（不知道）。
func (s *Traffic) rebuildDay(ctx context.Context, pool, day string, dayStart, edge time.Time, old domain.StatsDay) error {
	to := dayStart.Add(24 * time.Hour)
	if to.After(edge) {
		to = edge
	}
	hours := map[time.Time]bool{}
	for _, h := range hoursEnding(dayStart.Add(-time.Nanosecond), to) {
		if !h.Before(dayStart) {
			hours[h] = true
		}
	}
	// 前一天的 23 点小时在 0 点结束时才出，不属于这个文件的行里。
	c, err := s.compute(ctx, pool, dayStart, dayStart, to, hours)
	if err != nil {
		return err
	}
	oldMinutes := map[string]domain.StatsLine{}
	oldHours := map[string]domain.StatsLine{}
	for _, l := range old.Lines {
		if l.Kind == domain.StatsMinute {
			oldMinutes[l.At] = l
		} else {
			oldHours[l.At] = l
		}
	}
	var lines []domain.StatsLine
	var hs []time.Time
	for h := range hours {
		hs = append(hs, h)
	}
	sort.Slice(hs, func(i, j int) bool { return hs[i].Before(hs[j]) })
	for _, h := range hs {
		if l, ok := s.hourLine(h, c.hours[h]); ok {
			lines = append(lines, l)
		}
	}
	for m := dayStart; m.Before(to); m = m.Add(time.Minute) {
		listened := s.listenedOf(m)
		if o, ok := oldMinutes[domain.MinuteOf(m)]; ok && o.Listened != 0 {
			listened = o.Listened
		}
		if l, ok := s.minuteLine(m, c.minutes[m], listened); ok {
			lines = append(lines, l)
		}
	}
	for i := range lines {
		lines[i].Seq = int64(i + 1)
	}
	if len(lines) == 0 && !old.Exists {
		return nil
	}
	if err := s.cfg.Files.ReplaceStats(pool, day, lines); err != nil {
		return err
	}
	s.mu.Lock()
	s.seq[pool+"/"+day] = int64(len(lines))
	s.mu.Unlock()
	return nil
}

// ---- 跑 ----

// Run 起心跳和计数：先读上一个进程的存活标记、写第一次心跳，再在后台对账、之后每隔 statsEvery 做一轮。ctx 结束时记最后一次心跳。
// 心跳不等对账：存活标记一开始就在，对账多久都不挡它也不挡收日志。
func (s *Traffic) Run(ctx context.Context, aliveEvery, statsEvery time.Duration) {
	if gap := 3 * aliveEvery; gap > s.cfg.MaxHeartbeatGap {
		s.cfg.MaxHeartbeatGap = gap
	}
	s.Load()
	if err := s.Heartbeat(); err != nil {
		s.logf("stats: alive marker: %v", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := s.Reconcile(ctx); err != nil && ctx.Err() == nil {
			s.logf("stats: reconcile: %v", err)
		}
		tick := time.NewTicker(statsEvery)
		defer tick.Stop()
		for {
			if ctx.Err() == nil {
				if err := s.Refresh(ctx); err != nil && ctx.Err() == nil {
					s.noteErr(err)
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	tick := time.NewTicker(aliveEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			_ = s.Heartbeat()
			<-done
			return
		case <-tick.C:
			if err := s.Heartbeat(); err != nil {
				s.noteErr(fmt.Errorf("alive marker: %w", err))
			}
		}
	}
}

// noteErr 写一行诊断；同一个错误不连着写。
func (s *Traffic) noteErr(err error) {
	msg := err.Error()
	s.mu.Lock()
	same := s.lastErr == msg
	s.lastErr = msg
	s.mu.Unlock()
	if !same {
		s.logf("stats: %v", err)
	}
}

// ErrNoAlive 供读的一方区分「没有存活标记」。
var ErrNoAlive = fs.ErrNotExist
