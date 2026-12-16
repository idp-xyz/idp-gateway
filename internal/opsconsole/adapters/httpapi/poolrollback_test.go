package httpapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"

	"go.idp.xyz/idp-gateway/internal/opsconsole/adapters/files"
	"go.idp.xyz/idp-gateway/internal/opsconsole/adapters/httpapi"
	"go.idp.xyz/idp-gateway/internal/opsconsole/application"
	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
	"go.idp.xyz/idp-gateway/internal/opsconsole/ports"
)

// 池回滚（POST /v1/pools/rollback，ADR-0032 工作包 6）：每一条拒绝都证明「没有发给看守」，每一种结果都证明审计写了什么。

type fakeKeeperWriter struct {
	mu    sync.Mutex
	calls []struct {
		pool, path string
		body       map[string]any
	}
	reply func() (ports.Reply, error)
}

func (f *fakeKeeperWriter) Post(_ context.Context, pool, path string, body []byte) (ports.Reply, error) {
	var parsed map[string]any
	_ = json.Unmarshal(body, &parsed)
	f.mu.Lock()
	f.calls = append(f.calls, struct {
		pool, path string
		body       map[string]any
	}{pool, path, parsed})
	f.mu.Unlock()
	return f.reply()
}

func (f *fakeKeeperWriter) count() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.calls) }

type failingJournal struct{ ports.Journal }

func (failingJournal) Append(domain.AuditRecord) error { return errors.New("disk full") }

type rollbackFixture struct {
	*fixture
	keeper *fakeKeeperWriter
}

func newRollbackFixture(t *testing.T, journalFails bool) *rollbackFixture {
	t.Helper()
	f := newFixture(t, nil)
	k := &fakeKeeperWriter{reply: func() (ports.Reply, error) {
		return ports.Reply{Status: 200, Body: []byte(`{"result":"done","outcome":"ACTIVE","release":9,"rolled_back_to":4,"snapshot_id":"` + strings.Repeat("a", 64) + `","observed_digest":"d"}`)}, nil
	}}
	pools := []domain.Pool{
		{Name: "ingress", Kind: domain.KindIngress, Limiter: &domain.LimiterTarget{AdminURL: "https://x", ServerName: "l"},
			KeeperOps: &domain.OpsTarget{Address: "127.0.0.1:1", ServerName: "k"}},
		{Name: "wan", Kind: domain.KindEgress, KeeperOps: &domain.OpsTarget{Address: "127.0.0.1:2", ServerName: "k"}},
		{Name: "fab", Kind: domain.KindEgress, KeeperOps: &domain.OpsTarget{Address: "127.0.0.1:4", ServerName: "k"},
			FabricStatus: &domain.OpsTarget{Address: "127.0.0.1:3", ServerName: "f"}},
		{Name: "sf", Kind: domain.KindEgress},
	}
	var journal ports.Journal
	real, err := files.OpenJournal(f.auditTxt)
	if err != nil {
		t.Fatal(err)
	}
	journal = real
	if journalFails {
		journal = failingJournal{real}
	}
	f.handler = httpapi.New(httpapi.Options{Service: f.service, PublicOrigin: origin,
		PoolRollback: application.NewPoolRollback(pools, k, journal, fixedClock{}, nil)})
	return &rollbackFixture{fixture: f, keeper: k}
}

func (r *rollbackFixture) post(token string, o *string, body string) (int, map[string]any, string) {
	w := r.do(req{method: http.MethodPost, path: "/v1/pools/rollback", body: body, token: token, origin: o})
	var parsed map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &parsed)
	return w.Code, parsed, w.Body.String()
}

func (r *rollbackFixture) audit() []map[string]any {
	raw, err := os.ReadFile(r.auditTxt)
	if err != nil {
		return nil
	}
	var rows []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		var row map[string]any
		_ = json.Unmarshal([]byte(line), &row)
		rows = append(rows, row)
	}
	return rows
}

const rollbackGood = `{"pool":"wan","to":4,"expect_current":8,"reason":"checkout is broken"}`

