package domain

import (
	"errors"
	"math"
	"sort"
	"time"
)

// 流量数字（ADR-0032 决策 4、16，工作包 3）。数由 gateway-logd 从日志文件算出来、落成计数文件；控制台只读文件，
// 这里把读到的格子拼成 GET /v1/stats 要的东西：一个范围的合计、每一段的序列、每个后端一行、调用最多的调用方、每个池数据到哪里。
//
// 「没有数据」与「0」是两样东西：一个池的一个分钟有格子，才说得出这一分钟有几个请求（可以是 0）；没有格子，是 gateway-logd
// 那一分钟没在听，读出来是 null。池很久没有行不是「没有数据」，只是 last_line_at 老。

// 边界。
const (
	// MaxStatsRange 与请求页相同；检查时多给 StatsRangeSlack：范围要向外取到整分钟，页面算 7 天前用的是它自己的钟，
	// 比这边的现在早几毫秒，恰好 7 天的请求不该因此被拒。
	MaxStatsRange   = MaxRequestRange
	StatsRangeSlack = 2 * time.Minute
	// DefaultStatsRange 与请求页的默认相同。
	DefaultStatsRange = DefaultRequestRange
	// MaxSeriesPoints 是序列最多多少个点。
	MaxSeriesPoints = 120
	// DefaultStatsCallers、MaxStatsCallers 是返回多少个调用方。
	DefaultStatsCallers = 10
	MaxStatsCallers     = 50
	// MaxStatsBackends 是返回多少行后端（池数乘后端数；超过的略去，truncated 为真）。
	MaxStatsBackends = 100
	// MaxStatsRoutes 是应答里最多多少条路由。
	MaxStatsRoutes = 500
	// AliveStaleAfter：存活标记比现在早多于这么久，就说日志收集没在跑。写存活标记每 5 秒一次，2 分钟是它的二十四倍：
	// 容得下 logd 重启、磁盘忙，又不至于等太久才报。
	AliveStaleAfter = 2 * time.Minute
)

// BackendCell 是一个后端在一分钟里的计数（gateway-logd 的 BackendAgg）。
type BackendCell struct {
	Backend   string
	NoBackend bool
	N         int64
	Classes   [5]int64 // ok、blocked、upstream_error、unauthenticated、other
	E5xx      int64
	Reasons   map[string]int64
	Hist      []int64
}

// MinuteCell 是一个池的一个分钟格子。ListenedMS 是这一分钟 logd 在听的毫秒数；-1 是不知道（从日志重建）。
type MinuteCell struct {
	Minute     time.Time
	ListenedMS int64
	// Settled：这个格子已经定下来、落了盘；否则是 pending.json 里截至 ComputedAt 算的，之后还会变。
	Settled  bool
	Backends []BackendCell
}

// CallerCell 是一个调用方在一小时里的计数。
type CallerCell struct {
	ID, Subject string
	N, Denied   int64
	E5xx        int64
}

// RouteCell 是一条路由在一小时里的计数。Route 为空是没有匹配到路由的请求；Backend 是最后见到的后端。
type RouteCell struct {
	Route   string
	Backend string
	N       int64
	Classes [5]int64
	E5xx    int64
	Hist    []int64
}

// HourCell 是一个池一小时的调用方表与路由表。
type HourCell struct {
	Hour    time.Time
	Settled bool
	Callers []CallerCell
	Other   *CallerCell
	Merged  int
	Routes  []RouteCell
	// RoutesOther、RoutesMerged 是超过每小时上限、并进「其它」的合计与条数。
	RoutesOther  *RouteCell
	RoutesMerged int
	// RoutesUnknown 为真：这一小时有请求，但写它的 gateway-logd 还不会按路由数。不知道，不是 0。
	RoutesUnknown bool
}

// PoolStats 是从一个池的文件里读到的东西。
type PoolStats struct {
	Pool    Pool
	Minutes []MinuteCell
	Hours   []HourCell
	// DataUntil 是最后一个已经落盘的分钟格子的终点；没有落盘的格子（范围之外也算）是 nil。
	DataUntil *time.Time
	// SettledUntil 是 pending.json 里记的：这个时刻之前的分钟都已落盘；没有 pending.json 时等于 DataUntil。
	SettledUntil *time.Time
	// ComputedAt 是 pending.json 的算出时刻；没有就是 nil。
	ComputedAt *time.Time
	// LastLineAt 是这个池最后一行是什么时候收到的（存活标记里）。
	LastLineAt *time.Time
	// Alive 是这个池的日志目录的存活标记。
	Alive AliveInfo
}

// AliveInfo 是存活标记读出来的。Present 为假是没有这个文件（logd 没跑过这个版本，或目录不对）。
type AliveInfo struct {
	Present bool
	At      time.Time
	Started time.Time
}

// ---- 应答 ----

// ClassCounts 是五类各多少。
type ClassCounts struct {
	OK              int64 `json:"ok"`
	Blocked         int64 `json:"blocked"`
	UpstreamError   int64 `json:"upstream_error"`
	Unauthenticated int64 `json:"unauthenticated"`
	Other           int64 `json:"other"`
}

func classCounts(c [5]int64) ClassCounts {
	return ClassCounts{OK: c[0], Blocked: c[1], UpstreamError: c[2], Unauthenticated: c[3], Other: c[4]}
}

