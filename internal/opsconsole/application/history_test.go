package application_test

import (
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/opsconsole/application"
)

// 谁每 3 秒读一次总览，带持续时间的规则也要报得出来，起点是这一段真正开始的时间（2026-12-09 在真进程上看到：
// 相隔不到 5 秒的样本互相顶替，起点被推到现在）。
func TestForRulesAreReportedWhenTheOverviewIsReadEveryThreeSeconds(t *testing.T) {
	const step = 3 * time.Second
	cases := []struct {
		name string
		kind string
		hold time.Duration
		bad  func(*metrics)
		down bool
	}{
		{"keeper down", "keeper_down", time.Minute, nil, true},
		{"look failing", "keeper_look_failing", 2 * time.Minute, func(m *metrics) { m.failed = true }, false},
		{"pool not whole", "pool_not_whole", 2 * time.Minute, func(m *metrics) { m.condition = "down" }, false},
		{"not confirmed", "pool_not_confirmed", 5 * time.Minute, func(m *metrics) { m.outcome = "UNCONFIRMED" }, false},
		{"restart pending", "pool_restart_pending", 5 * time.Minute, func(m *metrics) { m.outcome = "RESTART_PENDING" }, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			poll := func(d time.Duration, bad bool) []application.AttentionItem {
				if bad && c.down {
					e.keeper.drop("wan")
					return e.at(d)
				}
				return e.feed("wan", d, func(m *metrics) {
					if bad && c.bad != nil {
						c.bad(m)
					}
				})
			}
			start := 30 * time.Second // 条件从这一刻起成立；之前每 3 秒一次都是好的
			var firstReported time.Duration
			for d := time.Duration(0); d <= start+c.hold+time.Minute; d += step {
				items := poll(d, d >= start)
				it := find(items, application.Kind(c.kind))
				if d < start+c.hold && it != nil {
					t.Fatalf("at +%v only %v after the start: reported too early", d, d-start)
				}
				if it != nil {
					if firstReported == 0 {
						firstReported = d
					}
					// 起点是真正开始的那一次抓取：不是「现在」。
					if want := t0.Add(start).Format(time.RFC3339); it.Since != want || it.SinceIsLowerBound {
						t.Fatalf("at +%v since = %s (lower bound %v), want %s", d, it.Since, it.SinceIsLowerBound, want)
					}
				}
			}
			if firstReported == 0 || firstReported > start+c.hold+step {
				t.Fatalf("first reported at +%v, want within one poll of +%v", firstReported, start+c.hold)
			}
		})
	}
}

// 条件中途恢复一次再坏：起点是第二段的，第二段自己要满持续时间。
func TestARecoveredConditionStartsANewRunWhenPolledFast(t *testing.T) {
	const step = 3 * time.Second
	e := newEnv(t)
	bad := func(m *metrics) { m.failed = true }
	var at time.Duration
	feed := func(until time.Duration, isBad bool) []application.AttentionItem {
		var items []application.AttentionItem
		for ; at <= until; at += step {
			items = e.feed("wan", at, func(m *metrics) {
				if isBad {
					bad(m)
				}
			})
		}
		return items
	}
	feed(9*time.Second, false)
	feed(120*time.Second, true) // 第一段：从 +12 起，到 +132 满 2 分钟
	items := feed(150*time.Second, true)
	if it := find(items, "keeper_look_failing"); it == nil || it.Since != t0.Add(12*time.Second).Format(time.RFC3339) {
		t.Fatalf("first run: %+v", it)
	}
	if find(feed(160*time.Second, false), "keeper_look_failing") != nil {
		t.Fatal("recovered, but still reported")
	}
	secondStart := at // 下一次抓取就是坏的第一次
	items = feed(secondStart+60*time.Second, true)
	if find(items, "keeper_look_failing") != nil {
		t.Fatalf("the second run is one minute old: %+v", items)
	}
	items = feed(secondStart+130*time.Second, true)
	it := find(items, "keeper_look_failing")
	if it == nil || it.Since != t0.Add(secondStart).Format(time.RFC3339) || it.SinceIsLowerBound {
		t.Fatalf("second run: %+v (started at +%v)", it, secondStart)
	}
}

// 增加类的两条规则：快速轮询算出的增加量与起点和慢轮询一样。
func TestCounterIncreaseDoesNotDependOnHowFastTheOverviewIsRead(t *testing.T) {
	for _, step := range []time.Duration{time.Second, 3 * time.Second, 15 * time.Second} {
		for _, kind := range []string{"pool_brought_back", "pool_snapshot_put_back"} {
			e := newEnv(t)
			set := func(m *metrics, n int) {
				if kind == "pool_brought_back" {
					m.starts = n
				} else {
					m.putBack = n
				}
			}
			var items []application.AttentionItem
			for d := time.Duration(0); d <= 6*time.Minute; d += step {
				n := 1 // 看守已经启动一个小时：这个 1 是以前的
				if d >= 90*time.Second {
					n = 2
				}
				if d >= 3*time.Minute {
					n = 4
				}
				items = e.feed("wan", d, func(m *metrics) { set(m, n) })
			}
			it := find(items, application.Kind(kind))
			if it == nil {
				t.Fatalf("step %v %s: not reported", step, kind)
			}
			if it.Facts["increase_in_window"] != int64(3) || it.Facts["total"] != int64(4) {
				t.Fatalf("step %v %s: %+v", step, kind, it.Facts)
			}
			// 第一次看见增加的那一次抓取：+90 秒（对齐到轮询的步长）。
			first := (90*time.Second + step - 1) / step * step
			if want := t0.Add(first).Format(time.RFC3339); it.Since != want {
				t.Fatalf("step %v %s: since %s, want %s", step, kind, it.Since, want)
			}
		}
	}
}