func TestPoolRollbackSendsTheRightRequestAndRecordsIt(t *testing.T) {
	r := newRollbackFixture(t, false)
	code, body, raw := r.post(r.token("owner"), str(origin), rollbackGood)
	if code != 200 || body["result"] != "done" || body["release"] != float64(9) {
		t.Fatalf("%d %s", code, raw)
	}
	if r.keeper.count() != 1 {
		t.Fatalf("the keeper was called %d times", r.keeper.count())
	}
	call := r.keeper.calls[0]
	// 发给看守的：路径、池、正文只有这四样，操作者是令牌里的 sub，不是请求里写的。
	if call.pool != "wan" || call.path != "/v1/ops/rollback" || len(call.body) != 4 || call.body["to"] != float64(4) ||
		call.body["expect_current"] != float64(8) || call.body["reason"] != "checkout is broken" || call.body["by"] != "owner" {
		t.Fatalf("sent %+v", call)
	}
	rows := r.audit()
	if len(rows) != 1 {
		t.Fatalf("%d audit rows", len(rows))
	}
	row := rows[0]
	if row["operation"] != "pool.rollback" || row["pool"] != "wan" || row["target"] != "4" || row["ref"] != "9" || row["result"] != "ok" ||
		row["sub"] != "owner" || row["role"] != "operator" || row["reason"] != "checkout is broken" || row["downstream_status"] != float64(200) {
		t.Fatalf("audit %v", row)
	}
}

func TestPoolRollbackIsOnlyForOperatorsWithTheRightOriginAndNothingGoesDownstreamOtherwise(t *testing.T) {
	r := newRollbackFixture(t, false)
	for name, c := range map[string]struct {
		token  string
		origin *string
		want   int
	}{
		"viewer":           {r.token("viewer"), str(origin), 403},
		"not on the list":  {r.token("stranger"), str(origin), 403},
		"no token":         {"", str(origin), 401},
		"garbage token":    {"x.y.z", str(origin), 401},
		"no origin":        {r.token("owner"), nil, 403},
		"another origin":   {r.token("owner"), str("https://evil.example"), 403},
		"origin with path": {r.token("owner"), str(origin + "/"), 403},
	} {
		code, _, raw := r.post(c.token, c.origin, rollbackGood)
		if code != c.want {
			t.Errorf("%s: %d %s", name, code, raw)
		}
	}
	// 内容类型不对、方法不对。
	if w := r.do(req{method: http.MethodPost, path: "/v1/pools/rollback", body: rollbackGood, token: r.token("owner"), origin: str(origin), contentType: "text/plain"}); w.Code != 415 {
		t.Errorf("content type: %d", w.Code)
	}
	if w := r.do(req{path: "/v1/pools/rollback", token: r.token("owner")}); w.Code != 405 || w.Header().Get("Allow") != "POST" {
		t.Errorf("GET: %d %v", w.Code, w.Header())
	}
	if r.keeper.count() != 0 || len(r.audit()) != 0 {
		t.Errorf("a refused request reached the keeper (%d) or the audit (%d)", r.keeper.count(), len(r.audit()))
	}
}