// Outcome 是「这些请求走到了哪一步」，四份之和恰好是请求数。总览的几个大数、分层图的检查一层和后端的表都用这一份，
// 所以同一个词在哪里都是同一个数。
type Outcome struct {
	// Passed：检查放行了（或没有检查的记录、但网关正常答了）。后面的应用自己答 4xx、5xx 也在这里：它确实收到了请求。
	Passed int64 `json:"passed"`
	// Denied：被拦下，即类别 blocked 加 unauthenticated（限流、封禁、停用、没有授权、令牌没过）。
	Denied int64 `json:"denied"`
	// Unrouted：没有匹配到路由，没走到检查，也没有被谁拦下（多半是 404）。
	Unrouted int64 `json:"unrouted"`
	// Unchecked：网关自己答了 5xx，检查没有做成（多半是连不上限流或授权服务）。
	Unchecked int64 `json:"unchecked"`
}

func (o *Outcome) add(b Outcome) {
	o.Passed += b.Passed
	o.Denied += b.Denied
	o.Unrouted += b.Unrouted
	o.Unchecked += b.Unchecked
}

// outcomeOf 由一个后端（或没有后端的那一项）的计数分成四份。计数里没有逐条的请求，所以「网关自己答的 5xx」是推出来的：
// 5xx 里去掉后面的应用出错的、再去掉被拦下的（拦下也可能答 5xx），剩下的才是。这是下界，不会把别的算进来。
func outcomeOf(a *acc, noBackend bool) Outcome {
	o := Outcome{Denied: a.classes[1] + a.classes[3]}
	rest := a.n - o.Denied
	answered := a.classes[0] + a.classes[2]
	if noBackend {
		answered = max(answered, a.forwarded())
	}
	o.Unchecked = max(0, min(a.e5xx-a.classes[2]-a.classes[1], rest-answered))
	if noBackend {
		o.Passed = answered
		o.Unrouted = rest - answered - o.Unchecked
	} else {
		o.Passed = rest - o.Unchecked
	}
	return o
}

// ReasonCount 是被拦下的一个原因有多少。
type ReasonCount struct {
	Reason string `json:"reason"`
	Count  int64  `json:"count"`
}

// Latency 是转给了后端的请求的延迟（由直方图估）。
type Latency struct {
	P50 *float64 `json:"p50_ms"`
	P95 *float64 `json:"p95_ms"`
	// P95Capped 为真：P95 落在最后一档（超过 10 秒），给的是下界。
	P95Capped bool `json:"p95_capped"`
}

// StatsSummary 是范围里的合计。没有任何格子时数都是 null。
type StatsSummary struct {
	Requests        *int64        `json:"requests"`
	Classes         *ClassCounts  `json:"classes"`
	Gateway5xx      *int64        `json:"gateway_5xx"`
	Gateway5xxRatio *float64      `json:"gateway_5xx_ratio"`
	Forwarded       *int64        `json:"forwarded"`
	Outcome         *Outcome      `json:"outcome"`
	Latency         Latency       `json:"latency"`
	BlockedReasons  []ReasonCount `json:"blocked_reasons"`
	// Minutes 是范围里有几个分钟（每个池各算）；CoveredMinutes 是有格子的；PartialMinutes 是其中 logd 没有听满一整分钟的。
	Minutes        int `json:"minutes"`
	CoveredMinutes int `json:"covered_minutes"`
	PartialMinutes int `json:"partial_minutes"`
	// Changing 为真：范围里有还没定下来的分钟，合计之后还会变。
	Changing bool `json:"changing"`
}

// SeriesPoint 是序列里的一个点（一段时间）。没有数据时 requests、ok、other 是 null。
type SeriesPoint struct {
	At      string `json:"at"`
	Seconds int    `json:"seconds"`
	// Requests 是总数，OK 是成功（类别 ok，即网关状态 200 到 399 且判定没有拒绝），Other 是其余（总数减成功）。
	Requests *int64 `json:"requests"`
	OK       *int64 `json:"ok"`
	Other    *int64 `json:"other"`
	// Forwarded 是转给了后端的；P50、P95 是它们的延迟（由同一份直方图估，与合计里的一样）。没有转过去的就是 null。
	Forwarded *int64   `json:"forwarded"`
	P50       *float64 `json:"p50_ms"`
	P95       *float64 `json:"p95_ms"`
	P95Capped bool     `json:"p95_capped"`
	// Minutes 是这一段里的分钟数（每个池各算），CoveredMinutes 是有格子的。
	Minutes        int  `json:"minutes"`
	CoveredMinutes int  `json:"covered_minutes"`
	Settled        bool `json:"settled"`
	Partial        bool `json:"partial"`
}

// BackendRow 是一个后端一行。Backend 为 null 是没有判定行（或判定行里没写后端）的请求。
type BackendRow struct {
	Pool            string   `json:"pool"`
	Backend         *string  `json:"backend"`
	Requests        int64    `json:"requests"`
	Forwarded       int64    `json:"forwarded"`
	Outcome         Outcome  `json:"outcome"`
	Gateway5xx      int64    `json:"gateway_5xx"`
	Gateway5xxRatio float64  `json:"gateway_5xx_ratio"`
	P95             *float64 `json:"p95_ms"`
	P95Capped       bool     `json:"p95_capped"`
}

