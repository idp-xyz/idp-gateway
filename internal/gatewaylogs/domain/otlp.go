package domain

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// OTLP 的接收（ADR-0033 工作包 4）。agentgateway 1.7.0 的 `accessLog.otlp`（protocol: http）向 <host><path> POST
// `application/x-protobuf`，正文是 ExportLogsServiceRequest；一个请求一个批次（量到的第 24 条）。
// 这里只读用得着的那一条路径，别的字段按线上类型跳过：
//
//	ExportLogsServiceRequest { resource_logs(1): ResourceLogs }
//	ResourceLogs             { scope_logs(2): ScopeLogs }
//	ScopeLogs                { log_records(2): LogRecord }
//	LogRecord                { time_unix_nano(1) fixed64, severity_number(2), severity_text(3) string,
//	                           attributes(6): KeyValue, observed_time_unix_nano(11) fixed64 }
//	KeyValue                 { key(1) string, value(2): AnyValue }
//	AnyValue                 { string_value(1), bool_value(2), int_value(3), double_value(4) }；数组、键值表、字节只留一个占位
//
// 不用第三方库（go.mod 没有依赖）。输入是不可信的（回环以外的地址也可能是别的容器），所以每一处长度都对着剩下的字节查，
// 数量、深度、单个键值的大小都有上限；坏输入返回 ErrOTLPMalformed，不 panic（fuzz 测试与真载荷截断/改坏的语料测过）。

// ErrOTLPMalformed：不是合法的（或超出上限的）ExportLogsServiceRequest。
var ErrOTLPMalformed = errors.New("gatewaylogs: malformed OTLP request")

// 上限。记录数是一个批次里最多多少条（网关一个请求一个批次，留余量给别的发送者）。
const (
	otlpMaxRecords    = 256
	otlpMaxAttributes = 128
	otlpMaxKeyBytes   = 256
)

// OTLPValue 是一个属性值：字符串，或整数（大小、状态码），或别的（占位，不进日志）。
type OTLPValue struct {
	Str   string
	Int   int64
	IsInt bool
	Other bool
}

// OTLPRecord 是一条日志记录。
type OTLPRecord struct {
	Time     time.Time // observed_time_unix_nano，没有就取 time_unix_nano，都没有是零值
	Severity string
	Attrs    map[string]OTLPValue
}

// ErrOTLPRecordTooLarge：一条记录比 maxRecord 大（正文超过网关的缓冲上限不会发生；这是别的发送者）。
var ErrOTLPRecordTooLarge = errors.New("gatewaylogs: OTLP record too large")

// DecodeOTLP 读一个放在内存里的 ExportLogsServiceRequest（测试用；接收端走 DecodeOTLPStream）。
func DecodeOTLP(b []byte, maxValue int) ([]OTLPRecord, error) {
	var out []OTLPRecord
	err := DecodeOTLPStream(bytes.NewReader(b), int64(len(b)), int64(len(b)), maxValue, func(r OTLPRecord) error {
		if len(out) >= otlpMaxRecords {
			return ErrOTLPMalformed
		}
		out = append(out, r)
		return nil
	})
	return out, err
}

// DecodeOTLPStream 从 r 里一条一条读记录，每读完一条调 fn：内存里最多一条记录（不是整个批次）。网关按条数攒批次（量到的：一个
// POST 里几百条，2 MiB 的正文一批就是几百兆），所以不能先把整个请求读进内存再解。total 是请求的长度（-1 是不知道，读到干净的结尾为止）；
// maxRecord 是一条记录最多多少字节，maxValue 是一个字符串值最多多少字节。fn 返回的错误原样返回。
// 外层（resource_logs、scope_logs）一层层往里走，不缓冲；别的字段读掉丢掉。
func DecodeOTLPStream(r io.Reader, total int64, maxRecord int64, maxValue int, fn func(OTLPRecord) error) error {
	cr := &countReader{br: bufio.NewReaderSize(r, 64<<10)}
	record := func(length int64) error {
		if length > maxRecord {
			return ErrOTLPRecordTooLarge
		}
		buf := make([]byte, length)
		if err := cr.readFull(buf); err != nil {
			return err
		}
		rec, err := decodeRecord(buf, maxValue)
		if err != nil {
			return err
		}
		return fn(rec)
	}
	return cr.walk(total, func(num, wt int, length int64, _ uint64) error { // ExportLogsServiceRequest
		if num != 1 || wt != wireBytes {
			return cr.skip(length, wt)
		}
		return cr.walk(length, func(num, wt int, length int64, _ uint64) error { // ResourceLogs
			if num != 2 || wt != wireBytes {
				return cr.skip(length, wt)
			}
			return cr.walk(length, func(num, wt int, length int64, _ uint64) error { // ScopeLogs
				if num != 2 || wt != wireBytes {
					return cr.skip(length, wt)
				}
				return record(length)
			})
		})
	})
}

