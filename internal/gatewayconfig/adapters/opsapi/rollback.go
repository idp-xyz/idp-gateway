package opsapi

// 看守的写路径：POST /v1/ops/rollback（docs/adr/ADR-0032.md 决策 11，工作包 6）。整个 opsapi 里唯一的写。
//
// 开关：看守启动时没给 --ops-allow-rollback 就没有 Roller，这个路径答 404 rollback_disabled（读路径不受影响）。
// 身份：与读路径同一个检查，只认 --ops-identity 那一个（握手已经只放运维控制台 CA 签的证书进来）。
// 执行的是 application.Publisher.RollbackExpecting，也就是 gateway-control rollback --to 的同一段应用层代码，
// 外加一道在池的锁里做的 expect_current 核对。与看守自己的对账、与别的发布、回滚的互斥是池的目录锁（flock，
// 非阻塞）：占不到就是 409 busy，不排队。
//
// 应答的 result 字段分三种，控制台据此分开转给页面：
//
//	done      200  做成了：release（新的发布编号）、snapshot_id（现在在用的快照）、observed_digest（网关报告的运行配置摘要）
//	rejected  400 404 409 422  没做成：error（原因码）。pool_touched 为假时池没有被碰过；为真时（not_effective）
//	                           换上去了没有生效，上一份已经放回去并得到确认
//	unknown   500  不知道做成没有：中途出错，history 里是历史记到哪一步
//
// 别的状态码（401 身份、405 方法）用读路径同一个 {"error":…}，不带 result。

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"mime"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"go.idp.xyz/idp-gateway/internal/gatewayconfig/application"
	"go.idp.xyz/idp-gateway/internal/gatewayconfig/domain"
	"go.idp.xyz/idp-gateway/internal/gatewayconfig/ports"
)

const (
	// PathRollback 是回滚的路径。
	PathRollback = "/v1/ops/rollback"
	// MaxRollbackBody 是请求正文最多多少字节。
	MaxRollbackBody = 4 << 10
	// MaxBy 是 by 最长多少字节。
	MaxBy = 128
	// NotePrefix 是写进历史的备注的开头：标明这一条来自运维控制台，操作者和理由都是它转来的、没有人核实。
	NotePrefix = "ops-console "
	// DefaultRollbackTimeout 是一次回滚最多做多久（离线加载、换上去、等网关、记历史）。
	DefaultRollbackTimeout = 90 * time.Second
)

// RollbackRequest 是通过检查的请求。
type RollbackRequest struct {
	To            uint64
	ExpectCurrent uint64
	// By 与 Reason 已经检查过；Note 是写进历史的备注（NotePrefix + by + ": " + reason），长度已核对。
	By, Reason, Note string
}

// Roller 做一次回滚。返回错误的含义同 application.Publisher：Result.Release 为 0 时池没有被碰过。
type Roller func(ctx context.Context, request RollbackRequest) (application.Result, error)

// WithRollback 打开回滚的写路径。timeout 为 0 用 DefaultRollbackTimeout。
// logger 可以为空：错误的全文（里面可能有路径、地址）只写在那里，应答里是固定的话。
func (h *Handler) WithRollback(roll Roller, timeout time.Duration, logger *log.Logger) *Handler {
	if timeout <= 0 {
		timeout = DefaultRollbackTimeout
	}
	h.roll, h.rollTimeout, h.logger = roll, timeout, logger
	return h
}

// WithRecordGuard 让发布列表带 would_lose_records 与 log_driver（它与回滚口里的检查是同一个 application.RecordGuard）。
func (h *Handler) WithRecordGuard(guard application.RecordGuard) *Handler {
	h.guard = &guard
	return h
}

func (h *Handler) logf(format string, args ...any) {
	if h.logger != nil {
		h.logger.Printf(format, args...)
	}
}

// BuildNote 是写进历史的备注。
func BuildNote(by, reason string) string { return NotePrefix + "(" + by + "): " + reason }

type rollbackBody struct {
	To            *uint64 `json:"to"`
	Reason        *string `json:"reason"`
	By            *string `json:"by"`
	ExpectCurrent *uint64 `json:"expect_current"`
}