// CallerRow 是一个调用方。ID 为 null 是没有调用方（令牌里没有，或判定行里没有账户）。
type CallerRow struct {
	Pool       string  `json:"pool"`
	ID         *string `json:"id"`
	Subject    *string `json:"subject,omitempty"`
	Requests   int64   `json:"requests"`
	Denied     int64   `json:"denied"`
	Gateway5xx int64   `json:"gateway_5xx"`
	// Trend 只在查询要了 caller_trend 时有。
	Trend *CallerTrend `json:"trend,omitempty"`
}

// CallerTrend 是一个调用方每一段（TrendStepSeconds）的数，从 CallersBlock.From 起。三个数组一样长。
// null 是不知道：那一段 gateway-logd 没在听；或者它那一小时不在表里、而那一小时有并进「其它」的，它可能在里面。0 是真的没有。
type CallerTrend struct {
	Requests   []*int64 `json:"requests"`
	Denied     []*int64 `json:"denied"`
	Gateway5xx []*int64 `json:"gateway_5xx"`
}

// CallersOther 是并进「其它」的合计。MergedCallers 是每小时并进去的调用方个数之和：同一个调用方在两个小时都被并进去，算两个。
type CallersOther struct {
	Requests      int64 `json:"requests"`
	Denied        int64 `json:"denied"`
	Gateway5xx    int64 `json:"gateway_5xx"`
	MergedCallers int   `json:"merged_callers"`
}

// CallersBlock 是调用最多的调用方。按小时数：From、To 是实际数了哪些整小时（比请求的范围大，到整点）。
type CallersBlock struct {
	From  string      `json:"from"`
	To    string      `json:"to"`
	Items []CallerRow `json:"items"`
	// Other 是每小时表里被并进「其它」的合计，没有就是 null。
	Other *CallersOther `json:"other"`
	// Truncated 为真：还有没列出来的调用方（超过 callers 个）。
	Truncated bool `json:"truncated"`
	// Changing 为真：范围里有还没结束或还没定下来的小时，数之后还会变。
	Changing bool `json:"changing"`
	// TrendStepSeconds 是 items[].trend 一格多久（整小时）；没有要 caller_trend 时是 null。
	TrendStepSeconds *int `json:"trend_step_seconds"`
}

// RouteRow 是一条路由。Route 为 null 是没有匹配到路由的请求（多半是 404）。
type RouteRow struct {
	Pool  string  `json:"pool"`
	Route *string `json:"route"`
	// Backend 是最后见到的后端；全是没走到判定的请求时说不出，是 null。
	Backend   *string `json:"backend"`
	Requests  int64   `json:"requests"`
	Forwarded int64   `json:"forwarded"`
	Outcome   Outcome `json:"outcome"`
	// Unauthenticated 是 Outcome.Denied 里令牌没过的那一部分：请求列表里它是单独一类，说不出是谁发的。
	Unauthenticated int64 `json:"unauthenticated"`
	// UpstreamErrors 是类别 upstream_error：转过去了，应用或承运商自己出错。Gateway5xx 是网关答的 5xx，不管是谁的错。
	UpstreamErrors int64    `json:"upstream_errors"`
	Gateway5xx     int64    `json:"gateway_5xx"`
	P50            *float64 `json:"p50_ms"`
	P95            *float64 `json:"p95_ms"`
	P95Capped      bool     `json:"p95_capped"`
	// Trend 与调用方的走势同一个样子，从 RoutesBlock.From 起。
	Trend *CallerTrend `json:"trend"`
}

// RoutesOther 是并进「其它」的合计。MergedRoutes 与 CallersOther.MergedCallers 同一个数法。
type RoutesOther struct {
	Requests     int64 `json:"requests"`
	Denied       int64 `json:"denied"`
	Gateway5xx   int64 `json:"gateway_5xx"`
	MergedRoutes int   `json:"merged_routes"`
}

// RoutesBlock 是各条路由的计数，与 CallersBlock 一样按整小时数。有请求的路由才在里面：哪些路由一次都没有被调用，
// 要拿现在的发布里的路由来比。
type RoutesBlock struct {
	From      string       `json:"from"`
	To        string       `json:"to"`
	Items     []RouteRow   `json:"items"`
	Other     *RoutesOther `json:"other"`
	Truncated bool         `json:"truncated"`
	Changing  bool         `json:"changing"`
	// UnknownHours 是有请求、但当时没有按路由数的整小时数（每个池各算）：那几小时的请求不在这里的任何一行里。
	UnknownHours     int `json:"unknown_hours"`
	TrendStepSeconds int `json:"trend_step_seconds"`
}

