package domain

import (
	"sort"
	"strings"
	"time"
)

// 流量计数（ADR-0032 工作包 3）：一条请求落进哪一分钟的格子、算进哪些数。请求是什么、属于哪一类、有没有转给后端、耗时，
// 全部取自 classify.go（与请求查询是同一份代码）；这里只加「怎么数」。

// 时间格子的写法（UTC）。
const (
	MinuteLayout = "2006-01-02T15:04"
	HourLayout   = "2006-01-02T15"
)

// HistEdgesMS 是延迟直方图的档位上界（毫秒，含）：第 i 档装 edges[i-1] < 耗时 <= edges[i]，第 0 档装 耗时 <= 1，
// 最后一档（下标 len(edges)）装 > 10000。耗时是网关行的 duration_ms（整毫秒）。固定在这里写死，不是参数：
// 计数文件里存的是各档的个数，档位变了旧文件就读不对，所以改档位要升计数文件的版本。
//
// 取这十三个上界的理由：1、2、5 的序列覆盖网关自己的开销（个位毫秒）到承运商的慢应答（秒级）；P95 要估在 ±一档之内，
// 常见的 50 到 500 毫秒里每档最宽差一倍；10 秒以上网关会超时，不值得再分。
var HistEdgesMS = []int64{1, 2, 5, 10, 20, 50, 100, 200, 500, 1000, 2000, 5000, 10000}

// HistBuckets 是档数：上界各一档，外加「大于最后一个上界」。
var HistBuckets = len(HistEdgesMS) + 1

// HistBucket 是耗时 ms 落进的档。没有耗时的转发请求（网关行里没有 duration_ms：logd 不写 0，所以不到 1 毫秒的请求就是没有）
// 按 0 算，落进第 0 档。
func HistBucket(ms int64) int {
	for i, edge := range HistEdgesMS {
		if ms <= edge {
			return i
		}
	}
	return len(HistEdgesMS)
}

// Quantile 由直方图估一个分位（0 到 1）：找到累计个数第一次达到 q×总数的那一档，在档内按个数线性插值。
// 第 0 档的下界按 0 算；最后一档没有上界，返回它的下界（10000）并报 capped（真值不小于它）。没有任何转发请求时 ok 为假。
func Quantile(hist []int64, q float64) (ms float64, capped, ok bool) {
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
				lower = float64(HistEdgesMS[i-1])
			}
			if i >= len(HistEdgesMS) {
				return lower, true, true
			}
			upper := float64(HistEdgesMS[i])
			return lower + (upper-lower)*(rank-float64(before))/float64(c), false, true
		}
		before += c
	}
	return float64(HistEdgesMS[len(HistEdgesMS)-1]), true, true
}

// ReasonNoDecision 是「被拦下但没有判定行」的原因：网关自己答了 401 或 403，没有走到限流服务或 gateway-authz。
const (
	ReasonNoDecision  = "NO_DECISION"
	ReasonUnspecified = "UNSPECIFIED"
)

// Agg 是一组请求的计数。
type Agg struct {
	N int64 `json:"n"`
	// Classes 按 Classes 的先后：ok、blocked、upstream_error、unauthenticated、other。
	Classes [5]int64 `json:"c"`
	// Gateway5xx：网关行的 status 是 5xx 的请求个数（不论类别）。
	Gateway5xx int64 `json:"e,omitempty"`
	// Reasons：被拦下的（类别 blocked 与 unauthenticated）按原因码各多少：第一条 DENY 判定行的 reason；
	// 没有判定行的 401/403 是 ReasonNoDecision。
	Reasons map[string]int64 `json:"r,omitempty"`
	// Hist：转给了后端的请求（ForwardedOf 是 yes）的延迟直方图，HistBuckets 个数。一个都没有时是 nil。
	Hist []int64 `json:"h,omitempty"`
}

// ClassIndex 是类别在 Classes 里的下标；不认识的归 other。
func ClassIndex(class string) int {
	for i, c := range Classes {
		if c == class {
			return i
		}
	}
	return len(Classes) - 1
}

// Denied 是被拦下的个数：blocked 加 unauthenticated。
func (a Agg) Denied() int64 {
	return a.Classes[ClassIndex(ClassBlocked)] + a.Classes[ClassIndex(ClassUnauthenticated)]
}

// Forwarded 是转给了后端的个数（直方图各档之和）。
func (a Agg) Forwarded() int64 {
	var n int64
	for _, c := range a.Hist {
		n += c
	}
	return n
}

