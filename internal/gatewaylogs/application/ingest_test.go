package application

import (
	"errors"
	"strings"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/gatewaylogs/domain"
	"go.idp.xyz/idp-gateway/internal/gatewaylogs/ports"
)

type fakeStore struct {
	entries []domain.Entry
	at      []time.Time
	err     error
	swept   []time.Time
	bodies  []domain.BodiesRecord
	bodyAt  []time.Time
	bodyErr error
}

func (f *fakeStore) AppendBodies(pool string, rec domain.BodiesRecord, at time.Time) error {
	if f.bodyErr != nil {
		return f.bodyErr
	}
	f.bodies, f.bodyAt = append(f.bodies, rec), append(f.bodyAt, at)
	return nil
}

func (f *fakeStore) Append(e domain.Entry, at time.Time) error {
	if f.err != nil {
		return f.err
	}
	f.entries, f.at = append(f.entries, e), append(f.at, at)
	return nil
}
func (f *fakeStore) Sweep(now time.Time) (ports.Swept, error) {
	f.swept = append(f.swept, now)
	return ports.Swept{Expired: 1}, nil
}
func (f *fakeStore) Close() error { return nil }

func syslog(app, text string) []byte {
	return []byte("<30>1 2026-12-03T19:28:51+08:00 tops " + app + " 1 " + app + " - " + text)
}

const limitLine = `{"time":"2026-12-03T11:28:51Z","level":"INFO","msg":"ingress limit","decision_id":"d1","status":429,"result":"DENY","reason":"RATE_LIMITED","subject":"s","tenant":"t"}`

func TestHandleKeepsDropsAndCounts(t *testing.T) {
	arrival := time.Date(2026, 12, 3, 11, 28, 52, 0, time.UTC)
	tests := []struct {
		name     string
		in       []byte
		storeErr error
		kept     bool
		dropped  domain.Dropped
		cut      uint64
		redacted uint64
	}{
		{"留下", syslog("ingress.gateway-limiter", limitLine), nil, true, "", 0, 0},
		{"不是 syslog", []byte("hello"), nil, false, domain.DropMalformed, 0, 0},
		{"不认识的 tag", syslog("ingress.front", "x"), nil, false, domain.DropUnknownTag, 0, 0},
		{"不认识的池", syslog("other.gateway-limiter", limitLine), nil, false, domain.DropUnknownPool, 0, 0},
		{"不是要留的行", syslog("ingress.gateway-limiter", `{"time":"2026-12-03T11:28:51Z","msg":"gateway-limiter listening"}`), nil, false, domain.DropNotWanted, 0, 0},
		{"满了", syslog("ingress.gateway-limiter", limitLine), ports.ErrFull, false, domain.DropOverCap, 0, 0},
		{"写盘失败", syslog("ingress.gateway-limiter", limitLine), errors.New("disk"), false, domain.DropWriteError, 0, 0},
		{"守卫动了手也留下", syslog("ingress.agentgateway", "2026-12-03T11:28:51Z\tinfo\trequest http.status=200 http.path=\"/a?x=1\""), nil, true, "", 1, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := &fakeStore{err: tc.storeErr}
			ingest, err := NewIngest(store, []string{"ingress"}, func() time.Time { return arrival })
			if err != nil {
				t.Fatal(err)
			}
			ingest.Handle(tc.in)
			s := ingest.Stats()
			if s.Received != 1 || (s.Kept == 1) != tc.kept || s.QueryCut != tc.cut || s.Redacted != tc.redacted {
				t.Fatalf("%+v", s)
			}
			if tc.dropped != "" && s.Dropped[tc.dropped] != 1 {
				t.Fatalf("要计在 %s 上：%+v", tc.dropped, s.Dropped)
			}
			if tc.kept {
				// 落在哪一天由收到的时刻定，不由行里的时间。
				if len(store.entries) != 1 || !store.at[0].Equal(arrival) {
					t.Fatalf("%+v %v", store.entries, store.at)
				}
			}
		})
	}
}