// PoolInfo 是每个池数据到哪里。
type PoolInfo struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
	// LogConfigured 为假：池清单里没有 log_root，读不了。
	LogConfigured bool `json:"log_configured"`
	// DataUntil：最后一个已落盘的分钟的终点。
	DataUntil *string `json:"data_until"`
	// SettledUntil 与 ChangingFrom：这之前的分钟是定下来的，之后的会变。ChangingTo 是 pending 算到的时刻（computed_at）。
	SettledUntil *string `json:"settled_until"`
	ChangingFrom *string `json:"changing_from"`
	ComputedAt   *string `json:"computed_at"`
	// LastLineAt 是这个池最后一行是什么时候收到的。只是一条信息：池很久没有行，可能是真的没有流量，也可能是它的日志路径断了。
	LastLineAt *string `json:"last_line_at"`
	// NoData 为真：范围里这个池一个格子也没有。
	NoData         bool `json:"no_data"`
	CoveredMinutes int  `json:"covered_minutes"`
	PartialMinutes int  `json:"partial_minutes"`
}

// Collection 是日志收集（gateway-logd）自己在不在跑。
type Collection struct {
	// Alive：存活标记不比现在早多于 StaleAfterSeconds。没有标记文件是 false，AliveAt 是 null。
	Alive             bool    `json:"alive"`
	AliveAt           *string `json:"alive_at"`
	StartedAt         *string `json:"started_at"`
	AgeSeconds        *int64  `json:"age_seconds"`
	StaleAfterSeconds int     `json:"stale_after_seconds"`
}

// StatsReport 是 GET /v1/stats 的应答。
type StatsReport struct {
	GeneratedAt        string        `json:"generated_at"`
	Pool               *string       `json:"pool"`
	From               string        `json:"from"`
	To                 string        `json:"to"`
	GranularitySeconds int           `json:"granularity_seconds"`
	HistogramEdgesMS   []int64       `json:"histogram_edges_ms"`
	Summary            StatsSummary  `json:"summary"`
	Series             []SeriesPoint `json:"series"`
	Backends           []BackendRow  `json:"backends"`
	BackendsTruncated  bool          `json:"backends_truncated"`
	Callers            CallersBlock  `json:"callers"`
	// Routes 只在查询要了 routes 时有。
	Routes     *RoutesBlock `json:"routes,omitempty"`
	Pools      []PoolInfo   `json:"pools"`
	Collection Collection   `json:"collection"`
}

// StatsQuery 是一次查询，已经过边界检查。
type StatsQuery struct {
	Pool         string
	Since, Until time.Time
	Callers      int
	// CallerTrend：每个调用方再给一条按小时的走势。只有调用方页要，默认不给（总览每半分钟读一次，不该白长几十倍）。
	CallerTrend bool
	// Routes：每条路由的计数。只有接口页要，默认不给，理由同上。
	Routes bool
}

// ErrBadStatsQuery：参数不合边界。
var ErrBadStatsQuery = errors.New("bad query")

// Bound 补默认值、查边界，并把范围向外取到整分钟：since 向下、until 向上。这样合计和请求页同一范围的条数是同一个数
// （请求页拿应答里的 from 与 to 去查）。Until 晚于现在时按现在算。
func (q StatsQuery) Bound(now time.Time) (StatsQuery, error) {
	if q.Until.IsZero() || q.Until.After(now) {
		q.Until = now
	}
	if q.Since.IsZero() {
		q.Since = q.Until.Add(-DefaultStatsRange)
	}
	if !q.Since.Before(q.Until) || q.Until.Sub(q.Since) > MaxStatsRange+StatsRangeSlack {
		return q, errors.New("bad query: the time range must be positive and at most 7 days")
	}
	q.Since = q.Since.UTC().Truncate(time.Minute)
	if end := q.Until.UTC().Truncate(time.Minute); end.Before(q.Until.UTC()) {
		q.Until = end.Add(time.Minute)
	} else {
		q.Until = end
	}
	if q.Callers == 0 {
		q.Callers = DefaultStatsCallers
	}
	if q.Callers < 1 || q.Callers > MaxStatsCallers {
		return q, errors.New("bad query: callers must be 1 to 50")
	}
	return q, nil
}

// granularities 是序列一个点可以是多久（秒）：取最小的、使点数不超过 MaxSeriesPoints 的。
var granularities = []int{60, 120, 300, 600, 900, 1800, 3600, 7200, 10800, 21600, 43200, 86400}

func granularityFor(span time.Duration) int {
	for _, g := range granularities {
		if int(math.Ceil(span.Seconds()/float64(g))) <= MaxSeriesPoints {
			return g
		}
	}
	return granularities[len(granularities)-1]
}

// trendHours 是调用方走势一格可以是几小时：取最小的、使格数不超过 MaxTrendPoints 的。
var trendHours = []int{1, 2, 3, 6, 12, 24}

// MaxTrendPoints 是调用方走势最多多少格（7 天是 169 个整小时，3 小时一格）。
const MaxTrendPoints = 60

func trendStepFor(span time.Duration) time.Duration {
	for _, h := range trendHours {
		step := time.Duration(h) * time.Hour
		if int(math.Ceil(span.Hours()/float64(h))) <= MaxTrendPoints {
			return step
		}
	}
	return time.Duration(trendHours[len(trendHours)-1]) * time.Hour
}

type acc struct {
	n         int64
	classes   [5]int64
	e5xx      int64
	reasons   map[string]int64
	hist      []int64
	backends  map[string]*acc
	noBackend bool
}

