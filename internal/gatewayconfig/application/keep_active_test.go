package application

import (
	"errors"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/gatewayconfig/domain"
)

// 每一眼带着历史里在用的那条发布（ADR-0031 决策 3）：发布、回滚是别的进程写的，下一眼就跟上；
// 历史读不成、没给历史、还没有 ACTIVE 的发布时是 nil，不是上一眼的。
func TestEveryLookCarriesTheReleaseInForce(t *testing.T) {
	at := func(m int) time.Time { return time.Date(2026, 12, 3, 10, m, 0, 0, time.UTC) }
	release := func(n uint64, snapshot string, states ...domain.ReleaseState) domain.Release {
		r := domain.Release{Number: n, Snapshot: snapshot}
		for i, s := range states {
			r.Steps = append(r.Steps, domain.ReleaseStep{State: s, At: at(int(n)*10 + i)})
		}
		return r
	}
	active := []domain.ReleaseState{domain.StateStaged, domain.StateActive}

	f := newFleet(t, "one", true)
	history := &memHistory{snapshots: map[string]domain.Snapshot{}}
	keeper := f.keeper().WithHistory(history)
	var watched []Tending
	keeper.Watch(func(tending Tending) { watched = append(watched, tending) })
	look := func() *domain.Release {
		t.Helper()
		watched = nil
		f.keep(keeper, 5*time.Second)
		if len(watched) == 0 {
			t.Fatal("没有看过一眼")
		}
		return watched[len(watched)-1].Active
	}

	if got := look(); got != nil {
		t.Fatalf("历史是空的，在用的却是 %+v", got)
	}
	history.releases = []domain.Release{release(1, "aaa", active...), release(2, "bbb", domain.StateStaged, domain.StateFailed)}
	if got := look(); got == nil || got.Number != 1 || !got.ActivatedAt().Equal(at(11)) {
		t.Fatalf("2 号失败了，在用的该是 1 号：%+v", got)
	}
	// 回滚是历史里新的一条：编号是新的，快照是回到的那一份。
	history.releases = append(history.releases, release(3, "aaa", active...))
	if got := look(); got == nil || got.Number != 3 || got.Snapshot != "aaa" {
		t.Fatalf("回滚之后在用的该是 3 号：%+v", got)
	}
	history.listErr = errors.New("permission denied")
	if got := look(); got != nil {
		t.Fatalf("历史读不成，不该留着上一眼的：%+v", got)
	}
}

func TestWithoutAHistoryNoLookCarriesARelease(t *testing.T) {
	f := newFleet(t, "one", true)
	keeper := f.keeper()
	var watched []Tending
	keeper.Watch(func(tending Tending) { watched = append(watched, tending) })
	f.keep(keeper, 30*time.Second)
	if len(watched) == 0 {
		t.Fatal("没有看过一眼")
	}
	for _, tending := range watched {
		if tending.Active != nil {
			t.Fatalf("没给历史却有在用的发布：%+v", tending.Active)
		}
	}
}
