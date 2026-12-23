package domain

import (
	"errors"
	"strings"
	"testing"
)

// 下面的行是 2026-12-03 在开发机上用真的入口池、docker 的 syslog 驱动（syslog-format=rfc5424）收到的，
// 只把 tag 与时间之外的部分原样留下。

const (
	gatewayText = "2026-12-03T11:28:51.642049Z\tinfo\trequest gateway=default/default listener=ingress-test route=default/bridged-items-get " +
		"endpoint=backend-bridge.idp.test:9443 src.addr=127.0.0.1:39788 http.method=GET http.host=bridged.ingress.example http.version=HTTP/1.1 " +
		"http.status=200 jwt.sub=caller.ingress.example protocol=http duration=3ms http.path=\"/v1/items\" " +
		"tenant_ref=\"tenant-a.example\" subject_ref=\"caller.ingress.example\" limit_decision_id=\"dec-80c25c073537\""
	limiterText = `{"time":"2026-12-03T11:28:51.643632223Z","level":"INFO","msg":"ingress limit","decision_id":"dec-80c25c073537","status":200,` +
		`"result":"ALLOW","reason":"WITHIN_LIMITS","backend":"bridged","route_id":"bridged-items","subject":"caller.ingress.example","tenant":"tenant-a.example"}`
	authzText = `{"time":"2026-12-03T11:30:00.5Z","level":"INFO","msg":"egress authorization","endpoint":"/v1/egress/authorize","caller":"spiffe://x/gateway",` +
		`"status":200,"result":"ALLOW","reason":"POLICY_ALLOW","decision_id":"dec-aaaa","route_id":"r1","provider_id":"wanb","operation_id":"op",` +
		`"environment":"TEST","tenant":"t1","subject":"s1","account":"acct","policy_version":"v1","revocation_epoch":3,"secret_extra":"must-not-appear"}`
)

func datagram(app, text string) []byte {
	return []byte("<30>1 2026-12-03T19:28:51+08:00 tops " + app + " 1106 " + app + " - " + text)
}

func TestParseSyslog(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		app     string
		text    string
		dropped Dropped
	}{
		{"docker 的 rfc5424", "<30>1 2026-12-03T19:28:51+08:00 tops ingress.agentgateway 1106 ingress.agentgateway - hello\n", "ingress.agentgateway", "hello", ""},
		{"带 BOM", "<27>1 2026-12-03T19:28:51+08:00 h a 1 a - \xef\xbb\xbfhello", "a", "hello", ""},
		{"带结构化数据", `<27>1 2026-12-03T19:28:51+08:00 h a 1 a [x@1 k="v\]\"w"] hello`, "a", "hello", ""},
		{"消息里有空格和制表符", "<30>1 t h a 1 a - x\ty z", "a", "x\ty z", ""},
		{"不是 5424（没有版本）", "<30>2026-12-03T19:28:51+08:00 tops x: hello", "", "", DropMalformed},
		{"没有尖括号", "hello", "", "", DropMalformed},
		{"PRI 不是数", "<xx>1 t h a 1 a - m", "", "", DropMalformed},
		{"PRI 太大", "<999>1 t h a 1 a - m", "", "", DropMalformed},
		{"头不全", "<30>1 t h a", "", "", DropMalformed},
		{"结构化数据没有闭合", "<30>1 t h a 1 a [x m", "", "", DropMalformed},
		{"空", "", "", "", DropMalformed},
		{"太大", "<30>1 t h a 1 a - " + strings.Repeat("x", MaxDatagram), "", "", DropMessageTooBig},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			msg, err := ParseSyslog([]byte(tc.in))
			if tc.dropped != "" {
				if why, ok := IsDropped(err); !ok || why != tc.dropped {
					t.Fatalf("err = %v，要的是 %s", err, tc.dropped)
				}
				return
			}
			if err != nil || msg.App != tc.app || msg.Text != tc.text {
				t.Fatalf("%+v %v", msg, err)
			}
		})
	}
}

