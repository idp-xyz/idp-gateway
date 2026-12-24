// Package application 是运维控制台的用例：认人、总览、请求查询、改动（封禁、限额、撤销）与改动记录。
// 它不认识 HTTP；状态码与头由 adapters/httpapi 定。
package application

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
	"go.idp.xyz/idp-gateway/internal/opsconsole/ports"
)

// 用例的错误。HTTP 层把它们对到状态码。
var (
	ErrUnauthenticated = domain.ErrUnauthenticated
	ErrForbidden       = errors.New("forbidden")
	ErrBadRequest      = errors.New("bad request")
	ErrUnknownPool     = errors.New("unknown pool")
	ErrNotConfigured   = errors.New("not configured")
	ErrAuditNotWritten = errors.New("audit line not written")
)

// StaleBlockAge 是「封了超过多久」要在总览里单列：决策 4 说封禁默认不到期，漏解封要在页面上看得见。
const StaleBlockAge = 7 * 24 * time.Hour

// MaxChanges 是改动记录一次最多返回多少条事件；MaxChangeRecords 是同一份应答里最多带多少行原始行。
const (
	DefaultChanges   = 50
	MaxChanges       = 500
	MaxChangeRecords = 200
)

// Config 是装配进来的东西。
type Config struct {
	Verifier domain.Verifier
	Pools    []domain.Pool
	Keys     ports.KeySource
	Roles    ports.RoleSource
	Keeper   ports.Keeper
	Certs    ports.Certs
	Logs     ports.Logs
	// Bodies 可以是 nil：没有这一项时 GET /v1/requests/detail 是 404。
	Bodies ports.Bodies
	// Stats 可以是 nil：没有这一项时 GET /v1/stats 是 404，「日志收集没在跑」也不报。
	Stats ports.Stats
	// LogStaleAfter 是 gateway-logd 的存活标记多久没动就算日志收集没在跑；0 是 domain.AliveStaleAfter（2 分钟）。
	LogStaleAfter time.Duration
	Limiter       ports.Limiter
	Revoker       ports.Revoker
	Journal       ports.Journal
	Clock         ports.Clock
	Log           *slog.Logger
	// Callers 是调用方名单（ADR-0032 决策 7）；nil 是没有配。
	Callers ports.CallerSource
	// Docs 是客户文档页的自动更新（ADR-0044）；nil 是没有接上。
	Docs *Docs
}

// Service 是控制台的用例集合。
type Service struct {
	Config
	pools   map[string]domain.Pool
	history *history
}

// New 构造 Service。
func New(c Config) *Service {
	s := &Service{Config: c, pools: map[string]domain.Pool{}, history: newHistory()}
	for _, p := range c.Pools {
		s.pools[p.Name] = p
	}
	if s.Log == nil {
		s.Log = slog.New(slog.NewTextHandler(discard{}, nil))
	}
	return s
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }

// Principal 是验过令牌、查过名单的人。
type Principal struct {
	Sub  string      `json:"sub"`
	Role domain.Role `json:"role"`
}

// Authenticate 验令牌再查名单。令牌不合格是 ErrUnauthenticated（401）；令牌合格但 sub 不在名单上是
// ErrForbidden（403），连读也不许：日志里有调用方和租户，查看也要点名。
// 身份只来自令牌里的 sub；调用方带来的任何 X-Forwarded-User 一类的头，这里看不到，也不会看。
func (s *Service) Authenticate(token string) (Principal, error) {
	claims, err := s.Verifier.Verify(token, s.Keys.Keys(), s.Clock.Now())
	if err != nil {
		return Principal{}, err
	}
	role := s.Roles.Roles().Of(claims.Subject)
	p := Principal{Sub: claims.Subject, Role: role}
	if !role.CanRead() {
		return p, ErrForbidden
	}
	return p, nil
}

// RoleList 是名单上的每个人和角色，只读。读它要的权限与别的读一样：查看者以上（Authenticate 已查过）。
// former 是写了名字、现在不在名单上的人：只为认得出旧记录里的编号。
func (s *Service) RoleList() (members []domain.Member, former []domain.Person) {
	roles := s.Roles.Roles()
	return roles.List(), roles.Former()
}