func (a *acc) add(b BackendCell) {
	a.n += b.N
	for i := range a.classes {
		a.classes[i] += b.Classes[i]
	}
	a.e5xx += b.E5xx
	for k, v := range b.Reasons {
		if a.reasons == nil {
			a.reasons = map[string]int64{}
		}
		a.reasons[k] += v
	}
	if len(b.Hist) > 0 {
		if a.hist == nil {
			a.hist = make([]int64, len(b.Hist))
		}
		for i, v := range b.Hist {
			if i < len(a.hist) {
				a.hist[i] += v
			}
		}
	}
}

func (a *acc) forwarded() int64 {
	var n int64
	for _, c := range a.hist {
		n += c
	}
	return n
}

// quantile 由直方图估分位。edges 是档位上界。
func quantile(hist, edges []int64, q float64) (ms float64, capped, ok bool) {
	var total int64
	for _, c := range hist {
		total += c
	}
	if total == 0 {
		return 0, false, false
	}
	rank := q * float64(total)
	var before int64
	for i, c := range hist {
		if c == 0 {
			continue
		}
		if float64(before+c) >= rank {
			lower := 0.0
			if i > 0 {
				lower = float64(edges[i-1])
			}
			if i >= len(edges) {
				return lower, true, true
			}
			upper := float64(edges[i])
			return lower + (upper-lower)*(rank-float64(before))/float64(c), false, true
		}
		before += c
	}
	return float64(edges[len(edges)-1]), true, true
}

func round1(v float64) *float64 {
	r := math.Round(v*10) / 10
	return &r
}

func latencyOf(hist, edges []int64) (l Latency) {
	if v, _, ok := quantile(hist, edges, 0.5); ok {
		l.P50 = round1(v)
	}
	if v, capped, ok := quantile(hist, edges, 0.95); ok {
		l.P95, l.P95Capped = round1(v), capped
	}
	return l
}

func iso(t time.Time) string { return t.UTC().Format(time.RFC3339) }
func isoP(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := iso(*t)
	return &s
}

