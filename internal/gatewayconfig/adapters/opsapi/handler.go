// Package opsapi 是看守给运维控制台的只读口（docs/adr/ADR-0032.md 决策 9）：一个池的发布列表、某一条发布里的路由、
// 两条发布之间路由的增删改。它读的是 ports.History（发布历史），不碰池、不碰 docker，也不写任何东西。
//
// 它挂在看守自己的监听上（gateway-control keep --ops-listen），监听只认运维控制台客户端 CA 签的证书；
// 这里再按证书里的身份认一次，只认 --ops-identity 那一个。别的路径一律 404，不看证书。
// 历史每次请求现开：目录没给、打不开、读不成样子时答 503 history_unavailable，看守别的事不受影响。
package opsapi

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.idp.xyz/idp-gateway/internal/gatewayconfig/application"
	"go.idp.xyz/idp-gateway/internal/gatewayconfig/domain"
	"go.idp.xyz/idp-gateway/internal/gatewayconfig/ports"
	"go.idp.xyz/idp-gateway/internal/platform/workloadtls"
)

const (
	// PathReleases 是发布列表；某一条的路由是 /v1/ops/releases/{编号}/routes，差别是 /v1/ops/releases/{编号}/diff。
	PathReleases = "/v1/ops/releases"

	// DefaultLimit 和 MaxLimit 是发布列表一次最多给几条（新的在前）。
	DefaultLimit = 50
	MaxLimit     = 200
)

// ErrNoHistory：看守没有给历史目录。
var ErrNoHistory = errors.New("opsapi: no history directory")

// Open 打开这个池的历史。没有给历史目录、目录不在、历史读不成时返回错误。
type Open func() (ports.History, error)

// Handler 是处理器。
type Handler struct {
	open     Open
	pool     string
	identity string
	// 回滚的写路径（rollback.go）；roll 为 nil 表示开关没开。
	roll Roller
	// guard 不为 nil 时发布列表给每一条标 would_lose_records（回滚会不会让池没有请求记录），与回滚口用的是同一段规则。
	guard       *application.RecordGuard
	rollTimeout time.Duration
	logger      *log.Logger
}

// New 构造处理器：pool 是历史里这个池的标识（没给历史时为空串），identity 是唯一允许读的客户端身份。
func New(open Open, pool, identity string) (*Handler, error) {
	if open == nil || identity == "" {
		return nil, errors.New("opsapi: a history opener and the operator identity are required")
	}
	return &Handler{open: open, pool: pool, identity: identity}, nil
}

type errorBody struct {
	Error  string `json:"error"`
	Detail string `json:"detail,omitempty"`
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == PathRollback {
		if workloadtls.PeerIdentity(r.TLS) != h.identity {
			write(w, http.StatusUnauthorized, errorBody{Error: "unauthorized"})
			return
		}
		h.rollbackServe(w, r)
		return
	}
	number, kind, ok := route(r.URL.Path)
	if !ok {
		write(w, http.StatusNotFound, errorBody{Error: "not_found"})
		return
	}
	if workloadtls.PeerIdentity(r.TLS) != h.identity {
		write(w, http.StatusUnauthorized, errorBody{Error: "unauthorized"})
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		write(w, http.StatusMethodNotAllowed, errorBody{Error: "method_not_allowed"})
		return
	}
	history, err := h.open()
	if err != nil {
		write(w, http.StatusServiceUnavailable, errorBody{Error: "history_unavailable", Detail: unavailable(err)})
		return
	}
	releases, err := history.List(r.Context())
	if err != nil {
		write(w, http.StatusServiceUnavailable, errorBody{Error: "history_unavailable", Detail: unavailable(err)})
		return
	}
	releases = domain.DeriveSuperseded(releases)
	switch kind {
	case "list":
		h.list(w, r, history, releases)
	case "routes":
		h.routes(w, r, history, releases, number)
	default:
		h.diff(w, r, history, releases, number)
	}
}

