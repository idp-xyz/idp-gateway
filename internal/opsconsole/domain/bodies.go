package domain

import (
	"errors"
	"time"
)

// 一个请求的请求头与正文（ADR-0033 决策 1、8）。数据在 gateway-logd 写的 <池>/<日>.bodies.jsonl 里，
// 请求列表不碰它；打开一个请求的详情时才按 req_id 去取。

// BodiesState 是「这一次取的结果」。除 ok 外都没有头与正文，页面各写一句话（console/src/wording.json 的 bodies_state）。
type BodiesState string

const (
	BodiesOK          BodiesState = "ok"
	BodiesNoReqID     BodiesState = "no_req_id"    // 这条请求没有 req_id：这个功能之前记的，或者这个池没有记
	BodiesFileMissing BodiesState = "file_missing" // 那一天没有正文文件：过期删掉了，或者从没写过
	BodiesNotInFile   BodiesState = "not_in_file"  // 文件在，里面没有这一行：logd 停着，或数据报丢了
	BodiesUnreadable  BodiesState = "unreadable"   // 读不了：权限、写坏了、一行太长
)

// BodiesView 是应答给到什么程度：操作员看全，查看者只看事实（ADR-0033 决策 8）。
type BodiesView string

const (
	ViewFull  BodiesView = "full"
	ViewFacts BodiesView = "facts"
)

// 没有记的原因。与 internal/gatewaylogs/domain 的 Why* 是同一张表（契约固定的）；控制台的包不导入别的限界上下文，所以这里再写一遍，
// tests/contracts/test_console_wording.py 核对页面的对照表里每一个都有话。
const (
	WhyTooLarge     = "too_large"
	WhyCompressed   = "compressed"
	WhyBinary       = "binary"
	WhyFieldMissing = "field_missing"
	WhyGuard        = "guard"
	WhyUnknown      = "unknown"
)

// 读正文文件的一侧给的几种失败。
var (
	ErrBodiesFileMissing = errors.New("bodies file missing")
	ErrBodiesNotInFile   = errors.New("request not in the bodies file")
	ErrBodiesUnreadable  = errors.New("bodies file unreadable")
)

// MaskedHeader 是名字像凭证的头，值是网关里缩短之后的样子。
type MaskedHeader struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// StoredSide 是读到的一个方向，原样。只在后端里用，不直接给任何人：给出去的是 FullSide 或 FactsSide。
type StoredSide struct {
	HeadersState string
	Headers      map[string]any
	Masked       []MaskedHeader
	BodyState    string
	Body         string
	BodySize     *int64
	BodyTrunc    bool
	Why          string
}

// StoredBodies 是读到的一行。
type StoredBodies struct {
	ReqID, Ts string
	Req, Resp StoredSide
}

// FullSide 是操作员看到的一个方向。Body 是页面显示的那段文字：今天是原文；个人信息的遮罩（工作包 2）在 present 里换掉它，
// 并把 BodyMasked 置真，页面不用改形状。
type FullSide struct {
	HeadersState string         `json:"headers_state"`
	Headers      map[string]any `json:"headers"`
	Masked       []MaskedHeader `json:"masked"`
	BodyState    string         `json:"body_state"`
	Body         *string        `json:"body"`
	BodyMasked   bool           `json:"body_masked"`
	BodySize     *int64         `json:"body_size"`
	BodyTrunc    bool           `json:"body_truncated"`
	Why          *string        `json:"why"`
}

// FactsSide 是查看者看到的一个方向：头记没记、正文的状态与大小、有没有被截、没记的原因。没有头的名字，没有头的值，没有正文，
// 连字段也没有：这个类型里根本没有放它们的地方。
type FactsSide struct {
	HeadersState string  `json:"headers_state"`
	BodyState    string  `json:"body_state"`
	BodySize     *int64  `json:"body_size"`
	BodyTrunc    bool    `json:"body_truncated"`
	Why          *string `json:"why"`
}

// RequestBodies 是 GET /v1/requests/detail 的应答。Req、Resp 的类型随 View 变：full 是 FullSide，facts 是 FactsSide；
// 状态不是 ok 时都没有。
type RequestBodies struct {
	State BodiesState `json:"state"`
	View  BodiesView  `json:"view"`
	ReqID string      `json:"req_id"`
	Req   any         `json:"req"`
	Resp  any         `json:"resp"`
}

// BodiesFinder 的参数：Ts 是元数据行里的时间，只用来定哪一天。
type BodiesKey struct {
	Pool  Pool
	Ts    time.Time
	ReqID string
}
