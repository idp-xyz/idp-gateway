package application

import (
	"context"
	"math"
	"sort"
	"sync"
	"time"

	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
)

// 总览的「需要处理」（ADR-0032 决策 5）：后端只给种类（Kind）、级别、持续了多久（Since）和事实（Facts），
// 不给中文的话；话由页面按 Kind 写。看守的八条告警规则（deploy/compose/idp-gateway-pool.rules.yml）一条一种，
// 条件、阈值、for: 照规则；另有上游地址没跟上、看守照看的服务没在跑、证书、限流服务、封禁、看守的数据过期。

// Severity 是两级：要处理、要留意。看守规则里的 critical 对「要处理」，warning 对「要留意」。
type Severity string

const (
	SeverityAction Severity = "action"
	SeverityWatch  Severity = "watch"
)

// Kind 是一种情况的稳定名字。新增只加不改：页面按它找话，contracts/console/openapi.yaml 的枚举与它逐一相同
// （tests/contracts 核对）。
type Kind string

const (
	// 看守的八条规则，各一种。
	KindKeeperDown        Kind = "keeper_down"         // GatewayKeeperDown
	KindKeeperStalled     Kind = "keeper_stalled"      // GatewayKeeperStalled
	KindKeeperLookFailing Kind = "keeper_look_failing" // GatewayKeeperLookFailing
	KindPoolNotWhole      Kind = "pool_not_whole"      // GatewayPoolNotWhole
	KindPoolNotConfirmed  Kind = "pool_not_confirmed"  // GatewayPoolNotConfirmed
	KindPoolRestartPend   Kind = "pool_restart_pending"
	KindPoolBroughtBack   Kind = "pool_brought_back"      // GatewayPoolBroughtBack
	KindPoolSnapshotBack  Kind = "pool_snapshot_put_back" // GatewayPoolSnapshotPutBack

	// 规则之外的。
	KindKeeperStale       Kind = "keeper_stale"        // 看守的数据太旧（Health stale）
	KindUpstreamUnfollow  Kind = "upstream_unfollowed" // idp_gateway_pool_unfollowed_addresses > 0
	KindTendedDown        Kind = "tended_service_down" // idp_gateway_pool_tended_running == 0
	KindCertExpiring      Kind = "certificate_expiring"
	KindCertsUnreadable   Kind = "certificates_unreadable"
	KindLimiterDown       Kind = "limiter_unreachable"
	KindLimiterLoadFailed Kind = "limiter_limits_load_failed"
	KindBlocksStale       Kind = "blocks_stale"
	// KindLogCollectionDown：gateway-logd 的存活标记比现在早得多（或没有）。流量数字和请求查询看不到最近的东西了。
	// 它不影响转发，只是看不见，所以是 watch。
	KindLogCollectionDown Kind = "log_collection_down"
	// KindBackendErrors：最近一段时间里，放行并转给后端（出站是承运商）的请求有相当一部分出错或超时。看守看不见它：池是好的，
	// 坏的是池后面的东西。数取自 gateway-logd 的计数，与 GET /v1/stats 同源。
	KindBackendErrors Kind = "backend_errors"
	// KindDocsStale：给客户看的文档页没有跟上（ADR-0044）：一直没换成，或者写它的程序停了。转发不受影响。
	KindDocsStale Kind = "docs_stale"
)

// AllKinds 是全部种类；契约里的枚举与它相同。
var AllKinds = []Kind{
	KindKeeperDown, KindKeeperStalled, KindKeeperLookFailing, KindPoolNotWhole, KindPoolNotConfirmed, KindPoolRestartPend,
	KindPoolBroughtBack, KindPoolSnapshotBack, KindKeeperStale, KindUpstreamUnfollow, KindTendedDown, KindCertExpiring,
	KindCertsUnreadable, KindLimiterDown, KindLimiterLoadFailed, KindBlocksStale, KindLogCollectionDown,
	KindBackendErrors, KindDocsStale,
}

