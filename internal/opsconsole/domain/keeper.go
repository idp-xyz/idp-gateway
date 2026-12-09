package domain

import (
	"sort"
	"strconv"
	"strings"
	"time"
)

// Health 是总览里一个池的健康。unknown 与 stale 与 unreachable 分开：看守说「不知道」、看守的数据太旧、
// 看守根本连不上，是三件要不同对待的事，混成一个「不健康」或者沿用旧值，都会让人以为自己看到了现状。
type Health string

const (
	HealthHealthy     Health = "healthy"
	HealthUnhealthy   Health = "unhealthy"
	HealthUnknown     Health = "unknown"
	HealthStale       Health = "stale"
	HealthUnreachable Health = "unreachable"
)

// staleLooks：最近一次看已经过了几个看的间隔就算数据太旧。
const staleLooks = 5

// Release 是 idp_gateway_pool_release_info 带的那一项。
type Release struct {
	ID          string `json:"id"`
	Snapshot    string `json:"snapshot"`
	ActivatedAt string `json:"activated_at"`
}

// KeeperStatus 是从看守的指标里读出来的。指针和空串都表示「指标里没有这一项」，不是零值。
type KeeperStatus struct {
	Health           Health     `json:"health"`
	Condition        string     `json:"condition,omitempty"`
	ReconcileOutcome string     `json:"reconcile_outcome,omitempty"`
	LastReconcileAt  *time.Time `json:"last_reconcile_at,omitempty"`
	LastLookAt       *time.Time `json:"last_look_at,omitempty"`
	LastLookFailed   *bool      `json:"last_look_failed,omitempty"`
	// Release 为 nil：指标里没有发布项（看守没有历史、读不成、还没有 ACTIVE 的发布）。总览把它标成未知，
	// 而不是显示上一次看到的编号——看守自己就是这么设计的（缺项而不是旧值）。
	Release *Release `json:"release"`
	// Signals 是为「需要处理」算规则读的那些项：不进应答（应答里要给人看的在上面），只给控制台自己的规则用。
	Signals KeeperSignals `json:"-"`
}

// KeeperSignals 是看守的指标里规则（deploy/compose/idp-gateway-pool.rules.yml）与总览的「需要处理」要的项。
// 指针表示「指标里没有这一项」：没有不等于 0（Prometheus 里没有这个序列的表达式也不成立）。
type KeeperSignals struct {
	// StartedAt：idp_gateway_keeper_start_time_seconds。
	StartedAt *time.Time
	// LastLookUnix：idp_gateway_keeper_last_look_timestamp_seconds 原样（秒）。
	LastLookUnix *float64
	// LookIntervalSeconds：idp_gateway_keeper_look_interval_seconds，没有是 0。
	LookIntervalSeconds float64
	// Whole：idp_gateway_pool_condition{condition="whole"} 是不是 1；没有这个序列是 nil。
	Whole *bool
	// Busy：idp_gateway_pool_busy。
	Busy *bool
	// UnrepairedAttempts：idp_gateway_pool_unrepaired_attempts。
	UnrepairedAttempts *int
	// StartsTotal、SnapshotsPutBackTotal：两个计数。
	StartsTotal           *float64
	SnapshotsPutBackTotal *float64
	// UnfollowedAddresses：idp_gateway_pool_unfollowed_addresses；看守没有照看别的服务时没有这一项。
	UnfollowedAddresses *int
	// Tended：idp_gateway_pool_tended_running 每个服务一项，按服务名排序；没有照看别的服务时是空。
	Tended []TendedService
}

// TendedService 是看守照看的一个服务（--tend）：最近一眼结束时它的容器是不是都在跑。
type TendedService struct {
	Name    string
	Running bool
}

type sample struct {
	labels map[string]string
	value  float64
}

