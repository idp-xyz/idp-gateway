package application

import (
	"math/rand"
	"reflect"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
)

func fp[T any](v T) *T { return &v }

func randomSample(r *rand.Rand, at time.Time, prev KeeperSample, flip float64) KeeperSample {
	if r.Float64() > flip && !prev.At.IsZero() {
		s := prev
		s.At = at
		// 每一眼都变的项：不影响任何规则。
		look := fp(float64(at.Unix()))
		s.Status.Signals.LastLookUnix = look
		s.Status.LastLookAt = fp(at)
		return s
	}
	s := KeeperSample{At: at, Reachable: r.Intn(8) != 0}
	if !s.Reachable {
		s.Status = domain.KeeperStatus{Health: domain.HealthUnreachable}
		return s
	}
	st := domain.KeeperStatus{Health: domain.HealthHealthy}
	st.Condition = []string{"whole", "down", "unknown"}[r.Intn(3)]
	st.ReconcileOutcome = []string{"IN_SYNC", "UNKNOWN", "UNCONFIRMED", "RESTART_PENDING", "RESTORED"}[r.Intn(5)]
	st.LastLookFailed = fp(r.Intn(4) == 0)
	st.Signals.Whole = fp(st.Condition == "whole")
	st.Signals.Busy = fp(r.Intn(2) == 0)
	st.Signals.UnrepairedAttempts = fp(r.Intn(3))
	st.Signals.UnfollowedAddresses = fp(r.Intn(3))
	st.Signals.Tended = []domain.TendedService{{Name: "a", Running: r.Intn(3) != 0}, {Name: "b", Running: r.Intn(3) != 0}}
	base := prev.Status.Signals
	starts, putBack := 0.0, 0.0
	if base.StartsTotal != nil {
		starts = *base.StartsTotal
	}
	if base.SnapshotsPutBackTotal != nil {
		putBack = *base.SnapshotsPutBackTotal
	}
	if r.Intn(10) == 0 {
		starts++
	}
	if r.Intn(10) == 0 {
		putBack++
	}
	if r.Intn(40) == 0 { // 看守重启：计数归零
		starts, putBack = 0, 0
		st.Signals.StartedAt = fp(at)
	} else {
		st.Signals.StartedAt = fp(at.Add(-time.Hour))
	}
	st.Signals.StartsTotal, st.Signals.SnapshotsPutBackTotal = fp(starts), fp(putBack)
	st.Signals.LastLookUnix = fp(float64(at.Unix()))
	s.Status = st
	return s
}

// 随机对比：同一串抓取，一份是每个样本都留着，一份是 record 留下的；每一条带持续时间与增加量的规则对两份给出
// 同样的结果。这是 shape 漏了某一项时会失败的那个测试。
func TestThinnedHistoryGivesTheRulesTheSameAnswersAsEverySample(t *testing.T) {
	t0 := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	for seed := int64(1); seed <= 40; seed++ {
		r := rand.New(rand.NewSource(seed))
		step := time.Duration(1+r.Intn(3)) * time.Second
		flip := []float64{0.02, 0.1, 0.5}[seed%3]
		h := newHistory()
		var full []KeeperSample
		var prev KeeperSample
		for at := t0; at.Before(t0.Add(25 * time.Minute)); at = at.Add(step) {
			s := randomSample(r, at, prev, flip)
			prev = s
			full = append(full, s)
			h.record("p", s)
			// 对比点：每一步都比。
			now := at
			p := PoolOverview{Name: "p", Kind: "egress", Keeper: s.Status}
			if !s.Reachable {
				p.Keeper = domain.KeeperStatus{Health: domain.HealthUnreachable}
			}
			want := keeperItems(p, windowOf(full, now), now)
			got := keeperItems(p, h.of("p"), now)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("seed %d at %v:\n thinned %+v\n full    %+v", seed, at.Sub(t0), got, want)
			}
		}
		if n := len(h.of("p")); n > len(full) {
			t.Fatalf("seed %d: %d kept of %d", seed, n, len(full))
		}
	}
}

// windowOf：与 record 一样只留最近一小时。
func windowOf(all []KeeperSample, now time.Time) []KeeperSample {
	cut := 0
	for cut < len(all)-1 && now.Sub(all[cut].At) > HistoryWindow {
		cut++
	}
	return all[cut:]
}

// 数量有上限：一直不变的状态，轮询得再快也只留头尾两个；状态每次都变，也不超过上限。
func TestHistoryIsBoundedHoweverFastItIsPolled(t *testing.T) {
	t0 := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	h := newHistory()
	for i := 0; i < 36000; i++ { // 10 分钟，每 16 毫秒一次
		h.record("calm", KeeperSample{At: t0.Add(time.Duration(i) * 16 * time.Millisecond), Reachable: true,
			Status: domain.KeeperStatus{Health: domain.HealthHealthy}})
	}
	if n := len(h.of("calm")); n != 2 {
		t.Fatalf("calm: %d samples kept", n)
	}
	for i := 0; i < 20000; i++ {
		failed := i%2 == 0
		h.record("flap", KeeperSample{At: t0.Add(time.Duration(i) * 10 * time.Millisecond), Reachable: true,
			Status: domain.KeeperStatus{Health: domain.HealthHealthy, LastLookFailed: &failed}})
	}
	if n := len(h.of("flap")); n > historyMaxSamples {
		t.Fatalf("flap: %d samples kept, limit %d", n, historyMaxSamples)
	}
}