// 规则里的阈值。
const (
	holdKeeperDown   = time.Minute      // GatewayKeeperDown   for: 1m
	stalledAfter     = 600              // GatewayKeeperStalled time() - last_look > 600（秒）
	holdLookFailing  = 2 * time.Minute  // GatewayKeeperLookFailing for: 2m
	holdNotWhole     = 2 * time.Minute  // GatewayPoolNotWhole for: 2m
	holdNotConfirmed = 5 * time.Minute  // GatewayPoolNotConfirmed for: 5m
	holdRestartPend  = 5 * time.Minute  // GatewayPoolRestartPending for: 5m
	increaseWindow   = 15 * time.Minute // increase(...[15m])
	startedRecently  = 900              // time() - idp_gateway_keeper_start_time_seconds < 900（秒）

	certWatchDays  = 30
	certActionDays = 7
)

// 后端出错的阈值（所有者 2026-12-22 定的）：最近 15 分钟转给一个后端的请求不到 20 个时不判断；出错的占 5% 起是「要留意」，
// 20% 起是「要处理」。窗口是固定的，与页面上选的时间范围无关：同一时刻每个人看到的「需要处理」是同一份。
const (
	backendErrorsWindow      = 15 * time.Minute
	backendErrorsMinRequests = 20
	backendErrorsWatchRatio  = 0.05
	backendErrorsActionRatio = 0.20
)

// AttentionItem 是「需要处理」里的一项。同一个池同一种 Kind 只有一项。
type AttentionItem struct {
	Kind     Kind     `json:"kind"`
	Pool     string   `json:"pool"`
	Severity Severity `json:"severity"`
	// Since 是这件事已经持续到现在的起点（RFC 3339，UTC）。给不出的种类（证书、封禁个数这类读一次就知道的）没有。
	Since string `json:"since,omitempty"`
	// SinceIsLowerBound 为真：Since 只是控制台手里最早的样本，事情可能更早就开始了（控制台刚启动，或者样本只留一小时）。
	SinceIsLowerBound bool `json:"since_is_lower_bound,omitempty"`
	// Facts 是这一种情况的数与名字。键与值的含义每种在契约里写明；没有事实时是空对象。
	Facts map[string]any `json:"facts"`
}

// Attention 算出全部池的「需要处理」：要处理的在前，同级按池名，再按种类名。全部正常时是空数组，不是 null。
func (s *Service) Attention(ctx context.Context, pools []PoolOverview, now time.Time) []AttentionItem {
	out := []AttentionItem{}
	for _, p := range pools {
		out = append(out, s.attentionOf(p, now)...)
	}
	out = append(out, s.logCollectionItems(pools, now)...)
	out = append(out, s.docsItems(now)...)
	out = append(out, s.backendErrorItems(ctx, pools, now)...)
	sortAttention(out)
	return out
}

// backendErrorItems：每个池一项，facts.backends 列出过了阈值的后端，出错比例高的在前，级别取其中最重的。
// 分母是转给它的请求（判定放行、网关有应答），分子是类别 upstream_error 的：被拦下的、判定服务读不到时网关自己答的 503 都不算在后端头上。
// 计数读不出来、日志收集没在跑时不报：没有数不等于没有错，那件事由 log_collection_down 说。
func (s *Service) backendErrorItems(ctx context.Context, pools []PoolOverview, now time.Time) []AttentionItem {
	if s.Config.Stats == nil {
		return nil
	}
	from := now.Add(-backendErrorsWindow).Truncate(time.Minute)
	perPool := make([]*AttentionItem, len(pools))
	var wg sync.WaitGroup
	for i, p := range pools {
		def, ok := s.pools[p.Name]
		if !ok || def.LogRoot == "" {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			read, err := s.Config.Stats.Read(ctx, def, from, now.Truncate(time.Minute).Add(time.Minute))
			if err != nil || !read.Alive.Present || now.Sub(read.Alive.At) > s.logStaleAfter() {
				return
			}
			perPool[i] = backendErrorItem(def, domain.UpstreamErrorsByBackend(read.Minutes, from))
		}()
	}
	wg.Wait()
	var items []AttentionItem
	for _, it := range perPool {
		if it != nil {
			items = append(items, *it)
		}
	}
	return items
}