// Pools 是池清单。
func (s *Service) Pools() []domain.Pool { return s.Config.Pools }

func (s *Service) pool(name string, kind string) (domain.Pool, error) {
	p, ok := s.pools[name]
	if !ok {
		return domain.Pool{}, fmt.Errorf("%w: %q", ErrUnknownPool, name)
	}
	if kind != "" && p.Kind != kind {
		return domain.Pool{}, fmt.Errorf("%w: pool %q is not an %s pool", ErrBadRequest, name, kind)
	}
	return p, nil
}

// PoolOverview 是总览里的一个池。
type PoolOverview struct {
	Name         string              `json:"name"`
	Kind         string              `json:"kind"`
	Keeper       domain.KeeperStatus `json:"keeper"`
	KeeperError  string              `json:"keeper_error,omitempty"`
	Certificates []ports.Certificate `json:"certificates"`
	CertsError   string              `json:"certificates_error,omitempty"`
	// NearestCertificate 是最近到期的那一张（读成了的里面天数最小的）；一张也没有就没有这一项。池表的一行摘要用它。
	NearestCertificate *NearestCertificate `json:"nearest_certificate,omitempty"`
	Limiter            *LimiterSummary     `json:"limiter,omitempty"`
	// TestBackends：池清单里写的只用来测试的后端。没有就没有这一项。
	TestBackends []string `json:"test_backends,omitempty"`
}

// NearestCertificate 是池里最近到期的一张证书。
type NearestCertificate struct {
	File     string `json:"file"`
	DaysLeft int    `json:"days_left"`
}

// LimiterSummary 是入口池的限流服务此刻的样子。
type LimiterSummary struct {
	Reachable      bool   `json:"reachable"`
	Error          string `json:"error,omitempty"`
	Version        string `json:"limits_version,omitempty"`
	Rules          int    `json:"rules"`
	Buckets        int    `json:"buckets"`
	LastLoadError  any    `json:"last_load_error"`
	ActiveBlocks   int    `json:"active_blocks"`
	BlocksOver7Day int    `json:"blocks_older_than_7_days"`
}

// OverviewReport 是总览的全部：每个池的样子，和「需要处理」的清单。
type OverviewReport struct {
	Pools     []PoolOverview
	Attention []AttentionItem
}

// Report 看一遍所有池，并算出「需要处理」。这一次对看守的抓取也记进样本（history.go）。
func (s *Service) Report(ctx context.Context) OverviewReport {
	pools := s.Overview(ctx)
	return OverviewReport{Pools: pools, Attention: s.Attention(ctx, pools, s.Clock.Now())}
}

// SampleKeepers 只抓各池的看守并记下样本，不读证书和限流服务。cmd/gateway-console 隔一阵叫它一次，
// 这样没有人开着页面的时候样本也不断：「持续了多久」靠它们算。
func (s *Service) SampleKeepers(ctx context.Context) {
	now := s.Clock.Now()
	var wg sync.WaitGroup
	for _, p := range s.Config.Pools {
		if p.KeeperMetricsURL == "" {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.readKeeper(ctx, p, now)
		}()
	}
	wg.Wait()
}

// readKeeper 抓一次看守的指标并记一个样本。
func (s *Service) readKeeper(ctx context.Context, p domain.Pool, now time.Time) (domain.KeeperStatus, string) {
	text, err := s.Keeper.Metrics(ctx, p)
	if err != nil {
		status := domain.KeeperStatus{Health: domain.HealthUnreachable}
		s.history.record(p.Name, KeeperSample{At: now, Status: status})
		return status, err.Error()
	}
	status := domain.ParseKeeperMetrics(text, now)
	s.history.record(p.Name, KeeperSample{At: now, Reachable: true, Status: status})
	return status, ""
}

// Overview 一个池一个池地看，彼此并行；一个池的任何一项读不到只影响它自己那一项。
func (s *Service) Overview(ctx context.Context) []PoolOverview {
	now := s.Clock.Now()
	out := make([]PoolOverview, len(s.Config.Pools))
	var wg sync.WaitGroup
	for i, p := range s.Config.Pools {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out[i] = s.overviewOf(ctx, p, now)
		}()
	}
	wg.Wait()
	return out
}