// BuildStats 把读到的各池的格子拼成应答。q 已经 Bound 过。edges 是直方图档位上界（gateway-logd 写进计数文件的档位）；
// staleAfter 是存活标记多久没动就算日志收集没在跑（AliveStaleAfter，--log-stale-after）。
func BuildStats(q StatsQuery, now time.Time, edges []int64, staleAfter time.Duration, pools []PoolStats) StatsReport {
	r := StatsReport{GeneratedAt: iso(now), From: iso(q.Since), To: iso(q.Until), HistogramEdgesMS: edges,
		Series: []SeriesPoint{}, Backends: []BackendRow{}, Pools: []PoolInfo{}}
	if q.Pool != "" {
		p := q.Pool
		r.Pool = &p
	}
	g := granularityFor(q.Until.Sub(q.Since))
	r.GranularitySeconds = g
	step := time.Duration(g) * time.Second

	// 每个池的每个分钟格子落进它所在的那一段（点）；合计、每个后端也在这一遍里数。
	type bucket struct {
		acc       acc
		covered   int
		partial   bool
		unsettled bool
	}
	nPoints := int(math.Ceil(q.Until.Sub(q.Since).Seconds() / float64(g)))
	points := make([]bucket, nPoints)
	var total acc
	perBackend := map[[2]string]*acc{} // {池, 后端}
	noBackend := map[[2]string]bool{}
	configured := 0
	for _, p := range pools {
		info := PoolInfo{Name: p.Pool.Name, Kind: p.Pool.Kind, LogConfigured: p.Pool.LogRoot != "",
			DataUntil: isoP(p.DataUntil), SettledUntil: isoP(p.SettledUntil), ChangingFrom: isoP(p.SettledUntil), ComputedAt: isoP(p.ComputedAt), LastLineAt: isoP(p.LastLineAt)}
		if info.LogConfigured {
			configured++
		}
		for _, c := range p.Minutes {
			if c.Minute.Before(q.Since) || !c.Minute.Before(q.Until) {
				continue
			}
			pt := &points[int(c.Minute.Sub(q.Since)/step)]
			pt.covered++
			info.CoveredMinutes++
			// 还没过完的那一分钟当然只听了一部分，那不叫「没听满」：只有过完了还没听满的才算。
			if c.ListenedMS < domainMinuteMS && !c.Minute.Add(time.Minute).After(now) {
				pt.partial = true
				info.PartialMinutes++
			}
			if !c.Settled {
				pt.unsettled = true
				r.Summary.Changing = true
			}
			for _, b := range c.Backends {
				pt.acc.add(b)
				total.add(b)
				key := [2]string{p.Pool.Name, b.Backend}
				a := perBackend[key]
				if a == nil {
					a = &acc{}
					perBackend[key] = a
				}
				a.add(b)
				noBackend[key] = b.NoBackend
			}
		}
		info.NoData = info.LogConfigured && info.CoveredMinutes == 0
		r.Summary.CoveredMinutes += info.CoveredMinutes
		r.Summary.PartialMinutes += info.PartialMinutes
		r.Pools = append(r.Pools, info)
	}
	rangeMinutes := int(q.Until.Sub(q.Since) / time.Minute)
	r.Summary.Minutes = rangeMinutes * configured

	// 合计
	r.Summary.BlockedReasons = []ReasonCount{}
	if r.Summary.CoveredMinutes > 0 {
		n, e5, fw := total.n, total.e5xx, total.forwarded()
		cc := classCounts(total.classes)
		r.Summary.Requests, r.Summary.Classes, r.Summary.Gateway5xx, r.Summary.Forwarded = &n, &cc, &e5, &fw
		if n > 0 {
			ratio := float64(e5) / float64(n)
			r.Summary.Gateway5xxRatio = &ratio
		} else {
			zero := 0.0
			r.Summary.Gateway5xxRatio = &zero
		}
		r.Summary.Latency = latencyOf(total.hist, edges)
		// 各行之和，不是拿总数再算一遍：分层图把各行加起来，要和这里是同一个数。
		var out Outcome
		for key, a := range perBackend {
			out.add(outcomeOf(a, noBackend[key]))
		}
		r.Summary.Outcome = &out
		for k, v := range total.reasons {
			r.Summary.BlockedReasons = append(r.Summary.BlockedReasons, ReasonCount{k, v})
		}
		sort.Slice(r.Summary.BlockedReasons, func(i, j int) bool {
			a, b := r.Summary.BlockedReasons[i], r.Summary.BlockedReasons[j]
			return a.Count > b.Count || (a.Count == b.Count && a.Reason < b.Reason)
		})
	}

	// 序列：没有格子的点是 null（logd 那一段没在听），不是 0。
	for i, bk := range points {
		start := q.Since.Add(time.Duration(i) * step)
		end := start.Add(step)
		if end.After(q.Until) {
			end = q.Until
		}
		pt := SeriesPoint{At: iso(start), Seconds: int(end.Sub(start).Seconds()), Minutes: int(end.Sub(start)/time.Minute) * configured,
			CoveredMinutes: bk.covered, Settled: !bk.unsettled, Partial: bk.partial || (bk.covered > 0 && bk.covered < int(end.Sub(start)/time.Minute)*configured)}
		if bk.covered > 0 {
			n, ok := bk.acc.n, bk.acc.classes[0]
			other := n - ok
			pt.Requests, pt.OK, pt.Other = &n, &ok, &other
			fw, l := bk.acc.forwarded(), latencyOf(bk.acc.hist, edges)
			pt.Forwarded, pt.P50, pt.P95, pt.P95Capped = &fw, l.P50, l.P95, l.P95Capped
		}
		r.Series = append(r.Series, pt)
	}

	// 后端
	for key, a := range perBackend {
		row := BackendRow{Pool: key[0], Requests: a.n, Forwarded: a.forwarded(), Outcome: outcomeOf(a, noBackend[key]), Gateway5xx: a.e5xx}
		if !noBackend[key] {
			b := key[1]
			row.Backend = &b
		}
		if a.n > 0 {
			row.Gateway5xxRatio = float64(a.e5xx) / float64(a.n)
		}
		l := latencyOf(a.hist, edges)
		row.P95, row.P95Capped = l.P95, l.P95Capped
		r.Backends = append(r.Backends, row)
	}
	sort.Slice(r.Backends, func(i, j int) bool {
		a, b := r.Backends[i], r.Backends[j]
		if a.Requests != b.Requests {
			return a.Requests > b.Requests
		}
		if a.Pool != b.Pool {
			return a.Pool < b.Pool
		}
		return deref(a.Backend) < deref(b.Backend)
	})
	if len(r.Backends) > MaxStatsBackends {
		r.Backends, r.BackendsTruncated = r.Backends[:MaxStatsBackends], true
	}

	r.Callers = buildCallers(q, pools)
	if q.Routes {
		r.Routes = buildRoutes(q, edges, pools)
	}
	r.Collection = collectionOf(now, staleAfter, pools)
	return r
}

const domainMinuteMS = int64(60_000)

// LogConfigured 是池清单里有没有 log_root。
func (p PoolStats) LogConfigured() bool { return p.Pool.LogRoot != "" }

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func buildCallers(q StatsQuery, pools []PoolStats) CallersBlock {
	from, to := q.Since.Truncate(time.Hour), q.Until.Add(time.Hour-time.Nanosecond).Truncate(time.Hour)
	blk := CallersBlock{From: iso(from), To: iso(to), Items: []CallerRow{}}
	type key struct {
		pool string
		id   string
	}
	rows := map[key]*CallerRow{}
	var other CallersOther
	for _, p := range pools {
		for _, h := range p.Hours {
			if h.Hour.Before(from) || !h.Hour.Before(to) {
				continue
			}
			blk.Changing = blk.Changing || !h.Settled
			for _, c := range h.Callers {
				k := key{p.Pool.Name, c.ID}
				row := rows[k]
				if row == nil {
					row = &CallerRow{Pool: p.Pool.Name}
					if c.ID != "" {
						id := c.ID
						row.ID = &id
					}
					rows[k] = row
				}
				if c.Subject != "" {
					s := c.Subject
					row.Subject = &s
				}
				row.Requests += c.N
				row.Denied += c.Denied
				row.Gateway5xx += c.E5xx
			}
			if h.Other != nil {
				other.Requests += h.Other.N
				other.Denied += h.Other.Denied
				other.Gateway5xx += h.Other.E5xx
				other.MergedCallers += h.Merged
			}
		}
	}
	list := make([]CallerRow, 0, len(rows))
	for _, row := range rows {
		list = append(list, *row)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Requests != list[j].Requests {
			return list[i].Requests > list[j].Requests
		}
		if list[i].Pool != list[j].Pool {
			return list[i].Pool < list[j].Pool
		}
		return deref(list[i].ID) < deref(list[j].ID)
	})
	if len(list) > q.Callers {
		list, blk.Truncated = list[:q.Callers], true
	}
	blk.Items = append(blk.Items, list...)
	if q.CallerTrend {
		addTrends(&blk, from, to, pools)
	}
	if other.Requests > 0 || other.MergedCallers > 0 {
		blk.Other = &other
	}
	return blk
}