func TestNewIngestRefusesWhatWouldLetAnyoneCreateDirectories(t *testing.T) {
	now := func() time.Time { return time.Time{} }
	for name, tc := range map[string]struct {
		store ports.Store
		pools []string
		now   func() time.Time
	}{
		"没有池":   {&fakeStore{}, nil, now},
		"池名不合法": {&fakeStore{}, []string{"../x"}, now},
		"没有存储":  {nil, []string{"a"}, now},
		"没有时钟":  {&fakeStore{}, []string{"a"}, nil},
		"空池名":   {&fakeStore{}, []string{""}, now},
	} {
		if _, err := NewIngest(tc.store, tc.pools, tc.now); err == nil {
			t.Errorf("%s：该拒绝", name)
		}
	}
}

func TestSweepUsesTheClock(t *testing.T) {
	store := &fakeStore{}
	at := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	ingest, _ := NewIngest(store, []string{"p"}, func() time.Time { return at })
	if swept, err := ingest.Sweep(); err != nil || swept.Expired != 1 || len(store.swept) != 1 || !store.swept[0].Equal(at) {
		t.Fatalf("%+v %v %v", swept, err, store.swept)
	}
}

// ---- ADR-0033：头与正文、被切开的行 ----

const bodiesGatewayLine = "2026-12-10T05:06:54.104545Z\tinfo\trequest listener=egress-test route=default/r http.method=POST http.status=200 " +
	`req_id="979d4844-438d-4817-b5ec-104017e9fd9f" req_h="content-type: application/json" req_h_masked="authorization: Bearer ****st [len 20]" req_body="{}" req_body_size=2 ` +
	`resp_h="" resp_h_masked="" resp_body="" resp_body_size=0`

func newIngest(t *testing.T, store *fakeStore) *Ingest {
	t.Helper()
	at := time.Date(2026, 12, 10, 5, 6, 55, 0, time.UTC)
	ingest, err := NewIngest(store, []string{"egress"}, func() time.Time { return at })
	if err != nil {
		t.Fatal(err)
	}
	return ingest
}

func TestBodiesAreWrittenWithTheSameTimeAsTheMetadataLine(t *testing.T) {
	store := &fakeStore{}
	ingest := newIngest(t, store)
	ingest.Handle(syslog("egress.agentgateway", bodiesGatewayLine))
	if len(store.entries) != 1 || store.entries[0].ReqID == "" || len(store.bodies) != 1 {
		t.Fatalf("%+v %+v", store.entries, store.bodies)
	}
	if !store.bodyAt[0].Equal(store.at[0]) || store.bodies[0].ReqID != store.entries[0].ReqID {
		t.Fatalf("day rule: %v %v", store.bodyAt, store.at)
	}
	if s := ingest.Stats(); s.Kept != 1 || s.BodiesKept != 1 || len(s.BodiesDropped) != 0 {
		t.Fatalf("%+v", s)
	}
	// 旧行：没有 req_id，没有 bodies 行。
	ingest.Handle(syslog("egress.agentgateway", "2026-12-10T05:06:54Z\tinfo\trequest http.status=200"))
	if len(store.entries) != 2 || len(store.bodies) != 1 {
		t.Fatalf("%+v", store.bodies)
	}
}

func TestBodiesWriteFailureIsCountedAndTheMetadataLineStays(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want domain.Dropped
	}{"满了": {ports.ErrFull, domain.DropOverCap}, "写盘失败": {errors.New("disk"), domain.DropWriteError}} {
		store := &fakeStore{bodyErr: tc.err}
		ingest := newIngest(t, store)
		ingest.Handle(syslog("egress.agentgateway", bodiesGatewayLine))
		s := ingest.Stats()
		if len(store.entries) != 1 || s.Kept != 1 || s.BodiesKept != 0 || s.BodiesDropped[tc.want] != 1 {
			t.Errorf("%s: %+v", name, s)
		}
	}
}

