// Package application 是运维控制台的用例：认人、总览、请求查询、改动（封禁、限额、撤销）与改动记录。
// 它不认识 HTTP；状态码与头由 adapters/httpapi 定。
package application

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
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
)

// StaleBlockAge 是「封了超过多久」要在总览里单列：决策 4 说封禁默认不到期，漏解封要在页面上看得见。
const StaleBlockAge = 7 * 24 * time.Hour

// MaxChanges 是改动记录一次最多返回多少条。
const (
	DefaultChanges = 50
	MaxChanges     = 200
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
	Limiter  ports.Limiter
	Revoker  ports.Revoker
	Journal  ports.Journal
	Clock    ports.Clock
	Log      *slog.Logger
}

// Service 是控制台的用例集合。
type Service struct {
	Config
	pools map[string]domain.Pool
}

// New 构造 Service。
func New(c Config) *Service {
	s := &Service{Config: c, pools: map[string]domain.Pool{}}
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
	Limiter      *LimiterSummary     `json:"limiter,omitempty"`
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
	o := PoolOverview{Name: p.Name, Kind: p.Kind, Certificates: []ports.Certificate{}}
	if p.KeeperMetricsURL == "" {
		o.Keeper = domain.KeeperStatus{Health: domain.HealthUnknown}
		o.KeeperError = "no keeper metrics address in the pool list"
	} else if text, err := s.Keeper.Metrics(ctx, p); err != nil {
		o.Keeper = domain.KeeperStatus{Health: domain.HealthUnreachable}
		o.KeeperError = err.Error()
	} else {
		o.Keeper = domain.ParseKeeperMetrics(text, now)
	}
	if p.PKIDir != "" {
		certs, err := s.Certs.Certificates(p.PKIDir, now)
		if err != nil {
			o.CertsError = err.Error()
		} else if certs != nil {
			o.Certificates = certs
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
	return s.Logs.Search(ctx, p, q)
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

// ChangesQuery 是改动记录的查询。
type ChangesQuery struct {
	Pool   string // 空：控制台自己的审计加所有入口池的 changes.jsonl
	Source string // "", "console", "limiter"
	Limit  int
}

// Changes 合并读控制台审计与各入口池限流服务的改动记录，新的在前。控制台审计只读文件末尾 Limit 行；
// 限流服务的记录经它的管理接口读（GET /v1/ops/changes?limit=），文件是 0600、属池的账号，控制台读不了。
// 总量有界：每个来源至多 Limit 行。某个池的限流服务答不出来时，这个池记入 unavailable，别的来源照常给，
// 页面不会因为一个池停了就整页打不开。
func (s *Service) Changes(ctx context.Context, q ChangesQuery) (rows []map[string]any, unavailable []string, err error) {
	if q.Limit == 0 {
		q.Limit = DefaultChanges
	}
	if q.Limit < 1 || q.Limit > MaxChanges {
		return nil, nil, fmt.Errorf("%w: limit must be 1 to %d", ErrBadRequest, MaxChanges)
	}
	if q.Source != "" && q.Source != "console" && q.Source != "limiter" {
		return nil, nil, fmt.Errorf("%w: source", ErrBadRequest)
	}
	var out []map[string]any
	if q.Source != "limiter" && q.Pool == "" {
		rows, err := s.Journal.Recent(s.Journal.ConsoleAuditPath(), q.Limit)
		if err != nil {
			return nil, nil, err
		}
		for _, r := range rows {
			r["source"] = "console"
			out = append(out, r)
		}
	} else if q.Source != "limiter" {
		rows, err := s.Journal.Recent(s.Journal.ConsoleAuditPath(), MaxChanges*5)
		if err != nil {
			return nil, nil, err
		}
		for _, r := range rows {
			if r["pool"] == q.Pool {
				r["source"] = "console"
				out = append(out, r)
			}
		}
	}
	if q.Source != "console" {
		for _, p := range s.Config.Pools {
			if p.Limiter == nil || (q.Pool != "" && q.Pool != p.Name) {
				continue
			}
			records, ok := s.limiterChanges(ctx, p.Name, q.Limit)
			if !ok {
				unavailable = append(unavailable, p.Name)
				continue
			}
			for _, r := range records {
				r["source"], r["pool"] = "limiter", p.Name
				out = append(out, r)
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return timeOf(out[i]).After(timeOf(out[j])) })
	if len(out) > q.Limit {
		out = out[:q.Limit]
	}
	if out == nil {
		out = []map[string]any{}
	}
	return out, unavailable, nil
}

// limiterChanges 经管理接口读一个池的改动记录。答不成（连不上、非 200、读不懂）就是 false。
func (s *Service) limiterChanges(ctx context.Context, pool string, limit int) ([]map[string]any, bool) {
	reply, err := s.Limiter.Call(ctx, pool, "GET", "/v1/ops/changes?limit="+strconv.Itoa(limit), nil)
	if err != nil || reply.Status != 200 {
		return nil, false
	}
	var body struct {
		Records []map[string]any `json:"records"`
	}
	if json.Unmarshal(reply.Body, &body) != nil || body.Records == nil {
		return nil, false
	}
	return body.Records, true
}

func timeOf(row map[string]any) time.Time {
	s, _ := row["time"].(string)
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}
