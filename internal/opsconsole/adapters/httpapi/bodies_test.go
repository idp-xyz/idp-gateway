package httpapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"go.idp.xyz/idp-gateway/internal/opsconsole/adapters/httpapi"
	"go.idp.xyz/idp-gateway/internal/opsconsole/application"
	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
	"go.idp.xyz/idp-gateway/internal/opsconsole/ports"
)

// 一个请求的请求头与正文（ADR-0033 决策 8）：操作员看全，查看者只看事实。「查看者看不到」在后端里定，所以这里查应答的字节。

type fakeBodies struct {
	calls []domain.BodiesKey
	line  domain.StoredBodies
	err   error
}

func (f *fakeBodies) Find(_ context.Context, k domain.BodiesKey) (domain.StoredBodies, error) {
	f.calls = append(f.calls, k)
	return f.line, f.err
}

const (
	secretBody   = "recipient: Zhang San 13800138000, Room 1203"
	secretHeader = "x-secret-header-value-abc123"
	maskedValue  = "Bearer eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJ4In0.****"
	detailPath   = "/v1/requests/detail?pool=wan&ts=2026-12-03T11:59:00.123456Z&req_id=7c1e0a3e-5b2f-4d6a-9c1d-0e4a8b2f4c6d"
)

func storedLine() domain.StoredBodies {
	size, big := int64(120), int64(9000)
	return domain.StoredBodies{ReqID: "7c1e0a3e-5b2f-4d6a-9c1d-0e4a8b2f4c6d", Req: domain.StoredSide{
		HeadersState: "recorded", Headers: map[string]any{"content-type": "application/json", "x-trace": []string{secretHeader, "b"}},
		Masked:    []domain.MaskedHeader{{Name: "authorization", Value: maskedValue}},
		BodyState: "recorded", Body: secretBody, BodySize: &size,
	}, Resp: domain.StoredSide{
		HeadersState: "recorded", Headers: map[string]any{"content-type": "application/json"},
		BodyState: "recorded", Body: secretBody, BodySize: &big, BodyTrunc: true,
	}}
}

func newBodiesFixture(t *testing.T) (*fixture, *fakeBodies) {
	f := newFixture(t, nil)
	b := &fakeBodies{line: storedLine()}
	f.service.Config.Bodies = b
	return f, b
}

func decodeMap(t *testing.T, body string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatalf("not JSON: %s", body)
	}
	return m
}

func TestOperatorGetsHeadersAndBodies(t *testing.T) {
	f, b := newBodiesFixture(t)
	w := f.do(req{path: detailPath, token: f.token("owner")})
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	m := decodeMap(t, w.Body.String())
	if m["state"] != "ok" || m["view"] != "full" {
		t.Fatalf("state/view: %v", m)
	}
	reqSide := m["req"].(map[string]any)
	if reqSide["body"] != secretBody || reqSide["body_state"] != "recorded" || reqSide["body_masked"] != false {
		t.Fatalf("req side: %v", reqSide)
	}
	if reqSide["headers"].(map[string]any)["x-trace"].([]any)[0] != secretHeader {
		t.Fatalf("repeated header lost: %v", reqSide["headers"])
	}
	if reqSide["masked"].([]any)[0].(map[string]any)["value"] != maskedValue {
		t.Fatalf("masked header: %v", reqSide["masked"])
	}
	resp := m["resp"].(map[string]any)
	if resp["body_truncated"] != true || resp["body_size"] != float64(9000) {
		t.Fatalf("resp side: %v", resp)
	}
	if len(b.calls) != 1 || b.calls[0].Pool.Name != "wan" || b.calls[0].ReqID != "7c1e0a3e-5b2f-4d6a-9c1d-0e4a8b2f4c6d" {
		t.Fatalf("lookup: %+v", b.calls)
	}
}

