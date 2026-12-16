// Package application 是 gateway-logd 的用例：收一个数据报，留下该留的；隔一阵清一次旧的。
package application

import (
	"errors"
	"strings"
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
	// BodiesKept 是写进 <池>/<日>.bodies.jsonl 的行数；BodiesDropped 是有 req_id 却没写进去的，按原因（over_cap、write_error）。
	BodiesKept    uint64
	BodiesDropped map[domain.Dropped]uint64
	// OTLP（ADR-0033 工作包 4）：OTLPRequests 是收到的 POST 数，OTLPRecords 是其中读出来的记录数（也算进 Received，写下的算进 Kept），
	// OTLPRejected 是整个请求没有收下的，按原因（unknown_pool、bad_request、too_large、unsupported、overloaded、timeout）。
	OTLPRequests, OTLPRecords uint64
	OTLPRejected              map[string]uint64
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
	opts     domain.NormaliseOptions
	// splitting：这个 tag 上一条消息是满长度的（被切的一行的某一段），下一条若不像一行的开头就是它的后续。
	// 只有一个读数据报的 goroutine 碰它（udp.Serve 串行），不用锁。
	splitting map[string]bool
	// otlpCopying：这个 tag 上一条消息是「另有 OTLP 记录」的那一行的一段，下一条若不像一行的开头就是它的后续。
	otlpCopying map[string]bool
	// readBacking：这个 tag 上一条消息是回读口请求那一行的一段，下一条若不像一行的开头就是它的后续。
	readBacking map[string]bool
}

// Option 改 Ingest 的缺省。
type Option func(*Ingest)

// WithBodyBufferLimit 告诉 logd 网关的 maxBufferSize（缺省 2 MiB）：正文字段没写、而 content-length 超过它，
// 原因记 too_large。
func WithBodyBufferLimit(n int64) Option {
	return func(i *Ingest) { i.opts.BodyBufferLimit = n }
}

// NewIngest 构造一个。pools 是认的池名，一个都不给不行：没有这张表，回环上的任何进程都能让它建目录。
func NewIngest(store ports.Store, pools []string, now func() time.Time, options ...Option) (*Ingest, error) {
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
	i := &Ingest{store: store, pools: known, now: now, stats: Stats{Dropped: map[domain.Dropped]uint64{}, BodiesDropped: map[domain.Dropped]uint64{}, OTLPRejected: map[string]uint64{}},
		lastLine: map[string]time.Time{}, splitting: map[string]bool{}, otlpCopying: map[string]bool{}, readBacking: map[string]bool{}}
	for _, o := range options {
		o(i)
	}
	return i, nil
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
		if i.readBack(msg) {
			return false, "", domain.DropReadBack
		}
		if i.otlpCopy(msg) {
			return false, "", domain.DropOTLPCopy
		}
		if i.splitLine(msg) {
			return false, "", domain.DropLineSplit
		}
		var entry domain.Entry
		var bodies *domain.BodiesRecord
		if entry, bodies, err = domain.NormaliseWithBodies(msg, i.pools, guard, i.opts); err == nil {
			return i.persist(entry, bodies, at)
		}
	}
	why, ok := domain.IsDropped(err)
	if !ok {
		why = domain.DropMalformed
	}
	return false, "", why
}

// persist 写元数据行，成功了再写头与正文。两条通道（syslog 与 OTLP）共用。
func (i *Ingest) persist(entry domain.Entry, bodies *domain.BodiesRecord, at time.Time) (bool, string, domain.Dropped) {
	err := i.store.Append(entry, at)
	switch {
	case err == nil:
		i.appendBodies(entry.Pool, bodies, at)
		return true, entry.Pool, ""
	case errors.Is(err, ports.ErrFull):
		return false, "", domain.DropOverCap
	default:
		return false, "", domain.DropWriteError
	}
}

// readBack 说这条消息是回读口上请求的那一行（或它被 docker 切开之后的后续各段）：丢，计 read_back。
// 在 otlpCopy 与 splitLine 之前看，所以一份配置转储（52 KB，被切成 4 个数据报）算 4 个 read_back，而不是 line_split。
func (i *Ingest) readBack(msg domain.Message) bool {
	if !strings.HasSuffix(msg.App, "."+string(domain.SourceGateway)) {
		return false
	}
	if i.readBacking[msg.App] && !msg.StartsLine() {
		i.readBacking[msg.App] = msg.IsFullChunk()
		i.splitting[msg.App] = i.readBacking[msg.App]
		i.otlpCopying[msg.App] = false
		return true
	}
	i.readBacking[msg.App] = false
	if !domain.IsReadBackHead(msg.Text) {
		return false
	}
	i.readBacking[msg.App] = msg.IsFullChunk()
	i.splitting[msg.App] = i.readBacking[msg.App]
	i.otlpCopying[msg.App] = false
	return true
}

