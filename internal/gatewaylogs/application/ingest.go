// Package application 是 gateway-logd 的用例：收一个数据报，留下该留的；隔一阵清一次旧的。
package application

import (
	"errors"
	"sync"
	"time"

	"go.idp.xyz/idp-gateway/internal/gatewaylogs/domain"
	"go.idp.xyz/idp-gateway/internal/gatewaylogs/ports"
)

// Stats 是 logd 自己的计数。日志本身不说丢了什么，这里说。
type Stats struct {
	Received uint64
	Kept     uint64
	// Dropped 按原因。
	Dropped map[domain.Dropped]uint64
	// QueryCut 与 Redacted 来自守卫（domain.Guard）。QueryCut 不是 0，说明网关的访问日志又带上了查询串。
	QueryCut, Redacted uint64
}

// Ingest 把数据报变成存下来的行。
type Ingest struct {
	store ports.Store
	pools map[string]bool
	now   func() time.Time

	mu    sync.Mutex
	stats Stats
	// lastLine 是每个池最后一行是什么时候收到的（留下的行，logd 的时钟）。
	lastLine map[string]time.Time
}

// NewIngest 构造一个。pools 是认的池名，一个都不给不行：没有这张表，回环上的任何进程都能让它建目录。
func NewIngest(store ports.Store, pools []string, now func() time.Time) (*Ingest, error) {
	if store == nil || now == nil {
		return nil, errors.New("gatewaylogs: a store and a clock are required")
	}
	if len(pools) == 0 {
		return nil, errors.New("gatewaylogs: at least one pool name is required")
	}
	known := map[string]bool{}
	for _, p := range pools {
		if err := domain.ValidatePool(p); err != nil {
			return nil, err
		}
		known[p] = true
	}
	return &Ingest{store: store, pools: known, now: now, stats: Stats{Dropped: map[domain.Dropped]uint64{}}, lastLine: map[string]time.Time{}}, nil
}

// Handle 处理一个数据报。丢掉的行只进计数，不返回错误：UDP 的另一头没有人听得到。
func (i *Ingest) Handle(datagram []byte) {
	var guard domain.Guard
	at := i.now()
	kept, pool, why := i.handle(datagram, &guard, at)
	i.mu.Lock()
	defer i.mu.Unlock()
	i.stats.Received++
	i.stats.QueryCut += uint64(guard.QueryCut)
	i.stats.Redacted += uint64(guard.Redacted)
	if kept {
		i.stats.Kept++
		i.lastLine[pool] = at
		return
	}
	i.stats.Dropped[why]++
}

func (i *Ingest) handle(datagram []byte, guard *domain.Guard, at time.Time) (bool, string, domain.Dropped) {
	msg, err := domain.ParseSyslog(datagram)
	if err == nil {
		var entry domain.Entry
		if entry, err = domain.Normalise(msg, i.pools, guard); err == nil {
			err = i.store.Append(entry, at)
			switch {
			case err == nil:
				return true, entry.Pool, ""
			case errors.Is(err, ports.ErrFull):
				return false, "", domain.DropOverCap
			default:
				return false, "", domain.DropWriteError
			}
		}
	}
	why, ok := domain.IsDropped(err)
	if !ok {
		why = domain.DropMalformed
	}
	return false, "", why
}

// LastLines 是每个池最后一行（留下的）是什么时候收到的。
func (i *Ingest) LastLines() map[string]time.Time {
	i.mu.Lock()
	defer i.mu.Unlock()
	out := make(map[string]time.Time, len(i.lastLine))
	for k, v := range i.lastLine {
		out[k] = v
	}
	return out
}

// Stats 是此刻计数的一份副本。
func (i *Ingest) Stats() Stats {
	i.mu.Lock()
	defer i.mu.Unlock()
	out := i.stats
	out.Dropped = make(map[domain.Dropped]uint64, len(i.stats.Dropped))
	for k, v := range i.stats.Dropped {
		out.Dropped[k] = v
	}
	return out
}

// Sweep 清一次旧的。它不碰计数。
func (i *Ingest) Sweep() (ports.Swept, error) { return i.store.Sweep(i.now()) }