// route 认路径：/v1/ops/releases、/v1/ops/releases/{n}/routes、/v1/ops/releases/{n}/diff。
func route(path string) (number uint64, kind string, ok bool) {
	if path == PathReleases {
		return 0, "list", true
	}
	rest, found := strings.CutPrefix(path, PathReleases+"/")
	if !found {
		return 0, "", false
	}
	text, kind, found := strings.Cut(rest, "/")
	if !found || (kind != "routes" && kind != "diff") {
		return 0, "", false
	}
	n, err := strconv.ParseUint(text, 10, 64)
	if err != nil || n == 0 || strconv.FormatUint(n, 10) != text {
		return 0, "", false
	}
	return n, kind, true
}

// releaseView 是发布列表的一行。
type releaseView struct {
	Number uint64 `json:"number"`
	// State 是给人看的状态（ACTIVE 而后来有更晚的 ACTIVE 的是 SUPERSEDED）；RecordedState 是历史里写下的。
	State         string `json:"state"`
	RecordedState string `json:"recorded_state"`
	StartedAt     string `json:"started_at"`
	// FinishedAt 在还没有结局时为空串。
	FinishedAt string `json:"finished_at"`
	// Command 是 publish、restart 或 rollback。
	Command string `json:"command"`
	// 谁：发布器证书里的身份和操作系统账号，都是进程自己报的，没有人核实。
	InitiatorWorkload string `json:"initiator_workload"`
	InitiatorAccount  string `json:"initiator_account"`
	// Note 是操作员的备注，没有人核实；没有备注时 HasNote 为假、Note 为空串。Fabric 发布的备注固定是 gateway-fabric。
	HasNote bool   `json:"has_note"`
	Note    string `json:"note"`
	// Snapshot 是快照摘要的前 12 位，SnapshotID 是全部 64 位。
	Snapshot     string `json:"snapshot"`
	SnapshotID   string `json:"snapshot_id"`
	RolledBackTo uint64 `json:"rolled_back_to,omitempty"`
	SupersededBy uint64 `json:"superseded_by,omitempty"`
	// Current 为真：这一条是历史里编号最大的 ACTIVE，也就是历史认为现在在用的那一条（池里实际是什么以池的记录为准，
	// gateway-control releases 里有对照）。
	Current bool `json:"current"`
	// Reason 是最后一个带原因的步骤的原因（没有生效时是为什么）。
	Reason string `json:"reason"`
	// WouldLoseRecords 为真：回到这一条会被看守的回滚口挡下（would_lose_records）：它没有 accessLog.otlp，在用的有，而网关容器的
	// 日志驱动不是 syslog（或读不到）。页面据此不给这一条回滚的按钮，而不是点了确认之后才失败。
	WouldLoseRecords bool `json:"would_lose_records"`
}

type listBody struct {
	Pool string `json:"pool"`
	// Current 是现在在用的那一条的编号；历史里没有 ACTIVE 时为 null。
	Current *uint64 `json:"current"`
	Total   int     `json:"total"`
	// Truncated 为真：还有更旧的没有列出来。
	Truncated bool `json:"truncated"`
	// RollbackEnabled 为真：这个看守启动时给了 --ops-allow-rollback，POST /v1/ops/rollback 会受理。页面据此决定要不要给回滚的按钮。
	RollbackEnabled bool `json:"rollback_enabled"`
	// LogDriver 是网关容器的日志驱动（syslog、local、none…）；没有问（在用的配置没有 otlp，用不着）或读不到时为空串。
	LogDriver string        `json:"log_driver"`
	Releases  []releaseView `json:"releases"`
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request, history ports.History, releases []domain.Release) {
	limit := DefaultLimit
	if text := r.URL.Query().Get("limit"); text != "" {
		n, err := strconv.Atoi(text)
		if err != nil || n < 1 || n > MaxLimit {
			write(w, http.StatusBadRequest, errorBody{Error: "bad_limit", Detail: "limit must be 1 to " + strconv.Itoa(MaxLimit)})
			return
		}
		limit = n
	}
	body := listBody{Pool: h.pool, Total: len(releases), RollbackEnabled: h.roll != nil, Releases: []releaseView{}}
	current := uint64(0)
	if last, ok := domain.LastActive(releases); ok {
		current = last.Number
		body.Current = &current
	}
	losing := h.losingReleases(r.Context(), history, releases, current, &body)
	for i := len(releases) - 1; i >= 0; i-- {
		if len(body.Releases) == limit {
			body.Truncated = true
			break
		}
		release := releases[i]
		body.Releases = append(body.Releases, releaseView{
			Number: release.Number, State: string(release.ShownState()), RecordedState: string(release.State()),
			StartedAt: moment(release.StartedAt()), FinishedAt: moment(release.FinishedAt()), Command: release.Command,
			InitiatorWorkload: release.By.Workload, InitiatorAccount: release.By.Account,
			HasNote: release.Note != "", Note: release.Note,
			Snapshot: domain.ShortSnapshot(release.Snapshot), SnapshotID: release.Snapshot,
			RolledBackTo: release.RolledBackTo, SupersededBy: release.SupersededBy,
			Current: release.Number == current, Reason: release.Reason(), WouldLoseRecords: losing[release.Number],
		})
	}
	write(w, http.StatusOK, body)
}