// addTrends 给已经选出来的调用方各加一条走势。
func addTrends(blk *CallersBlock, from, to time.Time, pools []PoolStats) {
	rows := map[string]map[string]*CallerTrend{}
	t := newTrends(from, to)
	seconds := int(t.step.Seconds())
	blk.TrendStepSeconds = &seconds
	for i := range blk.Items {
		row := &blk.Items[i]
		row.Trend = t.row(rows, row.Pool, deref(row.ID))
	}
	t.fill(rows, pools, func(h HourCell) (map[string]CallerCell, bool, bool) {
		cells := make(map[string]CallerCell, len(h.Callers))
		for _, c := range h.Callers {
			sum := cells[c.ID]
			cells[c.ID] = CallerCell{N: sum.N + c.N, Denied: sum.Denied + c.Denied, E5xx: sum.E5xx + c.E5xx}
		}
		return cells, h.Other != nil, true
	})
}

// buildRoutes 按路由合计，请求多的在前（没有匹配到路由的那一行按同一个规则排）。
func buildRoutes(q StatsQuery, edges []int64, pools []PoolStats) *RoutesBlock {
	from, to := q.Since.Truncate(time.Hour), q.Until.Add(time.Hour-time.Nanosecond).Truncate(time.Hour)
	t := newTrends(from, to)
	blk := &RoutesBlock{From: iso(from), To: iso(to), Items: []RouteRow{}, TrendStepSeconds: int(t.step.Seconds())}
	type sum struct {
		acc
		pool, route, backend string
		backendAt            time.Time
	}
	sums := map[[2]string]*sum{}
	var other RoutesOther
	for _, p := range pools {
		for _, h := range p.Hours {
			if h.Hour.Before(from) || !h.Hour.Before(to) {
				continue
			}
			blk.Changing = blk.Changing || !h.Settled
			if h.RoutesUnknown {
				blk.UnknownHours++
				continue
			}
			for _, c := range h.Routes {
				key := [2]string{p.Pool.Name, c.Route}
				s := sums[key]
				if s == nil {
					s = &sum{pool: p.Pool.Name, route: c.Route}
					sums[key] = s
				}
				if c.Backend != "" && !h.Hour.Before(s.backendAt) {
					s.backend, s.backendAt = c.Backend, h.Hour
				}
				s.add(BackendCell{N: c.N, Classes: c.Classes, E5xx: c.E5xx, Hist: c.Hist})
			}
			if o := h.RoutesOther; o != nil {
				other.Requests += o.N
				other.Denied += o.Classes[1] + o.Classes[3]
				other.Gateway5xx += o.E5xx
				other.MergedRoutes += h.RoutesMerged
			}
		}
	}
	rows := map[string]map[string]*CallerTrend{}
	for _, s := range sums {
		l := latencyOf(s.hist, edges)
		row := RouteRow{Pool: s.pool, Requests: s.n, Forwarded: s.forwarded(), Outcome: outcomeOf(&s.acc, s.route == ""), Unauthenticated: s.classes[3], UpstreamErrors: s.classes[2],
			Gateway5xx: s.e5xx, P50: l.P50, P95: l.P95, P95Capped: l.P95Capped}
		if s.route != "" {
			row.Route = &s.route
		}
		if s.backend != "" {
			row.Backend = &s.backend
		}
		blk.Items = append(blk.Items, row)
	}
	sort.Slice(blk.Items, func(i, j int) bool {
		a, b := blk.Items[i], blk.Items[j]
		if a.Requests != b.Requests {
			return a.Requests > b.Requests
		}
		if a.Pool != b.Pool {
			return a.Pool < b.Pool
		}
		return deref(a.Route) < deref(b.Route)
	})
	if len(blk.Items) > MaxStatsRoutes {
		blk.Items, blk.Truncated = blk.Items[:MaxStatsRoutes], true
	}
	for i := range blk.Items {
		row := &blk.Items[i]
		row.Trend = t.row(rows, row.Pool, deref(row.Route))
	}
	t.fill(rows, pools, func(h HourCell) (map[string]CallerCell, bool, bool) {
		cells := make(map[string]CallerCell, len(h.Routes))
		for _, c := range h.Routes {
			cells[c.Route] = CallerCell{N: c.N, Denied: c.Classes[1] + c.Classes[3], E5xx: c.E5xx}
		}
		return cells, h.RoutesOther != nil, !h.RoutesUnknown
	})
	if other.Requests > 0 || other.MergedRoutes > 0 {
		blk.Other = &other
	}
	return blk
}

