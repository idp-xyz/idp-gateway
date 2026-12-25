package domain

import (
	"encoding/json"
	"strings"
	"testing"
)

// 网关一行里新字段的样子（真网关 1.7.0 写的，值换成假的凭证）：字符串带引号、里面是 Rust 的转义，大小是裸整数。
const (
	bodiesHead = "2026-12-10T05:06:54.104545Z\tinfo\trequest gateway=default/default listener=egress-test route=default/wanbexpress-parcels-create " +
		"endpoint=127.0.0.1:29383 http.method=POST http.path=/providers/wanbexpress/v1/parcels http.status=200 duration=3ms " +
		"authz_decision_id=\"dec-1\" tenant_ref=\"tenant-blue\" "
	reqID = "979d4844-438d-4817-b5ec-104017e9fd9f"
)

func bodiesLine(extra string) string { return bodiesHead + extra }

func normaliseBodies(t *testing.T, text string, opts NormaliseOptions) (Entry, *BodiesRecord, Guard) {
	t.Helper()
	var g Guard
	msg, err := ParseSyslog(datagram("egress.agentgateway", text))
	if err != nil {
		t.Fatal(err)
	}
	e, b, err := NormaliseWithBodies(msg, map[string]bool{"egress": true}, &g, opts)
	if err != nil {
		t.Fatal(err)
	}
	return e, b, g
}

func TestNoNewFieldsMeansNoReqIDAndNoBodiesLine(t *testing.T) {
	e, b, _ := normaliseBodies(t, bodiesLine(`provider_reference_id="R1"`), NormaliseOptions{})
	if b != nil || e.ReqID != "" {
		t.Fatalf("%+v %+v", e, b)
	}
	// 元数据行与以前逐字相同：序列化后没有 req_id。
	line, _ := json.Marshal(e)
	if strings.Contains(string(line), "req_id") {
		t.Fatal(string(line))
	}
}

func TestReqIDIsTheOnlyAdditionToTheMetadataLine(t *testing.T) {
	plain, _, _ := normaliseBodies(t, bodiesLine(`provider_reference_id="R1"`), NormaliseOptions{})
	with, rec, _ := normaliseBodies(t, bodiesLine(`provider_reference_id="R1" req_id="`+reqID+`" req_h="" req_h_masked="" req_body="" req_body_size=0 resp_h="" resp_h_masked="" resp_body="" resp_body_size=0`), NormaliseOptions{})
	if rec == nil || with.ReqID != reqID {
		t.Fatalf("%+v %+v", with, rec)
	}
	with.ReqID = ""
	if with != plain {
		t.Fatalf("元数据行变了\n%+v\n%+v", with, plain)
	}
	if rec.ReqID != reqID || rec.Ts != "2026-12-10T05:06:54.104545Z" || rec.V != 1 {
		t.Fatalf("%+v", rec)
	}
}

func TestBadReqIDGivesNoRecord(t *testing.T) {
	for _, id := range []string{"", "x", "../../etc", strings.ToUpper(reqID), reqID + "0"} {
		e, b, _ := normaliseBodies(t, bodiesLine(`req_id="`+id+`" req_body="" req_body_size=0`), NormaliseOptions{})
		if b != nil || e.ReqID != "" {
			t.Errorf("%q: %+v %+v", id, e, b)
		}
	}
}

func TestBodiesRecordForTypicalRequest(t *testing.T) {
	text := bodiesLine(`req_body="{\"ReferenceId\":\"R1\",\"Notes\":\"中文 \\\\ 反斜杠\"}" req_body_size=50 ` +
		`req_h="accept: application/json\ncontent-type: application/json\nidempotency-key: idem-1" ` +
		`req_h_masked="authorization: Hc-OweDeveloper ****3256 [len 49]" req_id="` + reqID + `" ` +
		`resp_body="{\"Succeeded\":true}" resp_body_size=18 resp_h="content-type: application/json" resp_h_masked=""`)
	_, rec, g := normaliseBodies(t, text, NormaliseOptions{})
	if g.Redacted != 0 {
		t.Fatalf("%+v", g)
	}
	r := rec.Req
	if r.HeadersState != StateRecorded || r.Headers["content-type"] != "application/json" || r.Headers["idempotency-key"] != "idem-1" || len(r.Headers) != 3 {
		t.Fatalf("%+v", r)
	}
	if len(r.Masked) != 1 || r.Masked[0] != (MaskedHeader{"authorization", "Hc-OweDeveloper ****3256 [len 49]"}) {
		t.Fatalf("%+v", r.Masked)
	}
	if r.BodyState != StateRecorded || r.Body != `{"ReferenceId":"R1","Notes":"中文 \\ 反斜杠"}` || *r.BodySize != 50 || r.Why != "" {
		t.Fatalf("%+v", r)
	}
	if r.BodyTruncated || *r.BodySize != int64(len(r.Body)) {
		t.Fatalf("size and text agree: %+v", r)
	}
	if rec.Resp.Body != `{"Succeeded":true}` || rec.Resp.BodyTruncated || len(rec.Resp.Masked) != 0 {
		t.Fatalf("%+v", rec.Resp)
	}
	line, err := rec.MarshalLine()
	if err != nil || !strings.HasSuffix(string(line), "\n") || !strings.HasPrefix(string(line), `{"v":1,"req_id":"`+reqID+`","ts":"2026-12-10T05:06:54.104545Z","req":{"headers_state":"recorded","headers":{`) {
		t.Fatalf("%v %s", err, line)
	}
}

