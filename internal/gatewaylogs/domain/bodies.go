package domain

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// 请求与应答的头和正文（ADR-0033 工作包 1）。网关的一行里这些字段是（internal/routecompile/domain/bodylog.go 写出它们）：
//
//	req_id="…"  req_h="名字: 值\n名字: 值"  req_h_masked="名字: 缩短后的值\n…"  req_body="…"  req_body_size=N
//	resp_h  resp_h_masked  resp_body  resp_body_size（同样）
//	body_rule="unrecorded"  这个请求的路径在规格的名单里，正文不留（ADR-0046）；没有名单的池没有这一项
//
// 字符串都带引号，里面是 Rust 的 Debug 转义（\" \\ \n \r \t \0 \u{1f}）；大小是裸整数。logd 把它们拆到
// <池>/<日>.bodies.jsonl 的一行里（格式见 BodiesRecord），元数据行只多一个 req_id。

// BodiesVersion 是 bodies 文件一行的版本。
const BodiesVersion = 1

// 一侧（请求或应答）的状态与不记的原因。
const (
	StateRecorded    = "recorded"
	StateNotRecorded = "not_recorded"
	StateEmpty       = "empty"

	WhyTooLarge     = "too_large"     // 超过网关的缓冲上限
	WhyCompressed   = "compressed"    // Content-Encoding 写着压缩，文字不留
	WhyBinary       = "binary"        // 不是有效的 UTF-8 文本
	WhyFieldMissing = "field_missing" // 网关没写这个字段，也不知道更好的原因
	WhyNotRead      = "not_read"      // 网关在读请求正文之前就答了（401、403、404、429……）；只用于请求一侧
	WhyByRule       = "by_rule"       // 入口规格写了这个路径的正文不留（ADR-0046）
	WhyGuard        = "guard"         // 守卫拒绝存它（这一版不会写出来：守卫只换不拒，见 guard.go）
)

// DefaultBodyBufferLimit 是 agentgateway 的 maxBufferSize 缺省（ADR-0033 第 7 条）：正文超过它，网关两个方向的
// 正文字段都不写。logd 靠它与 content-length 头判断「没写」是不是因为太大。
const DefaultBodyBufferLimit = 2 << 20

// MaskedHeader 是一个名字像凭证的头，值是网关缩短后的样子。
type MaskedHeader struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Side 是 BodiesRecord 的一侧。字段先后固定（契约 §2）。
type Side struct {
	HeadersState  string            `json:"headers_state"`
	Headers       map[string]string `json:"headers"`
	Masked        []MaskedHeader    `json:"masked"`
	BodyState     string            `json:"body_state"`
	Body          string            `json:"body,omitempty"`
	BodySize      *int64            `json:"body_size,omitempty"`
	BodyTruncated bool              `json:"body_truncated"`
	Why           string            `json:"why,omitempty"` // 只对正文：body_state 是 not_recorded 时
}

// BodiesRecord 是 <池>/<日>.bodies.jsonl 的一行。
type BodiesRecord struct {
	V     int    `json:"v"`
	ReqID string `json:"req_id"`
	Ts    string `json:"ts"`
	Req   Side   `json:"req"`
	Resp  Side   `json:"resp"`
}

// NormaliseOptions 是规范化时 logd 要知道的、不在日志行里的东西。
type NormaliseOptions struct {
	// BodyBufferLimit 是网关的 maxBufferSize；0 取 DefaultBodyBufferLimit。
	BodyBufferLimit int64
}

func (o NormaliseOptions) bufferLimit() int64 {
	if o.BodyBufferLimit > 0 {
		return o.BodyBufferLimit
	}
	return DefaultBodyBufferLimit
}

var reqIDShape = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

var headerNameShape = regexp.MustCompile("^[a-z0-9!#$%&'*+.^_`|~-]{1,64}$")