func backendErrorItem(pool domain.Pool, counts []domain.UpstreamErrors) *AttentionItem {
	severity := SeverityWatch
	var bad []map[string]any
	for _, c := range counts {
		if c.Forwarded < backendErrorsMinRequests || c.Ratio() < backendErrorsWatchRatio {
			continue
		}
		if c.Ratio() >= backendErrorsActionRatio {
			severity = SeverityAction
		}
		one := map[string]any{"backend": c.Backend, "forwarded": c.Forwarded, "errors": c.Errors, "ratio": c.Ratio()}
		if pool.IsTestBackend(c.Backend) {
			one["test"] = true
		}
		bad = append(bad, one)
	}
	if len(bad) == 0 {
		return nil
	}
	return &AttentionItem{Kind: KindBackendErrors, Pool: pool.Name, Severity: severity,
		Facts: map[string]any{"window_seconds": int(backendErrorsWindow.Seconds()), "min_requests": backendErrorsMinRequests, "backends": bad}}
}

// logCollectionItems：每个日志根目录（一个 gateway-logd）一项，pool 为空，facts.pools 是用它的池；存活标记比现在早多于 AliveStaleAfter 就报一项
// （标记在、时间太老：stale；没有这个文件：missing；读不了：unreadable）。没有配 Stats 的控制台不报。
// 一个 gateway-logd 管几个池时只有一项（pool 为空，facts.pools 列出这些池）。
func (s *Service) logCollectionItems(pools []PoolOverview, now time.Time) []AttentionItem {
	if s.Config.Stats == nil {
		return nil
	}
	// 一个 gateway-logd 一项：按日志根目录（同一个存活标记）合并，pool 为空，facts.pools 列出受影响的池。
	byRoot := map[string][]string{}
	var roots []string
	for _, p := range pools {
		def, ok := s.pools[p.Name]
		if !ok || def.LogRoot == "" {
			continue
		}
		if _, seen := byRoot[def.LogRoot]; !seen {
			roots = append(roots, def.LogRoot)
		}
		byRoot[def.LogRoot] = append(byRoot[def.LogRoot], p.Name)
	}
	staleAfter := s.logStaleAfter()
	var items []AttentionItem
	for _, root := range roots {
		alive, err := s.Config.Stats.Alive(root)
		names := byRoot[root]
		sort.Strings(names)
		item := AttentionItem{Kind: KindLogCollectionDown, Severity: SeverityWatch, Facts: map[string]any{"stale_after_seconds": int(staleAfter.Seconds()), "pools": names}}
		switch {
		case err != nil:
			item.Facts["marker"] = "unreadable"
		case !alive.Present:
			item.Facts["marker"] = "missing"
		case now.Sub(alive.At) > staleAfter:
			item.Facts["marker"] = "stale"
			item.Facts["last_alive_at"] = stamp(alive.At)
			item.Facts["seconds_since_alive"] = int64(now.Sub(alive.At).Seconds())
			item.Since = stamp(alive.At)
		default:
			continue
		}
		items = append(items, item)
	}
	return items
}

func sortAttention(out []AttentionItem) {
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Severity != b.Severity {
			return a.Severity == SeverityAction
		}
		if a.Pool != b.Pool {
			return a.Pool < b.Pool
		}
		return a.Kind < b.Kind
	})
}

func (s *Service) attentionOf(p PoolOverview, now time.Time) []AttentionItem {
	var items []AttentionItem
	seen := map[Kind]bool{}
	add := func(item AttentionItem) {
		if seen[item.Kind] { // 同一个池同一种情况只出一项
			return
		}
		seen[item.Kind] = true
		item.Pool = p.Name
		if item.Facts == nil {
			item.Facts = map[string]any{}
		}
		items = append(items, item)
	}
	if def, ok := s.pools[p.Name]; ok && def.KeeperMetricsURL != "" {
		for _, item := range keeperItems(p, s.history.of(p.Name), now) {
			add(item)
		}
	}
	for _, item := range certificateItems(p) {
		add(item)
	}
	for _, item := range limiterItems(p) {
		add(item)
	}
	return items
}

// ---- 看守 ----

