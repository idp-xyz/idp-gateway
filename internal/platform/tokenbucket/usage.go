package tokenbucket

import (
	"time"
)

// MaxUsagePerRule 是 Usage 每条规则最多给多少个桶。读口按它截，持锁时间由它和 KeyCap 两个常数界住。
const MaxUsagePerRule = 50

// Level 是一个桶在某一刻的水位。Remaining 是按 min(容量, tokens + 经过的秒数 × 速率) 算的，
// 与下一次 Charge 在同一时刻补完之后的值是同一个数；算它不写任何桶。
type Level struct {
	Key           string
	Remaining     float64
	Capacity      float64
	SecondsToFull float64 // 照现在的速度多久补满；已满是 0
}

// RuleUsage 是一条规则的用量：它此刻有多少个桶，和其中最接近上限（剩余最少）的几个。
type RuleUsage struct {
	Buckets int
	Nearest []Level
}

// Remaining 是 b 在 now 这一刻的水位，只读。与 refill 的算术逐项相同：
// 时间不前进（now 不晚于 updated）时不补；补完不超过容量，不低于 0。
func (b *bucket) remaining(now time.Time, capacity, rate float64) float64 {
	tokens := b.tokens
	if now.After(b.updated) {
		tokens += now.Sub(b.updated).Seconds() * rate
	}
	if tokens > capacity {
		tokens = capacity
	}
	if tokens < 0 {
		tokens = 0
	}
	return tokens
}

// Usage 在锁里走一遍所有桶，给每条规则剩余最少的至多 perRule 个（相同时按键排，结果确定）。
// 它不写任何桶，也不 sweep、不碰 lastUsed。
//
// 持锁时间：一次遍历至多 KeyCap（8192）个桶，每个一次浮点运算加一次与当前第 perRule 名的比较；
// 只有比当前最差的更靠前才做一次至多 perRule 的插入。所以持锁时间有界：桶数 × 常数加上至多
// 桶数 × perRule 次移动（perRule 至多 MaxUsagePerRule）。锁里只复制字符串头与一个浮点数，不为每个桶分配新对象。
// 扣费路径与它抢同一把锁，但等待的上限就是这一次遍历，不会因为读口被调用得多而叠加（读口一次一遍，不缓存、不后台跑）。
func (t *Table) Usage(now time.Time, perRule int) []RuleUsage {
	if perRule < 1 {
		perRule = 1
	}
	if perRule > MaxUsagePerRule {
		perRule = MaxUsagePerRule
	}
	type pick struct {
		key       string
		remaining float64
	}
	picks := make([][]pick, len(t.rules))
	out := make([]RuleUsage, len(t.rules))
	t.mu.Lock()
	for key, b := range t.buckets {
		if b.rule < 0 || b.rule >= len(t.rules) {
			continue
		}
		rule := &t.rules[b.rule]
		out[b.rule].Buckets++
		rem := b.remaining(now, rule.capacity, rule.rate)
		list := picks[b.rule]
		if len(list) >= perRule {
			worst := list[len(list)-1]
			if rem > worst.remaining || (rem == worst.remaining && key >= worst.key) {
				continue
			}
		} else {
			list = append(list, pick{})
		}
		// 插入：list 末位是空位（已满时覆盖最差的那个）。
		i := len(list) - 1
		for i > 0 && (list[i-1].remaining > rem || (list[i-1].remaining == rem && list[i-1].key > key)) {
			list[i] = list[i-1]
			i--
		}
		list[i] = pick{key: key, remaining: rem}
		picks[b.rule] = list
	}
	t.mu.Unlock()
	for i := range out {
		rule := &t.rules[i]
		for _, p := range picks[i] {
			toFull := 0.0
			if p.remaining < rule.capacity {
				toFull = (rule.capacity - p.remaining) / rule.rate
			}
			out[i].Nearest = append(out[i].Nearest, Level{Key: p.key, Remaining: p.remaining, Capacity: rule.capacity, SecondsToFull: toFull})
		}
	}
	return out
}