// countReader 数读了多少字节：回调必须恰好读掉它那个字段，否则是实现错了，不是输入错了。
type countReader struct {
	br *bufio.Reader
	n  int64
}

func (c *countReader) ReadByte() (byte, error) {
	b, err := c.br.ReadByte()
	if err == nil {
		c.n++
	}
	return b, err
}

// ioErr：流在消息中间结束是格式错（400）；别的读错（超时、连接断了、超过请求上限）原样往上，由接收端按种类答。
func ioErr(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return ErrOTLPMalformed
	}
	return err
}

func (c *countReader) readFull(p []byte) error {
	m, err := io.ReadFull(c.br, p)
	c.n += int64(m)
	return ioErr(err)
}

func (c *countReader) skip(length int64, wt int) error {
	if wt != wireBytes {
		return nil
	}
	m, err := io.CopyN(io.Discard, c.br, length)
	c.n += m
	return ioErr(err)
}

func (c *countReader) varint() (uint64, error) {
	var v uint64
	for i := 0; i < 10; i++ {
		b, err := c.ReadByte()
		if err != nil {
			return 0, ioErr(err)
		}
		v |= uint64(b&0x7f) << (7 * uint(i))
		if b < 0x80 {
			if i == 9 && b > 1 {
				return 0, ErrOTLPMalformed
			}
			return v, nil
		}
	}
	return 0, ErrOTLPMalformed
}

// walk 读一条消息的字段，remaining 是它还剩多少字节（-1：到干净的结尾）。wireBytes 的字段，回调要恰好读掉 length 个字节
// （skip，或往里再 walk，或读成一条记录）。
func (c *countReader) walk(remaining int64, on func(num, wt int, length int64, n uint64) error) error {
	for remaining != 0 {
		start := c.n
		if remaining < 0 {
			if _, err := c.br.Peek(1); err != nil {
				if err == io.EOF {
					return nil
				}
				return err
			}
		}
		key, err := c.varint()
		if err != nil || key>>3 == 0 || key>>3 > math.MaxInt32 {
			return ErrOTLPMalformed
		}
		num, wt := int(key>>3), int(key&7)
		var length int64
		var n uint64
		switch wt {
		case wireVarint:
			if n, err = c.varint(); err != nil {
				return err
			}
		case wireFixed64:
			var b [8]byte
			if err := c.readFull(b[:]); err != nil {
				return err
			}
			for k := 7; k >= 0; k-- {
				n = n<<8 | uint64(b[k])
			}
		case wireFixed32:
			var b [4]byte
			if err := c.readFull(b[:]); err != nil {
				return err
			}
		case wireBytes:
			l, err := c.varint()
			if err != nil {
				return err
			}
			if remaining >= 0 && l > uint64(remaining-(c.n-start)) || l > math.MaxInt32*4 {
				return ErrOTLPMalformed
			}
			length = int64(l)
			before := c.n
			if err := on(num, wt, length, 0); err != nil {
				return err
			}
			if c.n-before != length {
				return ErrOTLPMalformed
			}
		default:
			return ErrOTLPMalformed
		}
		if wt != wireBytes {
			if err := on(num, wt, 0, n); err != nil {
				return err
			}
		}
		if remaining > 0 {
			remaining -= c.n - start
			if remaining < 0 {
				return ErrOTLPMalformed
			}
		}
	}
	return nil
}