type routesBody struct {
	Pool     string                 `json:"pool"`
	Release  uint64                 `json:"release"`
	Snapshot string                 `json:"snapshot"`
	Routes   []domain.SnapshotRoute `json:"routes"`
	// Apps 只有入口池有：各个应用对调用方的要求（ADR-0041）。
	Apps []domain.SnapshotApp `json:"apps,omitempty"`
}

func find(releases []domain.Release, number uint64) (domain.Release, bool) {
	for _, release := range releases {
		if release.Number == number {
			return release, true
		}
	}
	return domain.Release{}, false
}

func routesOf(ctx context.Context, history ports.History, release domain.Release) ([]domain.SnapshotRoute, []domain.SnapshotApp, *errorBody) {
	snapshot, err := history.Snapshot(ctx, release.Snapshot)
	if err != nil {
		return nil, nil, &errorBody{Error: "snapshot_unreadable", Detail: unavailable(err)}
	}
	routes, apps, err := domain.ReadRoutesAndApps(snapshot.Content())
	if err != nil {
		return nil, nil, &errorBody{Error: "snapshot_unreadable", Detail: oneLine(err)}
	}
	return routes, apps, nil
}

func (h *Handler) routes(w http.ResponseWriter, r *http.Request, history ports.History, releases []domain.Release, number uint64) {
	release, ok := find(releases, number)
	if !ok {
		write(w, http.StatusNotFound, errorBody{Error: "release_not_found"})
		return
	}
	routes, apps, bad := routesOf(r.Context(), history, release)
	if bad != nil {
		write(w, http.StatusInternalServerError, *bad)
		return
	}
	write(w, http.StatusOK, routesBody{Pool: h.pool, Release: number, Snapshot: release.Snapshot, Routes: routes, Apps: apps})
}

type diffBody struct {
	Pool    string `json:"pool"`
	Release uint64 `json:"release"`
	// Against 是拿来比的那一条；默认是它之前最近一条到过 ACTIVE 的。没有时为 null，Diff 也是 null。
	Against *uint64 `json:"against"`
	// AgainstDefault 为真：Against 是这样默认选出来的，不是请求里指定的。
	AgainstDefault bool              `json:"against_default"`
	Diff           *domain.RouteDiff `json:"diff"`
}