func TestBodyStates(t *testing.T) {
	const h = ` req_id="` + reqID + `" req_h_masked="" resp_h="" resp_h_masked="" resp_body="" resp_body_size=0 `
	tests := []struct {
		name  string
		extra string
		opts  NormaliseOptions
		state string
		why   string
		size  int64 // -1：没有
		body  string
		trunc bool
	}{
		{"空正文", `req_body="" req_body_size=0`, NormaliseOptions{}, StateEmpty, "", 0, "", false},
		{"网关读正文之前就拒绝了：正文是空的，头说有 10 字节", `req_h="content-length: 10" req_body="" req_body_size=0`, NormaliseOptions{}, StateNotRecorded, WhyNotRead, 10, "", false},
		{"整个正文", `req_h="content-length: 10" req_body="0123456789" req_body_size=10`, NormaliseOptions{}, StateRecorded, "", 10, "0123456789", false},
		{"截断", `req_h="content-length: 10" req_body="01234" req_body_size=10`, NormaliseOptions{}, StateRecorded, "", 10, "01234", true},
		{"二进制：U+FFFD", `req_body="a\u{fffd}b" req_body_size=3`, NormaliseOptions{}, StateNotRecorded, WhyBinary, 3, "", false},
		{"二进制：控制字符", `req_body="\0\u{1}\u{2}abc" req_body_size=6`, NormaliseOptions{}, StateNotRecorded, WhyBinary, 6, "", false},
		{"换行与制表是文本", `req_body="a\nb\tc\r\n" req_body_size=7`, NormaliseOptions{}, StateRecorded, "", 7, "a\nb\tc\r\n", false},
		{"没有字段，不大", `foo=1`, NormaliseOptions{}, StateNotRecorded, WhyFieldMissing, -1, "", false},
		{"只有大小没有文字", `req_body_size=10`, NormaliseOptions{}, StateNotRecorded, WhyFieldMissing, 10, "", false},
		{"按规则不留", `req_body="" req_body_size=214 body_rule="unrecorded"`, NormaliseOptions{}, StateNotRecorded, WhyByRule, 214, "", false},
		{"按规则不留，字段里却有字：也不存", `req_body="Zhang San" req_body_size=9 body_rule="unrecorded"`, NormaliseOptions{}, StateNotRecorded, WhyByRule, 9, "", false},
		{"按规则不留，本来就没有正文", `req_body="" req_body_size=0 body_rule="unrecorded"`, NormaliseOptions{}, StateEmpty, "", 0, "", false},
		{"有名单，路径不在里面", `req_body="0123456789" req_body_size=10 body_rule=""`, NormaliseOptions{}, StateRecorded, "", 10, "0123456789", false},
		{"转义读不懂", `req_body="a\qb" req_body_size=3`, NormaliseOptions{}, StateNotRecorded, WhyFieldMissing, 3, "", false},
		{"大小不是整数", `req_body="abc" req_body_size=x`, NormaliseOptions{}, StateNotRecorded, WhyFieldMissing, -1, "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, rec, _ := normaliseBodies(t, bodiesLine(tc.extra+h), tc.opts)
			s := rec.Req
			if s.BodyState != tc.state || s.Why != tc.why || s.Body != tc.body || s.BodyTruncated != tc.trunc {
				t.Fatalf("%+v", s)
			}
			if (tc.size < 0) != (s.BodySize == nil) || (s.BodySize != nil && *s.BodySize != tc.size) {
				t.Fatalf("size %v want %d", s.BodySize, tc.size)
			}
		})
	}
}