// DenyReason 是一条被拦下的请求的原因码。
func DenyReason(r Request) string {
	ds := r.DecisionLines()
	for _, d := range ds {
		if isDeny(d) {
			if d.Reason == "" {
				return ReasonUnspecified
			}
			return d.Reason
		}
	}
	if len(ds) == 0 {
		return ReasonNoDecision
	}
	return ReasonUnspecified
}

// Add 把一条请求数进来。
func (a *Agg) Add(r Request) {
	class := ClassOf(r)
	a.N++
	a.Classes[ClassIndex(class)]++
	if r.Gateway != nil && r.Gateway.Status >= 500 {
		a.Gateway5xx++
	}
	if class == ClassBlocked || class == ClassUnauthenticated {
		if a.Reasons == nil {
			a.Reasons = map[string]int64{}
		}
		a.Reasons[DenyReason(r)]++
	}
	if ForwardedOf(r) == ForwardedYes {
		if a.Hist == nil {
			a.Hist = make([]int64, HistBuckets)
		}
		var ms int64
		if d := DurationOf(r); d != nil {
			ms = *d
		}
		a.Hist[HistBucket(ms)]++
	}
}

// Merge 把 b 加进来。
func (a *Agg) Merge(b Agg) {
	a.N += b.N
	for i := range a.Classes {
		a.Classes[i] += b.Classes[i]
	}
	a.Gateway5xx += b.Gateway5xx
	for k, v := range b.Reasons {
		if a.Reasons == nil {
			a.Reasons = map[string]int64{}
		}
		a.Reasons[k] += v
	}
	if b.Hist != nil {
		if a.Hist == nil {
			a.Hist = make([]int64, HistBuckets)
		}
		for i, v := range b.Hist {
			if i < len(a.Hist) {
				a.Hist[i] += v
			}
		}
	}
}

// BackendAgg 是一个后端在一分钟里的计数。入口的后端是限流判定行里的 backend，出站是授权判定行里的 provider_id；
// 请求没有判定行，或判定行里没有写后端，归到 Backend 为空的那一项（NoBackend 置真）：不丢。
type BackendAgg struct {
	Backend   string `json:"b,omitempty"`
	NoBackend bool   `json:"nb,omitempty"`
	Agg
}

// BackendOf 是请求的后端。没有就是空串。
func BackendOf(r Request) string {
	for _, d := range r.DecisionLines() {
		if d.Backend != "" {
			return d.Backend
		}
	}
	for _, d := range r.DecisionLines() {
		if d.ProviderID != "" {
			return d.ProviderID
		}
	}
	return ""
}

// CallerOf 是请求的调用方：入口是判定行（没有就取网关行）的 subject；出站是判定行的 account，另带发起的 subject（行里有就带）。
// id 为空是「没有调用方」（令牌里没有，或判定行里没有写账户）。
func CallerOf(r Request) (id, subject string) {
	ds := r.DecisionLines()
	for _, d := range ds {
		if subject == "" {
			subject = d.Subject
		}
	}
	if subject == "" && r.Gateway != nil {
		subject = r.Gateway.Subject
	}
	for _, d := range ds {
		if d.Source == SourceAuthz {
			for _, e := range ds {
				if e.Account != "" {
					return e.Account, subject
				}
			}
			return "", subject
		}
	}
	return subject, ""
}

// MinuteOf 与 HourOf 是时刻所在格子的名字。
func MinuteOf(t time.Time) string { return t.UTC().Format(MinuteLayout) }
func HourOf(t time.Time) string   { return t.UTC().Format(HourLayout) }

// CallerAgg 是一个调用方在一小时里的计数。
type CallerAgg struct {
	ID      string `json:"id,omitempty"`
	Subject string `json:"s,omitempty"`
	N       int64  `json:"n"`
	Denied  int64  `json:"x,omitempty"`
	E5xx    int64  `json:"e,omitempty"`
}