// trends 把小时格子铺成走势：从 from 起，每格 step，共 n 格。
type trends struct {
	from, to time.Time
	step     time.Duration
	n        int
}

func newTrends(from, to time.Time) trends {
	step := trendStepFor(to.Sub(from))
	return trends{from: from, to: to, step: step, n: int((to.Sub(from) + step - 1) / step)}
}

// row 是池 pool 里键为 key 的那一行的走势，三个数组都还是 null。
func (t trends) row(rows map[string]map[string]*CallerTrend, pool, key string) *CallerTrend {
	if rows[pool] == nil {
		rows[pool] = map[string]*CallerTrend{}
	}
	tr := &CallerTrend{Requests: make([]*int64, t.n), Denied: make([]*int64, t.n), Gateway5xx: make([]*int64, t.n)}
	rows[pool][key] = tr
	return tr
}

// fill 填数。cellsOf 给一个小时格子里各个键的计数、有没有并进「其它」的、以及这一小时知不知道。
func (t trends) fill(rows map[string]map[string]*CallerTrend, pools []PoolStats, cellsOf func(HourCell) (cells map[string]CallerCell, merged, known bool)) {
	put := func(at **int64, v int64) {
		if *at == nil {
			*at = new(int64)
		}
		**at += v
	}
	for _, p := range pools {
		// 一小时里有分钟格子就是听着的：那一小时没有小时格子，是没有请求，不是不知道。
		listened, tables := map[time.Time]bool{}, map[time.Time]bool{}
		add := func(hour time.Time, cells map[string]CallerCell, merged bool) {
			i := int(hour.Sub(t.from) / t.step)
			for key, tr := range rows[p.Pool.Name] {
				c, found := cells[key]
				if !found && merged {
					continue
				}
				put(&tr.Requests[i], c.N)
				put(&tr.Denied[i], c.Denied)
				put(&tr.Gateway5xx[i], c.E5xx)
			}
		}
		for _, h := range p.Hours {
			if h.Hour.Before(t.from) || !h.Hour.Before(t.to) {
				continue
			}
			tables[h.Hour.UTC()] = true
			if cells, merged, known := cellsOf(h); known {
				add(h.Hour, cells, merged)
			}
		}
		for _, m := range p.Minutes {
			hour := m.Minute.UTC().Truncate(time.Hour)
			if hour.Before(t.from) || !hour.Before(t.to) || listened[hour] || tables[hour] {
				continue
			}
			listened[hour] = true
			add(hour, nil, false)
		}
	}
}

// collectionOf：日志收集在不在跑。多个池可能在同一个目录（一个 gateway-logd），也可能各有各的：取其中最老的存活标记，
// 所有的都新鲜才算在跑。没有配日志目录的池不算。
func collectionOf(now time.Time, staleAfter time.Duration, pools []PoolStats) Collection {
	c := Collection{StaleAfterSeconds: int(staleAfter.Seconds())}
	configured := false
	c.Alive = true
	var oldest *AliveInfo
	for i := range pools {
		if pools[i].Pool.LogRoot == "" {
			continue
		}
		configured = true
		a := pools[i].Alive
		if !a.Present {
			c.Alive = false
			oldest = nil
			break
		}
		if now.Sub(a.At) > staleAfter {
			c.Alive = false
		}
		if oldest == nil || a.At.Before(oldest.At) {
			oldest = &pools[i].Alive
		}
	}
	if !configured {
		c.Alive = false
		return c
	}
	if oldest != nil {
		at, started := iso(oldest.At), iso(oldest.Started)
		age := int64(now.Sub(oldest.At).Seconds())
		if age < 0 {
			age = 0
		}
		c.AliveAt, c.StartedAt, c.AgeSeconds = &at, &started, &age
	}
	return c
}

// UpstreamErrors 是一个后端在一段时间里转过去多少、其中多少出错或超时（类别 upstream_error）。
type UpstreamErrors struct {
	Backend           string
	Forwarded, Errors int64
}

// Ratio 是出错的占转过去的多少；一个也没有转过去是 0。
func (u UpstreamErrors) Ratio() float64 {
	if u.Forwarded <= 0 {
		return 0
	}
	return float64(u.Errors) / float64(u.Forwarded)
}

// UpstreamErrorsByBackend 把 from 起的分钟格子按后端合起来，出错比例高的在前（同比例按名字）。没有后端的那一项不在里面。
func UpstreamErrorsByBackend(minutes []MinuteCell, from time.Time) []UpstreamErrors {
	all := map[string]*acc{}
	for _, m := range minutes {
		if m.Minute.Before(from) {
			continue
		}
		for _, b := range m.Backends {
			if b.NoBackend {
				continue
			}
			if all[b.Backend] == nil {
				all[b.Backend] = &acc{}
			}
			all[b.Backend].add(b)
		}
	}
	out := make([]UpstreamErrors, 0, len(all))
	for name, a := range all {
		out = append(out, UpstreamErrors{Backend: name, Forwarded: a.forwarded(), Errors: a.classes[2]})
	}
	sort.Slice(out, func(i, j int) bool {
		if a, b := out[i].Ratio(), out[j].Ratio(); a != b {
			return a > b
		}
		return out[i].Backend < out[j].Backend
	})
	return out
}
