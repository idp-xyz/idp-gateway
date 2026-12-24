package application

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/fabricpub/domain"
	"go.idp.xyz/idp-gateway/internal/fabricpub/ports"
)

const setTarget = "fabric-target-ingress"

func toJSON(t *testing.T, doc any) []byte {
	t.Helper()
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// ingressConfig：示例规格，shipment 划给了 Fabric，它在规格里有两条手写路由。
func ingressConfig(t *testing.T, h *harness) Config {
	t.Helper()
	raw, err := os.ReadFile("../../../contracts/gateway/ingress-compile-spec.example.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	doc["backends"].([]any)[0].(map[string]any)["fabric"] = map[string]any{"path_prefixes": []any{"/v1"}}
	base, err := domain.ParseIngressBase(toJSON(t, doc))
	if err != nil {
		t.Fatal(err)
	}
	return Config{Ingress: &base, Store: h.store, Compiler: h.compiler, Policies: emptyPolicies{}, Publisher: h.pub,
		PoolWait: time.Second, Backoff: 5 * time.Millisecond}
}

func ingressService(t *testing.T, h *harness) {
	t.Helper()
	svc, err := New(ingressConfig(t, h))
	if err != nil {
		t.Fatal(err)
	}
	h.svc = svc
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); svc.Close() })
	svc.Start(ctx)
}

func newIngressHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{t: t, store: &memStore{}, compiler: &fakeCompiler{}, policy: &memPolicy{},
		pub: &fakePub{digest: "digest-1", outcome: ports.PublishOutcome{Outcome: ports.OutcomeActive, ObservedDigest: "digest-1"}}}
	ingressService(t, h)
	return h
}

type emptyPolicies struct{}

func (emptyPolicies) Apply(context.Context, []byte, string) ([]byte, error) { return nil, nil }
func (emptyPolicies) Restore(context.Context, []byte) error                 { return nil }

// setOf 是第 n 次发布的一套；paths 空就是空的一套。认下手写路由里会被关掉的那些。
func setOf(t *testing.T, n, generation int, paths ...string) []byte {
	t.Helper()
	routes := []any{}
	for _, path := range paths {
		routes = append(routes, map[string]any{"path": path, "methods": []any{"GET"}})
	}
	return toJSON(t, map[string]any{"idempotency_key": "fabric-op:set-000000:" + strconv.Itoa(n), "release_ref": "fabric-release:" + strconv.Itoa(n),
		"target_id": setTarget, "route_set": map[string]any{"gateway_pool": "ingress-test", "environment": "TEST",
			"public_hostname": "api.cargopai.example", "backend_service_ref": "service:cargopai/shipment-api",
			"api_asset_ref": "apiasset:cargopai/shipment/v1", "approval_ref": "APPROVAL-0001", "expected_generation": generation,
			"acknowledged_closures": []any{"GET /v1/shipments", "HEAD /v1/shipments", "GET /v1/shipments/{x}", "HEAD /v1/shipments/{x}"},
			"routes":                routes}})
}

func (h *harness) submitSet(t *testing.T, body []byte) RouteSetResult {
	t.Helper()
	got, err := h.svc.SubmitRouteSet(context.Background(), "shipment", body)
	if err != nil {
		t.Fatal(err, problemsOf(err))
	}
	return got
}

func (h *harness) view(t *testing.T) RouteSetView {
	t.Helper()
	view, found, err := h.svc.RouteSetStatus(context.Background(), "shipment")
	if err != nil || !found {
		t.Fatal(found, err)
	}
	return view
}

