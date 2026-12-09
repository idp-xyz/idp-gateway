package tokenbucket

import (
	"math"
	"math/rand"
	"strconv"
	"sync"
	"testing"
	"time"
)

type snapshot struct {
	tokens            float64
	updated, lastUsed time.Time
	rule              int
}

func snap(t *Table) map[string]snapshot {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make(map[string]snapshot, len(t.buckets))
	for k, b := range t.buckets {
		out[k] = snapshot{b.tokens, b.updated, b.lastUsed, b.rule}
	}
	return out
}

func usageTable(t *testing.T) *Table {
	return mustTable(t,
		Spec{ID: "per-caller", MaxRequests: 10, WindowSeconds: 10},            // 1/s，容量 10
		Spec{ID: "per-backend", MaxRequests: 60, WindowSeconds: 60, Burst: 5}, // 1/s，容量 5
	)
}

// 读用量不改任何桶：tokens、updated、lastUsed 逐个相同；读的时刻晚于最后一次扣费也一样。
func TestUsageChangesNoBucket(t *testing.T) {
	table := usageTable(t)
	for i := 0; i < 40; i++ {
		table.Charge(t0.Add(time.Duration(i)*100*time.Millisecond), []Hit{{0, "a" + strconv.Itoa(i%7)}, {1, "b"}})
	}
	before := snap(table)
	for _, at := range []time.Time{t0, t0.Add(2 * time.Second), t0.Add(time.Hour), t0.Add(-time.Hour)} {
		table.Usage(at, 50)
	}
	after := snap(table)
	if len(before) != len(after) {
		t.Fatalf("桶数 %d -> %d", len(before), len(after))
	}
	for k, b := range before {
		if after[k] != b {
			t.Errorf("%q 变了：%+v -> %+v", k, b, after[k])
		}
	}
}

// 同一时刻两种算法给同一个数：读到的剩余，等于紧接着的扣费在补完之后看到的 tokens；
// 读过一遍的表与没读过的表，随后扣费的判定和各桶的数都相同。
func TestUsageAgreesWithChargeAtTheSameInstant(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	read, plain := usageTable(t), usageTable(t)
	now := t0
	for i := 0; i < 600; i++ {
		now = now.Add(time.Duration(rng.Intn(900)) * time.Millisecond)
		hits := []Hit{{0, "c" + strconv.Itoa(rng.Intn(5))}}
		if rng.Intn(3) == 0 {
			hits = append(hits, Hit{1, "b" + strconv.Itoa(rng.Intn(2))})
		}
		a1, r1 := read.Charge(now, hits)
		a2, r2 := plain.Charge(now, hits)
		if a1 != a2 || r1 != r2 {
			t.Fatalf("第 %d 步：读过的表与没读过的表判定不同：%v/%d %v/%d", i, a1, r1, a2, r2)
		}
		// 在下一次扣费的时刻之前或同一刻读用量（只读 read 这张表）。
		at := now.Add(time.Duration(rng.Intn(1500)) * time.Millisecond)
		usage := read.Usage(at, 50)
		for ri, ru := range usage {
			for _, lv := range ru.Nearest {
				// 独立算：从桶里直接按公式算一遍。
				read.mu.Lock()
				b := read.buckets[lv.Key]
				c := read.rules[ri]
				want := math.Min(c.capacity, b.tokens+math.Max(0, at.Sub(b.updated).Seconds())*c.rate)
				read.mu.Unlock()
				if lv.Remaining != want {
					t.Fatalf("剩余 %v，公式 %v", lv.Remaining, want)
				}
				// 同一刻的真扣费（对一份拷贝：两张表在 at 这一刻各扣一次同一个键）。
			}
		}
		now = at
		hit := []Hit{{0, "c" + strconv.Itoa(rng.Intn(5))}}
		before := read.Usage(now, 50)[0]
		var remaining = map[string]float64{}
		for _, lv := range before.Nearest {
			remaining[lv.Key] = lv.Remaining
		}
		a1, _ = read.Charge(now, hit)
		a2, _ = plain.Charge(now, hit)
		if a1 != a2 {
			t.Fatalf("同一刻的扣费判定不同")
		}
		if rem, ok := remaining[hit[0].Key]; ok {
			if allowed := rem >= 1-tokenEpsilon; allowed != a1 {
				t.Fatalf("剩余 %v 与判定 %v 不一致", rem, a1)
			}
		}
	}
	// 两张表最后每个桶的数一致（读过的那张没有被读改变）。
	s1, s2 := snap(read), snap(plain)
	for k, b := range s1 {
		if s2[k] != b {
			t.Errorf("%q：%+v 对 %+v", k, b, s2[k])
		}
	}
}