func decodeRecord(b []byte, maxValue int) (OTLPRecord, error) {
	rec := OTLPRecord{Attrs: map[string]OTLPValue{}}
	var timeNano, observedNano uint64
	err := forEachField(b, func(num int, wt int, v []byte, n uint64) error {
		switch {
		case num == 1 && wt == wireFixed64:
			timeNano = n
		case num == 11 && wt == wireFixed64:
			observedNano = n
		case num == 3 && wt == wireBytes:
			if !utf8.Valid(v) || len(v) > 64 {
				return ErrOTLPMalformed
			}
			rec.Severity = string(v)
		case num == 6 && wt == wireBytes:
			if len(rec.Attrs) >= otlpMaxAttributes {
				return ErrOTLPMalformed
			}
			key, val, err := decodeKeyValue(v, maxValue)
			if err != nil {
				return err
			}
			rec.Attrs[key] = val
		}
		return nil
	})
	if err != nil {
		return rec, err
	}
	ns := observedNano
	if ns == 0 {
		ns = timeNano
	}
	if ns != 0 && ns <= math.MaxInt64 {
		rec.Time = time.Unix(0, int64(ns)).UTC()
	}
	return rec, nil
}

func decodeKeyValue(b []byte, maxValue int) (string, OTLPValue, error) {
	var key string
	var val OTLPValue
	err := forEachField(b, func(num int, wt int, v []byte, _ uint64) error {
		switch {
		case num == 1 && wt == wireBytes:
			if len(v) == 0 || len(v) > otlpMaxKeyBytes || !utf8.Valid(v) {
				return ErrOTLPMalformed
			}
			key = string(v)
		case num == 2 && wt == wireBytes:
			var err error
			val, err = decodeAnyValue(v, maxValue)
			return err
		}
		return nil
	})
	if err != nil || key == "" {
		return "", val, ErrOTLPMalformed
	}
	return key, val, nil
}

func decodeAnyValue(b []byte, maxValue int) (OTLPValue, error) {
	val := OTLPValue{Other: true}
	err := forEachField(b, func(num int, wt int, v []byte, n uint64) error {
		switch {
		case num == 1 && wt == wireBytes:
			if len(v) > maxValue || !utf8.Valid(v) {
				return ErrOTLPMalformed
			}
			val = OTLPValue{Str: string(v)}
		case num == 3 && wt == wireVarint:
			val = OTLPValue{Int: int64(n), IsInt: true}
		}
		return nil
	})
	return val, err
}

// 线上类型。组（3、4）和保留的（6、7）不收。
const (
	wireVarint  = 0
	wireFixed64 = 1
	wireBytes   = 2
	wireFixed32 = 5
)

// forEachField 逐个字段读 b：num 是字段号，wt 是线上类型；wireBytes 时 v 是内容，varint 与 fixed 时 n 是值。
// 任何一处长度对不上、varint 超过十个字节、字段号是零，都是 ErrOTLPMalformed。
func forEachField(b []byte, fn func(num, wt int, v []byte, n uint64) error) error {
	for i := 0; i < len(b); {
		key, used := readVarint(b[i:])
		if used == 0 || key>>3 == 0 || key>>3 > math.MaxInt32 {
			return ErrOTLPMalformed
		}
		i += used
		num, wt := int(key>>3), int(key&7)
		switch wt {
		case wireVarint:
			n, used := readVarint(b[i:])
			if used == 0 {
				return ErrOTLPMalformed
			}
			i += used
			if err := fn(num, wt, nil, n); err != nil {
				return err
			}
		case wireFixed64:
			if len(b)-i < 8 {
				return ErrOTLPMalformed
			}
			var n uint64
			for k := 7; k >= 0; k-- {
				n = n<<8 | uint64(b[i+k])
			}
			i += 8
			if err := fn(num, wt, nil, n); err != nil {
				return err
			}
		case wireFixed32:
			if len(b)-i < 4 {
				return ErrOTLPMalformed
			}
			i += 4
		case wireBytes:
			l, used := readVarint(b[i:])
			if used == 0 || l > uint64(len(b)-i-used) {
				return ErrOTLPMalformed
			}
			i += used
			if err := fn(num, wt, b[i:i+int(l)], 0); err != nil {
				return err
			}
			i += int(l)
		default:
			return ErrOTLPMalformed
		}
	}
	return nil
}