func TestSplitTag(t *testing.T) {
	tests := []struct {
		tag    string
		pool   string
		source Source
		ok     bool
	}{
		{"ingress.agentgateway", "ingress", SourceGateway, true},
		{"ingress.gateway-limiter", "ingress", SourceLimiter, true},
		{"wanbexpress.gateway-authz", "wanbexpress", SourceAuthz, true},
		{"a_b-c.agentgateway", "a_b-c", SourceGateway, true},
		{"agentgateway", "", "", false},
		{".agentgateway", "", "", false},
		{"ingress.front", "", "", false},
		{"../x.agentgateway", "", "", false},
		{"a.b.agentgateway", "", "", false}, // 池名里不许有点
		{"in gress.agentgateway", "", "", false},
		{"a/b.agentgateway", "", "", false},
	}
	for _, tc := range tests {
		pool, source, err := SplitTag(tc.tag)
		if (err == nil) != tc.ok || pool != tc.pool || source != tc.source {
			t.Errorf("%q: %q %q %v", tc.tag, pool, source, err)
		}
	}
}

var ingress = map[string]bool{"ingress": true}

func TestNormaliseKeepsOnlyTheNamedFields(t *testing.T) {
	tests := []struct {
		name string
		app  string
		text string
		want Entry
	}{
		{"网关的请求行", "ingress.agentgateway", gatewayText, Entry{
			Ts: "2026-12-03T11:28:51.642049Z", Pool: "ingress", Source: SourceGateway, Event: EventRequest, Level: "info",
			Status: 200, DecisionID: "dec-80c25c073537", Subject: "caller.ingress.example", Tenant: "tenant-a.example",
			Route: "default/bridged-items-get", Endpoint: "backend-bridge.idp.test:9443", Method: "GET", Path: "/v1/items",
			DurationMS: 3, Listener: "ingress-test", LimitDecisionID: "dec-80c25c073537"}},
		{"限流服务的判定行", "ingress.gateway-limiter", limiterText, Entry{
			Ts: "2026-12-03T11:28:51.643632223Z", Pool: "ingress", Source: SourceLimiter, Event: EventLimit, Level: "info",
			Status: 200, DecisionID: "dec-80c25c073537", Result: "ALLOW", Reason: "WITHIN_LIMITS", Backend: "bridged", Route: "bridged-items",
			Subject: "caller.ingress.example", Tenant: "tenant-a.example"}},
		{"gateway-authz 的判定行，多出来的键丢掉", "ingress.gateway-authz", authzText, Entry{
			Ts: "2026-12-03T11:30:00.5Z", Pool: "ingress", Source: SourceAuthz, Event: EventAuthz, Level: "info",
			Status: 200, DecisionID: "dec-aaaa", Result: "ALLOW", Reason: "POLICY_ALLOW", Caller: "spiffe://x/gateway", Endpoint: "/v1/egress/authorize",
			Route: "r1", ProviderID: "wanb", OperationID: "op", Environment: "TEST", Tenant: "t1", Subject: "s1", Account: "acct",
			PolicyVersion: "v1", RevocationEpoch: 3}},
		{"限流服务拒绝了调用方", "ingress.gateway-limiter",
			`{"time":"2026-12-03T11:28:51Z","level":"WARN","msg":"ingress limit refused","decision_id":"d1","caller":"spiffe://evil","status":401,"result":"DENY","reason":"CALLER_UNAUTHENTICATED"}`,
			Entry{Ts: "2026-12-03T11:28:51Z", Pool: "ingress", Source: SourceLimiter, Event: EventLimitRefused, Level: "warn", Status: 401,
				DecisionID: "d1", Result: "DENY", Reason: "CALLER_UNAUTHENTICATED", Caller: "spiffe://evil"}},
		{"出站的网关行带 authz_decision_id", "ingress.agentgateway",
			"2026-12-03T11:28:51.1Z\tinfo\trequest listener=out route=default/r http.status=200 authz_decision_id=\"dec-9\" tenant_ref=\"t\" provider_request_id=\"pr1\"",
			Entry{Ts: "2026-12-03T11:28:51.1Z", Pool: "ingress", Source: SourceGateway, Event: EventRequest, Level: "info", Status: 200, DecisionID: "dec-9",
				Tenant: "t", Route: "default/r", Listener: "out", AuthzDecisionID: "dec-9", ProviderRequestID: "pr1"}},
		{"入口的 front 给的请求编号", "ingress.agentgateway",
			"2026-12-03T11:28:51.1Z\tinfo\trequest listener=in http.status=401 request_id=\"b50b61d4580678cfcc13719760193d36\"",
			Entry{Ts: "2026-12-03T11:28:51.1Z", Pool: "ingress", Source: SourceGateway, Event: EventRequest, Level: "info", Status: 401, Listener: "in",
				RequestID: "b50b61d4580678cfcc13719760193d36"}},
		{"带引号的值里有空格和转义", "ingress.agentgateway",
			"2026-12-03T11:28:51Z\terror\trequest http.status=401 error=\"authentication failure: no \\\"bearer\\\" token found\" http.path=\"/a\"",
			Entry{Ts: "2026-12-03T11:28:51Z", Pool: "ingress", Source: SourceGateway, Event: EventRequest, Level: "error", Status: 401,
				Error: `authentication failure: no "bearer" token found`, Path: "/a"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var g Guard
			msg, err := ParseSyslog(datagram(tc.app, tc.text))
			if err != nil {
				t.Fatal(err)
			}
			got, err := Normalise(msg, ingress, &g)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("\n got %+v\nwant %+v", got, tc.want)
			}
			if g.QueryCut != 0 || g.Redacted != 0 {
				t.Fatalf("守卫动了手：%+v", g)
			}
		})
	}
}