// bodiesFrom 读一行网关日志里的新字段。没有合法的 req_id 就没有记录（旧行、手改的配置），返回 nil。
func bodiesFrom(fields map[string]rawField, ts string, g *Guard, opts NormaliseOptions) (reqID string, rec *BodiesRecord) {
	raw, ok := fields["req_id"]
	if !ok {
		return "", nil
	}
	id, ok := raw.text()
	if !ok || !reqIDShape.MatchString(id) {
		return "", nil
	}
	rule, _ := fields["body_rule"].text()
	unrecorded := rule == "unrecorded"
	return id, &BodiesRecord{
		V: BodiesVersion, ReqID: id, Ts: ts,
		Req:  side(fields, "req", unrecorded, g, opts),
		Resp: side(fields, "resp", unrecorded, g, opts),
	}
}

func side(fields map[string]rawField, prefix string, unrecorded bool, g *Guard, opts NormaliseOptions) Side {
	s := Side{HeadersState: StateNotRecorded, Headers: map[string]string{}, Masked: []MaskedHeader{}}
	plain, plainOK := fields[prefix+"_h"].text()
	masked, maskedOK := fields[prefix+"_h_masked"].text()
	var contentLength int64 = -1
	var contentEncoding string
	if plainOK && maskedOK {
		s.HeadersState = StateRecorded
		for _, line := range strings.Split(plain, "\n") {
			name, value, ok := splitHeaderLine(line)
			if !ok {
				continue
			}
			if old, dup := s.Headers[name]; dup {
				value = old + ", " + value
			}
			s.Headers[name] = g.Body(value)
		}
		for _, line := range strings.Split(masked, "\n") {
			name, value, ok := splitHeaderLine(line)
			if !ok {
				continue
			}
			s.Masked = append(s.Masked, MaskedHeader{Name: name, Value: g.Body(value)})
		}
	} else if plainOK {
		// 头缩短的那一半没写出来：凭证头在不在、什么样不知道，整个头都不留。但 content-* 两项是正文的判断要用的。
		s.HeadersState = StateNotRecorded
	}
	if plainOK {
		for _, line := range strings.Split(plain, "\n") {
			name, value, ok := splitHeaderLine(line)
			switch {
			case ok && name == "content-length":
				if n, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64); err == nil && n >= 0 {
					contentLength = n
				}
			case ok && name == "content-encoding":
				contentEncoding = strings.ToLower(value)
			}
		}
	}

	bodyField, bodyOK := fields[prefix+"_body"]
	sizeField, sizeOK := fields[prefix+"_body_size"]
	var size int64 = -1
	if sizeOK && !sizeField.quoted {
		if n, err := strconv.ParseInt(sizeField.raw, 10, 64); err == nil && n >= 0 {
			size = n
		}
	}
	if size >= 0 {
		s.BodySize = &size
	}
	text, textOK := bodyField.text()
	switch {
	case !bodyOK && size < 0:
		// 两个字段都没有：网关在超过缓冲上限时是这样的（ADR-0033 第 7 条）。
		s.BodyState, s.Why = StateNotRecorded, WhyFieldMissing
		if contentLength > opts.bufferLimit() {
			s.Why = WhyTooLarge
			s.BodySize = &contentLength // 大小来自头，不是网关量的；契约里 body_size 是原始大小
		}
	case !bodyOK || !textOK || size < 0:
		s.BodyState, s.Why = StateNotRecorded, WhyFieldMissing
	case size == 0 && contentLength > 0 && prefix == "req":
		// 网关在读请求正文之前就拒绝了请求（401、403、404、429……）：它写的正文是空的，但头说发来了正文（ADR-0033 第 4 条）。
		// 只有请求一侧会这样。应答一侧同样的样子（正文空、content-length 大于 0）是 HEAD 或 304 的应答：头描述的是
		// 本来会有的正文，根本没有发，所以那一侧按 empty 算，不叫 not_read。
		s.BodyState, s.Why = StateNotRecorded, WhyNotRead
		s.BodySize = &contentLength
	case size == 0:
		s.BodyState = StateEmpty
	case unrecorded:
		// 正文字段这时本来就是空的；真带着字也不留。
		s.BodyState, s.Why = StateNotRecorded, WhyByRule
	case compressed(contentEncoding):
		s.BodyState, s.Why = StateNotRecorded, WhyCompressed
	case !utf8.ValidString(text) || notText(text):
		s.BodyState, s.Why = StateNotRecorded, WhyBinary
	case text == "":
		s.BodyState, s.Why = StateNotRecorded, WhyFieldMissing
	default:
		s.BodyState = StateRecorded
		s.BodyTruncated = size > int64(len(text))
		s.Body = g.Body(text)
	}
	return s
}

