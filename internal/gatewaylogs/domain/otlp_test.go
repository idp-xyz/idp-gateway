package domain

import (
	"bytes"
	"encoding/binary"
	"errors"
	"strings"
	"testing"
	"time"
)

// ---- 一个够用的 protobuf 写入器，只在测试里：与网关发的形状一样（ExportLogsServiceRequest → … → LogRecord）----

func pbVarint(v uint64) []byte {
	var b []byte
	for v >= 0x80 {
		b = append(b, byte(v)|0x80)
		v >>= 7
	}
	return append(b, byte(v))
}
func pbBytes(num int, v []byte) []byte {
	return append(append(pbVarint(uint64(num)<<3|2), pbVarint(uint64(len(v)))...), v...)
}
func pbFixed64(num int, v uint64) []byte {
	b := make([]byte, 8)
	binary.LittleEndian.PutUint64(b, v)
	return append(pbVarint(uint64(num)<<3|1), b...)
}
func pbAttrStr(k, v string) []byte {
	return pbBytes(6, append(pbBytes(1, []byte(k)), pbBytes(2, pbBytes(1, []byte(v)))...))
}
func pbAttrInt(k string, v int64) []byte {
	return pbBytes(6, append(pbBytes(1, []byte(k)), pbBytes(2, append(pbVarint(3<<3), pbVarint(uint64(v))...))...))
}

func otlpRequest(records ...[]byte) []byte {
	var scope []byte
	for _, r := range records {
		scope = append(scope, pbBytes(2, r)...)
	}
	resource := pbBytes(2, scope)
	return pbBytes(1, resource)
}

func otlpRecord(at time.Time, severity string, attrs ...[]byte) []byte {
	var r []byte
	r = append(append(r, pbVarint(2<<3)...), 9)
	r = append(r, pbBytes(3, []byte(severity))...)
	r = append(r, pbFixed64(11, uint64(at.UnixNano()))...)
	for _, a := range attrs {
		r = append(r, a...)
	}
	return r
}

var otlpAt = time.Date(2026, 12, 10, 7, 0, 0, 123456000, time.UTC)

func typicalRecord() []byte {
	return otlpRecord(otlpAt, "INFO",
		pbAttrStr("gateway", "default/default"), pbAttrStr("listener", "egress-test"), pbAttrStr("route", "default/wanbexpress-parcels-create"),
		pbAttrStr("endpoint", "127.0.0.1:29383"), pbAttrStr("http.request.method", "POST"), pbAttrStr("url.path", "/providers/wanbexpress/v1/parcels"),
		pbAttrStr("url.query", "secret=1"), pbAttrInt("http.response.status_code", 200), pbAttrStr("duration", "3ms"),
		pbAttrStr("authz_decision_id", "dec-1"), pbAttrStr("tenant_ref", "tenant-blue"), pbAttrStr("log_via", "otlp"),
		pbAttrStr("req_id", reqID), pbAttrStr("req_h", "content-type: application/json"), pbAttrStr("req_h_masked", "authorization: Hc-OweDeveloper ****3256 [len 49]"),
		pbAttrStr("req_body", "{\"a\":\"中文 \\\\ <b>\"}"), pbAttrInt("req_body_size", 18),
		pbAttrStr("resp_h", "content-length: 3"), pbAttrStr("resp_h_masked", ""), pbAttrStr("resp_body", "ok\n"), pbAttrInt("resp_body_size", 3))
}

func TestDecodeOTLPTypicalRecord(t *testing.T) {
	recs, err := DecodeOTLP(otlpRequest(typicalRecord(), typicalRecord()), 1<<20)
	if err != nil || len(recs) != 2 {
		t.Fatalf("%v %d", err, len(recs))
	}
	r := recs[0]
	if !r.Time.Equal(otlpAt) || r.Severity != "INFO" || r.Attrs["http.response.status_code"] != (OTLPValue{Int: 200, IsInt: true}) || r.Attrs["url.path"].Str != "/providers/wanbexpress/v1/parcels" {
		t.Fatalf("%+v", r)
	}
}

