package httpapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"go.idp.xyz/idp-gateway/internal/opsconsole/adapters/httpapi"
	"go.idp.xyz/idp-gateway/internal/opsconsole/application"
	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
	"go.idp.xyz/idp-gateway/internal/opsconsole/ports"
)

// fakeOpsReader 数调用，按路径答。
type fakeOpsReader struct {
	mu    sync.Mutex
	calls []string
	reply func(pool, path string) (ports.Reply, error)
}

func (f *fakeOpsReader) Get(_ context.Context, pool, path string) (ports.Reply, error) {
	f.mu.Lock()
	f.calls = append(f.calls, pool+" "+path)
	f.mu.Unlock()
	return f.reply(pool, path)
}

func (f *fakeOpsReader) count() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.calls) }

type detailFixture struct {
	*fixture
	keeper, fabric *fakeOpsReader
	handler        http.Handler
}

func newDetailFixture(t *testing.T) *detailFixture {
	t.Helper()
	f := newFixture(t, nil)
	d := &detailFixture{fixture: f,
		keeper: &fakeOpsReader{reply: func(pool, path string) (ports.Reply, error) {
			return ports.Reply{Status: 200, Body: []byte(`{"pool":"` + pool + `","path":"` + path + `"}`)}, nil
		}},
		fabric: &fakeOpsReader{reply: func(pool, path string) (ports.Reply, error) {
			return ports.Reply{Status: 200, Body: []byte(`{"target_id":"t","pool":"x","received":true,"last_intent":{"intent_id":"i","state":"ACTIVE","terminal":true,"received_at":"2026-12-09T08:00:00Z"},"active_intents":[]}`)}, nil
		}},
	}
	pools := []domain.Pool{
		{Name: "ingress", Kind: domain.KindIngress, Limiter: &domain.LimiterTarget{AdminURL: "https://x", ServerName: "l"},
			KeeperOps: &domain.OpsTarget{Address: "127.0.0.1:1", ServerName: "k"}},
		{Name: "wan", Kind: domain.KindEgress, KeeperOps: &domain.OpsTarget{Address: "127.0.0.1:2", ServerName: "k"},
			FabricStatus: &domain.OpsTarget{Address: "127.0.0.1:3", ServerName: "f"}},
		{Name: "sf", Kind: domain.KindEgress},
	}
	d.handler = httpapi.New(httpapi.Options{Service: f.service, PublicOrigin: origin, PoolDetail: application.NewPoolDetail(pools, d.keeper, d.fabric)})
	return d
}

func (d *detailFixture) get(token, target string) (int, map[string]any, string) {
	request := httptest.NewRequest(http.MethodGet, target, nil)
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	recorder := httptest.NewRecorder()
	d.handler.ServeHTTP(recorder, request)
	var body map[string]any
	_ = json.Unmarshal(recorder.Body.Bytes(), &body)
	return recorder.Code, body, recorder.Body.String()
}

func TestPoolDetailReadsAreForViewersAndNotForStrangers(t *testing.T) {
	d := newDetailFixture(t)
	for _, target := range []string{"/v1/pools/releases?pool=wan", "/v1/pools/release-routes?pool=wan&release=2", "/v1/pools/release-diff?pool=wan&release=2", "/v1/pools/fabric?pool=wan"} {
		for _, sub := range []string{"viewer", "owner"} {
			if code, _, body := d.get(d.token(sub), target); code != 200 {
				t.Errorf("%s as %s: %d %s", target, sub, code, body)
			}
		}
		calls := d.keeper.count() + d.fabric.count()
		for name, token := range map[string]string{"nobody": "", "garbage": "x.y.z", "stranger": d.token("stranger")} {
			code, _, body := d.get(token, target)
			if code != 401 && code != 403 || strings.Contains(body, "wan") && name != "stranger" {
				t.Errorf("%s as %s: %d %s", target, name, code, body)
			}
		}
		if d.keeper.count()+d.fabric.count() != calls {
			t.Errorf("%s: a caller who is not on the list reached a downstream", target)
		}
	}
	// 写不了：这几个路径只收 GET。
	request := httptest.NewRequest(http.MethodPost, "/v1/pools/releases?pool=wan", strings.NewReader("{}"))
	request.Header.Set("Authorization", "Bearer "+d.token("owner"))
	request.Header.Set("Origin", origin)
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	d.handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d", recorder.Code)
	}
}

