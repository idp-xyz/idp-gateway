package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
)

// 控制台读 <池>/<日>.bodies.jsonl 里的一行（ADR-0033 决策 1）：写它的是本包的 BodiesRecord（bodies.go）；这里是读的一边，
// 严格解码一行。头与正文的状态、没记的原因的常量在 bodies.go。

// WhyUnknown：读到的 why 不在已知的码里（契约只增不改；读成 unknown，页面照常显示）。
const WhyUnknown = "unknown"

// BodySide 是一个方向（请求或应答）。
type BodySide struct {
	HeadersState string         `json:"headers_state"`
	Headers      map[string]any `json:"headers,omitempty"` // 值是 string 或 []string
	Masked       []MaskedHeader `json:"masked,omitempty"`
	BodyState    string         `json:"body_state"`
	Body         string         `json:"body,omitempty"`
	BodySize     *int64         `json:"body_size,omitempty"`
	BodyTrunc    bool           `json:"body_truncated,omitempty"`
	Why          string         `json:"why,omitempty"`
}

// BodiesLine 是一行。
type BodiesLine struct {
	V     int      `json:"v"`
	ReqID string   `json:"req_id"`
	Ts    string   `json:"ts"`
	Req   BodySide `json:"req"`
	Resp  BodySide `json:"resp"`
}

// ErrBadBodiesLine：这一行不是约定的形状。
var ErrBadBodiesLine = errors.New("gatewaylogs: the bodies line is not in the agreed shape")

var knownWhy = map[string]bool{WhyTooLarge: true, WhyCompressed: true, WhyBinary: true, WhyFieldMissing: true, WhyGuard: true, WhyNotRead: true, WhyByRule: true}

// rawSide 与 BodySide 的区别：头的值先按原样收下再逐个检查。
type rawSide struct {
	HeadersState string                     `json:"headers_state"`
	Headers      map[string]json.RawMessage `json:"headers"`
	Masked       []MaskedHeader             `json:"masked"`
	BodyState    string                     `json:"body_state"`
	Body         *string                    `json:"body"`
	BodySize     *int64                     `json:"body_size"`
	BodyTrunc    bool                       `json:"body_truncated"`
	Why          string                     `json:"why"`
}

type rawLine struct {
	V     int     `json:"v"`
	ReqID string  `json:"req_id"`
	Ts    string  `json:"ts"`
	Req   rawSide `json:"req"`
	Resp  rawSide `json:"resp"`
}

// DecodeBodiesLine 严格地读一行：不认的字段、不认的版本、不认的状态、头的值不是字符串（或字符串的数组）、
// 一行后面还有别的东西，都是 ErrBadBodiesLine。唯一放宽的是 why：不认识的码读成 "unknown"。
func DecodeBodiesLine(line []byte) (BodiesLine, error) {
	var raw rawLine
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		return BodiesLine{}, fmt.Errorf("%w: %v", ErrBadBodiesLine, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return BodiesLine{}, fmt.Errorf("%w: trailing data", ErrBadBodiesLine)
	}
	if raw.V != BodiesVersion || raw.ReqID == "" {
		return BodiesLine{}, fmt.Errorf("%w: version or req_id", ErrBadBodiesLine)
	}
	req, err := raw.Req.side()
	if err != nil {
		return BodiesLine{}, fmt.Errorf("%w: req: %v", ErrBadBodiesLine, err)
	}
	resp, err := raw.Resp.side()
	if err != nil {
		return BodiesLine{}, fmt.Errorf("%w: resp: %v", ErrBadBodiesLine, err)
	}
	return BodiesLine{V: raw.V, ReqID: raw.ReqID, Ts: raw.Ts, Req: req, Resp: resp}, nil
}

func (r rawSide) side() (BodySide, error) {
	if r.HeadersState != StateRecorded && r.HeadersState != StateNotRecorded {
		return BodySide{}, errors.New("headers_state")
	}
	if r.BodyState != StateRecorded && r.BodyState != StateEmpty && r.BodyState != StateNotRecorded {
		return BodySide{}, errors.New("body_state")
	}
	if r.BodySize != nil && *r.BodySize < 0 {
		return BodySide{}, errors.New("body_size")
	}
	out := BodySide{HeadersState: r.HeadersState, Masked: r.Masked, BodyState: r.BodyState, BodySize: r.BodySize, BodyTrunc: r.BodyTrunc}
	if len(r.Headers) > 0 {
		out.Headers = make(map[string]any, len(r.Headers))
		for name, v := range r.Headers {
			var one string
			if json.Unmarshal(v, &one) == nil {
				out.Headers[name] = one
				continue
			}
			var many []string
			if json.Unmarshal(v, &many) != nil || many == nil {
				return BodySide{}, errors.New("a header value is neither a string nor a list of strings")
			}
			out.Headers[name] = many
		}
	}
	if r.BodyState == StateRecorded && r.Body != nil {
		out.Body = *r.Body
	}
	if r.Why != "" {
		out.Why = r.Why
		if !knownWhy[r.Why] {
			out.Why = WhyUnknown
		}
	}
	return out, nil
}

var readReqIDShape = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// ValidReqID：req_id 进查找的子串预筛，只许 uuid 一类的字符。
func ValidReqID(id string) bool { return readReqIDShape.MatchString(id) }
