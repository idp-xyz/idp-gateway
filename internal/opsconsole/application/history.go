package application

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
)

// 看守的告警规则里有两类，看一次抓取算不出来：带 for:（要持续一段时间才响），和 increase(...[15m])（一段时间内增加了多少）。
// 控制台在内存里留每个池最近一小时的抓取样本，用它们算。样本只在内存里：进程重启就没了，重启之后的头一段时间
// 样本不够，「需要处理」对这两类的处理见 attention.go 的 holdFor 与 increaseOver。

// HistoryWindow 是每个池的样本留多久。比最长的 for:（5 分钟）与最长的 increase 窗口（15 分钟）都长。
const HistoryWindow = time.Hour

// historyMaxSamples 是每个池最多留多少个样本。一段「看起来没变」的样本只留头尾两个（见 record），所以平时远远
// 到不了；到得了的只有看守的状态一直在变、而且有人在飞快地轮询的情形，那时丢最旧的。
const historyMaxSamples = 2048

// KeeperSample 是对一个池的看守的一次抓取。Reachable 为假时 Status 只有 Health（unreachable），没有任何信号。
type KeeperSample struct {
	At        time.Time
	Reachable bool
	Status    domain.KeeperStatus
}

type history struct {
	mu     sync.Mutex
	byPool map[string][]KeeperSample
}

func newHistory() *history { return &history{byPool: map[string][]KeeperSample{}} }

// record 记一个样本。时钟倒退（新样本比最后一个还早）时丢掉旧的：旧的不再可信。
//
// 样本不能一律「相隔太近就顶替前一个」：总览被每 3 秒读一次时，每个新样本都顶替上一个，一段「读不到」的第一个
// 样本永远被换掉，起点被推到现在，带 for: 的规则就永远报不出来（2026-12-09 在真进程上看到）。现在是：与前一个样本
// 的状态（shape）相同的，连续的一段只留头一个和最近一个；状态变了就是新的一个头。这样每一段的起点、每一次计数的
// 变化都在，数量却不随轮询的快慢增加。
func (h *history) record(pool string, s KeeperSample) {
	h.mu.Lock()
	defer h.mu.Unlock()
	list := h.byPool[pool]
	if n := len(list); n > 0 && s.At.Before(list[n-1].At) {
		list = nil
	}
	if n := len(list); n >= 2 && list[n-2].shape() == s.shape() && list[n-1].shape() == s.shape() {
		list[n-1] = s
	} else {
		list = append(list, s)
	}
	cut := 0
	for cut < len(list)-1 && (s.At.Sub(list[cut].At) > HistoryWindow || len(list)-cut > historyMaxSamples) {
		cut++
	}
	h.byPool[pool] = append([]KeeperSample(nil), list[cut:]...)
}

// shape 是样本里「需要处理」的规则（keeperItems、counterItem）用到的那些项，拼成一个串：两个样本的 shape 相同，
// 就是说任何一条规则对它们的看法都一样。每一眼都会变的时刻（最近一眼的时刻、最近对账的时刻）不在里面。
// 规则里用到了新的项，要加在这里；history_test.go 的随机对比会在漏了的时候失败。
func (s KeeperSample) shape() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%t|%s|%s|%s", s.Reachable, s.Status.Health, s.Status.Condition, s.Status.ReconcileOutcome)
	ptr := func(label string, v any) {
		fmt.Fprintf(&b, "|%s=", label)
		switch x := v.(type) {
		case *bool:
			if x != nil {
				fmt.Fprint(&b, *x)
			}
		case *int:
			if x != nil {
				fmt.Fprint(&b, *x)
			}
		case *float64:
			if x != nil {
				fmt.Fprint(&b, *x)
			}
		case *time.Time:
			if x != nil {
				fmt.Fprint(&b, x.Unix())
			}
		}
	}
	g := s.Status.Signals
	ptr("failed", s.Status.LastLookFailed)
	ptr("whole", g.Whole)
	ptr("busy", g.Busy)
	ptr("unrepaired", g.UnrepairedAttempts)
	ptr("unfollowed", g.UnfollowedAddresses)
	ptr("starts", g.StartsTotal)
	ptr("putback", g.SnapshotsPutBackTotal)
	ptr("started", g.StartedAt)
	for _, t := range g.Tended {
		fmt.Fprintf(&b, "|%s:%t", t.Name, t.Running)
	}
	return b.String()
}

// of 给出一个池的样本，旧的在前。给的是副本。
func (h *history) of(pool string) []KeeperSample {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]KeeperSample(nil), h.byPool[pool]...)
}