func TestViewerGetsFactsOnly(t *testing.T) {
	f, _ := newBodiesFixture(t)
	w := f.do(req{path: detailPath, token: f.token("viewer")})
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	raw := w.Body.String()
	// 没有一个字：不是头的值、不是头的名字、不是正文，也不是缩短的头的值
	for _, forbidden := range []string{secretBody, "Zhang", "13800138000", secretHeader, maskedValue, "eyJ", "content-type", "x-trace", "authorization", "application/json"} {
		if strings.Contains(raw, forbidden) {
			t.Fatalf("a viewer's answer has %q: %s", forbidden, raw)
		}
	}
	m := decodeMap(t, raw)
	if m["view"] != "facts" || m["state"] != "ok" {
		t.Fatalf("view/state: %v", m)
	}
	for _, side := range []string{"req", "resp"} {
		keys := map[string]bool{}
		for k := range m[side].(map[string]any) {
			keys[k] = true
		}
		for _, k := range []string{"headers", "masked", "body", "body_masked"} {
			if keys[k] {
				t.Fatalf("a viewer's %s has the field %q", side, k)
			}
		}
		for _, k := range []string{"headers_state", "body_state", "body_size", "body_truncated", "why"} {
			if !keys[k] {
				t.Fatalf("a viewer's %s lacks the fact %q", side, k)
			}
		}
	}
	resp := m["resp"].(map[string]any)
	if resp["body_state"] != "recorded" || resp["body_size"] != float64(9000) || resp["body_truncated"] != true || resp["headers_state"] != "recorded" {
		t.Fatalf("facts: %v", resp)
	}
}

func TestBodiesStates(t *testing.T) {
	cases := map[string]struct {
		path  string
		err   error
		state string
		calls int
	}{
		"no req_id":    {"/v1/requests/detail?pool=wan&ts=2026-12-03T11:59:00Z", nil, "no_req_id", 0},
		"file missing": {detailPath, domain.ErrBodiesFileMissing, "file_missing", 1},
		"not in file":  {detailPath, domain.ErrBodiesNotInFile, "not_in_file", 1},
		"unreadable":   {detailPath, errors.Join(domain.ErrBodiesUnreadable, errors.New("open /var/log/idp/wan/2026-12-03.bodies.jsonl: permission denied")), "unreadable", 1},
	}
	for name, c := range cases {
		for _, who := range []string{"owner", "viewer"} {
			t.Run(name+"/"+who, func(t *testing.T) {
				f, b := newBodiesFixture(t)
				b.err = c.err
				w := f.do(req{path: c.path, token: f.token(who)})
				if w.Code != http.StatusOK {
					t.Fatalf("status %d: %s", w.Code, w.Body)
				}
				m := decodeMap(t, w.Body.String())
				if m["state"] != c.state || m["req"] != nil || m["resp"] != nil {
					t.Fatalf("answer: %v", m)
				}
				if strings.Contains(w.Body.String(), "/var/log") || strings.Contains(w.Body.String(), "permission") {
					t.Fatalf("a path or an operating system message in the answer: %s", w.Body)
				}
				if len(b.calls) != c.calls {
					t.Fatalf("lookups: %d", len(b.calls))
				}
			})
		}
	}
}