// docker 把超过 16384 字节的一行切成 16384 字节一段、一段一个数据报，没有后面还有的标记：
// 第一段、中间各段、最后一段都要算 line_split，下一行照常收。
func TestSplitLinesAreNamedNotMalformed(t *testing.T) {
	store := &fakeStore{}
	ingest := newIngest(t, store)
	head := "2026-12-10T05:06:54.104545Z\tinfo\trequest http.status=200 req_body=\""
	first := head + strings.Repeat("x", domain.ChunkBytes-len(head))
	middle := strings.Repeat("y", domain.ChunkBytes)
	last := strings.Repeat("z", 700) + `" req_body_size=40000`
	for _, chunk := range []string{first, middle, last} {
		ingest.Handle(syslog("egress.agentgateway", chunk))
	}
	ingest.Handle(syslog("egress.agentgateway", bodiesGatewayLine))
	s := ingest.Stats()
	if s.Dropped[domain.DropLineSplit] != 3 || s.Dropped[domain.DropMalformed] != 0 || s.Dropped[domain.DropNotWanted] != 0 || s.Kept != 1 {
		t.Fatalf("%+v", s)
	}
}

func TestAFullLengthLineIsFollowedByARealLineNotSwallowed(t *testing.T) {
	// 恰好 16384 字节的整行与被切的第一段分不开，按被切的算；但它后面真正的下一行（以时间戳开头）照常收。
	store := &fakeStore{}
	ingest := newIngest(t, store)
	head := "2026-12-10T05:06:54Z\tinfo\trequest http.status=200 pad=\""
	ingest.Handle(syslog("egress.agentgateway", head+strings.Repeat("x", domain.ChunkBytes-len(head)-1)+`"`))
	ingest.Handle(syslog("egress.agentgateway", bodiesGatewayLine))
	if s := ingest.Stats(); s.Dropped[domain.DropLineSplit] != 1 || s.Kept != 1 {
		t.Fatalf("%+v", s)
	}
}

func TestSplitStateIsPerTag(t *testing.T) {
	store := &fakeStore{}
	ingest := newIngest(t, store)
	ingest.Handle(syslog("egress.agentgateway", strings.Repeat("a", domain.ChunkBytes)))
	// 另一个来源的短消息不是这一行的后续。
	ingest.Handle(syslog("egress.gateway-limiter", limitLine))
	if s := ingest.Stats(); s.Dropped[domain.DropLineSplit] != 1 || s.Kept != 1 {
		t.Fatalf("%+v", s)
	}
}

// ---- ADR-0033 工作包 4：同一个 logd 同时收两条通道 ----

func otlpAttrs(extra ...string) domain.OTLPRecord {
	rec := domain.OTLPRecord{Time: time.Date(2026, 12, 10, 5, 6, 54, 0, time.UTC), Severity: "INFO", Attrs: map[string]domain.OTLPValue{
		"route": {Str: "default/r"}, "http.request.method": {Str: "POST"}, "url.path": {Str: "/a"}, "http.response.status_code": {Int: 200, IsInt: true},
		"req_id": {Str: "979d4844-438d-4817-b5ec-104017e9fd9f"}, "req_h": {Str: "a: b"}, "req_h_masked": {Str: ""}, "req_body": {Str: "{}"}, "req_body_size": {Int: 2, IsInt: true},
		"resp_h": {Str: ""}, "resp_h_masked": {Str: ""}, "resp_body": {Str: ""}, "resp_body_size": {Int: 0, IsInt: true}}}
	for i := 0; i+1 < len(extra); i += 2 {
		rec.Attrs[extra[i]] = domain.OTLPValue{Str: extra[i+1]}
	}
	return rec
}

func TestMixedFleetEachRequestIsWrittenOnceAndNothingIsLost(t *testing.T) {
	store := &fakeStore{}
	ingest := newIngest(t, store)
	marked := strings.Replace(bodiesGatewayLine, "http.status=200 ", `http.status=200 log_via="otlp" `, 1)
	// 池 A 在新通道上：标准输出的副本（有标记）与 OTLP 记录各一份；池 B 还在 syslog 上：只有标准输出的行，没有标记。
	ingest.Handle(syslog("egress.agentgateway", marked))
	if n := ingest.HandleOTLP("egress", []domain.OTLPRecord{otlpAttrs()}); n != 1 {
		t.Fatal(n)
	}
	ingest.Handle(syslog("egress.agentgateway", bodiesGatewayLine))
	s := ingest.Stats()
	if len(store.entries) != 2 || len(store.bodies) != 2 || s.Dropped[domain.DropOTLPCopy] != 1 || s.Kept != 2 || s.OTLPRecords != 1 {
		t.Fatalf("%+v %d", s, len(store.entries))
	}
	// 两条通道写下的元数据行是同一种东西：同样的字段有值。
	a, b := store.entries[0], store.entries[1]
	if a.Source != b.Source || a.Event != b.Event || a.Status != b.Status || a.Method != b.Method || a.ReqID == "" || b.ReqID == "" || a.Route == "" || b.Route == "" {
		t.Fatalf("%+v\n%+v", a, b)
	}
}