func TestPoolDetailPassesTheKeepersAnswerThroughWithTheRightPaths(t *testing.T) {
	d := newDetailFixture(t)
	for target, want := range map[string]string{
		"/v1/pools/releases?pool=wan":                         "/v1/ops/releases",
		"/v1/pools/releases?pool=wan&limit=20":                "/v1/ops/releases?limit=20",
		"/v1/pools/release-routes?pool=wan&release=7":         "/v1/ops/releases/7/routes",
		"/v1/pools/release-diff?pool=wan&release=7":           "/v1/ops/releases/7/diff",
		"/v1/pools/release-diff?pool=wan&release=7&against=3": "/v1/ops/releases/7/diff?against=3",
		"/v1/pools/releases?pool=ingress":                     "/v1/ops/releases",
	} {
		code, body, raw := d.get(d.token("viewer"), target)
		if code != 200 || body["path"] != want {
			t.Errorf("%s: %d %s", target, code, raw)
		}
	}
	// 池清单里没有写看守的口：照实说没有配，不去连任何东西。
	before := d.keeper.count()
	code, body, raw := d.get(d.token("viewer"), "/v1/pools/releases?pool=sf")
	if code != 200 || body["configured"] != false || body["pool"] != "sf" || d.keeper.count() != before {
		t.Errorf("not configured: %d %s", code, raw)
	}
}

func TestPoolDetailRefusesBadQueriesAndUnknownPools(t *testing.T) {
	d := newDetailFixture(t)
	calls := d.keeper.count()
	for _, target := range []string{
		"/v1/pools/releases", "/v1/pools/releases?pool=wan&limit=0", "/v1/pools/releases?pool=wan&limit=201", "/v1/pools/releases?pool=wan&limit=x", "/v1/pools/releases?pool=wan&limit=07",
		"/v1/pools/release-routes?pool=wan", "/v1/pools/release-routes?pool=wan&release=0", "/v1/pools/release-routes?pool=wan&release=-1", "/v1/pools/release-routes?pool=wan&release=1/../2",
		"/v1/pools/release-diff?pool=wan", "/v1/pools/release-diff?pool=wan&release=3&against=3", "/v1/pools/release-diff?pool=wan&release=3&against=x",
	} {
		if code, _, body := d.get(d.token("viewer"), target); code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", target, code, body)
		}
	}
	for _, target := range []string{"/v1/pools/releases?pool=nope", "/v1/pools/fabric?pool=nope", "/v1/pools/release-routes?pool=nope&release=1"} {
		if code, _, body := d.get(d.token("viewer"), target); code != http.StatusNotFound {
			t.Errorf("%s: %d %s", target, code, body)
		}
	}
	if d.keeper.count() != calls {
		t.Error("a refused query reached the keeper")
	}
}

func TestPoolDetailSaysWhenTheKeeperCannotBeRead(t *testing.T) {
	d := newDetailFixture(t)
	d.keeper.reply = func(string, string) (ports.Reply, error) { return ports.Reply{}, errors.New("port is not reachable") }
	code, body, raw := d.get(d.token("viewer"), "/v1/pools/releases?pool=wan")
	if code != http.StatusBadGateway || body["error"] != "downstream_unreachable" || strings.Contains(raw, "127.0.0.1") {
		t.Errorf("unreachable: %d %s", code, raw)
	}
	d.keeper.reply = func(string, string) (ports.Reply, error) {
		return ports.Reply{Status: 503, Body: []byte(`{"error":"history_unavailable","detail":"the release history could not be read"}`)}, nil
	}
	code, body, raw = d.get(d.token("viewer"), "/v1/pools/releases?pool=wan")
	if code != http.StatusBadGateway || body["error"] != "downstream_error" || body["downstream_status"] != float64(503) {
		t.Errorf("history unavailable: %d %s", code, raw)
	}
	d.keeper.reply = func(string, string) (ports.Reply, error) {
		return ports.Reply{Status: 404, Body: []byte(`{"error":"release_not_found"}`)}, nil
	}
	if code, body, raw = d.get(d.token("viewer"), "/v1/pools/release-routes?pool=wan&release=9"); code != 404 || body["error"] != "release_not_found" {
		t.Errorf("no such release: %d %s", code, raw)
	}
	// 401 是看守不认控制台的证书身份：控制台与下游之间的毛病，不是操作员的请求有错。
	d.keeper.reply = func(string, string) (ports.Reply, error) {
		return ports.Reply{Status: 401, Body: []byte(`{"error":"unauthorized"}`)}, nil
	}
	if code, body, raw = d.get(d.token("viewer"), "/v1/pools/releases?pool=wan"); code != http.StatusBadGateway || body["downstream_status"] != float64(401) {
		t.Errorf("the keeper refused the console: %d %s", code, raw)
	}
}

