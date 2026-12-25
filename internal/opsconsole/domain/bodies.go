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
	BodiesNoReqID     BodiesState = "no_req_id"    // 这条请求没有 req_id：这个功能上线之前记的
	BodiesPoolOff     BodiesState = "pool_off"     // 池清单写着这个池不记头与正文（record_bodies 为 false），请求也没有 req_id；不去找文件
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
	WhyNotRead      = "not_read"
	WhyByRule       = "by_rule"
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

// FullSide 是操作员看到的一个方向。Body 是页面显示的那段文字：个人信息的值已经遮过（application/mask.go，遮住的值夹在
// MaskStart 与 MaskEnd 之间），整份正文要另走「显示完整」（RevealBody）。
type FullSide struct {
	HeadersState string         `json:"headers_state"`
	Headers      map[string]any `json:"headers"`
	Masked       []MaskedHeader `json:"masked"`
	BodyState    string         `json:"body_state"`
	Body         *string        `json:"body"`
	BodyMasked   bool           `json:"body_masked"`
	MaskedCount  int            `json:"masked_count"` // body 里有几个值被遮了（body_masked 为真时 ≥ 1）
	// Body 只是遮过的正文的头一段（至多 DefaultBodyPart 个字节，在字符和遮住的值的边界上断）；BodyTotal 是遮过的整份的字节数，
	// BodyShown 是 Body 的字节数，BodyMore 为真是还有，要另取（GET /v1/requests/body）。整份未遮的正文永远不在这个应答里。
	BodyTotal int     `json:"body_total"`
	BodyShown int     `json:"body_shown"`
	BodyMore  bool    `json:"body_more"`
	DigitHint bool    `json:"digit_hint"` // 没有任何规则命中、而正文里有 8 位以上的数字串：页面提示「这里可能有没遮住的个人信息」
	BodySize  *int64  `json:"body_size"`
	BodyTrunc bool    `json:"body_truncated"`
	Why       *string `json:"why"`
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

// 「显示完整」的几种结果：除 BodiesOK 以及找不到的那几种（同 RequestBodies），还有这一侧没有正文可展开。
const RevealNoBody BodiesState = "no_body"

// RevealedBody 是 POST /v1/requests/body/reveal 的应答：一个方向的整份正文。
type RevealedBody struct {
	State     BodiesState `json:"state"`
	ReqID     string      `json:"req_id"`
	Side      string      `json:"side"`
	Body      *string     `json:"body"`
	BodySize  *int64      `json:"body_size"`
	BodyTrunc bool        `json:"body_truncated"`
}

// 一次给多少正文（ADR-0033 工作包 4）：2 MiB 的正文整个放进应答和页面又慢又没有必要，默认给头 100 KiB。
// 100 KiB 的 JSON 缩进后约 3000 行、遮住的值几百个，页面在一帧里排得完（工作包 4 的控制台量过）；再要就另取，最多一次 8 MiB。
const (
	DefaultBodyPart = 100 << 10
	MinBodyPart     = 1 << 10
	MaxBodyPart     = 8 << 20
)

// BodyPart 是 GET /v1/requests/body 的应答：遮过的正文从 Offset 起的一段。Text 是这一段；Next 是下一段从哪里起（没有了是 nil）；
// Total 是遮过的整份的字节数。操作员才有（查看者 403）。
type BodyPart struct {
	State  BodiesState `json:"state"`
	ReqID  string      `json:"req_id"`
	Side   string      `json:"side"`
	Offset int         `json:"offset"`
	Text   *string     `json:"text"`
	Next   *int        `json:"next"`
	Total  int         `json:"total"`
}