func TestBodiesBadRequests(t *testing.T) {
	f, b := newBodiesFixture(t)
	for name, c := range map[string]struct {
		path   string
		status int
	}{
		"no pool":        {"/v1/requests/detail?ts=2026-12-03T11:59:00Z&req_id=abc", 400},
		"no ts":          {"/v1/requests/detail?pool=wan&req_id=abc", 400},
		"bad ts":         {"/v1/requests/detail?pool=wan&ts=yesterday&req_id=abc", 400},
		"bad req_id":     {"/v1/requests/detail?pool=wan&ts=2026-12-03T11:59:00Z&req_id=../../etc", 400},
		"long req_id":    {"/v1/requests/detail?pool=wan&ts=2026-12-03T11:59:00Z&req_id=" + strings.Repeat("a", 65), 400},
		"unknown pool":   {"/v1/requests/detail?pool=nope&ts=2026-12-03T11:59:00Z&req_id=abc", 404},
		"path in a pool": {"/v1/requests/detail?pool=../wan&ts=2026-12-03T11:59:00Z&req_id=abc", 404},
	} {
		w := f.do(req{path: c.path, token: f.token("owner")})
		if w.Code != c.status {
			t.Errorf("%s: status %d, want %d: %s", name, w.Code, c.status, w.Body)
		}
	}
	if len(b.calls) != 0 {
		t.Fatalf("a bad request reached the file reader: %+v", b.calls)
	}
	if w := f.do(req{path: detailPath}); w.Code != http.StatusUnauthorized {
		t.Fatalf("no token: %d", w.Code)
	}
	if w := f.do(req{path: detailPath, token: f.token("stranger")}); w.Code != http.StatusForbidden {
		t.Fatalf("not on the list: %d", w.Code)
	}
	if w := f.do(req{method: http.MethodPost, path: detailPath, token: f.token("owner"), origin: str(origin), body: `{}`}); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST: %d", w.Code)
	}
}

// ---- 个人信息的遮罩与「显示完整」（ADR-0033 工作包 2） ----

const (
	jsonBody  = `{"ShippingAddress":{"Contacter":"Imogen Featherstone","Tel":"07700900123","CountryCode":"GB"},"WeightInKg":1.0}`
	revealURL = "/v1/requests/body/reveal"
	revealReq = `{"pool":"wan","ts":"2026-12-03T11:59:00.123456Z","req_id":"7c1e0a3e-5b2f-4d6a-9c1d-0e4a8b2f4c6d","side":"req"}`
)

func personalLine() domain.StoredBodies {
	l := storedLine()
	l.Req.Headers = map[string]any{"content-type": "application/json"}
	l.Req.Body = jsonBody
	return l
}

func newRevealFixture(t *testing.T) (*fixture, *fakeBodies) {
	f, b := newBodiesFixture(t)
	b.line = personalLine()
	return f, b
}

func (f *fixture) reveal(who, body string) *httptest.ResponseRecorder {
	return f.do(req{method: http.MethodPost, path: revealURL, token: f.token(who), origin: str(origin), body: body})
}

func TestDefaultAnswerIsMaskedAndDoesNotCarryTheWholeBody(t *testing.T) {
	f, _ := newRevealFixture(t)
	w := f.do(req{path: detailPath, token: f.token("owner")})
	raw := w.Body.String()
	for _, whole := range []string{"Imogen", "Featherstone", "07700900123", "700900"} {
		if strings.Contains(raw, whole) {
			t.Fatalf("the default answer has %q: %s", whole, raw)
		}
	}
	side := decodeMap(t, raw)["req"].(map[string]any)
	if side["body_masked"] != true || side["masked_count"] != float64(2) {
		t.Fatalf("%v", side)
	}
	if !strings.Contains(side["body"].(string), `"CountryCode":"GB"`) {
		t.Fatalf("an ordinary field was changed: %v", side["body"])
	}
}

func TestRevealIsForOperatorsOnly(t *testing.T) {
	f, b := newRevealFixture(t)
	if w := f.reveal("viewer", revealReq); w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "Imogen") {
		t.Fatalf("viewer: %d %s", w.Code, w.Body)
	}
	if w := f.do(req{method: http.MethodPost, path: revealURL, token: f.token("owner"), body: revealReq}); w.Code != http.StatusForbidden {
		t.Fatalf("no Origin: %d", w.Code)
	}
	if w := f.do(req{method: http.MethodPost, path: revealURL, token: f.token("owner"), origin: str(origin), body: revealReq, contentType: "text/plain"}); w.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("content type: %d", w.Code)
	}
	if w := f.do(req{method: http.MethodPost, path: revealURL, body: revealReq, origin: str(origin)}); w.Code != http.StatusUnauthorized {
		t.Fatalf("no token: %d", w.Code)
	}
	if len(b.calls) != 0 || len(f.auditLines(t)) != 0 {
		t.Fatalf("a refused reveal read the file (%d) or wrote an audit line (%d)", len(b.calls), len(f.auditLines(t)))
	}
}