func splitHeaderLine(line string) (name, value string, ok bool) {
	name, value, ok = strings.Cut(line, ": ")
	if !ok || !headerNameShape.MatchString(name) {
		return "", "", false
	}
	return name, value, true
}

// compressed：Content-Encoding 里有 identity 之外的编码。
func compressed(encoding string) bool {
	for _, part := range strings.Split(encoding, ",") {
		if p := strings.TrimSpace(part); p != "" && p != "identity" {
			return true
		}
	}
	return false
}

// notText：string(body) 在 1.7.0 里对无效字节给 U+FFFD，对控制字符给 \u{1} 一类的转义（解出来是控制字符）；
// 有其中任何一个，就不是文本。\t \n \r 是文本的一部分。
func notText(s string) bool {
	for _, r := range s {
		switch {
		case r == utf8.RuneError, r == 0x7f, r >= 0x80 && r < 0xa0:
			return true
		case r < 0x20 && r != '\t' && r != '\n' && r != '\r':
			return true
		}
	}
	return false
}

// ---- 一行里的字段：带引号的字符串（Rust 的 Debug 转义）或裸的一段 ----

// rawField 是一个 k=v 的 v：raw 是引号里面还没解转义的文字（带引号时）或到下一个空格的一段。
type rawField struct {
	raw    string
	quoted bool
	plain  bool // OTLP 来的字符串：已经是文字，没有转义要解
}

// text 解出带引号的字符串。不带引号的、转义读不懂的返回 false。零值（字段不存在）也是 false。
func (f rawField) text() (string, bool) {
	if !f.quoted {
		return "", false
	}
	if f.plain {
		return f.raw, true
	}
	return unescapeRust(f.raw)
}

// unescapeRust 读 Rust 的 Debug 转义：\" \\ \' \n \r \t \0 \u{十六进制}。别的反斜杠开头的都读不懂。
func unescapeRust(s string) (string, bool) {
	if !strings.Contains(s, `\`) {
		return s, true
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		c := s[i]
		if c != '\\' {
			b.WriteByte(c)
			i++
			continue
		}
		if i+1 >= len(s) {
			return "", false
		}
		switch s[i+1] {
		case '"', '\\', '\'':
			b.WriteByte(s[i+1])
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		case '0':
			b.WriteByte(0)
		case 'u':
			if i+2 >= len(s) || s[i+2] != '{' {
				return "", false
			}
			end := strings.IndexByte(s[i+3:], '}')
			if end < 1 || end > 6 {
				return "", false
			}
			n, err := strconv.ParseUint(s[i+3:i+3+end], 16, 32)
			if err != nil || n > utf8.MaxRune || (n >= 0xD800 && n < 0xE000) {
				return "", false
			}
			b.WriteRune(rune(n))
			i += 3 + end + 1
			continue
		default:
			return "", false
		}
		i += 2
	}
	return b.String(), true
}

// MarshalLine 是 bodies 文件里的一行：紧凑 JSON 加换行。
func (r BodiesRecord) MarshalLine() ([]byte, error) {
	// 不转义 < > &：整份正文最多 2 MiB 一个方向，HTML 转义会让一个字节变六个，一行就可能超过控制台读一行的上限（16 MiB）。
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(r); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