func (h *Handler) diff(w http.ResponseWriter, r *http.Request, history ports.History, releases []domain.Release, number uint64) {
	release, ok := find(releases, number)
	if !ok {
		write(w, http.StatusNotFound, errorBody{Error: "release_not_found"})
		return
	}
	body := diffBody{Pool: h.pool, Release: number}
	var base domain.Release
	if text := r.URL.Query().Get("against"); text != "" {
		n, err := strconv.ParseUint(text, 10, 64)
		if err != nil || n == 0 || n == number {
			write(w, http.StatusBadRequest, errorBody{Error: "bad_against", Detail: "against must be the number of another release"})
			return
		}
		if base, ok = find(releases, n); !ok {
			write(w, http.StatusNotFound, errorBody{Error: "release_not_found", Detail: "against " + text})
			return
		}
	} else {
		body.AgainstDefault = true
		base, ok = previousEffective(releases, number)
	}
	if !ok {
		write(w, http.StatusOK, body)
		return
	}
	against := base.Number
	body.Against = &against
	after, _, bad := routesOf(r.Context(), history, release)
	if bad != nil {
		write(w, http.StatusInternalServerError, *bad)
		return
	}
	before, _, bad := routesOf(r.Context(), history, base)
	if bad != nil {
		write(w, http.StatusInternalServerError, *bad)
		return
	}
	diff := domain.DiffRoutes(before, after)
	body.Diff = &diff
	write(w, http.StatusOK, body)
}

// previousEffective 是 number 之前最近一条到过 ACTIVE 的发布。
func previousEffective(releases []domain.Release, number uint64) (domain.Release, bool) {
	sorted := append([]domain.Release(nil), releases...)
	sort.Slice(sorted, func(a, b int) bool { return sorted[a].Number < sorted[b].Number })
	for i := len(sorted) - 1; i >= 0; i-- {
		if sorted[i].Number < number && sorted[i].ReachedActive() {
			return sorted[i], true
		}
	}
	return domain.Release{}, false
}

func moment(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	return at.UTC().Format(time.RFC3339)
}

// unavailable 说历史为什么读不到：固定的几句话，不带路径（错误值里有历史目录的路径，答案会一路显示在控制台的页面上）。
func unavailable(err error) string {
	switch {
	case errors.Is(err, ports.ErrHistoryDamaged):
		return "the release history is damaged"
	case errors.Is(err, ports.ErrSnapshotDamaged):
		return "a stored snapshot does not match its digest"
	case errors.Is(err, ports.ErrSnapshotNotFound):
		return "the history has no stored snapshot for this release"
	case errors.Is(err, ErrNoHistory):
		return "the keeper was given no history directory"
	}
	return "the release history could not be read"
}

// oneLine 把错误压成一行（读快照里的路由时的错误，内容是配置文件的文字，不含路径）。
func oneLine(err error) string {
	text := strings.Join(strings.Fields(err.Error()), " ")
	if len(text) > 300 {
		text = text[:300]
	}
	return text
}

func write(w http.ResponseWriter, status int, body any) {
	encoded, err := json.Marshal(body)
	if err != nil {
		http.Error(w, `{"error":"internal"}`, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(encoded)
}

// losingReleases 是发布列表里回滚会被 would_lose_records 挡下的那些条（编号）。只在开了回滚、给了规则、历史里在用的那一条有 otlp 时才去读
// 各条的快照和驱动；别的情形一条都不标，也不问 docker。读不到在用的快照时不标（回滚口自己会查）。
func (h *Handler) losingReleases(ctx context.Context, history ports.History, releases []domain.Release, current uint64, body *listBody) map[uint64]bool {
	out := map[uint64]bool{}
	if h.roll == nil || h.guard == nil || current == 0 {
		return out
	}
	currentRelease, ok := find(releases, current)
	if !ok {
		return out
	}
	live, err := history.Snapshot(ctx, currentRelease.Snapshot)
	if err != nil || !live.HasOTLP() {
		return out
	}
	driver, err := "", errors.New("no driver probe")
	if h.guard.Driver != nil {
		driver, err = h.guard.Driver.GatewayLogDriver(ctx)
	}
	if err == nil {
		body.LogDriver = driver
		if driver == application.LogDriverSyslog {
			return out
		}
	}
	for _, release := range releases {
		if release.Number == current || !release.ReachedActive() {
			continue
		}
		target, err := history.Snapshot(ctx, release.Snapshot)
		if err == nil && !target.HasOTLP() {
			out[release.Number] = true
		}
	}
	return out
}