func TestOTLPRecordBecomesTheSameEntryAsTheSyslogLine(t *testing.T) {
	// 同一个请求从两条通道写下的元数据行与头正文记录，逐字段相同（除了 syslog 的 http.path 带不带查询串这种已知的差别：OTLP 取 url.path）。
	recs, _ := DecodeOTLP(otlpRequest(typicalRecord()), 1<<20)
	var g Guard
	e, b, err := NormaliseOTLP("egress", recs[0], time.Now(), &g, NormaliseOptions{})
	if err != nil || b == nil {
		t.Fatalf("%v %v", err, b)
	}
	line := "2026-12-10T07:00:00.123456Z\tinfo\trequest listener=egress-test route=default/wanbexpress-parcels-create endpoint=127.0.0.1:29383 http.method=POST " +
		"http.path=/providers/wanbexpress/v1/parcels http.status=200 duration=3ms authz_decision_id=\"dec-1\" tenant_ref=\"tenant-blue\" " +
		`req_id="` + reqID + `" req_h="content-type: application/json" req_h_masked="authorization: Hc-OweDeveloper ****3256 [len 49]" ` +
		`req_body="{\"a\":\"中文 \\\\ <b>\"}" req_body_size=18 resp_h="content-length: 3" resp_h_masked="" resp_body="ok\n" resp_body_size=3`
	e2, b2, _ := normaliseBodies(t, line, NormaliseOptions{})
	e2.Pool = "egress"
	if e != e2 {
		t.Fatalf("\notlp   %+v\nsyslog %+v", e, e2)
	}
	j1, _ := b.MarshalLine()
	j2, _ := b2.MarshalLine()
	if string(j1) != string(j2) {
		t.Fatalf("\n%s\n%s", j1, j2)
	}
	if !strings.Contains(string(j1), `<b>`) {
		t.Fatalf("< > & are written as they are, so a 2 MiB body cannot grow six times: %s", j1)
	}
}

func TestSyslogCopyOfAnOTLPRequestIsMarked(t *testing.T) {
	line := "2026-12-10T07:00:00.1Z\tinfo\trequest listener=x http.status=200 log_via=\"otlp\" req_id=\"" + reqID + "\" req_body=\"abc\" req_body_size=3"
	if !IsOTLPCopyHead(line) {
		t.Fatal("head check")
	}
	msg, _ := ParseSyslog(datagram("egress.agentgateway", line))
	_, _, err := NormaliseWithBodies(msg, map[string]bool{"egress": true}, &Guard{}, NormaliseOptions{})
	if why, ok := IsDropped(err); !ok || why != DropOTLPCopy {
		t.Fatalf("%v", err)
	}
	if IsOTLPCopyHead("2026-12-10T07:00:00.1Z\tinfo\trequest listener=x req_body=\"a log_via=\\\"otlp\\\" b\"") {
		t.Fatal("a body that happens to say it must not make the line a copy (escaped quotes)")
	}
}

func TestDecodeOTLPRefusesBadInputWithoutPanicking(t *testing.T) {
	good := otlpRequest(typicalRecord())
	cases := map[string][]byte{
		"truncated at every length": nil,
		"garbage":                   []byte("\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\x01"),
		"length past the end":       append([]byte{0x0a}, pbVarint(1<<40)...),
		"field number zero":         {0x00, 0x01},
		"group wire type":           {0x0b},
		"varint of 11 bytes":        append([]byte{0x08}, []byte("\x80\x80\x80\x80\x80\x80\x80\x80\x80\x80\x01")...),
	}
	for i := 0; i < len(good); i++ {
		if recs, err := DecodeOTLP(good[:i], 1<<20); err == nil && len(recs) > 0 && i < len(good)-1 {
			// 一个截断点恰好落在字段边界上，读出来的是较短的合法消息：可以，但不能多出东西。
			if len(recs) > 1 {
				t.Fatalf("cut at %d gave %d records", i, len(recs))
			}
		}
	}
	for name, b := range cases {
		if name == "truncated at every length" {
			continue
		}
		if _, err := DecodeOTLP(b, 1<<20); err == nil {
			t.Errorf("%s: should be refused", name)
		}
	}
	// 太大的字符串值、非 UTF-8 的字符串、太多的记录。
	big := otlpRequest(otlpRecord(otlpAt, "INFO", pbAttrStr("req_body", strings.Repeat("x", 100))))
	if _, err := DecodeOTLP(big, 50); err == nil {
		t.Error("a value over the limit")
	}
	if _, err := DecodeOTLP(otlpRequest(otlpRecord(otlpAt, "INFO", pbAttrStr("req_body", "a\xffb"))), 1<<20); err == nil {
		t.Error("a string that is not UTF-8")
	}
	var many [][]byte
	for i := 0; i < otlpMaxRecords+1; i++ {
		many = append(many, otlpRecord(otlpAt, "INFO"))
	}
	if _, err := DecodeOTLP(otlpRequest(many...), 1<<20); err == nil {
		t.Error("too many records")
	}
}

func FuzzDecodeOTLP(f *testing.F) {
	f.Add(otlpRequest(typicalRecord()))
	f.Add([]byte{})
	f.Add([]byte("\x0a\x05\x12\x03\x12\x01\x00"))
	good := otlpRequest(typicalRecord())
	for _, cut := range []int{1, 7, 40, len(good) / 2, len(good) - 1} {
		f.Add(good[:cut])
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		recs, err := DecodeOTLP(b, 1<<16)
		if err != nil {
			return
		}
		var g Guard
		for _, r := range recs {
			_, _, _ = NormaliseOTLP("egress", r, otlpAt, &g, NormaliseOptions{}) // 读出来的记录再往下走也不能 panic
		}
	})
}