func TestRevealGivesTheWholeBodyAndWritesOneAuditLine(t *testing.T) {
	f, _ := newRevealFixture(t)
	w := f.reveal("owner", revealReq)
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	m := decodeMap(t, w.Body.String())
	if m["state"] != "ok" || m["body"] != jsonBody || m["side"] != "req" {
		t.Fatalf("%v", m)
	}
	lines := f.auditLines(t)
	if len(lines) != 1 {
		t.Fatalf("%d audit lines", len(lines))
	}
	a := lines[0]
	if a["operation"] != "request.body.reveal" || a["sub"] != "owner" || a["role"] != "operator" || a["pool"] != "wan" ||
		a["target"] != "7c1e0a3e-5b2f-4d6a-9c1d-0e4a8b2f4c6d:req" || a["result"] != "ok" || a["time"] == "" {
		t.Fatalf("audit line: %v", a)
	}
	if strings.Contains(string(mustRead(t, f.auditTxt)), "Imogen") {
		t.Fatal("the body is in the audit line")
	}
	// 每点一次一行，没有次数限制
	f.reveal("owner", revealReq)
	if n := len(f.auditLines(t)); n != 2 {
		t.Fatalf("%d lines after two reveals", n)
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type refusingJournal struct{ ports.Journal }

func (refusingJournal) Append(domain.AuditRecord) error { return errors.New("disk full") }

func TestRevealWithoutAnAuditLineGivesNoBody(t *testing.T) {
	f, _ := newRevealFixture(t)
	f.service.Config.Journal = refusingJournal{f.service.Config.Journal}
	w := f.reveal("owner", revealReq)
	if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "Imogen") || strings.Contains(w.Body.String(), "Tel") || decodeMap(t, w.Body.String())["error"] != "audit_not_written" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestRevealOfAMissWritesNothing(t *testing.T) {
	for name, c := range map[string]struct {
		err    error
		mutate func(l *domain.StoredBodies)
		body   string
		state  string
		status int
	}{
		"file missing": {err: domain.ErrBodiesFileMissing, body: revealReq, state: "file_missing", status: 200},
		"not in file":  {err: domain.ErrBodiesNotInFile, body: revealReq, state: "not_in_file", status: 200},
		"unreadable":   {err: errors.Join(domain.ErrBodiesUnreadable, errors.New("x")), body: revealReq, state: "unreadable", status: 200},
		"no body":      {mutate: func(l *domain.StoredBodies) { l.Req.BodyState, l.Req.Body = "empty", "" }, body: revealReq, state: "no_body", status: 200},
		"not recorded": {mutate: func(l *domain.StoredBodies) { l.Req.BodyState, l.Req.Why = "not_recorded", "too_large" }, body: revealReq, state: "no_body", status: 200},
		"bad side":     {body: strings.Replace(revealReq, `"req"`, `"both"`, 1), status: 400},
		"no req_id":    {body: strings.Replace(revealReq, `"req_id":"7c1e0a3e-5b2f-4d6a-9c1d-0e4a8b2f4c6d",`, "", 1), status: 400},
		"bad ts":       {body: strings.Replace(revealReq, "2026-12-03T11:59:00.123456Z", "yesterday", 1), status: 400},
		"unknown pool": {body: strings.Replace(revealReq, `"wan"`, `"nope"`, 1), status: 404},
		"extra fields": {body: strings.Replace(revealReq, `"side"`, `"reason":"x","side"`, 1), status: 400},
	} {
		t.Run(name, func(t *testing.T) {
			f, b := newRevealFixture(t)
			b.err = c.err
			if c.mutate != nil {
				c.mutate(&b.line)
			}
			w := f.reveal("owner", c.body)
			if w.Code != c.status {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			if c.state != "" {
				m := decodeMap(t, w.Body.String())
				if m["state"] != c.state || m["body"] != nil {
					t.Fatalf("%v", m)
				}
			}
			if n := len(f.auditLines(t)); n != 0 {
				t.Fatalf("%d audit lines for a reveal that gave nothing", n)
			}
		})
	}
}

// 用例自己也拒绝查看者（不只靠 HTTP 层的角色检查）：没有读文件，没有审计行。
func TestRevealUseCaseRefusesAViewerByItself(t *testing.T) {
	f, b := newRevealFixture(t)
	for _, role := range []domain.Role{domain.RoleViewer, domain.RoleNone} {
		_, err := f.service.RevealBody(context.Background(), application.Principal{Sub: "viewer", Role: role}, "wan", "2026-12-03T11:59:00Z", "7c1e0a3e-5b2f-4d6a-9c1d-0e4a8b2f4c6d", "req")
		if !errors.Is(err, application.ErrForbidden) {
			t.Fatalf("role %q: %v", role, err)
		}
	}
	if len(b.calls) != 0 || len(f.auditLines(t)) != 0 {
		t.Fatalf("a refused reveal read the file or wrote a line")
	}
}

// ---- 池清单里的 record_bodies（ADR-0033 工作包 3） ----

func (f *fixture) withPoolOff(t *testing.T) {
	t.Helper()
	cfg := f.service.Config
	off := false
	pools := append([]domain.Pool(nil), cfg.Pools...)
	for i := range pools {
		if pools[i].Name == "wan" {
			pools[i].RecordBodies = &off
		}
	}
	cfg.Pools = pools
	f.handler = httpapi.New(httpapi.Options{Service: application.New(cfg), PublicOrigin: origin})
}

func TestAPoolThatDoesNotRecordSaysSoWithoutLookingForFiles(t *testing.T) {
	f, b := newBodiesFixture(t)
	f.withPoolOff(t)
	for _, who := range []string{"owner", "viewer"} {
		w := f.do(req{path: "/v1/requests/detail?pool=wan&ts=2026-12-03T11:59:00Z", token: f.token(who)})
		m := decodeMap(t, w.Body.String())
		if w.Code != 200 || m["state"] != "pool_off" || m["req"] != nil {
			t.Fatalf("%s: %d %v", who, w.Code, m)
		}
	}
	if len(b.calls) != 0 {
		t.Fatalf("the files were looked at: %+v", b.calls)
	}
	// 关掉之前记下的请求有 req_id：照常取
	w := f.do(req{path: detailPath, token: f.token("owner")})
	if m := decodeMap(t, w.Body.String()); m["state"] != "ok" {
		t.Fatalf("%v", m)
	}
	// 别的池不受影响：没有 req_id 是「上线之前」
	w = f.do(req{path: "/v1/requests/detail?pool=ingress&ts=2026-12-03T11:59:00Z", token: f.token("owner")})
	if m := decodeMap(t, w.Body.String()); m["state"] != "no_req_id" {
		t.Fatalf("%v", m)
	}
}

func TestParsePoolsReadsRecordBodies(t *testing.T) {
	ps, err := domain.ParsePools([]byte(`[{"name":"a","kind":"ingress","pki_dir":"/p","log_root":"/l","record_bodies":false,"limiter":{"admin_url":"https://127.0.0.1:9446","server_name":"x"}},` +
		`{"name":"b","kind":"egress","pki_dir":"/p","log_root":"/l"}]`))
	if err != nil || ps[0].RecordsBodies() || !ps[1].RecordsBodies() {
		t.Fatalf("%+v %v", ps, err)
	}
}