func TestNormaliseDropsWhatItShouldNot(t *testing.T) {
	tests := []struct {
		name string
		app  string
		text string
		want Dropped
	}{
		{"网关的启动行", "ingress.agentgateway", "2026-12-03T11:28:47.031332Z\tinfo\tagentgateway_app::commands::run\tversion: 1.7.0\t", DropNotWanted},
		{"回读口上的请求", "ingress.agentgateway",
			"2026-12-03T11:28:48.2Z\tinfo\trequest gateway=default/default listener=read-back route=default/read-back http.status=200 http.path=\"/config_dump\"", DropReadBack},
		{"网关行的时间读不成", "ingress.agentgateway", "yesterday\tinfo\trequest http.status=200", DropMalformed},
		{"网关行的字段读不成", "ingress.agentgateway", "2026-12-03T11:28:48Z\tinfo\trequest garbage", DropMalformed},
		{"引号没有闭合", "ingress.agentgateway", "2026-12-03T11:28:48Z\tinfo\trequest http.path=\"/a", DropMalformed},
		{"限流服务的启动行", "ingress.gateway-limiter", `{"time":"2026-12-03T11:28:45Z","level":"INFO","msg":"gateway-limiter listening","addr":"[::]:9445"}`, DropNotWanted},
		{"限流服务的行不是 JSON", "ingress.gateway-limiter", "panic: boom", DropNotWanted},
		{"限流服务的行时间读不成", "ingress.gateway-limiter", `{"time":"x","msg":"ingress limit"}`, DropMalformed},
		{"gateway-authz 的撤销行", "ingress.gateway-authz", `{"time":"2026-12-03T11:28:45Z","level":"INFO","msg":"egress revocation","account":"a"}`, DropNotWanted},
		{"别的 tag", "ingress.front", "x", DropUnknownTag},
		{"不认识的池", "other.agentgateway", gatewayText, DropUnknownPool},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var g Guard
			msg, err := ParseSyslog(datagram(tc.app, tc.text))
			if err != nil {
				t.Fatal(err)
			}
			_, err = Normalise(msg, ingress, &g)
			if why, ok := IsDropped(err); !ok || why != tc.want {
				t.Fatalf("err = %v，要的是 %s", err, tc.want)
			}
		})
	}
}

// 令牌从别人的路径里漏进来的实例：2026-12-03 量到，路径里的令牌原样出现在 404 的访问行里。
const jwtSample = "eyJhbGciOiJSUzI1NiIsImtpZCI6ImluZ3Jlc3MtcG9vbC10ZXN0In0.eyJpc3MiOiJodHRwczovL2lzc3Vlci5leGFtcGxlIn0.QGUIIocq3ezLm33fTceAfICZ0Av"