func TestAMarkedLongLineAndItsPiecesAreCountedAsCopiesNotSplits(t *testing.T) {
	store := &fakeStore{}
	ingest := newIngest(t, store)
	head := "2026-12-10T05:06:54.104545Z\tinfo\trequest http.status=200 log_via=\"otlp\" req_body=\""
	for _, chunk := range []string{head + strings.Repeat("x", domain.ChunkBytes-len(head)), strings.Repeat("y", domain.ChunkBytes), strings.Repeat("z", 700) + `" req_body_size=40000`} {
		ingest.Handle(syslog("egress.agentgateway", chunk))
	}
	ingest.Handle(syslog("egress.agentgateway", bodiesGatewayLine)) // the next line is not swallowed
	s := ingest.Stats()
	if s.Dropped[domain.DropOTLPCopy] != 3 || s.Dropped[domain.DropLineSplit] != 0 || s.Kept != 1 {
		t.Fatalf("%+v", s)
	}
}

func TestOTLPRecordsOfAnUnknownPoolAreNotWritten(t *testing.T) {
	store := &fakeStore{}
	ingest := newIngest(t, store)
	ingest.HandleOTLP("other", []domain.OTLPRecord{otlpAttrs()})
	if len(store.entries) != 0 || ingest.Stats().Dropped[domain.DropUnknownPool] != 1 {
		t.Fatalf("%+v", ingest.Stats())
	}
}

// 还在用旧配置的池里，看守每分钟读的 /config_dump（一份 52 KB 的配置转储作 resp_body）仍会来：单独计 read_back，
// 不算进 not_wanted、line_split 或 otlp_copy；后面真正的请求照常收。
func TestReadBackLinesAreCountedByNameWhateverTheirSizeOrChannel(t *testing.T) {
	store := &fakeStore{}
	ingest := newIngest(t, store)
	head := "2026-12-10T05:06:54.104545Z\tinfo\trequest gateway=default/default listener=read-back route=default/read-back http.method=GET http.path=/config_dump http.status=200 log_via=\"otlp\" resp_body=\""
	// 一份 52 KB 的行，被切成 4 段
	for _, chunk := range []string{head + strings.Repeat("x", domain.ChunkBytes-len(head)), strings.Repeat("y", domain.ChunkBytes), strings.Repeat("y", domain.ChunkBytes), strings.Repeat("z", 700) + `" resp_body_size=52708`} {
		ingest.Handle(syslog("egress.agentgateway", chunk))
	}
	// 一份放得进一个数据报的（/api/runtime），没有标记（syslog 池）
	ingest.Handle(syslog("egress.agentgateway", "2026-12-10T05:06:55.1Z\tinfo\trequest gateway=default/default listener=read-back route=default/read-back http.path=/api/runtime http.status=200 resp_body=\"{}\""))
	// 同一个请求在 OTLP 上的那份
	ingest.HandleOTLP("egress", []domain.OTLPRecord{otlpAttrs("listener", "read-back")})
	ingest.Handle(syslog("egress.agentgateway", bodiesGatewayLine)) // the next real line is not swallowed
	s := ingest.Stats()
	if s.Dropped[domain.DropReadBack] != 6 || s.Dropped[domain.DropLineSplit] != 0 || s.Dropped[domain.DropNotWanted] != 0 || s.Dropped[domain.DropOTLPCopy] != 0 || s.Kept != 1 || len(store.entries) != 1 {
		t.Fatalf("%+v", s)
	}
}