// otlpCopy 说这条消息是标准输出里「同一个请求另有 OTLP 记录」的那一行（或它被 docker 切开之后的后续各段）：丢，计 otlp_copy。
// 只看网关的 tag；标记在行的前面（元数据之后、第一个大字段之前），先看一眼开头，不为要丢的副本读几兆。
func (i *Ingest) otlpCopy(msg domain.Message) bool {
	if !strings.HasSuffix(msg.App, "."+string(domain.SourceGateway)) {
		return false
	}
	if i.otlpCopying[msg.App] && !msg.StartsLine() {
		i.otlpCopying[msg.App] = msg.IsFullChunk()
		i.splitting[msg.App] = i.otlpCopying[msg.App]
		return true
	}
	i.otlpCopying[msg.App] = false
	if !domain.IsOTLPCopyHead(msg.Text) {
		return false
	}
	i.otlpCopying[msg.App] = msg.IsFullChunk()
	i.splitting[msg.App] = i.otlpCopying[msg.App]
	return true
}

// HandleOTLP 收一个 OTLP 请求里读出来的记录（接收端已经按路径里的令牌认出了池）。返回写下了几条。
func (i *Ingest) HandleOTLP(pool string, records []domain.OTLPRecord) int {
	kept := 0
	for _, rec := range records {
		var guard domain.Guard
		at := i.now()
		ok, p, why := false, "", domain.Dropped("")
		entry, bodies, err := domain.NormaliseOTLP(pool, rec, at, &guard, i.opts)
		if err == nil && !i.pools[pool] {
			err = domain.ErrDropped{Why: domain.DropUnknownPool}
		}
		if err == nil {
			ok, p, why = i.persist(entry, bodies, at)
		} else if w, isDrop := domain.IsDropped(err); isDrop {
			why = w
		} else {
			why = domain.DropMalformed
		}
		i.mu.Lock()
		i.stats.Received++
		i.stats.OTLPRecords++
		i.stats.QueryCut += uint64(guard.QueryCut)
		i.stats.Redacted += uint64(guard.Redacted)
		if ok {
			i.stats.Kept++
			i.lastLine[p] = at
			kept++
		} else {
			i.stats.Dropped[why]++
		}
		i.mu.Unlock()
	}
	return kept
}

// OTLPRequest 记一个 OTLP 请求的结果：reason 空是收下了，不空是整个请求没收（见 Stats.OTLPRejected）。
func (i *Ingest) OTLPRequest(reason string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.stats.OTLPRequests++
	if reason != "" {
		i.stats.OTLPRejected[reason]++
	}
}

// KnowsPool 说池名是不是 --pools 里的。
func (i *Ingest) KnowsPool(pool string) bool { return i.pools[pool] }

// splitLine 说这条消息是不是被 docker 切开的一行的一段（domain.ChunkBytes）。是的话这一行没有留下，计 line_split：
// 以前第一段算 malformed（半行）、后面各段算 not_wanted，看不出是行太长。
func (i *Ingest) splitLine(msg domain.Message) bool {
	full := msg.IsFullChunk()
	continuation := i.splitting[msg.App] && !msg.StartsLine()
	i.splitting[msg.App] = full
	return full || continuation
}

// appendBodies 在元数据行写成之后写头与正文。写不进去只记计数：元数据行已经在，控制台按 req_id 找不到正文时写「没有记」。
func (i *Ingest) appendBodies(pool string, rec *domain.BodiesRecord, at time.Time) {
	if rec == nil {
		return
	}
	err := i.store.AppendBodies(pool, *rec, at)
	i.mu.Lock()
	defer i.mu.Unlock()
	switch {
	case err == nil:
		i.stats.BodiesKept++
	case errors.Is(err, ports.ErrFull):
		i.stats.BodiesDropped[domain.DropOverCap]++
	default:
		i.stats.BodiesDropped[domain.DropWriteError]++
	}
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
	out.OTLPRejected = make(map[string]uint64, len(i.stats.OTLPRejected))
	for k, v := range i.stats.OTLPRejected {
		out.OTLPRejected[k] = v
	}
	out.BodiesDropped = make(map[domain.Dropped]uint64, len(i.stats.BodiesDropped))
	for k, v := range i.stats.BodiesDropped {
		out.BodiesDropped[k] = v
	}
	return out
}

// Sweep 清一次旧的。它不碰计数。
func (i *Ingest) Sweep() (ports.Swept, error) { return i.store.Sweep(i.now()) }
