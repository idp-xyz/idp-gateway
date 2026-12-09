package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/fabricpub/application"
	"go.idp.xyz/idp-gateway/internal/fabricpub/domain"
	"go.idp.xyz/idp-gateway/internal/platform/workloadtls/tlstest"
)

const opsID = "spiffe://idp.xyz/ops-console"

type fakeOps struct {
	view  application.OpsStatusView
	err   error
	calls int
}

func (f *fakeOps) OpsStatus(context.Context) (application.OpsStatusView, error) {
	f.calls++
	return f.view, f.err
}

func opsRequest(method, path string, leaf *tlstest.Leaf) *http.Request {
	r := httptest.NewRequest(method, path, nil)
	if leaf != nil {
		r.TLS = tlstest.PeerState(*leaf)
	}
	return r
}

func TestOpsHandlerAnswersOnlyTheOperatorAndOnlyItsOnePath(t *testing.T) {
	ca := tlstest.NewCA(t, "ops ca")
	ops := ca.Issue("ops", []string{opsID})
	fabric := ca.Issue("fabric", []string{fabricID})
	api := &fakeOps{view: application.OpsStatusView{TargetID: "t", Pool: "egress-x", Active: []application.OpsActive{}}}
	h, err := NewOpsHandler(api, opsID)
	if err != nil {
		t.Fatal(err)
	}
	serve := func(r *http.Request) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	// 没收到过：照实说。
	w := serve(opsRequest(http.MethodGet, PathOpsStatus, &ops))
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != 200 || body["received"] != false || body["last_intent"] != nil ||
		body["target_id"] != "t" || len(body["active_intents"].([]any)) != 0 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	// 别的身份（包括 Fabric 自己的）：401，不碰状态。
	calls := api.calls
	for _, leaf := range []*tlstest.Leaf{&fabric, nil} {
		if w := serve(opsRequest(http.MethodGet, PathOpsStatus, leaf)); w.Code != http.StatusUnauthorized || strings.Contains(w.Body.String(), "egress-x") {
			t.Errorf("%v: %d %s", leaf != nil, w.Code, w.Body.String())
		}
	}
	if api.calls != calls {
		t.Error("an unauthorised caller reached the service")
	}
	// Fabric 的两个路径在这里是 404，哪怕身份对；写方法不收。
	for _, path := range []string{PathSubmit, "/v1/route-intents/x/status", "/", "/v1/ops/fabric-status/x"} {
		if w := serve(opsRequest(http.MethodGet, path, &ops)); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
	if w := serve(opsRequest(http.MethodPost, PathOpsStatus, &ops)); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d", w.Code)
	}
	// 有收到过的：字段齐全，时间是 RFC3339。
	api.view.Last = &application.OpsIntent{IntentID: "gwi-1", ReleaseRef: "rel-1", State: domain.StatePartial, ReceivedAt: time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC)}
	api.view.Active = []application.OpsActive{{IntentID: "gwi-1", OperationID: "whoami.get", Method: "GET", LogicalPath: "/p"}}
	w = serve(opsRequest(http.MethodGet, PathOpsStatus, &ops))
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	last := body["last_intent"].(map[string]any)
	if body["received"] != true || last["intent_id"] != "gwi-1" || last["state"] != "PARTIAL" || last["terminal"] != false || last["received_at"] != "2026-12-09T08:00:00Z" ||
		len(body["active_intents"].([]any)) != 1 {
		t.Fatalf("%s", w.Body.String())
	}
	// 读不到状态目录：503，不说原因。
	api.err = errors.New("/secret/state/dir: boom")
	if w := serve(opsRequest(http.MethodGet, PathOpsStatus, &ops)); w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "secret") {
		t.Errorf("%d %s", w.Code, w.Body.String())
	}
	if _, err := NewOpsHandler(nil, opsID); err == nil {
		t.Error("a handler without a service")
	}
	if _, err := NewOpsHandler(api, ""); err == nil {
		t.Error("a handler without an identity")
	}
}
