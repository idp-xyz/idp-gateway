// Package tokenbucket 是进程内令牌桶的机制：桶的算术、带键数上限的键表、
// 「先把命中的规则都查完、再一起扣」这一步。出站的 gateway-authz（ADR-0017）和入口池的
// gateway-limiter（ADR-0028）共用它；两边各自决定规则长什么样、怎么匹配、键由哪些维度拼成，
// 这些不在这里。
package tokenbucket

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"sync"
	"time"
)

// KeyCap 是进程内桶的个数上限。超过之后先丢掉闲置的，还多就丢最久没用的，一次丢到 LowWater。
// 被丢掉的键下一次请求会拿到满的新桶，所以这是内存上限，不是跨重启的精确配额；
// 表的大小在 LowWater 与 KeyCap（加上一次请求新建的几只）之间。
const KeyCap = 8192

// LowWater 是越过 KeyCap 之后一次回收到的个数（KeyCap 的 7/8）。回收有代价（一遍扫描加一次排序，都在锁里），
// 回收到上限正下方的话，之后每来一个新键都要再回收一次；回收到低水位，这个代价约每 KeyCap/8 个新键才付一次。
const LowWater = KeyCap / 8 * 7

// MaxWindowSeconds 是窗口的上限，一天。
const MaxWindowSeconds = 86400

// tokenEpsilon 用来吸收浮点误差：整数次补充之后，差一丁点不到 1 的余额仍算有一个令牌。
const tokenEpsilon = 1e-9

// Spec 是一条规则里和桶有关的三个数。ADR-0017 对它们的含义：补充速率始终是 MaxRequests/WindowSeconds；
// Burst 为 0 表示不单独给出，容量就是 MaxRequests；给出时容量取 Burst，且必须在 1 和 MaxRequests 之间。
type Spec struct {
	ID            string
	MaxRequests   int
	WindowSeconds int
	Burst         int
}

// Capacity 是桶的容量。
func (s Spec) Capacity() int {
	if s.Burst > 0 {
		return s.Burst
	}
	return s.MaxRequests
}

// CheckID 拒绝空的和重复的规则 id，并把这个 id 记进 seen。
func CheckID(seen map[string]struct{}, id string) error {
	if id == "" {
		return errors.New("quota rule has an empty id")
	}
	if _, ok := seen[id]; ok {
		return fmt.Errorf("quota rule %q is duplicated", id)
	}
	seen[id] = struct{}{}
	return nil
}

// Validate 拒绝越界的数字。它不查 id：id 的空与重复由 CheckID 管，两边各自决定先后。
func (s Spec) Validate() error {
	if s.MaxRequests < 1 {
		return fmt.Errorf("quota rule %q: max_requests must be at least 1", s.ID)
	}
	if s.WindowSeconds < 1 || s.WindowSeconds > MaxWindowSeconds {
		return fmt.Errorf("quota rule %q: window_seconds must be between 1 and 86400", s.ID)
	}
	if s.Burst < 0 || s.Burst > s.MaxRequests {
		return fmt.Errorf("quota rule %q: burst must be omitted or between 1 and max_requests", s.ID)
	}
	return nil
}

// Hit 是一次请求命中的一条规则：Rule 是它在构造 Table 时那张 Spec 列表里的下标，
// Key 是这条规则对这次请求的桶键（由调用方拼，同一个键共用一个桶）。
type Hit struct {
	Rule int
	Key  string
}

// Table 是一组令牌桶。规则在构造之后不变；每个键一个桶，由互斥锁保护。
//
// 一次请求要过全部命中的规则：先在锁里看完，再一起扣。被第二条规则拒绝时，第一条的桶不动。
// 多条规则同时拒绝时，等待时间取其中最大的，并且至少 1 秒。
type Table struct {
	mu      sync.Mutex
	rules   []compiled
	buckets map[string]*bucket
	idleFor time.Duration
}

type compiled struct {
	capacity      float64
	rate          float64
	maxRequests   int
	windowSeconds int
}

type bucket struct {
	rule     int // 建桶时命中的规则下标；只给 Usage 读，扣费不看它
	tokens   float64
	updated  time.Time
	lastUsed time.Time
}

// NewTable 校验每条 Spec 的数字并编译。id 的唯一性不在这里查（见 CheckID）。
func NewTable(specs []Spec) (*Table, error) {
	rules := make([]compiled, len(specs))
	maxWindow := 1
	for i, spec := range specs {
		if err := spec.Validate(); err != nil {
			return nil, err
		}
		if spec.WindowSeconds > maxWindow {
			maxWindow = spec.WindowSeconds
		}
		rules[i] = compiled{
			capacity:      float64(spec.Capacity()),
			rate:          float64(spec.MaxRequests) / float64(spec.WindowSeconds),
			maxRequests:   spec.MaxRequests,
			windowSeconds: spec.WindowSeconds,
		}
	}
	return &Table{
		rules:   rules,
		buckets: make(map[string]*bucket),
		idleFor: time.Duration(maxWindow) * time.Second * 2,
	}, nil
}