func (s *Service) overviewOf(ctx context.Context, p domain.Pool, now time.Time) PoolOverview {
	o := PoolOverview{Name: p.Name, Kind: p.Kind, Certificates: []ports.Certificate{}, TestBackends: p.TestBackends}
	if p.KeeperMetricsURL == "" {
		o.Keeper = domain.KeeperStatus{Health: domain.HealthUnknown}
		o.KeeperError = "no keeper metrics address in the pool list"
	} else {
		o.Keeper, o.KeeperError = s.readKeeper(ctx, p, now)
	}
	if p.PKIDir != "" {
		certs, err := s.Certs.Certificates(p.PKIDir, now)
		if err != nil {
			o.CertsError = err.Error()
		} else if certs != nil {
			o.Certificates = certs
			for _, c := range certs {
				if c.Error == "" && (o.NearestCertificate == nil || c.DaysLeft < o.NearestCertificate.DaysLeft) {
					o.NearestCertificate = &NearestCertificate{File: c.File, DaysLeft: c.DaysLeft}
				}
			}
		}
	}
	if p.Kind == domain.KindIngress {
		o.Limiter = s.limiterSummary(ctx, p, now)
	}
	return o
}

func (s *Service) limiterSummary(ctx context.Context, p domain.Pool, now time.Time) *LimiterSummary {
	sum := &LimiterSummary{}
	limits, err := s.Limiter.Call(ctx, p.Name, "GET", "/v1/ops/limits", nil)
	if err != nil || limits.Status != 200 {
		sum.Error = "limiter admin API is not answering"
		if err == nil {
			sum.Error = fmt.Sprintf("limiter admin API answered %d", limits.Status)
		}
		return sum
	}
	var l struct {
		Version       string            `json:"version"`
		Buckets       int               `json:"buckets"`
		LastLoadError any               `json:"last_load_error"`
		Rules         []json.RawMessage `json:"rules"`
	}
	if json.Unmarshal(limits.Body, &l) != nil {
		sum.Error = "limiter limits answer is not understood"
		return sum
	}
	sum.Version, sum.Buckets, sum.LastLoadError, sum.Rules = l.Version, l.Buckets, l.LastLoadError, len(l.Rules)
	blocks, err := s.Limiter.Call(ctx, p.Name, "GET", "/v1/ops/blocks", nil)
	if err != nil || blocks.Status != 200 {
		sum.Error = "limiter block list is not readable"
		return sum
	}
	var b struct {
		Blocks []struct {
			At      string `json:"at"`
			Expired bool   `json:"expired"`
		} `json:"blocks"`
	}
	if json.Unmarshal(blocks.Body, &b) != nil {
		sum.Error = "limiter block list is not understood"
		return sum
	}
	sum.Reachable = true
	for _, blk := range b.Blocks {
		if blk.Expired {
			continue
		}
		sum.ActiveBlocks++
		if at, err := time.Parse(time.RFC3339Nano, blk.At); err == nil && now.Sub(at) > StaleBlockAge {
			sum.BlocksOver7Day++
		}
	}
	return sum
}

// SearchRequests 按边界检查过的条件查一个池的请求日志。
func (s *Service) SearchRequests(ctx context.Context, poolName string, q domain.LogQuery) (domain.RequestResult, error) {
	p, err := s.pool(poolName, "")
	if err != nil {
		return domain.RequestResult{}, err
	}
	if p.LogRoot == "" {
		return domain.RequestResult{}, fmt.Errorf("%w: pool %q has no log_root", ErrNotConfigured, p.Name)
	}
	q.Pool = p.Name
	q, err = q.Bound(s.Clock.Now())
	if err != nil {
		return domain.RequestResult{}, fmt.Errorf("%w: %s", ErrBadRequest, err)
	}
	result, err := s.Logs.Search(ctx, p, q)
	if err != nil {
		return result, err
	}
	if result.Next != nil {
		result.NextCursor, result.Truncated = q.EncodeCursor(*result.Next), true
	}
	return result, nil
}

