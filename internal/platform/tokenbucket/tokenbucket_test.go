package tokenbucket

import (
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"
)

var t0 = time.Unix(1_700_000_000, 0)

func mustTable(t *testing.T, specs ...Spec) *Table {
	t.Helper()
	table, err := NewTable(specs)
	if err != nil {
		t.Fatal(err)
	}
	return table
}

func TestSpecValidate(t *testing.T) {
	cases := map[string]struct {
		spec Spec
		ok   bool
	}{
		"好":          {Spec{ID: "a", MaxRequests: 10, WindowSeconds: 1}, true},
		"burst 等于上限": {Spec{ID: "a", MaxRequests: 10, WindowSeconds: 1, Burst: 10}, true},
		"burst 超过上限": {Spec{ID: "a", MaxRequests: 10, WindowSeconds: 1, Burst: 11}, false},
		"burst 为负":   {Spec{ID: "a", MaxRequests: 10, WindowSeconds: 1, Burst: -1}, false},
		"上限为 0":      {Spec{ID: "a", MaxRequests: 0, WindowSeconds: 1}, false},
		"窗口为 0":      {Spec{ID: "a", MaxRequests: 1, WindowSeconds: 0}, false},
		"窗口一天":       {Spec{ID: "a", MaxRequests: 1, WindowSeconds: 86400}, true},
		"窗口超过一天":     {Spec{ID: "a", MaxRequests: 1, WindowSeconds: 86401}, false},
	}
	for name, tc := range cases {
		if err := tc.spec.Validate(); (err == nil) != tc.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestCheckID(t *testing.T) {
	seen := map[string]struct{}{}
	if err := CheckID(seen, ""); err == nil {
		t.Error("空 id 被接受")
	}
	if err := CheckID(seen, "a"); err != nil {
		t.Fatal(err)
	}
	if err := CheckID(seen, "a"); err == nil {
		t.Error("重复 id 被接受")
	}
}

func TestRefillAndBurst(t *testing.T) {
	// 每秒 1 个，容量 3（burst）：先用光 3 个，之后每秒回 1 个，攒不过 3 个。
	table := mustTable(t, Spec{ID: "a", MaxRequests: 60, WindowSeconds: 60, Burst: 3})
	hits := []Hit{{Rule: 0, Key: "k"}}
	for i := 0; i < 3; i++ {
		if ok, _ := table.Charge(t0, hits); !ok {
			t.Fatalf("第 %d 次被拒", i+1)
		}
	}
	ok, retry := table.Charge(t0, hits)
	if ok || retry != 1 {
		t.Fatalf("第 4 次：ok=%v retry=%d", ok, retry)
	}
	if ok, _ := table.Charge(t0.Add(time.Second), hits); !ok {
		t.Fatal("过 1 秒仍无令牌")
	}
	if ok, _ := table.Charge(t0.Add(time.Second), hits); ok {
		t.Fatal("过 1 秒只回 1 个")
	}
	// 隔很久也只回到容量。
	later := t0.Add(time.Hour)
	for i := 0; i < 3; i++ {
		if ok, _ := table.Charge(later, hits); !ok {
			t.Fatalf("隔了一小时第 %d 次被拒", i+1)
		}
	}
	if ok, _ := table.Charge(later, hits); ok {
		t.Fatal("容量被 burst 之外撑大了")
	}
}

func TestChargeIsCheckThenCharge(t *testing.T) {
	table := mustTable(t, Spec{ID: "wide", MaxRequests: 10, WindowSeconds: 10}, Spec{ID: "narrow", MaxRequests: 1, WindowSeconds: 100})
	both := []Hit{{Rule: 0, Key: "w"}, {Rule: 1, Key: "n"}}
	if ok, _, _ := table.ChargeReport(t0, both); !ok {
		t.Fatal("第一次被拒")
	}
	ok, retry, refused := table.ChargeReport(t0, both)
	if ok || refused != 1 || retry != 100 {
		t.Fatalf("第二次：ok=%v retry=%d refused=%d", ok, retry, refused)
	}
	// 窄规则拒绝的那一次没有扣宽规则：宽规则还剩 9 个。
	wide := []Hit{{Rule: 0, Key: "w"}}
	for i := 0; i < 9; i++ {
		if ok, _ := table.Charge(t0, wide); !ok {
			t.Fatalf("宽规则第 %d 次被拒：被拒的请求扣了它", i+1)
		}
	}
	if ok, _ := table.Charge(t0, wide); ok {
		t.Fatal("宽规则多出了令牌")
	}
}

func TestLongestRetryWins(t *testing.T) {
	table := mustTable(t, Spec{ID: "fast", MaxRequests: 1, WindowSeconds: 2}, Spec{ID: "slow", MaxRequests: 1, WindowSeconds: 30})
	both := []Hit{{Rule: 0, Key: "f"}, {Rule: 1, Key: "s"}}
	table.Charge(t0, both)
	ok, retry, refused := table.ChargeReport(t0, both)
	if ok || retry != 30 || refused != 1 {
		t.Fatalf("ok=%v retry=%d refused=%d", ok, retry, refused)
	}
}

func TestNoHitsAllowsWithoutBuckets(t *testing.T) {
	table := mustTable(t, Spec{ID: "a", MaxRequests: 1, WindowSeconds: 1})
	if ok, _ := table.Charge(t0, nil); !ok || table.Len() != 0 {
		t.Fatalf("ok=%v buckets=%d", ok, table.Len())
	}
}

func TestBucketsStayUnderTheCap(t *testing.T) {
	table := mustTable(t, Spec{ID: "a", MaxRequests: 1, WindowSeconds: 60})
	for i := 0; i < KeyCap+1000; i++ {
		table.Charge(t0.Add(time.Duration(i)*time.Millisecond), []Hit{{Rule: 0, Key: strconv.Itoa(i)}})
	}
	if n := table.Len(); n > KeyCap+1 {
		t.Fatalf("桶有 %d 只，上限是 %d", n, KeyCap)
	}
}

func TestConcurrentChargesNeverExceedCapacity(t *testing.T) {
	table := mustTable(t, Spec{ID: "a", MaxRequests: 50, WindowSeconds: 3600})
	var wg sync.WaitGroup
	var mu sync.Mutex
	granted := 0
	for i := 0; i < 200; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if ok, _ := table.Charge(t0, []Hit{{Rule: 0, Key: "k"}}); ok {
				mu.Lock()
				granted++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if granted != 50 {
		t.Fatalf("放行了 %d 次，应为 50", granted)
	}
}

// 超过上限后一次回收到低水位（KeyCap 的 7/8），不是每来一个新键都回收一遍。
func TestSweepTrimsToTheLowWaterMarkInOnePass(t *testing.T) {
	table := mustTable(t, Spec{ID: "a", MaxRequests: 1, WindowSeconds: 60})
	for i := 0; i <= KeyCap; i++ { // KeyCap+1 个键，最后一个让表越过上限
		table.Charge(t0.Add(time.Duration(i)*time.Microsecond), []Hit{{Rule: 0, Key: fmt.Sprintf("k%06d", i)}})
	}
	if n := table.Len(); n != KeyCap+1 {
		t.Fatalf("还没回收过，桶应有 %d 只，实际 %d", KeyCap+1, n)
	}
	table.Charge(t0.Add(time.Second), []Hit{{Rule: 0, Key: "next"}})
	if n := table.Len(); n != LowWater+1 {
		t.Fatalf("回收后应是低水位 %d 加新来的一只，实际 %d", LowWater, n)
	}
	// 丢的是最久没用的：k000000 … 之后的都没了，最近用过的还在。
	if _, ok := table.buckets["k000000"]; ok {
		t.Fatal("最久没用的键应已被丢掉")
	}
	if _, ok := table.buckets[fmt.Sprintf("k%06d", KeyCap)]; !ok {
		t.Fatal("最近用过的键应还在")
	}
}

// 最后使用时间相同的键按键名定先后（键名小的先丢），结果与 map 遍历顺序无关。
func TestSweepTieBreaksByKey(t *testing.T) {
	table := mustTable(t, Spec{ID: "a", MaxRequests: 1, WindowSeconds: 60})
	for i := 0; i <= KeyCap; i++ {
		table.Charge(t0, []Hit{{Rule: 0, Key: fmt.Sprintf("k%06d", i)}})
	}
	table.Charge(t0, []Hit{{Rule: 0, Key: "z-next"}})
	drop := KeyCap + 1 - LowWater
	for i := 0; i < KeyCap+1; i++ {
		_, ok := table.buckets[fmt.Sprintf("k%06d", i)]
		if want := i >= drop; ok != want {
			t.Fatalf("k%06d: 在表里=%v，应为 %v", i, ok, want)
		}
	}
}

// 回归：越过上限之后，每个新键都做一次整表排序，20 万个不同的键要几分钟。
// 现在每约 KeyCap/8 个新键才回收一次。界取得很宽，只防数量级的回归（旧实现 2 万个键就要 13 秒、20 万个按比例约 200 秒，新实现 20 万个约 0.4 秒）。
func TestManyDistinctKeysAreCheap(t *testing.T) {
	const keys = 200_000
	table := mustTable(t, Spec{ID: "a", MaxRequests: 1, WindowSeconds: 3600})
	names := make([]string, keys)
	for i := range names {
		names[i] = fmt.Sprintf("k%07d", i)
	}
	start := time.Now()
	for i, name := range names {
		table.Charge(t0.Add(time.Duration(i)*time.Microsecond), []Hit{{Rule: 0, Key: name}})
	}
	elapsed := time.Since(start)
	t.Logf("%d 个不同的键，用时 %v，桶 %d 只", keys, elapsed, table.Len())
	if elapsed > 5*time.Second {
		t.Fatalf("%d 个不同的键用了 %v", keys, elapsed)
	}
	if n := table.Len(); n > KeyCap+1 {
		t.Fatalf("桶有 %d 只，上限是 %d", n, KeyCap)
	}
	// 最近用过的 LowWater 个键里，最后 1000 个一定还在。
	for _, name := range names[keys-1000:] {
		if _, ok := table.buckets[name]; !ok {
			t.Fatalf("最近用过的键 %s 被丢了", name)
		}
	}
}