// Len 是此刻的桶数。
func (t *Table) Len() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.buckets)
}

// Charge 报告 now 这一刻 hits 里的规则是否都还有令牌；都有才各扣一个。拒绝时 retryAfterSeconds 至少为 1。
// hits 为空时放行，也不创建桶（但仍会在超过键上限时回收）。
func (t *Table) Charge(now time.Time, hits []Hit) (allowed bool, retryAfterSeconds int) {
	allowed, retryAfterSeconds, _ = t.ChargeReport(now, hits)
	return allowed, retryAfterSeconds
}

// ChargeReport 与 Charge 相同，拒绝时另外给出等得最久的那条规则的下标（日志要写是哪条规则拒绝的）；
// 放行时是 -1。
func (t *Table) ChargeReport(now time.Time, hits []Hit) (allowed bool, retryAfterSeconds int, refusedBy int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.sweep(now)

	charges := make([]*bucket, 0, len(hits))
	denied := false
	retry := 0
	refused := -1
	for _, hit := range hits {
		rule := &t.rules[hit.Rule]
		b := t.bucket(now, rule, hit.Rule, hit.Key)
		b.refill(now, rule.capacity, rule.rate)
		b.lastUsed = now
		if b.tokens < 1-tokenEpsilon {
			denied = true
			if wait := retryAfter(b.tokens, rule); wait > retry || refused < 0 {
				retry, refused = wait, hit.Rule
			}
			continue
		}
		charges = append(charges, b)
	}
	if denied {
		if retry < 1 {
			retry = 1
		}
		return false, retry, refused
	}
	for _, b := range charges {
		b.tokens -= 1
		if b.tokens < 0 {
			b.tokens = 0
		}
	}
	return true, 0, -1
}

func (t *Table) bucket(now time.Time, rule *compiled, index int, key string) *bucket {
	b := t.buckets[key]
	if b == nil {
		b = &bucket{rule: index, tokens: rule.capacity, updated: now, lastUsed: now}
		t.buckets[key] = b
	}
	return b
}

func (b *bucket) refill(now time.Time, capacity, rate float64) {
	if now.After(b.updated) {
		elapsed := now.Sub(b.updated).Seconds()
		b.tokens += elapsed * rate
		b.updated = now
	}
	if b.tokens > capacity {
		b.tokens = capacity
	}
	if b.tokens < 0 {
		b.tokens = 0
	}
}

// retryAfter 是凑够 1 个令牌还要多少秒，向上取整，至少 1。
// 用窗口和上限来算，避免先把速率收成不精确的小数再除掉。
func retryAfter(tokens float64, rule *compiled) int {
	if tokens < 0 {
		tokens = 0
	}
	deficit := 1 - tokens
	if deficit <= tokenEpsilon || rule.maxRequests < 1 {
		return 1
	}
	seconds := math.Ceil(deficit * float64(rule.windowSeconds) / float64(rule.maxRequests))
	if math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds < 1 {
		return 1
	}
	if seconds > MaxWindowSeconds {
		return MaxWindowSeconds
	}
	return int(seconds)
}

// sweep 在桶的数量超过上限时回收。先丢闲置超过两个最长窗口的，还多就丢最久没用的，一遍丢到 LowWater。
// 不是丢到刚好 KeyCap：那样越过上限之后每个新键都要再扫一遍、再排一次序（都在锁里），实测每个新键约 1 毫秒，
// 20 万个不同的键要几分钟。丢到低水位，这个代价约每 KeyCap/8 个新键才付一次。最后使用时间相同的按键名定先后，结果是确定的。
func (t *Table) sweep(now time.Time) {
	if len(t.buckets) <= KeyCap {
		return
	}
	cutoff := now.Add(-t.idleFor)
	for key, b := range t.buckets {
		if !b.lastUsed.After(cutoff) {
			delete(t.buckets, key)
		}
	}
	if len(t.buckets) <= KeyCap {
		return
	}
	type aged struct {
		key  string
		when time.Time
	}
	order := make([]aged, 0, len(t.buckets))
	for key, b := range t.buckets {
		order = append(order, aged{key: key, when: b.lastUsed})
	}
	sort.Slice(order, func(i, j int) bool {
		if order[i].when.Equal(order[j].when) {
			return order[i].key < order[j].key
		}
		return order[i].when.Before(order[j].when)
	})
	extra := len(t.buckets) - LowWater
	for i := 0; i < extra; i++ {
		delete(t.buckets, order[i].key)
	}
}