func TestOTLPDropsTheReadBackListenerAndKeepsTheLevel(t *testing.T) {
	recs, _ := DecodeOTLP(otlpRequest(otlpRecord(otlpAt, "ERROR", pbAttrStr("listener", "read-back"))), 1<<20)
	if _, _, err := NormaliseOTLP("egress", recs[0], otlpAt, &Guard{}, NormaliseOptions{}); err == nil {
		t.Fatal("read-back")
	}
	recs, _ = DecodeOTLP(otlpRequest(otlpRecord(otlpAt, "ERROR", pbAttrInt("http.response.status_code", 401), pbAttrStr("error", "authentication failure"), pbAttrStr("reason", "JwtAuth"))), 1<<20)
	e, _, err := NormaliseOTLP("egress", recs[0], otlpAt, &Guard{}, NormaliseOptions{})
	if err != nil || e.Level != "error" || e.Status != 401 || e.Reason != "JwtAuth" || e.Error == "" {
		t.Fatalf("%v %+v", err, e)
	}
}

// 整份正文：2 MiB 的一个方向进 bodies 文件，一行不超过控制台读一行的上限（16 MiB）。
func TestWholeBodyLineStaysUnderTheConsoleLineCap(t *testing.T) {
	body := strings.Repeat("\"<&\\\n", (2<<20)/5)
	if len(body) > 2<<20 {
		body = body[:2<<20]
	}
	attrs := [][]byte{pbAttrStr("req_id", reqID), pbAttrStr("req_h", ""), pbAttrStr("req_h_masked", ""), pbAttrStr("req_body", body), pbAttrInt("req_body_size", int64(len(body))),
		pbAttrStr("resp_h", ""), pbAttrStr("resp_h_masked", ""), pbAttrStr("resp_body", body), pbAttrInt("resp_body_size", int64(len(body)))}
	recs, err := DecodeOTLP(otlpRequest(otlpRecord(otlpAt, "INFO", attrs...)), 6<<20)
	if err != nil {
		t.Fatal(err)
	}
	_, b, err := NormaliseOTLP("egress", recs[0], otlpAt, &Guard{}, NormaliseOptions{})
	if err != nil || b.Req.BodyState != StateRecorded || b.Req.BodyTruncated || len(b.Req.Body) != len(body) {
		t.Fatalf("%v %+v", err, b.Req.BodyState)
	}
	line, _ := b.MarshalLine()
	if len(line) > 16<<20 {
		t.Fatalf("%d bytes", len(line))
	}
	t.Logf("worst-ish line for two 2 MiB bodies of quotes, angle brackets, backslashes and newlines: %d bytes", len(line))
}

func TestStreamingReadsABatchOfBigRecordsOneAtATime(t *testing.T) {
	// 网关按条数攒批次：一个 POST 里几百条，每条带几百 KB 的正文。解码一条一条交出去，不要求整个请求在内存里（接收端的内存上限由此而来）。
	big := strings.Repeat("x", 300<<10)
	var recs [][]byte
	for i := 0; i < 600; i++ {
		recs = append(recs, otlpRecord(otlpAt, "INFO", pbAttrStr("req_body", big), pbAttrInt("req_body_size", int64(len(big)))))
	}
	req := otlpRequest(recs...) // 约 180 MB
	n := 0
	err := DecodeOTLPStream(bytes.NewReader(req), int64(len(req)), 1<<20, 1<<20, func(r OTLPRecord) error {
		if len(r.Attrs["req_body"].Str) != len(big) {
			t.Fatal("record changed")
		}
		n++
		return nil
	})
	if err != nil || n != 600 {
		t.Fatalf("%v %d", err, n)
	}
	// 一条超过上限：ErrOTLPRecordTooLarge，不读下去。
	err = DecodeOTLPStream(bytes.NewReader(req), int64(len(req)), 1<<10, 1<<20, func(OTLPRecord) error { t.Fatal("no record fits"); return nil })
	if !errors.Is(err, ErrOTLPRecordTooLarge) {
		t.Fatalf("%v", err)
	}
	// 总长度未知（分块）时读到干净的结尾；回调的错误原样返回。
	n = 0
	if err := DecodeOTLPStream(bytes.NewReader(req[:len(req)/10]), -1, 1<<20, 1<<20, func(OTLPRecord) error { n++; return nil }); err == nil && n == 0 {
		t.Fatal("a tenth of the request has records or is malformed")
	}
	stop := errors.New("stop")
	if err := DecodeOTLPStream(bytes.NewReader(req), int64(len(req)), 1<<20, 1<<20, func(OTLPRecord) error { return stop }); !errors.Is(err, stop) {
		t.Fatalf("%v", err)
	}
}
