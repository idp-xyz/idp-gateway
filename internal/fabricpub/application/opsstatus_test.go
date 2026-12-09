package application

import (
	"context"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/fabricpub/domain"
)

func TestOpsStatusSaysSoWhenNothingWasEverReceived(t *testing.T) {
	h := newHarness(t)
	view, err := h.svc.OpsStatus(context.Background())
	if err != nil || view.Last != nil || len(view.Active) != 0 || view.TargetID == "" || view.Pool == "" {
		t.Fatalf("%+v %v", view, err)
	}
}

func TestOpsStatusShowsTheLastIntentAndTheTargetItRemembers(t *testing.T) {
	h := newHarness(t)
	before := time.Now().Add(-time.Second)
	first := h.submit(t, h.example)
	h.wait(t, first.IntentID, domain.StateActive)
	view, err := h.svc.OpsStatus(context.Background())
	if err != nil || view.Last == nil {
		t.Fatalf("%+v %v", view, err)
	}
	if view.Last.IntentID != first.IntentID || view.Last.ReleaseRef != first.ReleaseRef || view.Last.State != domain.StateActive || !view.Last.Terminal ||
		view.Last.DesiredDigest == "" || view.Last.DesiredDigest != view.Last.ObservedDigest || view.Last.ReceivedAt.Before(before) || view.Last.ReceivedAt.After(time.Now()) {
		t.Fatalf("last: %+v", view.Last)
	}
	if len(view.Active) != 1 || view.Active[0].IntentID != first.IntentID || view.Active[0].Method == "" || view.Active[0].LogicalPath == "" || view.Active[0].OperationID == "" {
		t.Fatalf("active: %+v", view.Active)
	}
	// 读它不改状态目录：代次没变，记录没多。
	if h.store.generation() != 1 || len(h.store.records()) != 1 {
		t.Fatalf("reading changed the state: generation %d, %d records", h.store.generation(), len(h.store.records()))
	}
}
