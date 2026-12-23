package application

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/fabricpub/domain"
	"go.idp.xyz/idp-gateway/internal/fabricpub/ports"
)

const ingressTargetID = "fabric-target-ingress"

func readJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func toJSON(t *testing.T, doc any) []byte {
	t.Helper()
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// newIngressHarness 是一个入口池：示例规格，shipment 这个后端划给了 Fabric，规格里它有一条手写的路由。
func newIngressHarness(t *testing.T) *harness {
	t.Helper()
	doc := readJSON(t, "../../../contracts/gateway/ingress-compile-spec.example.json")
	doc["backends"].([]any)[0].(map[string]any)["fabric"] = map[string]any{"path_prefixes": []any{"/v1"}}
	base, err := domain.ParseIngressBase(toJSON(t, doc))
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, store: &memStore{}, compiler: &fakeCompiler{}, policy: &memPolicy{},
		pub: &fakePub{digest: "digest-1", outcome: ports.PublishOutcome{Outcome: ports.OutcomeActive, ObservedDigest: "digest-1"}}}
	h.svc, err = New(Config{TargetID: ingressTargetID, Ingress: &base, Store: h.store, Compiler: h.compiler,
		Policies: emptyPolicies{}, Publisher: h.pub, PoolWait: time.Second, Backoff: 5 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); h.svc.Close() })
	h.svc.Start(ctx)
	return h
}

type emptyPolicies struct{}

func (emptyPolicies) Apply(context.Context, []byte, string) ([]byte, error) { return nil, nil }
func (emptyPolicies) Restore(context.Context, []byte) error                 { return nil }

func ingressBody(t *testing.T, id, path string, generation int, methods ...any) []byte {
	t.Helper()
	intent := readJSON(t, "../../../contracts/gateway/route-intent.ingress.example.json")
	intent["intent_id"], intent["logical_path"], intent["allowed_methods"], intent["expected_generation"] = id, path, methods, generation
	return toJSON(t, map[string]any{"idempotency_key": "pub-" + id + "-0001", "release_ref": "fabric-release-0001",
		"target_id": ingressTargetID, "intent": intent})
}

func withdrawalBody(t *testing.T, key string, generation int) []byte {
	t.Helper()
	return toJSON(t, map[string]any{"idempotency_key": key, "release_ref": "fabric-release-0002", "target_id": ingressTargetID,
		"approval_ref": "APPROVAL-0002", "expected_generation": generation})
}

func TestIngressPublishThenWithdraw(t *testing.T) {
	h := newIngressHarness(t)
	ctx := context.Background()
	status, err := h.svc.OpsStatus(ctx)
	if err != nil || len(status.Active) == 0 {
		t.Fatalf("还没有发布过，应当列出手写的路由：%+v %v", status, err)
	}
	handmade := len(status.Active)
	first := h.submit(t, ingressBody(t, "gwi-labels-create", "/v1/labels", 0, "POST"))
	if first.State != domain.StateDraft {
		t.Fatal(first.State)
	}
	h.wait(t, "gwi-labels-create", domain.StateActive)
	st, _ := h.store.Load(ctx)
	if len(st.IngressActive) != handmade+1 || len(st.IngressTaken) != 1 || st.IngressTaken[0] != "shipment" || len(st.Active) != 0 || st.Generation != 1 {
		t.Fatalf("有效集 %+v 接手过 %v", st.IngressActive, st.IngressTaken)
	}
	if rec := st.Records[0]; len(rec.GatewayYAML)+len(rec.NewIngress)+len(rec.NewTaken) != 0 || rec.DesiredDigest == "" {
		t.Fatalf("有了结局的入口记录应当只留摘要：%+v", rec)
	}
	status, _ = h.svc.OpsStatus(ctx)
	last := status.Active[len(status.Active)-1]
	if last.LogicalPath != "/shipment/v1/labels" || last.Method != "POST" || last.OperationID != "labels-create" {
		t.Fatalf("状态口的一行 %+v", last)
	}

	// 撤下：WITHDRAW_REQUESTED 起，REVOKED 止；代次照样加一；发布过的那条记成被取代。
	got, err := h.svc.Withdraw(ctx, "gwi-labels-create", withdrawalBody(t, "wd-labels-create-0001", 1))
	if err != nil || got.State != domain.StateWithdrawRequested {
		t.Fatalf("%+v %v", got, err)
	}
	h.wait(t, "gwi-labels-create", domain.StateRevoked)
	st, _ = h.store.Load(ctx)
	if len(st.IngressActive) != handmade || st.Generation != 2 || st.Records[0].State != domain.StateSuperseded {
		t.Fatalf("撤下之后 %+v 代次 %d", st.IngressActive, st.Generation)
	}
	// 重放给回同样的受理，不再做一遍。
	if again, err := h.svc.Withdraw(ctx, "gwi-labels-create", withdrawalBody(t, "wd-labels-create-0001", 1)); err != nil || again != got || h.store.generation() != 2 {
		t.Fatalf("重放 %+v %v", again, err)
	}
	for name, c := range map[string]struct {
		id, key    string
		generation int
		status     int
		reason     string
	}{
		"已经不在了":  {"gwi-labels-create", "wd-labels-create-0002", 2, 409, "intent_not_active"},
		"代次过期":   {"gwi-labels-create", "wd-labels-create-0003", 1, 409, "generation_conflict"},
		"键用在另一条": {"gwi-labels-other", "wd-labels-create-0001", 2, 409, "idempotency_key_reused"},
	} {
		_, err := h.svc.Withdraw(ctx, c.id, withdrawalBody(t, c.key, c.generation))
		if statusOf(err) != c.status || reasonOf(err) != c.reason {
			t.Errorf("%s：%d %s", name, statusOf(err), reasonOf(err))
		}
	}
	// 撤下之后可以再发布回来。
	back := mutate(t, ingressBody(t, "gwi-labels-create", "/v1/labels", 2, "POST"), func(doc map[string]any) { doc["idempotency_key"] = "pub-labels-create-0009" })
	h.submit(t, back)
	h.wait(t, "gwi-labels-create", domain.StateActive)
}