func readVarint(b []byte) (uint64, int) {
	var v uint64
	for i := 0; i < len(b) && i < 10; i++ {
		v |= uint64(b[i]&0x7f) << (7 * uint(i))
		if b[i] < 0x80 {
			if i == 9 && b[i] > 1 {
				return 0, 0
			}
			return v, i + 1
		}
	}
	return 0, 0
}

// ---- 网关的字段名：OTLP 里几个是语义约定的名字，其余与标准输出的行相同 ----

var otlpRename = map[string]string{
	"http.request.method":       "http.method",
	"http.response.status_code": "http.status",
	"url.path":                  "http.path",
}

// otlpMarker 是网关在两处输出里都加的标记字段（编译器写，bodylog.go）：值 otlp。
const (
	otlpMarkerKey   = "log_via"
	otlpMarkerValue = "otlp"
)

// marked 说标准输出的这一行有标记：同一个请求另有一份 OTLP 记录。
func marked(raws map[string]rawField) bool {
	f, ok := raws[otlpMarkerKey]
	if !ok {
		return false
	}
	v, ok := f.text()
	return ok && v == otlpMarkerValue
}

// IsOTLPCopyHead 在整行解析之前先看一眼数据报的前一段：不为一条要丢的副本去读几兆。标记的写法与 scanFields 读的一致。
func IsOTLPCopyHead(text string) bool {
	head := text
	if len(head) > 8192 {
		head = head[:8192]
	}
	return strings.Contains(head, " "+otlpMarkerKey+`="`+otlpMarkerValue+`"`)
}

// IsReadBackHead 在整行解析之前先看一眼数据报的开头：回读口上的请求行（listener=read-back）。listener 紧跟在 gateway= 之后，
// 在任何头与正文之前，调用方写不进这一段；只看前 512 字节，不为一条要丢的行读 52 KB（一份配置转储）。
func IsReadBackHead(text string) bool {
	head := text
	if len(head) > 512 {
		head = head[:512]
	}
	return strings.Contains(head, "\trequest ") && strings.Contains(head, " listener=read-back ")
}

// NormaliseOTLP 把一条 OTLP 记录变成与标准输出的行同样的东西：元数据行和（有 req_id 时）头与正文的记录。
// pool 来自请求的路径（接收端按令牌认出），不是记录里的东西；at 是 logd 收到的时刻，记录没有时间时用。
func NormaliseOTLP(pool string, rec OTLPRecord, at time.Time, g *Guard, opts NormaliseOptions) (Entry, *BodiesRecord, error) {
	if err := ValidatePool(pool); err != nil {
		return Entry{}, nil, ErrDropped{DropUnknownPool}
	}
	raws := make(map[string]rawField, len(rec.Attrs))
	for k, v := range rec.Attrs {
		if v.Other {
			continue
		}
		if to, ok := otlpRename[k]; ok {
			k = to
		}
		if v.IsInt {
			raws[k] = rawField{raw: strconv.FormatInt(v.Int, 10)}
		} else {
			raws[k] = rawField{raw: v.Str, quoted: true, plain: true}
		}
	}
	// url.query 不进日志（ADR-0029）；网关配置里写了 remove 它就不会来，来了也不看：路径取 url.path，不含查询串。
	delete(raws, "url.query")
	if f, ok := raws["listener"]; ok && f.raw == "read-back" {
		return Entry{}, nil, ErrDropped{DropReadBack}
	}
	if rec.Time.IsZero() {
		rec.Time = at
	}
	level := "info"
	switch rec.Severity {
	case "ERROR", "FATAL":
		level = "error"
	case "WARN":
		level = "warn"
	case "DEBUG", "TRACE":
		level = "debug"
	}
	entry, bodies, err := entryFromFields(rec.Time.UTC(), level, raws, g, opts)
	if err != nil {
		return Entry{}, nil, err
	}
	entry.Pool, entry.Source = pool, SourceGateway
	return entry, bodies, nil
}