// CapCallers 把调用方按请求数从多到少（相同按编号）排，留前 max 个，其余并成一项「其它」并数出并了几个。
// 排序是全序，所以同一批数据总是得到同一个结果（重建与不重启时相同）。
func CapCallers(all map[string]*CallerAgg, max int) (kept []CallerAgg, other *CallerAgg, merged int) {
	list := make([]CallerAgg, 0, len(all))
	for _, c := range all {
		list = append(list, *c)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].N != list[j].N {
			return list[i].N > list[j].N
		}
		return list[i].ID < list[j].ID
	})
	if len(list) <= max {
		return list, nil, 0
	}
	other = &CallerAgg{}
	for _, c := range list[max:] {
		other.N += c.N
		other.Denied += c.Denied
		other.E5xx += c.E5xx
	}
	return list[:max], other, len(list) - max
}

// AddCaller 把一条请求数进调用方表。
func AddCaller(all map[string]*CallerAgg, r Request) {
	id, subject := CallerOf(r)
	c := all[id]
	if c == nil {
		c = &CallerAgg{ID: id}
		all[id] = c
	}
	if subject != "" {
		c.Subject = subject
	}
	c.N++
	switch ClassOf(r) {
	case ClassBlocked, ClassUnauthenticated:
		c.Denied++
	}
	if r.Gateway != nil && r.Gateway.Status >= 500 {
		c.E5xx++
	}
}

// RouteAgg 是一条路由在一小时里的计数。Route 是发布里那条路由的名字（见 RouteOf）。
// 没有匹配到路由的请求（多半是 404）归到 Route 为空的那一项：不丢，所以一小时里各项加起来就是请求数。
type RouteAgg struct {
	Route string `json:"rt,omitempty"`
	// Backend 是这一小时里最后见到的后端（令牌没过的请求没有判定行，说不出后端）。
	Backend string `json:"b,omitempty"`
	Agg
}

// staticNamespace 是网关给静态配置里的路由加的名字空间：日志里是 default/<名字>，发布里是 <名字>。
const staticNamespace = "default/"

// RouteOf 是请求匹配到的路由，写成发布里的名字。没有匹配到就是空串。
// 网关行的算数：一个接口收几种方法时，网关里每种方法一条路由（<接口>-get、<接口>-head），判定行里只写 <接口>。
// 只有判定行的请求说不出是哪种方法，就记在判定行写的那个名字下。
func RouteOf(r Request) string {
	if r.Gateway != nil && r.Gateway.Route != "" {
		return strings.TrimPrefix(r.Gateway.Route, staticNamespace)
	}
	for _, d := range r.DecisionLines() {
		if d.Route != "" {
			return d.Route
		}
	}
	return ""
}

// AddRoute 把一条请求数进路由表。被拦下的原因不按路由留：分钟格子里有。
func AddRoute(all map[string]*RouteAgg, r Request) {
	route := RouteOf(r)
	a := all[route]
	if a == nil {
		a = &RouteAgg{Route: route}
		all[route] = a
	}
	if b := BackendOf(r); b != "" {
		a.Backend = b
	}
	a.Add(r)
	a.Reasons = nil
}

// CapRoutes 与 CapCallers 同一个办法：按请求数从多到少（相同按名字）留前 max 条，其余并成一项并数出并了几条。
// 没有匹配到路由的那一项总是留着，不占名额。
func CapRoutes(all map[string]*RouteAgg, max int) (kept []RouteAgg, other *RouteAgg, merged int) {
	list := make([]RouteAgg, 0, len(all))
	for _, a := range all {
		if a.Route != "" {
			list = append(list, *a)
		}
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].N != list[j].N {
			return list[i].N > list[j].N
		}
		return list[i].Route < list[j].Route
	})
	if len(list) > max {
		other = &RouteAgg{}
		for _, a := range list[max:] {
			other.Merge(a.Agg)
		}
		list, merged = list[:max], len(list)-max
	}
	if none := all[""]; none != nil {
		list = append(list, *none)
	}
	return list, other, merged
}