// Traffic 读流量数字。pool 为空是所有配了 log_root 的池。范围向外取到整分钟（见 domain.StatsQuery.Bound）。
func (s *Service) Traffic(ctx context.Context, q domain.StatsQuery) (domain.StatsReport, error) {
	if s.Config.Stats == nil {
		return domain.StatsReport{}, fmt.Errorf("%w: traffic numbers are not configured", ErrNotConfigured)
	}
	var selected []domain.Pool
	if q.Pool != "" {
		p, err := s.pool(q.Pool, "")
		if err != nil {
			return domain.StatsReport{}, err
		}
		if p.LogRoot == "" {
			return domain.StatsReport{}, fmt.Errorf("%w: pool %q has no log_root", ErrNotConfigured, p.Name)
		}
		selected = []domain.Pool{p}
	} else {
		for _, p := range s.Config.Pools {
			if p.LogRoot != "" {
				selected = append(selected, p)
			}
		}
		if len(selected) == 0 {
			return domain.StatsReport{}, fmt.Errorf("%w: no pool has a log_root", ErrNotConfigured)
		}
	}
	now := s.Clock.Now()
	q, err := q.Bound(now)
	if err != nil {
		return domain.StatsReport{}, fmt.Errorf("%w: %s", ErrBadRequest, err)
	}
	read := make([]domain.PoolStats, len(selected))
	errs := make([]error, len(selected))
	var wg sync.WaitGroup
	for i, p := range selected {
		wg.Add(1)
		go func() {
			defer wg.Done()
			read[i], errs[i] = s.Config.Stats.Read(ctx, p, q.Since, q.Until)
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return domain.StatsReport{}, err
		}
	}
	return domain.BuildStats(q, now, s.Config.Stats.HistogramEdgesMS(), s.logStaleAfter(), read), nil
}

func (s *Service) logStaleAfter() time.Duration {
	if s.Config.LogStaleAfter > 0 {
		return s.Config.LogStaleAfter
	}
	return domain.AliveStaleAfter
}

// Surfaced 是对下游应答的统一整理，HTTP 层原样写出。下游的 400、404、409、422 与 200 原样透出（409 与 422 是
// 操作员要读懂的：版本冲突要重来、整份表不成立）；别的状态与连不上都是 502，因为那是控制台与下游之间的毛病，
// 不是操作员的请求有错，也不该与控制台自己的 401 混在一起。
type Surfaced struct {
	Status           int
	Body             json.RawMessage
	DownstreamStatus int
}

// Surface 把下游应答整理成对操作员的应答。
func Surface(reply ports.Reply, err error) Surfaced {
	if err != nil {
		body, _ := json.Marshal(map[string]string{"error": "downstream_unreachable"})
		return Surfaced{Status: 502, Body: body}
	}
	switch reply.Status {
	case 200, 400, 404, 409, 422:
		if json.Valid(reply.Body) {
			return Surfaced{Status: reply.Status, Body: reply.Body, DownstreamStatus: reply.Status}
		}
	}
	inner := reply.Body
	if !json.Valid(inner) {
		inner = []byte("null")
	}
	body, _ := json.Marshal(map[string]any{"error": "downstream_error", "downstream_status": reply.Status, "downstream": json.RawMessage(inner)})
	return Surfaced{Status: 502, Body: body, DownstreamStatus: reply.Status}
}

// Read 是只读的下游调用（查看者就能做）。
func (s *Service) ReadLimiter(ctx context.Context, poolName, path string) (Surfaced, error) {
	p, err := s.pool(poolName, domain.KindIngress)
	if err != nil {
		return Surfaced{}, err
	}
	return Surface(s.Limiter.Call(ctx, p.Name, "GET", path, nil)), nil
}

// ReadRevocations 读出站池的撤销表。
func (s *Service) ReadRevocations(ctx context.Context, poolName string) (Surfaced, error) {
	p, err := s.EgressPool(poolName)
	if err != nil {
		return Surfaced{}, err
	}
	return Surface(s.Revoker.List(ctx, p.Name)), nil
}

