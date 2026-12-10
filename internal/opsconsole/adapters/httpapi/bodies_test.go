package httpapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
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