func TestUsageNearestOrderCapAndCounts(t *testing.T) {
	table := mustTable(t, Spec{ID: "r", MaxRequests: 100, WindowSeconds: 100}) // 1/s，容量 100
	// k0 扣 1 次，k1 扣 2 次 ... k59 扣 60 次
	for i := 0; i < 60; i++ {
		for j := 0; j <= i; j++ {
			table.Charge(t0, []Hit{{0, "k" + strconv.Itoa(i)}})
		}
	}
	u := table.Usage(t0, 5)[0]
	if u.Buckets != 60 || len(u.Nearest) != 5 {
		t.Fatalf("%d 个桶，给了 %d", u.Buckets, len(u.Nearest))
	}
	for i, lv := range u.Nearest {
		wantKey, wantRem := "k"+strconv.Itoa(59-i), float64(100-(60-i))
		if lv.Key != wantKey || lv.Remaining != wantRem || lv.Capacity != 100 || lv.SecondsToFull != 100-wantRem {
			t.Errorf("第 %d 个：%+v 应是 %s %v", i, lv, wantKey, wantRem)
		}
	}
	// 上限：要 1000 个也只给 50；要 0 个当 1。
	if got := len(table.Usage(t0, 1000)[0].Nearest); got != MaxUsagePerRule {
		t.Errorf("要 1000 个：%d", got)
	}
	if got := len(table.Usage(t0, 0)[0].Nearest); got != 1 {
		t.Errorf("要 0 个：%d", got)
	}
	// 补充：10 秒之后 k59 补回 10 个，已满的桶 SecondsToFull 是 0。
	later := table.Usage(t0.Add(10*time.Second), 1)[0].Nearest[0]
	if later.Key != "k59" || later.Remaining != 50 {
		t.Errorf("10 秒后：%+v", later)
	}
	full := table.Usage(t0.Add(1000*time.Second), 1)[0].Nearest[0]
	if full.Remaining != 100 || full.SecondsToFull != 0 {
		t.Errorf("补满：%+v", full)
	}
	// 相同的剩余按键排，结果确定。
	tie := mustTable(t, Spec{ID: "r", MaxRequests: 5, WindowSeconds: 5})
	for _, k := range []string{"z", "b", "m", "a"} {
		tie.Charge(t0, []Hit{{0, k}})
	}
	got := tie.Usage(t0, 3)[0].Nearest
	if got[0].Key != "a" || got[1].Key != "b" || got[2].Key != "m" {
		t.Errorf("%v", got)
	}
	// 没有桶的规则：空的，不是 nil 之外的东西。
	if e := mustTable(t, Spec{ID: "r", MaxRequests: 1, WindowSeconds: 1}).Usage(t0, 10)[0]; e.Buckets != 0 || len(e.Nearest) != 0 {
		t.Errorf("%+v", e)
	}
}

// 读与扣费同时跑：-race 下不报竞态，扣费的结果不因读而变（总数守恒）。
func TestUsageConcurrentWithCharges(t *testing.T) {
	table := mustTable(t, Spec{ID: "r", MaxRequests: 1000, WindowSeconds: 3600})
	var wg sync.WaitGroup
	var mu sync.Mutex
	allowed := 0
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			n := 0
			for i := 0; i < 500; i++ {
				if ok, _ := table.Charge(t0, []Hit{{0, "k" + strconv.Itoa((w*500+i)%3)}}); ok {
					n++
				}
			}
			mu.Lock()
			allowed += n
			mu.Unlock()
		}(w)
	}
	for r := 0; r < 3; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				table.Usage(t0, 50)
			}
		}()
	}
	wg.Wait()
	if allowed != 2000 {
		t.Fatalf("放行 %d 次，应是 2000（三个键各 1000 个令牌，2000 次请求里每键约 667，都在容量内）", allowed)
	}
}

// 满桶（KeyCap 个）时一次读用量要多久：这是读口让扣费路径多等的上限。不设紧阈值，只防数量级回归。
func TestUsageHoldsTheLockBriefly(t *testing.T) {
	table := mustTable(t, Spec{ID: "r", MaxRequests: 100, WindowSeconds: 100})
	rng := rand.New(rand.NewSource(1))
	for i := 0; i < KeyCap; i++ {
		for j := rng.Intn(5); j >= 0; j-- {
			table.Charge(t0, []Hit{{0, "key-" + strconv.Itoa(i)}})
		}
	}
	start := time.Now()
	for i := 0; i < 20; i++ {
		table.Usage(t0, MaxUsagePerRule)
	}
	per := time.Since(start) / 20
	t.Logf("%d 个桶，每次读用量 %v（持锁的上限，含锁外的整理）", table.Len(), per)
	if per > 20*time.Millisecond {
		t.Errorf("读一次要 %v", per)
	}
}