func keeperItems(p PoolOverview, samples []KeeperSample, now time.Time) []AttentionItem {
	var items []AttentionItem
	put := func(kind Kind, severity Severity, hold held, facts map[string]any) {
		items = append(items, AttentionItem{Kind: kind, Severity: severity, Since: stamp(hold.since), SinceIsLowerBound: hold.lowerBound, Facts: facts})
	}
	status := p.Keeper
	sig := status.Signals

	// GatewayKeeperDown：读不到看守，持续 1 分钟。读不到时没有任何别的信号，下面的都不会成立。
	if h := holdFor(samples, func(s KeeperSample) bool { return !s.Reachable }, holdKeeperDown); h.active {
		facts := map[string]any{}
		for i := len(samples) - 1; i >= 0; i-- {
			if samples[i].Reachable {
				facts["last_reachable_at"] = stamp(samples[i].At)
				break
			}
		}
		put(KindKeeperDown, SeverityAction, h, facts)
	}
	if status.Health == domain.HealthUnreachable {
		return items
	}

	// GatewayKeeperStalled：time() - 最后一眼的时刻 > 600 秒（没有 for:）。
	if sig.LastLookUnix != nil {
		if age := float64(now.Unix()) - *sig.LastLookUnix; age > stalledAfter {
			put(KindKeeperStalled, SeverityAction, held{}, map[string]any{
				"seconds_since_last_look": int64(age), "threshold_seconds": stalledAfter,
				"last_look_at": stamp(time.Unix(int64(*sig.LastLookUnix), 0)),
			})
		}
	}
	// 看守的数据太旧（最近一眼过了 5 个看的间隔，且池是完整的）：与上一条不是一回事，它更早、更轻。
	if status.Health == domain.HealthStale {
		facts := map[string]any{"look_interval_seconds": sig.LookIntervalSeconds, "threshold_looks": 5}
		if status.LastLookAt != nil {
			facts["last_look_at"] = stamp(*status.LastLookAt)
			facts["seconds_since_last_look"] = int64(now.Sub(*status.LastLookAt).Seconds())
		}
		put(KindKeeperStale, SeverityWatch, held{}, facts)
	}
	lookFailed := func(s KeeperSample) bool {
		return s.Reachable && s.Status.LastLookFailed != nil && *s.Status.LastLookFailed
	}
	// GatewayKeeperLookFailing：最近一眼没看成，持续 2 分钟。
	if h := holdFor(samples, lookFailed, holdLookFailing); h.active {
		put(KindKeeperLookFailing, SeverityWatch, h, nil)
	}
	// GatewayPoolNotWhole：whole 是 0（含「没看成」），持续 2 分钟。
	notWhole := func(s KeeperSample) bool {
		return s.Reachable && s.Status.Signals.Whole != nil && !*s.Status.Signals.Whole
	}
	if h := holdFor(samples, notWhole, holdNotWhole); h.active {
		facts := map[string]any{"condition": status.Condition}
		if sig.Busy != nil {
			facts["busy"] = *sig.Busy
		}
		if sig.UnrepairedAttempts != nil {
			facts["unrepaired_attempts"] = *sig.UnrepairedAttempts
		}
		put(KindPoolNotWhole, SeverityAction, h, facts)
	}
	outcomeIn := func(names ...string) func(KeeperSample) bool {
		return func(s KeeperSample) bool {
			if !s.Reachable {
				return false
			}
			for _, n := range names {
				if s.Status.ReconcileOutcome == n {
					return true
				}
			}
			return false
		}
	}
	// GatewayPoolNotConfirmed：对账结局是 UNKNOWN 或 UNCONFIRMED，持续 5 分钟。
	if h := holdFor(samples, outcomeIn("UNKNOWN", "UNCONFIRMED"), holdNotConfirmed); h.active {
		put(KindPoolNotConfirmed, SeverityAction, h, map[string]any{"outcome": status.ReconcileOutcome})
	}
	// GatewayPoolRestartPending：RESTART_PENDING，持续 5 分钟。
	if h := holdFor(samples, outcomeIn("RESTART_PENDING"), holdRestartPend); h.active {
		facts := map[string]any{}
		if status.LastReconcileAt != nil {
			facts["last_reconcile_at"] = stamp(*status.LastReconcileAt)
		}
		put(KindPoolRestartPend, SeverityWatch, h, facts)
	}
	// GatewayPoolBroughtBack / GatewayPoolSnapshotPutBack：15 分钟里计数增加过，或者看守启动不到 15 分钟而计数不是 0。
	for _, c := range []struct {
		kind Kind
		get  func(domain.KeeperSignals) *float64
	}{
		{KindPoolBroughtBack, func(g domain.KeeperSignals) *float64 { return g.StartsTotal }},
		{KindPoolSnapshotBack, func(g domain.KeeperSignals) *float64 { return g.SnapshotsPutBackTotal }},
	} {
		if item, ok := counterItem(c.kind, c.get, samples, sig, now); ok {
			items = append(items, item)
		}
	}
	// 看守照看的上游：地址没跟上。没有 for:，不把它当成告警规则：它在看守下一眼就会自己修，持续了多久由 Since 说。
	if sig.UnfollowedAddresses != nil && *sig.UnfollowedAddresses > 0 {
		h := holdFor(samples, func(s KeeperSample) bool {
			g := s.Status.Signals.UnfollowedAddresses
			return s.Reachable && g != nil && *g > 0
		}, 0)
		put(KindUpstreamUnfollow, SeverityWatch, h, map[string]any{"count": *sig.UnfollowedAddresses})
	}
	// 看守照看的服务没在跑。最近一眼没看成时看守把它们一概算作没在跑，那是「没看见」，由 keeper_look_failing 说，这里不报。
	if down := tendedDown(status); len(down) > 0 {
		h := holdFor(samples, func(s KeeperSample) bool { return s.Reachable && len(tendedDown(s.Status)) > 0 }, 0)
		put(KindTendedDown, SeverityAction, h, map[string]any{"services": down})
	}
	return items
}