// reply 是 POST 的应答。字段没有值时不写出来。
type reply struct {
	Result string `json:"result"`
	Error  string `json:"error,omitempty"`
	Detail string `json:"detail,omitempty"`
	// done
	Outcome         string `json:"outcome,omitempty"`
	Release         uint64 `json:"release,omitempty"`
	RolledBackTo    uint64 `json:"rolled_back_to,omitempty"`
	Previous        string `json:"previous_snapshot_id,omitempty"`
	Snapshot        string `json:"snapshot,omitempty"`
	SnapshotID      string `json:"snapshot_id,omitempty"`
	ObservedDigest  string `json:"observed_digest,omitempty"`
	HistoryComplete *bool  `json:"history_complete,omitempty"`
	// Warnings 是发布器说的警告有几条；原文在看守的日志里（里面可能有路径）。
	Warnings int `json:"warnings,omitempty"`
	// rejected
	PoolTouched *bool    `json:"pool_touched,omitempty"`
	Current     *uint64  `json:"current,omitempty"`
	Restart     []string `json:"restart,omitempty"`
	// unknown
	History *historyPosition `json:"history,omitempty"`
}

// historyPosition 是历史里这一次回滚记到哪一步了。
type historyPosition struct {
	Release uint64 `json:"release"`
	State   string `json:"state"`
	Step    string `json:"step,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

func rejected(code, detail string) reply {
	no := false
	return reply{Result: "rejected", Error: code, Detail: detail, PoolTouched: &no}
}

func (h *Handler) rollbackServe(w http.ResponseWriter, r *http.Request) {
	if h.roll == nil {
		write(w, http.StatusNotFound, reply{Result: "rejected", Error: "rollback_disabled", Detail: "this keeper was not started with --ops-allow-rollback"})
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		write(w, http.StatusMethodNotAllowed, errorBody{Error: "method_not_allowed"})
		return
	}
	if mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mediaType != "application/json" {
		write(w, http.StatusBadRequest, rejected("bad_request", "the content type must be application/json"))
		return
	}
	request, bad := decodeRollback(r)
	if bad != nil {
		write(w, http.StatusBadRequest, *bad)
		return
	}
	// 回滚要等网关加载和回读，比服务器默认的写超时长：给这一个请求另设。
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(h.rollTimeout + 15*time.Second))
	// 客户端等得不耐烦断开，不能让做了一半的回滚跟着取消：发布器动过池之后本来也不随 ctx 取消，但前面的几步（离线加载）会。
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), h.rollTimeout)
	defer cancel()
	result, err := h.roll(ctx, request)
	status, body := h.describe(request, result, err)
	write(w, status, body)
}

func decodeRollback(r *http.Request) (RollbackRequest, *reply) {
	var request RollbackRequest
	raw, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, MaxRollbackBody))
	if err != nil {
		bad := rejected("bad_request", "the body could not be read or is longer than "+itoa(MaxRollbackBody)+" bytes")
		return request, &bad
	}
	var body rollbackBody
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		bad := rejected("bad_request", "the body is not the expected JSON object")
		return request, &bad
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		bad := rejected("bad_request", "unexpected data after the JSON object")
		return request, &bad
	}
	switch {
	case body.To == nil || *body.To == 0:
		bad := rejected("bad_to", "to must be a release number")
		return request, &bad
	case body.ExpectCurrent == nil || *body.ExpectCurrent == 0:
		bad := rejected("bad_expect_current", "expect_current must be the number of the release the operator saw in use")
		return request, &bad
	case body.Reason == nil || *body.Reason == "":
		bad := rejected("bad_reason", "reason is required")
		return request, &bad
	case body.By == nil || *body.By == "":
		bad := rejected("bad_by", "by is required")
		return request, &bad
	case len(*body.By) > MaxBy || !plain(*body.By):
		bad := rejected("bad_by", "by must be 1 to "+itoa(MaxBy)+" bytes of plain text")
		return request, &bad
	case len(*body.Reason) > domain.MaxNoteBytes || !plain(*body.Reason):
		bad := rejected("bad_reason", "reason must be 1 to "+itoa(domain.MaxNoteBytes)+" bytes of plain text without control characters")
		return request, &bad
	}
	note := BuildNote(*body.By, *body.Reason)
	if domain.ValidateNote(note) != nil {
		bad := rejected("reason_too_long", "the history note (who and why) would be longer than "+itoa(domain.MaxNoteBytes)+" bytes")
		return request, &bad
	}
	return RollbackRequest{To: *body.To, ExpectCurrent: *body.ExpectCurrent, By: *body.By, Reason: *body.Reason, Note: note}, nil
}

func plain(text string) bool {
	if !utf8.ValidString(text) {
		return false
	}
	for _, r := range text {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// describe 把发布器的结局整理成状态码和应答。
func (h *Handler) describe(request RollbackRequest, result application.Result, err error) (int, reply) {
	no, yes := false, true
	if err != nil {
		if errors.Is(err, ports.ErrBusy) {
			return http.StatusConflict, rejected("busy", "another publication, rollback or the keeper's own reconcile holds the pool; nothing was done, try again in a moment")
		}
		h.logf("rollback to %d: %v", request.To, err)
		if result.Release == 0 {
			// 动手之前的第一步（往历史里开一条）都没有成：池没有被碰过。
			return http.StatusUnprocessableEntity, rejected("not_done", "the rollback could not be started and the pool was not touched: "+unavailable(err))
		}
		return http.StatusInternalServerError, h.unknown(request, result, "error",
			"the rollback stopped on an error after it had begun; the full error is in the keeper's log")
	}
	switch result.Outcome {
	case application.OutcomeActive, application.OutcomeActiveNotRecorded:
		body := reply{Result: "done", Outcome: string(result.Outcome), Release: result.Release, RolledBackTo: request.To,
			Previous: result.Previous, Snapshot: domain.ShortSnapshot(result.Snapshot), SnapshotID: result.Snapshot,
			ObservedDigest: result.Observed.Digest, HistoryComplete: &yes, Warnings: len(result.Warnings)}
		for _, warning := range result.Warnings {
			h.logf("rollback to %d: warning: %s", request.To, warning)
		}
		if result.Outcome == application.OutcomeActiveNotRecorded {
			body.HistoryComplete, body.Detail = &no, lineOf(result.Reason)
		}
		return http.StatusOK, body
	case application.OutcomeCurrentChanged:
		body := rejected(application.CodeCurrentChanged, lineOf(result.Reason))
		current := result.Current
		body.Current = &current
		return http.StatusConflict, body
	case application.OutcomeRestored:
		body := rejected("not_effective", lineOf(result.Reason))
		body.PoolTouched, body.Release = &yes, result.Release
		return http.StatusUnprocessableEntity, body
	case application.OutcomeUnknown:
		h.logf("rollback to %d: outcome UNKNOWN: %s", request.To, result.Reason)
		return http.StatusInternalServerError, h.unknown(request, result, "UNKNOWN",
			"the new snapshot did not take effect and the keeper could not confirm that the previous one is back; the pool needs a reconcile (details are in the keeper's log)")
	case application.OutcomeRestartRequired:
		body := rejected("restart_required", lineOf(result.Reason))
		body.Restart = result.Restart
		return http.StatusUnprocessableEntity, body
	case application.OutcomePoolNotReady:
		return http.StatusUnprocessableEntity, rejected("pool_not_ready", lineOf(result.Reason))
	case application.OutcomeRefused:
		code := result.Code
		status := http.StatusUnprocessableEntity
		switch code {
		case application.CodeReleaseNotFound:
			status = http.StatusNotFound
		case "":
			code = "refused"
		}
		if code == "history_unavailable" {
			// 原因里有读历史时的错误全文，可能带路径：全文只写日志，应答里是固定的话。
			h.logf("rollback to %d: refused, history unavailable: %s", request.To, result.Reason)
			return status, rejected(code, "the release history could not be read, so nothing was done to the pool; the reason is in the keeper's log")
		}
		return status, rejected(code, lineOf(result.Reason))
	}
	// 不认识的结局：不假装知道。
	h.logf("rollback to %d: unexpected outcome %q: %s", request.To, result.Outcome, result.Reason)
	return http.StatusInternalServerError, h.unknown(request, result, string(result.Outcome), "the keeper reported an outcome this rollback does not know")
}

// unknown 是「不知道做成没有」：把历史里这一条现在记到哪一步如实写出来。
func (h *Handler) unknown(request RollbackRequest, result application.Result, outcome, detail string) reply {
	body := reply{Result: "unknown", Outcome: outcome, Detail: detail, Release: result.Release, RolledBackTo: request.To}
	if result.Release == 0 {
		return body
	}
	body.History = &historyPosition{Release: result.Release, State: "unreadable"}
	history, err := h.open()
	if err != nil {
		return body
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	release, err := history.Get(ctx, result.Release)
	if err != nil {
		return body
	}
	body.History.State = string(release.State())
	if n := len(release.Steps); n > 0 {
		body.History.Step, body.History.Reason = release.Steps[n-1].Name, release.Reason()
	}
	return body
}

// lineOf 把发布器给的原因压成一行、最多 300 字节。
func lineOf(text string) string { return oneLine(errors.New(text)) }