func TestGuardCutsTheQueryAndRedactsTokens(t *testing.T) {
	tests := []struct {
		name    string
		text    string // 网关行里 http.path 与 error 的值
		path    string
		cut     int
		redact  int
		wantNot []string
	}{
		{"查询串", `/v1/items?marker=QMARK123&x=1`, "/v1/items", 1, 0, []string{"QMARK123", "?"}},
		{"只有一个问号", `/v1/items?`, "/v1/items", 1, 0, nil},
		{"编码的问号不是查询串", `/v1/items%3Fa=b`, "/v1/items%3Fa=b", 0, 0, nil},
		{"路径里的令牌", "/v1/items/" + jwtSample, "/v1/items/[redacted:jwt]", 0, 1, []string{jwtSample, "eyJ"}},
		{"查询串里的令牌，先切", "/v1/items?access_token=" + jwtSample, "/v1/items", 1, 0, []string{jwtSample}},
		{"Bearer 前缀", "/x/Bearer abcdefghijklmnop", "/x/[redacted:bearer]", 0, 1, []string{"abcdefghijklmnop"}},
		{"PEM", "/x/-----BEGIN PRIVATE KEY-----MIIEvQ", "/x/[redacted:pem]", 0, 1, []string{"MIIEvQ", "BEGIN"}},
		{"普通路径不动", "/v1/shipments/123-abc", "/v1/shipments/123-abc", 0, 0, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			line := "2026-12-03T11:28:51Z\terror\trequest http.status=404 http.path=\"" + tc.text + "\""
			var g Guard
			msg, _ := ParseSyslog(datagram("ingress.agentgateway", line))
			got, err := Normalise(msg, ingress, &g)
			if err != nil {
				t.Fatal(err)
			}
			if got.Path != tc.path || g.QueryCut != tc.cut || g.Redacted != tc.redact {
				t.Fatalf("path %q cut %d redacted %d", got.Path, g.QueryCut, g.Redacted)
			}
			for _, bad := range tc.wantNot {
				if strings.Contains(got.Path, bad) {
					t.Fatalf("%q 还在路径里：%q", bad, got.Path)
				}
			}
		})
	}
}

func TestGuardAlsoCoversOtherStringFields(t *testing.T) {
	text := `{"time":"2026-12-03T11:28:51Z","level":"ERROR","msg":"egress authorization","error":"upstream said Bearer ` + `abcdefghijklmnop1234` + ` was bad","subject":"` + jwtSample + `"}`
	var g Guard
	msg, _ := ParseSyslog(datagram("ingress.gateway-authz", text))
	got, err := Normalise(msg, ingress, &g)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got.Error, "abcdefghijklmnop") || strings.Contains(got.Subject, "eyJ") || g.Redacted != 2 {
		t.Fatalf("%+v %+v", got, g)
	}
}

func TestLongErrorIsClippedOnACharacterBoundary(t *testing.T) {
	text := `{"time":"2026-12-03T11:28:51Z","msg":"egress authorization","error":"` + strings.Repeat("错", 200) + `"}`
	var g Guard
	msg, _ := ParseSyslog(datagram("ingress.gateway-authz", text))
	got, err := Normalise(msg, ingress, &g)
	if err != nil || len(got.Error) > maxError || strings.ContainsRune(got.Error, '�') {
		t.Fatalf("%d %v", len(got.Error), err)
	}
}

func TestJoinByDecisionID(t *testing.T) {
	gw := func(id string) Entry { return Entry{Source: SourceGateway, Event: EventRequest, DecisionID: id} }
	lim := func(id string) Entry { return Entry{Source: SourceLimiter, Event: EventLimit, DecisionID: id} }
	in := []Entry{gw("a"), lim("a"), gw(""), lim("b"), gw("c"), gw("a")}
	got := Join(in)
	if len(got) != 4 {
		t.Fatalf("%d 组：%+v", len(got), got)
	}
	if got[0].Gateway == nil || len(got[0].Decisions) != 2 {
		t.Fatalf("a：%+v", got[0]) // 同一个编号的第二行网关行不丢，放进 Decisions
	}
	if got[1].Gateway == nil || got[1].Gateway.DecisionID != "" || len(got[1].Decisions) != 0 {
		t.Fatalf("没有编号的网关行自成一组：%+v", got[1])
	}
	if got[2].Gateway != nil || len(got[2].Decisions) != 1 {
		t.Fatalf("只有判定行：%+v", got[2])
	}
	if got[3].Gateway == nil || got[3].Gateway.DecisionID != "c" {
		t.Fatalf("%+v", got[3])
	}
}

func TestValidatePool(t *testing.T) {
	for pool, ok := range map[string]bool{"ingress": true, "wanb-1_x": true, "": false, "-a": false, "a.b": false, "a/b": false, "..": false, strings.Repeat("a", 65): false} {
		if err := ValidatePool(pool); (err == nil) != ok {
			t.Errorf("%q: %v", pool, err)
		}
	}
	var d ErrDropped
	if !errors.As(ErrDropped{DropNotWanted}, &d) {
		t.Fatal("ErrDropped 要能 errors.As")
	}
}