// Fabric 状态：三种情形分得开，是否由 Fabric 发布看池清单里有没有 fabric_status。
func TestFabricStatusHasThreeDistinctAnswers(t *testing.T) {
	d := newDetailFixture(t)
	// 已连接
	code, body, raw := d.get(d.token("viewer"), "/v1/pools/fabric?pool=wan")
	last, _ := body["last_intent"].(map[string]any)
	if code != 200 || body["configured"] != true || body["connected"] != true || body["received"] != true || last["received_at"] != "2026-12-09T08:00:00Z" {
		t.Fatalf("connected: %d %s", code, raw)
	}
	// 已连接，还没有收到过意图
	d.fabric.reply = func(string, string) (ports.Reply, error) {
		return ports.Reply{Status: 200, Body: []byte(`{"target_id":"t","pool":"x","received":false,"last_intent":null,"active_intents":[]}`)}, nil
	}
	code, body, raw = d.get(d.token("viewer"), "/v1/pools/fabric?pool=wan")
	if code != 200 || body["connected"] != true || body["received"] != false || body["last_intent"] != nil {
		t.Errorf("connected but nothing received: %d %s", code, raw)
	}
	// 没有配：这个池由人用命令发布
	before := d.fabric.count()
	for _, pool := range []string{"sf", "ingress"} {
		code, body, raw = d.get(d.token("viewer"), "/v1/pools/fabric?pool="+pool)
		if code != 200 || body["configured"] != false || body["connected"] != nil || d.fabric.count() != before {
			t.Errorf("%s not configured: %d %s", pool, code, raw)
		}
	}
	// 读不到：连不上、被拒、不是那种正文
	for name, reply := range map[string]func(string, string) (ports.Reply, error){
		"unreachable": func(string, string) (ports.Reply, error) { return ports.Reply{}, errors.New("port is not reachable") },
		"refused": func(string, string) (ports.Reply, error) {
			return ports.Reply{Status: 401, Body: []byte(`{"error":"unauthorized"}`)}, nil
		},
		"not fabric": func(string, string) (ports.Reply, error) {
			return ports.Reply{Status: 200, Body: []byte(`{"hello":1}`)}, nil
		},
		"not json": func(string, string) (ports.Reply, error) {
			return ports.Reply{Status: 200, Body: []byte(`<html>`)}, nil
		},
	} {
		d.fabric.reply = reply
		code, body, raw = d.get(d.token("viewer"), "/v1/pools/fabric?pool=wan")
		if code != http.StatusBadGateway || body["connected"] != nil || body["configured"] != nil {
			t.Errorf("%s: %d %s", name, code, raw)
		}
	}
}

func TestPoolListRefusesHalfWrittenPorts(t *testing.T) {
	good := `[{"name":"w","kind":"egress","keeper_ops":{"address":"127.0.0.1:9","server_name":"k"},"fabric_status":{"address":"127.0.0.1:8","server_name":"f","ca":"/x"}},
	{"name":"i","kind":"ingress","limiter":{"admin_url":"https://x","server_name":"l"},"keeper_ops":{"address":"127.0.0.1:9","server_name":"k"}}]`
	pools, err := domain.ParsePools([]byte(good))
	if err != nil || pools[0].FabricStatus == nil || pools[0].KeeperOps == nil || pools[1].FabricStatus != nil {
		t.Fatalf("%v %+v", err, pools)
	}
	// 入口池也能接 gateway-fabric（ADR-0039）
	joined, err := domain.ParsePools([]byte(`[{"name":"i","kind":"ingress","limiter":{"admin_url":"https://x","server_name":"l"},"fabric_status":{"address":"127.0.0.1:9","server_name":"f"}}]`))
	if err != nil || joined[0].FabricStatus == nil {
		t.Errorf("an ingress pool with a Fabric status port: %v", err)
	}
	for name, bad := range map[string]string{
		"no host":       `[{"name":"w","kind":"egress","keeper_ops":{"address":":9","server_name":"k"}}]`,
		"no name":       `[{"name":"w","kind":"egress","fabric_status":{"address":"127.0.0.1:9"}}]`,
		"unknown field": `[{"name":"w","kind":"egress","keeper_ops":{"address":"127.0.0.1:9","server_name":"k","x":1}}]`,
	} {
		if _, err := domain.ParsePools([]byte(bad)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