// StatsLine 是计数文件（<池>/<日期>.stats.jsonl）里的一行：一分钟的格子或一小时的调用方表与路由表。
// 一行一个 JSON，N 是文件内的序号（从 1 起，连续）：缺一行、多一行、写了一半都看得出来，见 filestore。
// 同一个格子写了两次（重算）时，后写的算数。
type StatsLine struct {
	Seq  int64  `json:"n"`
	Kind string `json:"k"` // StatsMinute 或 StatsHour
	At   string `json:"t"` // MinuteLayout 或 HourLayout
	// Listened 只有分钟格子有：这一分钟里 gateway-logd 在听的毫秒数（0 到 60000）；-1 是不知道（从日志重建、没有存活记录）。
	Listened int64 `json:"l,omitempty"`
	// Backends 只有分钟格子有：每个后端一项，按后端名排序；没有请求的分钟没有。
	Backends []BackendAgg `json:"b,omitempty"`
	// Callers、Other、Merged 只有小时格子有：留下的调用方、并进「其它」的合计、并了几个。
	Callers []CallerAgg `json:"c,omitempty"`
	Other   *CallerAgg  `json:"o,omitempty"`
	Merged  int         `json:"m,omitempty"`
	// Routes、RoutesOther、RoutesMerged 只有小时格子有，同样的三样，按路由数。有请求的小时总有 Routes（没有匹配到路由的也是一项）；
	// 有调用方表而没有它的，是还不会按路由数的版本写的（HasRoutes）。
	Routes       []RouteAgg `json:"r,omitempty"`
	RoutesOther  *RouteAgg  `json:"ro,omitempty"`
	RoutesMerged int        `json:"rm,omitempty"`
}

// HasRoutes 为假：这个小时格子有请求，但写它的版本没有按路由数。分钟格子总是真。
func (l StatsLine) HasRoutes() bool {
	return l.Kind != StatsHour || len(l.Routes) > 0 || (len(l.Callers) == 0 && l.Other == nil)
}

const (
	// StatsMinuteMS 是一整分钟的毫秒数。
	StatsMinuteMS = int64(60_000)
	StatsMinute   = "m"
	StatsHour     = "h"
	// StatsVersion 写在存活标记里，直方图的档位或计数文件的形状变了就加一。
	StatsVersion = 1
)

// Total 是一个分钟格子里所有后端的合计。
func (l StatsLine) Total() Agg {
	var t Agg
	for _, b := range l.Backends {
		t.Merge(b.Agg)
	}
	return t
}

// SortBackends 把后端项排成固定的先后：有名字的按名字，没有后端的那一项最后。
func SortBackends(b []BackendAgg) {
	sort.Slice(b, func(i, j int) bool {
		if b[i].NoBackend != b[j].NoBackend {
			return !b[i].NoBackend
		}
		return strings.Compare(b[i].Backend, b[j].Backend) < 0
	})
}

// StatsDay 是读出来的一个计数文件。
type StatsDay struct {
	// Exists：文件在不在。
	Exists bool
	// Lines 是读得懂的行，按文件里的先后。同一个格子出现两次时两行都在，后一行算数（由读的一方合）。
	Lines []StatsLine
	// Damaged：有读不懂的行（包括末尾没写完的半行）、序号接不上、格子的时刻不属于这个文件的日期。读得懂的行仍在 Lines 里。
	Damaged bool
	Why     string
	// LastSeq 是读得懂的行里最大的序号。
	LastSeq int64
}

// Alive 是存活标记（<目录>/_logd/alive.json），gateway-logd 每隔几秒写一次。控制台读它：时间戳比现在早得多，就是 logd 没在跑。
type Alive struct {
	V int `json:"v"`
	// At 是最近一次写它的时刻；Started 是这个进程起来的时刻。
	At      string `json:"at"`
	Started string `json:"started"`
	PID     int    `json:"pid"`
	// LastLine 是每个池最后一行是什么时候收到的（RFC 3339）。没收到过的池没有。它只是一条信息：
	// 池很久没有行，可能是真的没有流量，也可能是那个池的日志路径断了，从这里分不出来。
	LastLine map[string]string `json:"last_line"`
	// Listened 是还没落盘的分钟里 logd 在听的毫秒数（分钟 -> 毫秒）。logd 重启后用它补上崩溃前那几分钟「在听」的记录。
	Listened map[string]int64 `json:"listened,omitempty"`
}

// Pending 是还没定下来的分钟与小时（<目录>/_logd/pending.json）：截至 ComputedAt 从日志算出来的值，之后还会变
// （一条请求要等它的判定行与网关行凑齐，窗口是 5 分钟）。SettledUntil 之前的分钟已经落盘，在计数文件里。
type Pending struct {
	V            int                    `json:"v"`
	ComputedAt   string                 `json:"computed_at"`
	SettledUntil string                 `json:"settled_until"`
	Pools        map[string]PendingPool `json:"pools"`
}

// PendingPool 是一个池的未定下来的格子：序号 n 没有意义（0）。
type PendingPool struct {
	Minutes []StatsLine `json:"minutes,omitempty"`
	Hours   []StatsLine `json:"hours,omitempty"`
}