// ParseKeeperMetrics 读看守的 Prometheus 文本。读不懂的行略过。now 用来判断数据是不是太旧。
func ParseKeeperMetrics(text []byte, now time.Time) KeeperStatus {
	byName := map[string][]sample{}
	for _, line := range strings.Split(string(text), "\n") {
		name, labels, value, ok := parseSample(line)
		if ok {
			byName[name] = append(byName[name], sample{labels, value})
		}
	}
	one := func(name string) (float64, bool) {
		if s := byName[name]; len(s) == 1 && len(s[0].labels) == 0 {
			return s[0].value, true
		}
		return 0, false
	}
	set := func(name, label string) string {
		for _, s := range byName[name] {
			if s.value == 1 {
				return s.labels[label]
			}
		}
		return ""
	}
	status := KeeperStatus{Health: HealthUnknown}
	status.Signals = signalsOf(byName, one)
	status.Condition = set("idp_gateway_pool_condition", "condition")
	status.ReconcileOutcome = set("idp_gateway_pool_reconcile_outcome", "outcome")
	if v, ok := one("idp_gateway_pool_last_reconcile_timestamp_seconds"); ok && v > 0 {
		t := time.Unix(int64(v), 0).UTC()
		status.LastReconcileAt = &t
	}
	if v, ok := one("idp_gateway_keeper_last_look_timestamp_seconds"); ok && v > 0 {
		t := time.Unix(int64(v), 0).UTC()
		status.LastLookAt = &t
	}
	if v, ok := one("idp_gateway_keeper_last_look_failed"); ok {
		failed := v == 1
		status.LastLookFailed = &failed
	}
	if s := byName["idp_gateway_pool_release_info"]; len(s) == 1 && s[0].value == 1 {
		status.Release = &Release{ID: s[0].labels["id"], Snapshot: s[0].labels["snapshot"], ActivatedAt: s[0].labels["activated_at"]}
	}
	switch {
	case status.Condition == "" || status.Condition == "unknown":
	case status.Condition != "whole":
		status.Health = HealthUnhealthy
	default:
		status.Health = HealthHealthy
		interval, _ := one("idp_gateway_keeper_look_interval_seconds")
		if status.LastLookAt != nil && interval > 0 && now.Sub(*status.LastLookAt) > time.Duration(staleLooks*interval*float64(time.Second)) {
			status.Health = HealthStale
		}
	}
	return status
}

func signalsOf(byName map[string][]sample, one func(string) (float64, bool)) KeeperSignals {
	var sig KeeperSignals
	if v, ok := one("idp_gateway_keeper_start_time_seconds"); ok && v > 0 {
		at := time.Unix(int64(v), 0).UTC()
		sig.StartedAt = &at
	}
	if v, ok := one("idp_gateway_keeper_last_look_timestamp_seconds"); ok {
		sig.LastLookUnix = &v
	}
	sig.LookIntervalSeconds, _ = one("idp_gateway_keeper_look_interval_seconds")
	for _, s := range byName["idp_gateway_pool_condition"] {
		if s.labels["condition"] == "whole" {
			whole := s.value == 1
			sig.Whole = &whole
		}
	}
	if v, ok := one("idp_gateway_pool_busy"); ok {
		busy := v == 1
		sig.Busy = &busy
	}
	if v, ok := one("idp_gateway_pool_unrepaired_attempts"); ok {
		n := int(v)
		sig.UnrepairedAttempts = &n
	}
	if v, ok := one("idp_gateway_pool_starts_total"); ok {
		sig.StartsTotal = &v
	}
	if v, ok := one("idp_gateway_pool_snapshots_put_back_total"); ok {
		sig.SnapshotsPutBackTotal = &v
	}
	if v, ok := one("idp_gateway_pool_unfollowed_addresses"); ok {
		n := int(v)
		sig.UnfollowedAddresses = &n
	}
	for _, s := range byName["idp_gateway_pool_tended_running"] {
		if name := s.labels["service"]; name != "" {
			sig.Tended = append(sig.Tended, TendedService{Name: name, Running: s.value == 1})
		}
	}
	sort.Slice(sig.Tended, func(i, j int) bool { return sig.Tended[i].Name < sig.Tended[j].Name })
	return sig
}

func parseSample(line string) (name string, labels map[string]string, value float64, ok bool) {
	line = strings.TrimSpace(line)
	if line == "" || line[0] == '#' {
		return
	}
	end := strings.IndexAny(line, "{ ")
	if end < 0 {
		return
	}
	name = line[:end]
	rest := line[end:]
	labels = map[string]string{}
	if rest[0] == '{' {
		i := 1
		for i < len(rest) && rest[i] != '}' {
			eq := strings.IndexByte(rest[i:], '=')
			if eq < 0 || i+eq+1 >= len(rest) || rest[i+eq+1] != '"' {
				return "", nil, 0, false
			}
			key := rest[i : i+eq]
			j := i + eq + 2
			var b strings.Builder
			for j < len(rest) && rest[j] != '"' {
				if rest[j] == '\\' && j+1 < len(rest) {
					j++
					if rest[j] == 'n' {
						b.WriteByte('\n')
						j++
						continue
					}
				}
				b.WriteByte(rest[j])
				j++
			}
			if j >= len(rest) {
				return "", nil, 0, false
			}
			labels[strings.TrimLeft(key, ", ")] = b.String()
			i = j + 1
		}
		if i >= len(rest) {
			return "", nil, 0, false
		}
		rest = rest[i+1:]
	}
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return "", nil, 0, false
	}
	v, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return "", nil, 0, false
	}
	return name, labels, v, true
}
