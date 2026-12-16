package main

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"go.idp.xyz/idp-gateway/internal/gatewayconfig/adapters/telemetry"
	"go.idp.xyz/idp-gateway/internal/gatewayconfig/application"
	"go.idp.xyz/idp-gateway/internal/gatewayconfig/domain"
)

// 看守的替身：真的看守要一整个 docker 池。这里给出的指标文本由看守自己的导出器（internal/gatewayconfig/adapters/telemetry）
// 写出来，所以名字、标签、HELP 与 TYPE 行、数的写法与真的一字不差；替身只决定「看守这一眼看到了什么」（一个 application.Tending）。
// 每次被读时现做一眼，再给出文本，与真看守「每隔一阵看一眼」的区别只在于这里是被读时才看。

// 状态：
//
//	healthy        三个容器都在跑，对账结局 IN_SYNC，有发布项
//	unreachable    读不到：连接被直接断开（看守进程不在）
//	not_whole      有一个容器没在跑（condition=down）
//	look_failing   这一眼没看成（last_look_failed=1，condition=unknown）
//	not_confirmed  对账结局 UNCONFIRMED
//	restart_pending 对账结局 RESTART_PENDING
//	unfollowed     钉住的上游有一个地址看守还没让网关跟上（只有带 --tend 的池）
//	tended_down    照看的服务有一个没在跑（只有带 --tend 的池）
//	stale          最近一眼是 60 秒前（间隔 5 秒的看守，数据过期）
//	stalled        最近一眼是 11 分钟前
//	snapshot_put_back  一次动作：对账把记录里的快照写回了池
//	brought_back   一次动作：看守跑了启动命令
var keeperStates = []string{"healthy", "unreachable", "not_whole", "look_failing", "not_confirmed", "restart_pending", "unfollowed", "tended_down", "stale", "stalled"}

type keeperPool struct {
	name    string
	mu      sync.Mutex
	state   string
	metrics *telemetry.Metrics
	tended  bool
	release domain.Release
}

func newKeeperPool(name string, tended bool, started time.Time) *keeperPool {
	m := telemetry.New("idp-gateway-"+name, application.DefaultPace(), started)
	if tended {
		m.Tend([]string{"gateway-authz", "authz-state"}, []string{"gateway-authz"})
	}
	// 池里在跑的发布：架子起历史时（seedHistory）换成历史里最后生效的那一条，和真看守一样读自历史；这里只是起点。
	active := domain.Release{Number: 1, Pool: name, Snapshot: strings.Repeat("0", 64),
		Steps: []domain.ReleaseStep{{State: domain.StateActive, At: started.Add(10 * time.Minute)}}}
	return &keeperPool{name: name, state: "healthy", metrics: m, tended: tended, release: active}
}

func (k *keeperPool) set(state string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	switch state {
	case "snapshot_put_back", "brought_back":
		return k.oneShot(state)
	}
	for _, s := range keeperStates {
		if s == state {
			if (state == "unfollowed" || state == "tended_down") && !k.tended {
				return fmt.Errorf("pool %s has no tended services", k.name)
			}
			k.state = state
			return nil
		}
	}
	return fmt.Errorf("unknown keeper state %q", state)
}

func (k *keeperPool) members(down ...string) domain.Members {
	t0 := time.Now().Add(-time.Hour)
	up := func(n int) domain.Member {
		return domain.Member{Running: true, Started: t0.Add(time.Duration(n) * time.Second), State: "running"}
	}
	m := domain.Members{Holder: up(-30), Gateway: up(-20), Front: up(-10)}
	for _, d := range down {
		dead := domain.Member{State: "exited (137)"}
		switch d {
		case "gateway":
			m.Gateway = dead
		case "front":
			m.Front = dead
		}
	}
	return m
}

func (k *keeperPool) services(authzStateUp bool) []domain.Service {
	if !k.tended {
		return nil
	}
	state := domain.Replica{Name: "pool-authz-state-1", State: "exited (137)"}
	if authzStateUp {
		state = domain.Replica{Name: "pool-authz-state-1", Running: true, State: "running", Addresses: []string{"172.30.0.4"}}
	}
	return []domain.Service{
		{Name: "gateway-authz", Pinned: true, Replicas: []domain.Replica{{Name: "pool-gateway-authz-1", Running: true, State: "running", Addresses: []string{"172.30.0.5"}}}},
		{Name: "authz-state", Replicas: []domain.Replica{state}},
	}
}

func (k *keeperPool) looked(members domain.Members) application.Tending {
	condition, why := members.Condition()
	t := application.Tending{Members: members, Condition: condition, Why: why, Services: k.services(true)}
	rel := k.release
	t.Active = &rel
	return t
}

func (k *keeperPool) oneShot(state string) error {
	t := k.looked(k.members())
	whole := k.members()
	switch state {
	case "brought_back":
		t.Started, t.After, t.ServicesAfter = true, &whole, k.services(true)
	case "snapshot_put_back":
		t.Reconciled = &application.Result{Outcome: application.OutcomeRestored, Replaced: true}
	}
	k.metrics.Observe(t, time.Now())
	return nil
}

// observe 按当前状态现做这一眼。
func (k *keeperPool) observe() {
	at := time.Now()
	t := k.looked(k.members())
	t.Reconciled = &application.Result{Outcome: application.OutcomeInSync}
	switch k.state {
	case "not_whole":
		t = k.looked(k.members("front"))
		t.Reconciled = &application.Result{Outcome: application.OutcomeInSync}
	case "look_failing":
		t = application.Tending{Err: errors.New("pool: docker ps: exit status 1")}
	case "not_confirmed":
		t.Reconciled = &application.Result{Outcome: application.OutcomeUnconfirmed}
	case "restart_pending":
		t.Reconciled = &application.Result{Outcome: application.OutcomeRestartPending}
	case "unfollowed":
		t.Moved, t.Busy = []string{"gateway-authz 172.30.0.9"}, true
	case "tended_down":
		t.Services = k.services(false)
	case "stale":
		at = at.Add(-60 * time.Second)
	case "stalled":
		at = at.Add(-11 * time.Minute)
	}
	k.metrics.Observe(t, at)
}

func (k *keeperPool) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		k.mu.Lock()
		defer k.mu.Unlock()
		if r.URL.Path != "/"+k.name+telemetry.Path {
			http.NotFound(w, r)
			return
		}
		if k.state == "unreachable" {
			// 看守进程不在：连接直接断开，与「拒绝连接」对读的一方是同一类失败。
			if hj, ok := w.(http.Hijacker); ok {
				if c, _, err := hj.Hijack(); err == nil {
					_ = c.Close()
					return
				}
			}
			http.Error(w, "gone", http.StatusServiceUnavailable)
			return
		}
		k.observe()
		w.Header().Set("Content-Type", telemetry.ContentType)
		_, _ = w.Write(k.metrics.Text())
	})
}

func keeperMux(pools ...*keeperPool) http.Handler {
	mux := http.NewServeMux()
	for _, p := range pools {
		mux.Handle("/"+p.name+"/", p.handler())
	}
	return mux
}

func (k *keeperPool) current() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.state
}