func TestPoolRollbackNeedsAReasonAndAValidRequestBeforeAnythingIsSent(t *testing.T) {
	r := newRollbackFixture(t, false)
	long := strings.Repeat("x", 513)
	almost := strings.Repeat("y", 500) // 加上开头和操作者超过历史备注的 512 字节
	cases := map[string]struct {
		body string
		want int
	}{
		"no reason":              {`{"pool":"wan","to":4,"expect_current":8}`, 400},
		"empty reason":           {`{"pool":"wan","to":4,"expect_current":8,"reason":""}`, 400},
		"blank reason":           {`{"pool":"wan","to":4,"expect_current":8,"reason":"   "}`, 400},
		"reason with a newline":  {`{"pool":"wan","to":4,"expect_current":8,"reason":"a\nb"}`, 400},
		"reason too long":        {`{"pool":"wan","to":4,"expect_current":8,"reason":"` + long + `"}`, 400},
		"too long for the note":  {`{"pool":"wan","to":4,"expect_current":8,"reason":"` + almost + `"}`, 400},
		"no to":                  {`{"pool":"wan","expect_current":8,"reason":"r"}`, 400},
		"to is zero":             {`{"pool":"wan","to":0,"expect_current":8,"reason":"r"}`, 400},
		"to is a string":         {`{"pool":"wan","to":"4","expect_current":8,"reason":"r"}`, 400},
		"no expect_current":      {`{"pool":"wan","to":4,"reason":"r"}`, 400},
		"expect_current is zero": {`{"pool":"wan","to":4,"expect_current":0,"reason":"r"}`, 400},
		"no pool":                {`{"to":4,"expect_current":8,"reason":"r"}`, 400},
		"an unknown field":       {`{"pool":"wan","to":4,"expect_current":8,"reason":"r","with_restart":true}`, 400},
		"a by of its own":        {`{"pool":"wan","to":4,"expect_current":8,"reason":"r","by":"someone-else"}`, 400},
		"not json":               {`nope`, 400},
		"two objects":            {rollbackGood + rollbackGood, 400},
		"unknown pool":           {`{"pool":"nope","to":4,"expect_current":8,"reason":"r"}`, 404},
		"a Fabric pool":          {`{"pool":"fab","to":4,"expect_current":8,"reason":"r"}`, 422},
		"a pool with no port":    {`{"pool":"sf","to":4,"expect_current":8,"reason":"r"}`, 422},
	}
	for name, c := range cases {
		code, body, raw := r.post(r.token("owner"), str(origin), c.body)
		if code != c.want {
			t.Errorf("%s: %d %s, want %d", name, code, raw, c.want)
		}
		if name == "a Fabric pool" && body["error"] != "fabric_published" {
			t.Errorf("%s: %s", name, raw)
		}
		if name == "a pool with no port" && body["error"] != "not_configured" {
			t.Errorf("%s: %s", name, raw)
		}
	}
	if r.keeper.count() != 0 {
		t.Errorf("%d of these reached the keeper", r.keeper.count())
	}
	if len(r.audit()) != 0 {
		t.Errorf("a request that never left the console left %d audit rows", len(r.audit()))
	}
}