// ReadBans 读出站池的操作封禁表。
func (s *Service) ReadBans(ctx context.Context, poolName string) (Surfaced, error) {
	p, err := s.EgressPool(poolName)
	if err != nil {
		return Surfaced{}, err
	}
	return Surface(s.Revoker.ListBans(ctx, p.Name)), nil
}

// EgressPool 选出站池：给了名字就要是出站池；没给且只有一个出站池就用它；否则要求写明。
func (s *Service) EgressPool(name string) (domain.Pool, error) {
	if name != "" {
		return s.pool(name, domain.KindEgress)
	}
	var only []domain.Pool
	for _, p := range s.Config.Pools {
		if p.Kind == domain.KindEgress {
			only = append(only, p)
		}
	}
	if len(only) != 1 {
		return domain.Pool{}, fmt.Errorf("%w: pool is required", ErrBadRequest)
	}
	return only[0], nil
}

// IngressPool 选入口池，规则同 EgressPool。
func (s *Service) IngressPool(name string) (domain.Pool, error) {
	if name != "" {
		return s.pool(name, domain.KindIngress)
	}
	var only []domain.Pool
	for _, p := range s.Config.Pools {
		if p.Kind == domain.KindIngress {
			only = append(only, p)
		}
	}
	if len(only) != 1 {
		return domain.Pool{}, fmt.Errorf("%w: pool is required", ErrBadRequest)
	}
	return only[0], nil
}

// Change 是一次要执行的改动。
type Change struct {
	Operation string
	Pool      string
	Target    string
	Reason    string
}

// MutationResult 是一次改动的结局。AuditFailed 为真：下游已经改了，但控制台的审计行没写成——
// 调用方要把这一点告诉操作员，不能当作一次干净的成功。
type MutationResult struct {
	Surfaced
	AuditFailed bool
}

// Mutate 执行一次改动：角色（只有操作员）、理由（1 到 512 字节）都在下游调用之前查，任何一项不过就不发给
// 任何下游，也不记审计（没有发生改动，也避免谁都能往审计里灌行）。下游调用之后，无论成败都追加一行审计。
func (s *Service) Mutate(ctx context.Context, p Principal, c Change, call func(ctx context.Context) (ports.Reply, error)) (MutationResult, error) {
	if !p.Role.CanWrite() {
		return MutationResult{}, ErrForbidden
	}
	if err := domain.ValidateReason(c.Reason); err != nil {
		return MutationResult{}, fmt.Errorf("%w: %s", ErrBadRequest, err)
	}
	reply, err := call(ctx)
	surfaced := Surface(reply, err)
	record := domain.AuditRecord{
		Time: s.Clock.Now().UTC().Format(time.RFC3339Nano), Sub: p.Sub, Role: string(p.Role),
		Operation: c.Operation, Pool: c.Pool, Target: c.Target, Reason: c.Reason,
		DownstreamStatus: reply.Status, Ref: refOf(reply.Body),
	}
	switch {
	case err != nil:
		record.Result, record.DownstreamStatus = "failed", 0
	case reply.Status == 200:
		record.Result = "ok"
	case surfaced.Status == reply.Status:
		record.Result = "refused"
	default:
		record.Result = "failed"
	}
	result := MutationResult{Surfaced: surfaced}
	if err := s.Journal.Append(record); err != nil {
		s.Log.Error("console audit line not written", "operation", c.Operation, "pool", c.Pool, "error", err.Error())
		result.AuditFailed = true
	}
	return result, nil
}

// refOf 从下游的正文里挑一个能认出这次结局的标记：错误名，或 outcome，或封禁的 id，或限额表的新版本。
func refOf(body []byte) string {
	var m map[string]json.RawMessage
	if json.Unmarshal(body, &m) != nil {
		return ""
	}
	str := func(key string) string {
		var s string
		if json.Unmarshal(m[key], &s) == nil {
			return s
		}
		return ""
	}
	for _, key := range []string{"error", "outcome"} {
		if v := str(key); v != "" {
			return v
		}
	}
	for _, key := range []string{"block", "removed"} {
		var inner struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(m[key], &inner) == nil && inner.ID != "" {
			return inner.ID
		}
	}
	return str("version")
}
