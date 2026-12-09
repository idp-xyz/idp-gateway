package application

import (
	"sync"
	"time"

	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
)

// 看守的告警规则里有两类，看一次抓取算不出来：带 for:（要持续一段时间才响），和 increase(...[15m])（一段时间内增加了多少）。
// 控制台在内存里留每个池最近一小时的抓取样本，用它们算。样本只在内存里：进程重启就没了，重启之后的头一段时间
// 样本不够，「需要处理」对这两类的处理见 attention.go 的 holdFor 与 increaseOver。

// HistoryWindow 是每个池的样本留多久。比最长的 for:（5 分钟）与最长的 increase 窗口（15 分钟）都长。
const HistoryWindow = time.Hour

// historyMinGap：两次抓取不到这么久，后一次顶替前一次（时间记新的）。总览被反复刷新时样本不会无限增多：
// 一个池一小时至多 720 个。
const historyMinGap = 5 * time.Second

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
func (h *history) record(pool string, s KeeperSample) {
	h.mu.Lock()
	defer h.mu.Unlock()
	list := h.byPool[pool]
	if n := len(list); n > 0 {
		last := list[n-1].At
		switch {
		case s.At.Before(last):
			list = nil
		case s.At.Sub(last) < historyMinGap:
			list = list[:n-1]
		}
	}
	list = append(list, s)
	cut := 0
	for cut < len(list)-1 && s.At.Sub(list[cut].At) > HistoryWindow {
		cut++
	}
	h.byPool[pool] = append([]KeeperSample(nil), list[cut:]...)
}

// of 给出一个池的样本，旧的在前。给的是副本。
func (h *history) of(pool string) []KeeperSample {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]KeeperSample(nil), h.byPool[pool]...)
}