func tendedDown(status domain.KeeperStatus) []string {
	if status.LastLookFailed != nil && *status.LastLookFailed {
		return nil
	}
	var down []string
	for _, t := range status.Signals.Tended {
		if !t.Running {
			down = append(down, t.Name)
		}
	}
	return down
}

// counterItem 是两条「发生过」的规则：
//
//	increase(counter[15m]) > 0 or (counter > 0 and time() - idp_gateway_keeper_start_time_seconds < 900)
//
// 第一半用样本算（increaseOver）；第二半只看这一次抓取。第一半在样本不够长时只能算出控制台看到的那一段：
// 控制台启动之前发生、看守没有重启的那一次，看不出来（第二半兜住看守刚启动的情形）。
func counterItem(kind Kind, get func(domain.KeeperSignals) *float64, samples []KeeperSample, sig domain.KeeperSignals, now time.Time) (AttentionItem, bool) {
	total := get(sig)
	if total == nil {
		return AttentionItem{}, false
	}
	inc, firstAt := increaseOver(samples, get, now, increaseWindow)
	recent := *total > 0 && sig.StartedAt != nil && float64(now.Unix()-sig.StartedAt.Unix()) < startedRecently
	if inc <= 0 && !recent {
		return AttentionItem{}, false
	}
	facts := map[string]any{"total": int64(*total), "window_seconds": int(increaseWindow.Seconds()), "increase_in_window": int64(math.Round(inc))}
	item := AttentionItem{Kind: kind, Severity: SeverityWatch, Facts: facts}
	if inc > 0 {
		facts["basis"] = "increase_in_window"
		item.Since = stamp(firstAt)
	} else {
		facts["basis"] = "keeper_started_recently"
		item.Since = stamp(*sig.StartedAt)
	}
	if sig.StartedAt != nil {
		facts["keeper_started_at"] = stamp(*sig.StartedAt)
	}
	return item, true
}

// held 是 holdFor 的结果。
type held struct {
	active     bool
	since      time.Time
	lowerBound bool
}