func (h *harness) waitSet(t *testing.T, want domain.ReleaseState) RouteSetView {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		view := h.view(t)
		if view.Latest != nil && view.Latest.State == want {
			return view
		}
		if time.Now().After(deadline) {
			t.Fatalf("没有到 %s：%+v %+v", want, view.Latest, h.store.records())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func problemsOf(err error) []domain.Problem {
	if call, ok := err.(*CallError); ok {
		return call.Problems
	}
	return nil
}

func (h *harness) outcome(o ports.PublishOutcome) {
	h.pub.mu.Lock()
	h.pub.outcome = o
	h.pub.mu.Unlock()
}

func TestIngressTargetFollowsTheGenerationOnly(t *testing.T) {
	h := newIngressHarness(t)
	read := func() IngressTargetView {
		view, found, err := h.svc.IngressTarget(context.Background())
		if err != nil || !found {
			t.Fatal(found, err)
		}
		return view
	}
	before := read()
	h.submitSet(t, setOf(t, 1, 0, "/v1/labels"))
	status := h.waitSet(t, domain.StateActive)
	after := read()
	if before.Generation != 0 || after.Generation != 1 || status.Generation != after.Generation {
		t.Fatal(before.Generation, status.Generation, after.Generation)
	}
	// 发布换的是在放行的路由，摘录说的是底稿。
	if !reflect.DeepEqual(before.Target, after.Target) || len(after.Target.Backends) != 1 || len(after.Target.Backends[0].HandwrittenRoutes) != 2 {
		t.Fatalf("%+v %+v", before.Target, after.Target)
	}
}

func TestRouteSetPublishEmptyAndAgain(t *testing.T) {
	h := newIngressHarness(t)
	view := h.view(t)
	if view.Latest != nil || view.Generation != 0 || view.Serving != (RouteSetServing{Source: SourceHandwritten, RouteCount: 2}) {
		t.Fatalf("%+v", view)
	}
	first := h.submitSet(t, setOf(t, 1, 0, "/v1/labels", "/v1/shipments/{id}"))
	if first.State != domain.StateDraft || first.BackendKey != "shipment" || first.ReleaseRef != "fabric-release:1" {
		t.Fatalf("%+v", first)
	}
	view = h.waitSet(t, domain.StateActive)
	if view.Generation != 1 || view.Serving != (RouteSetServing{SourceFabric, "fabric-release:1", setTarget, 2}) ||
		view.Latest.TargetID != setTarget || view.Latest.IdempotencyKey != "fabric-op:set-000000:1" ||
		view.Latest.DesiredDigest == "" || view.Latest.DesiredDigest != view.Latest.ObservedDigest || view.Latest.ReceivedAt.IsZero() {
		t.Fatalf("%+v %+v", view, view.Latest)
	}
	st, _ := h.store.Load(context.Background())
	if len(st.IngressTaken) != 1 || len(st.IngressTaken["shipment"].Routes) != 2 || len(st.Active) != 0 {
		t.Fatalf("%+v", st.IngressTaken)
	}
	if rec := st.Records[0]; rec.IntentID != "route-set:shipment" || len(rec.GatewayYAML) != 0 || rec.NewTaken != nil {
		t.Fatalf("有了结局的记录应当只留摘要：%+v", rec)
	}
	status, _ := h.svc.OpsStatus(context.Background())
	if status.Last.IntentID != "route-set:shipment" || status.Pool != "ingress-test" || len(status.Active) != 2 || status.Active[0].LogicalPath != "/shipment/v1/labels" {
		t.Fatalf("%+v", status)
	}
	// 重放给回第一次的 202，不再做一遍；同一把键换了正文是 409。
	if again := h.submitSet(t, setOf(t, 1, 0, "/v1/labels", "/v1/shipments/{id}")); again != first || h.store.generation() != 1 || len(h.store.records()) != 1 {
		t.Fatalf("重放 %+v", again)
	}
	for name, c := range map[string]struct {
		body   []byte
		reason string
	}{
		"同键异体": {setOf(t, 1, 1, "/v1/labels"), "idempotency_key_reused"},
		"代次过期": {setOf(t, 9, 0, "/v1/labels"), "generation_conflict"},
	} {
		if _, err := h.svc.SubmitRouteSet(context.Background(), "shipment", c.body); statusOf(err) != 409 || reasonOf(err) != c.reason {
			t.Errorf("%s：%v", name, err)
		}
	}
	// 空的一套：撤下的那几个词，NONE；配置没变化的发布也照收（release_ref 变了）。
	empty := h.submitSet(t, setOf(t, 2, 1))
	if empty.State != domain.StateWithdrawRequested {
		t.Fatalf("%+v", empty)
	}
	view = h.waitSet(t, domain.StateRevoked)
	if view.Generation != 2 || view.Serving != (RouteSetServing{SourceNone, "fabric-release:2", setTarget, 0}) {
		t.Fatalf("%+v", view)
	}
	if h.store.records()[0].State != domain.StateSuperseded {
		t.Fatal("上一套应当记成被取代")
	}
	h.submitSet(t, setOf(t, 3, 2, "/v1/labels"))
	if view = h.waitSet(t, domain.StateActive); view.Serving.RouteCount != 1 || h.store.records()[1].State != domain.StateRevoked {
		t.Fatalf("%+v", view)
	}
}

func TestFailedRouteSetLeavesServingAsItWas(t *testing.T) {
	h := newIngressHarness(t)
	h.submitSet(t, setOf(t, 1, 0, "/v1/a"))
	before := h.waitSet(t, domain.StateActive)
	for n, c := range map[int]struct {
		outcome ports.PublishOutcome
		state   domain.ReleaseState
	}{
		2: {ports.PublishOutcome{Outcome: ports.OutcomeRefused}, domain.StateRejected},
		3: {ports.PublishOutcome{Outcome: ports.OutcomeRestored, Replaced: true}, domain.StateFailed},
		4: {ports.PublishOutcome{Outcome: ports.OutcomeUnknown, Replaced: true, ObservedDigest: "other"}, domain.StateUnknown},
	} {
		h.outcome(c.outcome)
		h.submitSet(t, setOf(t, n, 1, "/v1/a", "/v1/b"))
		view := h.waitSet(t, c.state)
		if view.Generation != 1 || view.Serving != before.Serving {
			t.Fatalf("%d：%+v", n, view)
		}
	}
	// 第一次发布就失败：仍是手写的。
	h = newIngressHarness(t)
	h.outcome(ports.PublishOutcome{Outcome: ports.OutcomeRefused})
	h.submitSet(t, setOf(t, 1, 0))
	if view := h.waitSet(t, domain.StateRejected); view.Serving.Source != SourceHandwritten || view.Serving.RouteCount != 2 {
		t.Fatalf("%+v", view)
	}
}

func TestRouteSetRefusals(t *testing.T) {
	h := newIngressHarness(t)
	ctx := context.Background()
	submit := func(key string, body []byte) error {
		_, err := h.svc.SubmitRouteSet(ctx, key, body)
		return err
	}
	if err := submit("shipment", []byte("{")); statusOf(err) != 422 || reasonOf(err) != "schema" || len(problemsOf(err)) != 1 {
		t.Fatal(err)
	}
	if err := submit("orders", setOf(t, 1, 0, "/v1/a")); reasonOf(err) != "backend_not_opened_to_fabric" {
		t.Fatal(err)
	}
	many := []string{}
	for i := range 150 {
		many = append(many, "/x"+strconv.Itoa(i))
	}
	err := submit("shipment", setOf(t, 1, 0, many...))
	call, _ := err.(*CallError)
	if call == nil || call.ProblemCount != 150 || len(call.Problems) != maxProblems || call.Reason != "path_not_opened" {
		t.Fatalf("%+v", err)
	}
	h.compiler.err = fmtRefused()
	err = submit("shipment", setOf(t, 1, 0, "/v1/a"))
	if statusOf(err) != 422 || reasonOf(err) != "compile_refused" || len(problemsOf(err)) != 1 {
		t.Fatal(err)
	}
	if len(h.store.records()) != 0 || h.store.generation() != 0 {
		t.Fatal("被拒的发布落下了记录")
	}
	h.compiler.err = nil
	h.submitSet(t, setOf(t, 1, 0, "/v1/a")) // 同一把键没有被占
	h.waitSet(t, domain.StateActive)
	other := []byte(strings.Replace(string(setOf(t, 2, 1, "/v1/a")), setTarget, "fabric-target-other", 1))
	if err := submit("shipment", other); reasonOf(err) != "backend_held_by_another_target" {
		t.Fatal(err)
	}
	// 单条意图在入口池上一律这一句。
	if _, err := h.svc.Submit(ctx, []byte(`{}`)); statusOf(err) != 422 || reasonOf(err) != "use_route_sets" {
		t.Fatal(err)
	}
	for _, key := range []string{"orders", "billing"} {
		if _, found, err := h.svc.RouteSetStatus(ctx, key); found || err != nil {
			t.Fatal(key, found, err)
		}
	}
	if _, found, _ := h.svc.Status(ctx, "route-set:shipment"); found {
		t.Fatal("整套的记录不该从单条意图的状态口读到")
	}
}

func TestRouteSetPublishInProgress(t *testing.T) {
	h := &harness{t: t, store: &memStore{}, compiler: &fakeCompiler{}, policy: &memPolicy{},
		pub: &fakePub{digest: "digest-1", hold: make(chan struct{}), outcome: ports.PublishOutcome{Outcome: ports.OutcomeActive, ObservedDigest: "digest-1"}}}
	ingressService(t, h)
	h.submitSet(t, setOf(t, 1, 0, "/v1/a"))
	if _, err := h.svc.SubmitRouteSet(context.Background(), "shipment", setOf(t, 2, 0, "/v1/b")); reasonOf(err) != "publish_in_progress" {
		t.Fatal(err)
	}
	close(h.pub.hold)
	h.waitSet(t, domain.StateActive)
}

// 在每一个状态上停机重启：都走到底，空的一套走撤下的词。
func TestRouteSetRestartInEveryState(t *testing.T) {
	for _, paths := range [][]string{{"/v1/a"}, nil} {
		done := domain.StateActive
		if paths == nil {
			done = domain.StateRevoked
		}
		states := []domain.ReleaseState{domain.StateDraft, domain.StateValidated, domain.StateApproved, domain.StateStaged, domain.StateApplying, domain.StateObserving}
		if paths == nil {
			states = []domain.ReleaseState{domain.StateWithdrawRequested, domain.StateRevoking}
		}
		for _, state := range append(states, domain.StateUnknown, domain.StatePartial) {
			// 先收下一套但停在离线加载上，停掉进程，把记录改到要试的状态，再起一个。
			h := &harness{t: t, store: &memStore{}, compiler: &fakeCompiler{}, policy: &memPolicy{},
				pub: &fakePub{digest: "digest-1", hold: make(chan struct{}), outcome: ports.PublishOutcome{Outcome: ports.OutcomeActive, ObservedDigest: "digest-1"},
					recon: ports.ReconcileOutcome{Outcome: ports.OutcomeInSync, ObservedDigest: "digest-1"}}}
			ingressService(t, h)
			h.submitSet(t, setOf(t, 1, 0, paths...))
			// 停之前先记下状态：内存里的状态目录不理会已经取消的 ctx，停机时那个后台任务还写得进 REJECTED。
			unlock, _ := h.store.Hold(context.Background())
			saved, _ := h.store.Load(context.Background())
			unlock()
			h.svc.Close()
			h.store.mu.Lock()
			h.store.state = saved
			rec := &h.store.state.Records[0]
			rec.State = state
			if state != domain.StateDraft && state != domain.StateValidated && state != domain.StateApproved && state != domain.StateWithdrawRequested {
				rec.DesiredDigest = "digest-1"
			}
			h.store.mu.Unlock()
			h.pub.hold = nil
			ingressService(t, h)
			view := h.waitSet(t, done)
			if view.Generation != 1 || view.Serving.ReleaseRef != "fabric-release:1" || view.Serving.RouteCount != len(paths) {
				t.Fatalf("%s %v：%+v", state, paths, view)
			}
		}
	}
}

func TestEgressPoolsHaveNoRouteSets(t *testing.T) {
	h := newHarness(t)
	if h.svc.Ingress() {
		t.Fatal("出站池不是入口")
	}
	if _, found, _ := h.svc.RouteSetStatus(context.Background(), "shipment"); found {
		t.Fatal("出站池没有整套状态")
	}
	// 出站池的状态文件里没有入口那几项。
	got := h.submit(t, h.example)
	h.wait(t, got.IntentID, domain.StateActive)
	st, _ := h.store.Load(context.Background())
	for _, key := range []string{"ingress_taken", "target_id", "revoke", "new_taken"} {
		if strings.Contains(string(toJSON(t, st)), `"`+key+`"`) {
			t.Fatalf("出站池的状态文件多了 %s", key)
		}
	}
}