func TestCompressedAndTooLargeComeFromTheHeaders(t *testing.T) {
	const tail = ` req_id="` + reqID + `" resp_h="" resp_h_masked="" resp_body="" resp_body_size=0`
	_, rec, _ := normaliseBodies(t, bodiesLine(`req_h="content-encoding: gzip\ncontent-length: 24" req_h_masked="" req_body="\u{fffd}" req_body_size=24`+tail), NormaliseOptions{})
	if s := rec.Req; s.BodyState != StateNotRecorded || s.Why != WhyCompressed || s.Body != "" || *s.BodySize != 24 {
		t.Fatalf("%+v", s)
	}
	_, rec, _ = normaliseBodies(t, bodiesLine(`req_h="content-encoding: identity" req_h_masked="" req_body="abc" req_body_size=3`+tail), NormaliseOptions{})
	if rec.Req.BodyState != StateRecorded {
		t.Fatalf("identity is not compression: %+v", rec.Req)
	}
	// 网关超过缓冲上限时两个正文字段都不写（ADR-0033 第 7 条）；content-length 头说它超过上限。
	big := `req_h="content-length: 3000000" req_h_masked=""` + tail
	_, rec, _ = normaliseBodies(t, bodiesLine(big), NormaliseOptions{})
	if s := rec.Req; s.Why != WhyTooLarge || *s.BodySize != 3000000 {
		t.Fatalf("%+v", s)
	}
	_, rec, _ = normaliseBodies(t, bodiesLine(big), NormaliseOptions{BodyBufferLimit: 5_000_000})
	if s := rec.Req; s.Why != WhyFieldMissing || s.BodySize != nil {
		t.Fatalf("under the configured limit it is not too_large: %+v", s)
	}
	// 分块的大请求没有 content-length：说不出为什么，field_missing。
	_, rec, _ = normaliseBodies(t, bodiesLine(`req_h="transfer-encoding: chunked" req_h_masked=""`+tail), NormaliseOptions{})
	if rec.Req.Why != WhyFieldMissing {
		t.Fatalf("%+v", rec.Req)
	}
}

func TestHeadersNotRecordedWhenEitherHalfIsMissing(t *testing.T) {
	_, rec, _ := normaliseBodies(t, bodiesLine(`req_id="`+reqID+`" req_h="a: b" req_body="" req_body_size=0`), NormaliseOptions{})
	s := rec.Req
	if s.HeadersState != StateNotRecorded || len(s.Headers) != 0 || len(s.Masked) != 0 {
		t.Fatalf("%+v", s)
	}
	b, _ := json.Marshal(s)
	if !strings.Contains(string(b), `"headers":{},"masked":[]`) {
		t.Fatal(string(b))
	}
	_, rec, _ = normaliseBodies(t, bodiesLine(`req_id="`+reqID+`"`), NormaliseOptions{})
	if rec.Req.BodyState != StateNotRecorded || rec.Req.Why != WhyFieldMissing || rec.Resp.HeadersState != StateNotRecorded {
		t.Fatalf("a line with only req_id still gets a record: %+v", rec)
	}
}

func TestGuardOverHeadersAndBodies(t *testing.T) {
	const jwtHead = "eyJhbGciOiJSUzI1NiIsImtpZCI6ImsxIn0.eyJzdWIiOiJjbGllbnQtYmx1ZSIsInRlbmFudF9pZCI6InQxIn0"
	const sig = "SIGNATURESEGMENT_abcdefghijklmnopqrstuvwxyz0123456789"
	tests := []struct {
		name     string
		in, want string
		hits     int
	}{
		{"JWT 在正文里：头和载荷留着，签名换成 ****", `token ` + jwtHead + "." + sig + ` end`, `token ` + jwtHead + `.**** end`, 1},
		{"网关缩短过的 JWT 原样放过", `Bearer ` + jwtHead + `.****`, `Bearer ` + jwtHead + `.****`, 0},
		{"万邦的凭证", `echo Hc-OweDeveloper ACCT-BLUE;TOK-SECRET-0123456789;nonce71af84c33256 echo`, `echo Hc-OweDeveloper [redacted:carrier] echo`, 1},
		{"顺丰的凭证", `Sf-OpenApi APPKEY-BLUE;auth_4b060911cbb7;4RXCUDfqrZ8H9JN2Bn5hc2gh+G8`, `Sf-OpenApi [redacted:carrier]`, 1},
		{"缩短过的承运商凭证原样", `Hc-OweDeveloper ****3256 [len 49]`, `Hc-OweDeveloper ****3256 [len 49]`, 0},
		{"Bearer 后的不透明令牌", `Authorization: Bearer abcdefghijklmnop`, `Authorization: [redacted:bearer]`, 1},
		{"缩短过的 Bearer 原样", `Bearer ****st [len 20]`, `Bearer ****st [len 20]`, 0},
		{"PEM", "x -----BEGIN PRIVATE KEY-----\nabc", "x [redacted:pem]", 1},
		{"没有凭证", `{"a":"中文"}`, `{"a":"中文"}`, 0},
		// 太长的 JWT 在网关里被截（头与载荷各自写 ...），收尾的 .**** 一定在：认作已经缩短过。没有收尾标记的、被整体截断的仍然要换掉。
		{"网关截过载荷的 JWT 原样放过", `Bearer ` + jwtHead + `-PAYLOADPREFIX....****`, `Bearer ` + jwtHead + `-PAYLOADPREFIX....****`, 0},
		{"头也截过的原样放过", `Bearer eyJhbGciOiJSUzI1NiIsImtpZCI6ImsxIiwidHlwIjoiSldUIn0....eyJzdWIiOiJjbGllbnQ....****`, `Bearer eyJhbGciOiJSUzI1NiIsImtpZCI6ImsxIiwidHlwIjoiSldUIn0....eyJzdWIiOiJjbGllbnQ....****`, 0},
		{"被截断而没有 .**** 收尾的要换掉", `authorization: Bearer ` + jwtHead + `-PAYLOADPREF`, `authorization: [redacted:bearer]`, 1},
		{"截到签名里面的也要换掉", `Bearer ` + jwtHead + `.SIGNATURESEGMENT_abcdefghij`, `Bearer ` + jwtHead + `.****`, 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var g Guard
			if got := g.Body(tc.in); got != tc.want || g.Redacted != tc.hits {
				t.Fatalf("got %q (%d hits)\nwant %q (%d)", got, g.Redacted, tc.want, tc.hits)
			}
		})
	}
}