func TestIngressRefusals(t *testing.T) {
	h := newIngressHarness(t)
	ctx := context.Background()
	for name, c := range map[string]struct {
		body   []byte
		reason string
	}{
		"没有开放的路径": {ingressBody(t, "gwi-admin-list", "/admin", 0, "GET"), "path_not_opened"},
		"出站的意图":   {mutateTarget(t), "traffic_class"},
	} {
		_, err := h.svc.Submit(ctx, c.body)
		if statusOf(err) != 422 || reasonOf(err) != c.reason {
			t.Errorf("%s：%d %s", name, statusOf(err), reasonOf(err))
		}
	}
	// 池不收：REJECTED，有效集不动，撤下的那条也不算撤了。
	h.pub.mu.Lock()
	h.pub.outcome = ports.PublishOutcome{Outcome: ports.OutcomeRefused}
	h.pub.mu.Unlock()
	id := h.anyActive(t)
	if _, err := h.svc.Withdraw(ctx, id, withdrawalBody(t, "wd-refused-0000001", 0)); err != nil {
		t.Fatal(err)
	}
	h.wait(t, id, domain.StateRejected)
	if st, _ := h.store.Load(ctx); st.Generation != 0 || len(st.IngressTaken) != 0 || h.anyActive(t) != id {
		t.Fatalf("没有做成，却动了有效集：%+v", st)
	}
}

func (h *harness) anyActive(t *testing.T) string {
	t.Helper()
	status, err := h.svc.OpsStatus(context.Background())
	if err != nil || len(status.Active) == 0 {
		t.Fatalf("%+v %v", status, err)
	}
	return status.Active[0].IntentID
}

func mutateTarget(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile("../../../contracts/fabric/route-publication-intent.example.json")
	if err != nil {
		t.Fatal(err)
	}
	return mutate(t, raw, func(doc map[string]any) { doc["target_id"] = ingressTargetID })
}

func TestEgressPoolsTakeNoIngressIntentAndNoWithdrawal(t *testing.T) {
	h := newHarness(t)
	_, err := h.svc.Withdraw(context.Background(), "gwi-mockcarrier-tracking", withdrawalBody(t, "wd-egress-00000001", 0))
	if statusOf(err) != 422 || reasonOf(err) != "withdrawal_not_supported" {
		t.Fatalf("%d %s", statusOf(err), reasonOf(err))
	}
	body := strings.Replace(string(ingressBody(t, "gwi-labels-create", "/v1/labels", 0, "POST")), ingressTargetID, "fabric-target-test", 1)
	if _, err := h.svc.Submit(context.Background(), []byte(body)); statusOf(err) != 422 || reasonOf(err) != "traffic_class" {
		t.Fatalf("%d %s", statusOf(err), reasonOf(err))
	}
}