// holdFor：条件在最近的样本上一直成立、而且已经成立了 hold 那么久吗（Prometheus 的 for:）。
//
//   - 此刻不成立：不成立。
//   - 一直成立到样本的最早一个（控制台刚启动，或样本只留一小时）：不知道它是什么时候开始的。这时照实报出，
//     Since 取最早的样本并标 lowerBound：此刻条件确实成立，只是持续了多久验证不了；不把「验证不了」当成「没有」。
//   - 成立的这一段前面有一个不成立的样本：开始的时刻是看见的。成立得够 hold 才算；不够的是「还在等」，不报。
//
// 样本之间的空隙当作条件没变（后台每 15 秒抓一次，所以空隙一般很小）。
func holdFor(samples []KeeperSample, cond func(KeeperSample) bool, hold time.Duration) held {
	n := len(samples)
	if n == 0 || !cond(samples[n-1]) {
		return held{}
	}
	start := n - 1
	for start > 0 && cond(samples[start-1]) {
		start--
	}
	since := samples[start].At
	if start == 0 {
		return held{active: true, since: since, lowerBound: true}
	}
	if samples[n-1].At.Sub(since) < hold {
		return held{}
	}
	return held{active: true, since: since}
}

// increaseOver 是 increase(counter[window]) 的近似：窗口内相邻两个样本的差之和，计数变小当作重置（重置之后的值全算增加）。
// 窗口之前最近的一个样本当作起点；没有（样本不够长）就从最早的一个样本算起，那是控制台看到的那一段。
// 返回增加了多少，和第一次看见增加的样本的时刻。
func increaseOver(samples []KeeperSample, get func(domain.KeeperSignals) *float64, now time.Time, window time.Duration) (float64, time.Time) {
	type point struct {
		at time.Time
		v  float64
	}
	var points []point
	for _, s := range samples {
		if v := get(s.Status.Signals); s.Reachable && v != nil {
			points = append(points, point{s.At, *v})
		}
	}
	from := now.Add(-window)
	base := 0
	for i, p := range points {
		if !p.at.After(from) {
			base = i
		}
	}
	var sum float64
	var first time.Time
	for i := base + 1; i < len(points); i++ {
		delta := points[i].v - points[i-1].v
		if delta < 0 {
			delta = points[i].v
		}
		if delta > 0 {
			if first.IsZero() {
				first = points[i].at
			}
			sum += delta
		}
	}
	return sum, first
}

func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// ---- 证书 ----

func certificateItems(p PoolOverview) []AttentionItem {
	var items []AttentionItem
	var soon []map[string]any
	severity := SeverityWatch
	var unreadable []string
	for _, c := range p.Certificates {
		if c.Error != "" {
			unreadable = append(unreadable, c.File)
			continue
		}
		if c.DaysLeft < certWatchDays {
			soon = append(soon, map[string]any{"file": c.File, "days_left": c.DaysLeft, "expired": c.DaysLeft < 0})
			if c.DaysLeft < certActionDays {
				severity = SeverityAction
			}
		}
	}
	if len(soon) > 0 {
		sort.SliceStable(soon, func(i, j int) bool { return soon[i]["days_left"].(int) < soon[j]["days_left"].(int) })
		items = append(items, AttentionItem{Kind: KindCertExpiring, Severity: severity, Facts: map[string]any{"certificates": soon}})
	}
	if p.CertsError != "" || len(unreadable) > 0 {
		facts := map[string]any{"directory_unreadable": p.CertsError != ""}
		if unreadable != nil {
			facts["files"] = unreadable
		}
		items = append(items, AttentionItem{Kind: KindCertsUnreadable, Severity: SeverityWatch, Facts: facts})
	}
	return items
}

// ---- 限流服务 ----

func limiterItems(p PoolOverview) []AttentionItem {
	l := p.Limiter
	if l == nil {
		return nil
	}
	if !l.Reachable {
		return []AttentionItem{{Kind: KindLimiterDown, Severity: SeverityAction}}
	}
	var items []AttentionItem
	if l.LastLoadError != nil {
		// 限流服务读额度文件失败，还在用上一份表。
		facts := map[string]any{"limits_version": l.Version}
		if m, ok := l.LastLoadError.(map[string]any); ok {
			if at, ok := m["at"].(string); ok {
				facts["at"] = at
			}
		}
		items = append(items, AttentionItem{Kind: KindLimiterLoadFailed, Severity: SeverityWatch, Facts: facts})
	}
	if l.BlocksOver7Day > 0 {
		items = append(items, AttentionItem{Kind: KindBlocksStale, Severity: SeverityWatch,
			Facts: map[string]any{"count": l.BlocksOver7Day, "older_than_days": int(StaleBlockAge.Hours() / 24), "active_blocks": l.ActiveBlocks}})
	}
	return items
}
