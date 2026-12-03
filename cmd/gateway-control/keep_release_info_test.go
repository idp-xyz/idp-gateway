package main

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"go.idp.xyz/idp-gateway/internal/gatewayconfig/domain"
	"go.idp.xyz/idp-gateway/internal/gatewayconfig/ports"
)

// breakable 是一个读得成、也可以让它读不成的历史：只有 List 受它管，写照常。
type breakable struct {
	ports.History
	broken *atomic.Bool
}

func (b breakable) List(ctx context.Context) ([]domain.Release, error) {
	if b.broken.Load() {
		return nil, errors.New("releases.log: permission denied")
	}
	return b.History.List(ctx)
}

// 发布、回滚之后 keep 的指标里在用的发布跟着变；历史读不成时那一项缺，读得成了又回来
// （ADR-0031 工作包 4）。
func TestKeepReleaseInfoFollowsPublishAndRollbackAndIsAbsentWhenTheHistoryCannotBeRead(t *testing.T) {
	h := newHistoryHarness(t)
	var broken atomic.Bool
	h.wrap = func(real ports.History) ports.History { return breakable{History: real, broken: &broken} }

	if r := h.publishH(one); r.code != exitActive {
		t.Fatalf("发布 one：%d %s%s", r.code, r.stdout, r.stderr)
	}
	h.compose()
	address := freeAddress(t)
	k := h.keep("--history-dir", h.dir, "--pool", "main", "--metrics-listen", address)
	k.next("开头的那一行", func(tended) bool { return true })

	const family = "idp_gateway_pool_release_info"
	release := func(found map[string]string) (series string, count int) {
		for s := range found {
			if strings.HasPrefix(s, family) {
				series, count = s, count+1
			}
		}
		return series, count
	}
	withID := func(id string) func(map[string]string) bool {
		return func(found map[string]string) bool {
			series, n := release(found)
			return n == 1 && strings.HasPrefix(series, family+`{id="`+id+`",snapshot="`+id12(one)+`"`)
		}
	}
	first := until(t, address, "在用的是 1 号", withID("1"))
	series, _ := release(first)
	if first[series] != "1" || !strings.Contains(series, `activated_at="`) {
		t.Fatalf("%s %s", series, first[series])
	}

	if r := h.publishH(two); r.code != exitActive {
		t.Fatalf("发布 two：%d %s%s", r.code, r.stdout, r.stderr)
	}
	until(t, address, "在用的是 2 号", func(found map[string]string) bool {
		series, n := release(found)
		return n == 1 && strings.HasPrefix(series, family+`{id="2",snapshot="`+id12(two)+`"`)
	})

	if r := h.run(h.rollbackArgs(1)); r.code != exitActive {
		t.Fatalf("回滚：%d %s%s", r.code, r.stdout, r.stderr)
	}
	// 回滚是历史里新的一条：编号 3，快照是回到的那一份。
	until(t, address, "回滚之后在用的是 3 号", withIDSnapshot(family, "3", id12(one)))

	broken.Store(true)
	until(t, address, "历史读不成时这一项缺", func(found map[string]string) bool {
		_, n := release(found)
		return n == 0
	})
	broken.Store(false)
	until(t, address, "读得成了又回来", withIDSnapshot(family, "3", id12(one)))
}

func withIDSnapshot(family, id, snapshot string) func(map[string]string) bool {
	return func(found map[string]string) bool {
		for s := range found {
			if strings.HasPrefix(s, family+`{id="`+id+`",snapshot="`+snapshot+`"`) {
				return true
			}
		}
		return false
	}
}

func id12(content string) string { return id(content)[:12] }