func TestGuardRunsOnTheStoredBodyAndHeaders(t *testing.T) {
	text := bodiesLine(`req_id="` + reqID + `" req_h="x-echo: Sf-OpenApi AK;auth_tok;AESKEY" req_h_masked="" req_body="{\"echo\":\"Hc-OweDeveloper A;T;N\"}" req_body_size=32 resp_h="" resp_h_masked="" resp_body="" resp_body_size=0`)
	_, rec, g := normaliseBodies(t, text, NormaliseOptions{})
	if g.Redacted != 2 || rec.Req.Headers["x-echo"] != "Sf-OpenApi [redacted:carrier]" || rec.Req.Body != `{"echo":"Hc-OweDeveloper [redacted:carrier]"}` {
		t.Fatalf("%+v %+v", g, rec.Req)
	}
	// 截断与否按守卫动手之前的长度算。
	if rec.Req.BodyTruncated {
		t.Fatalf("%+v", rec.Req)
	}
}

func TestUnescapeRust(t *testing.T) {
	for in, want := range map[string]string{
		`plain`: `plain`, `a\"b\\c`: `a"b\c`, `\n\r\t\0`: "\n\r\t\x00", `\u{1}\u{4e2d}\u{1f600}`: "\x01中😀", `it\'s`: `it's`,
	} {
		if got, ok := unescapeRust(in); !ok || got != want {
			t.Errorf("%q: %q %v", in, got, ok)
		}
	}
	for _, bad := range []string{`\`, `\q`, `\u`, `\u{`, `\u{}`, `\u{zz}`, `\u{d800}`, `\u{110000}`, `\u{1234567}`, `\x41`} {
		if _, ok := unescapeRust(bad); ok {
			t.Errorf("%q should not parse", bad)
		}
	}
}

func TestOldQuotedFieldsStillDecodeTheOldWay(t *testing.T) {
	// 旧字段的读法没变：\n \t 解开，别的反斜杠只留后面的字符（网关的路径里 \r 变 r 是已知的旧行为，不在这次改）。
	raws, ok := scanFields(`a="x\ny\tz\\w\"q" b=plain c="\u{1}"`)
	if !ok {
		t.Fatal("scan")
	}
	got := decodedFields(raws)
	if got["a"] != "x\ny\tz\\w\"q" || got["b"] != "plain" || got["c"] != "u{1}" {
		t.Fatalf("%q", got)
	}
}

func TestScanFieldsRejectsWhatItAlwaysDid(t *testing.T) {
	for _, in := range []string{`a="unterminated`, `noequals`, `=x`, `a b=c`, `a="x\"`} {
		if _, ok := scanFields(in); ok {
			t.Errorf("%q", in)
		}
	}
}

// 应答一侧：正文空而 content-length 大于 0 是 HEAD 或 304 的样子，没有正文发出来，不是「没读」。
func TestResponseWithContentLengthButNoBodyIsEmptyNotNotRead(t *testing.T) {
	_, rec, _ := normaliseBodies(t, bodiesLine(`req_id="`+reqID+`" req_h="" req_h_masked="" req_body="" req_body_size=0 `+
		`resp_h="content-length: 1234" resp_h_masked="" resp_body="" resp_body_size=0`), NormaliseOptions{})
	if s := rec.Resp; s.BodyState != StateEmpty || s.Why != "" || *s.BodySize != 0 {
		t.Fatalf("%+v", s)
	}
}