func TestPoolRollbackPassesTheThreeKindsOfAnswerOnApartAndRecordsEach(t *testing.T) {
	type kase struct {
		name      string
		reply     ports.Reply
		err       error
		status    int
		errorCode string // 页面看到的 error
		result    string // 审计里的 result
		ref       string
	}
	for _, c := range []kase{
		{name: "done", reply: ports.Reply{Status: 200, Body: []byte(`{"result":"done","release":12}`)}, status: 200, result: "ok", ref: "12"},
		{name: "stale confirmation", reply: ports.Reply{Status: 409, Body: []byte(`{"result":"rejected","error":"current_changed","current":11,"pool_touched":false}`)}, status: 409, errorCode: "current_changed", result: "refused", ref: "current_changed"},
		{name: "never active", reply: ports.Reply{Status: 422, Body: []byte(`{"result":"rejected","error":"never_active","pool_touched":false}`)}, status: 422, errorCode: "never_active", result: "refused", ref: "never_active"},
		{name: "would lose records", reply: ports.Reply{Status: 422, Body: []byte(`{"result":"rejected","error":"would_lose_records","pool_touched":false}`)}, status: 422, errorCode: "would_lose_records", result: "refused", ref: "would_lose_records"},
		{name: "no such release", reply: ports.Reply{Status: 404, Body: []byte(`{"result":"rejected","error":"release_not_found","pool_touched":false}`)}, status: 404, errorCode: "release_not_found", result: "refused", ref: "release_not_found"},
		{name: "busy", reply: ports.Reply{Status: 409, Body: []byte(`{"result":"rejected","error":"busy","pool_touched":false}`)}, status: 409, errorCode: "busy", result: "refused", ref: "busy"},
		{name: "keeper switch off", reply: ports.Reply{Status: 404, Body: []byte(`{"result":"rejected","error":"rollback_disabled","pool_touched":false}`)}, status: 404, errorCode: "rollback_disabled", result: "refused", ref: "rollback_disabled"},
		{name: "put back", reply: ports.Reply{Status: 422, Body: []byte(`{"result":"rejected","error":"not_effective","pool_touched":true,"release":12}`)}, status: 422, errorCode: "not_effective", result: "refused", ref: "not_effective"},
		{name: "unknown", reply: ports.Reply{Status: 500, Body: []byte(`{"result":"unknown","outcome":"UNKNOWN","release":12,"history":{"release":12,"state":"APPLYING"}}`)}, status: 502, errorCode: "downstream_error", result: "failed", ref: "unknown"},
		{name: "unknown by an error", reply: ports.Reply{Status: 500, Body: []byte(`{"result":"unknown","outcome":"error","release":12}`)}, status: 502, errorCode: "downstream_error", result: "failed", ref: "unknown"},
		{name: "no answer", err: errors.New("port is not reachable"), status: 502, errorCode: "downstream_unreachable", result: "failed", ref: "downstream_unreachable"},
		{name: "the keeper does not know the console", reply: ports.Reply{Status: 401, Body: []byte(`{"error":"unauthorized"}`)}, status: 502, errorCode: "downstream_error", result: "failed", ref: "downstream_error"},
		{name: "an answer that is not JSON", reply: ports.Reply{Status: 200, Body: []byte(`<html>`)}, status: 502, errorCode: "downstream_error", result: "failed", ref: "downstream_error"},
		{name: "done without a release", reply: ports.Reply{Status: 200, Body: []byte(`{"result":"done"}`)}, status: 502, errorCode: "downstream_error", result: "failed", ref: "downstream_error"},
		{name: "rejected with the wrong status", reply: ports.Reply{Status: 200, Body: []byte(`{"result":"rejected","error":"busy"}`)}, status: 502, errorCode: "downstream_error", result: "failed", ref: "downstream_error"},
		{name: "a server error without a result", reply: ports.Reply{Status: 503, Body: []byte(`{"error":"history_unavailable"}`)}, status: 502, errorCode: "downstream_error", result: "failed", ref: "downstream_error"},
		{name: "an answer the page must not take for success", reply: ports.Reply{Status: 200, Body: []byte(`{"result":"unknown","release":3}`)}, status: 502, errorCode: "downstream_error", result: "failed", ref: "unknown"},
	} {
		r := newRollbackFixture(t, false)
		r.keeper.reply = func() (ports.Reply, error) { return c.reply, c.err }
		code, body, raw := r.post(r.token("owner"), str(origin), rollbackGood)
		if code != c.status || (c.errorCode != "" && body["error"] != c.errorCode) {
			t.Errorf("%s: %d %s", c.name, code, raw)
		}
		if c.status == 502 && strings.Contains(raw, "127.0.0.1") {
			t.Errorf("%s: an address in the answer: %s", c.name, raw)
		}
		if c.name == "unknown" {
			down, _ := body["downstream"].(map[string]any)
			if down["result"] != "unknown" || down["release"] != float64(12) {
				t.Errorf("%s: the page needs the keeper's own words: %s", c.name, raw)
			}
		}
		rows := r.audit()
		if len(rows) != 1 || rows[0]["operation"] != "pool.rollback" || rows[0]["result"] != c.result || rows[0]["ref"] != c.ref || rows[0]["target"] != "4" ||
			rows[0]["pool"] != "wan" || rows[0]["reason"] != "checkout is broken" {
			t.Errorf("%s: audit %v", c.name, rows)
		}
	}
}

func TestPoolRollbackThatWentThroughButCouldNotBeRecordedSaysSo(t *testing.T) {
	r := newRollbackFixture(t, true)
	code, body, raw := r.post(r.token("owner"), str(origin), rollbackGood)
	if code != 500 || body["error"] != "change_in_effect_console_audit_not_written" {
		t.Fatalf("%d %s", code, raw)
	}
	down, _ := body["downstream"].(map[string]any)
	if down["release"] != float64(9) {
		t.Errorf("the operator must still be told the new release number: %s", raw)
	}
	// 没做成的，审计写不进去，不改变应答。
	r.keeper.reply = func() (ports.Reply, error) {
		return ports.Reply{Status: 409, Body: []byte(`{"result":"rejected","error":"current_changed","pool_touched":false}`)}, nil
	}
	if code, body, raw := r.post(r.token("owner"), str(origin), rollbackGood); code != 409 || body["error"] != "current_changed" {
		t.Errorf("%d %s", code, raw)
	}
}

func TestPoolRollbackRouteIsAbsentWhenNotAssembled(t *testing.T) {
	f := newFixture(t, nil)
	w := f.do(req{method: http.MethodPost, path: "/v1/pools/rollback", body: rollbackGood, token: f.token("owner"), origin: str(origin)})
	if w.Code != 404 {
		t.Errorf("%d %s", w.Code, w.Body.String())
	}
}
