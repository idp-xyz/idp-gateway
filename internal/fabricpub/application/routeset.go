package application

import (
	"context"
	"time"

	"go.idp.xyz/idp-gateway/internal/fabricpub/domain"
	"go.idp.xyz/idp-gateway/internal/fabricpub/ports"
)

// 入口池的整套发布和它的状态（docs/adr/ADR-0039.md）。记录、锁、代次、幂等、对账都与单条意图是同一套，
// 记录的 intent_id 是 route-set:<后端 key>。

const maxProblems = 100

const (
	SourceHandwritten = "HANDWRITTEN"
	SourceFabric      = "FABRIC"
	SourceNone        = "NONE"
)

func routeSetID(backendKey string) string { return "route-set:" + backendKey }

// RouteSetResult 是 202 的三项。
type RouteSetResult struct {
	BackendKey string
	ReleaseRef string
	State      domain.ReleaseState
}

// RouteSetServing 是池里这个后端现在真在放行的。
type RouteSetServing struct {
	Source     string
	ReleaseRef string
	TargetID   string
	RouteCount int
}

// RouteSetLatest 是这个后端最近收下的一次发布。
type RouteSetLatest struct {
	IdempotencyKey string
	ReleaseRef     string
	TargetID       string
	State          domain.ReleaseState
	DesiredDigest  string
	ObservedDigest string
	ReceivedAt     time.Time
}

// RouteSetView 是一个后端的状态。
type RouteSetView struct {
	BackendKey string
	Generation int
	Serving    RouteSetServing
	Latest     *RouteSetLatest
}

// Ingress 报告这个进程发布的是不是入口池。
func (s *Service) Ingress() bool { return s.ingress != nil }

// IngressTargetView 是入口目标的摘录和池现在的代次。
type IngressTargetView struct {
	Generation int
	Target     domain.IngressTarget
}

// IngressTarget 给出底稿的摘录；出站池 found 为 false。代次与 RouteSetStatus 的同一个来源。
func (s *Service) IngressTarget(ctx context.Context) (IngressTargetView, bool, error) {
	if s.ingress == nil {
		return IngressTargetView{}, false, nil
	}
	view := IngressTargetView{Target: s.ingress.Target()}
	err := s.withState(ctx, func(st *ports.State) error {
		view.Generation = st.Generation
		return errReadOnly
	})
	return view, true, err
}

// SubmitRouteSet 收下一个后端的整套路由。毛病一次找全；收下之后与单条意图一样往前走。
func (s *Service) SubmitRouteSet(ctx context.Context, backendKey string, rawBody []byte) (RouteSetResult, error) {
	if s.ingress == nil {
		return RouteSetResult{}, &CallError{Status: 503, Reason: "not_an_ingress_pool"}
	}
	set, err := domain.ParseRouteSet(backendKey, rawBody)
	if err != nil {
		return RouteSetResult{}, refused([]domain.Problem{{Reason: "schema"}})
	}
	state := domain.StateDraft
	if len(set.Routes) == 0 {
		state = domain.StateWithdrawRequested
	}
	got, err := s.accept(ctx, request{
		intentID: routeSetID(backendKey), key: set.IdempotencyKey, releaseRef: set.ReleaseRef, hash: set.Hash,
		generation: set.ExpectedGeneration, state: state,
		merge: func(st *ports.State, _ string, rec *ports.Record) ([]byte, error) {
			publication, problems := s.ingress.Plan(set, st.IngressTaken)
			if len(problems) > 0 {
				return nil, refused(problems)
			}
			served := s.ingress.Carry(st.IngressTaken)
			served[backendKey] = publication
			rec.TargetID, rec.Revoke, rec.NewTaken = set.TargetID, len(publication.Routes) == 0, served
			return s.ingress.Spec(served)
		},
	})
	if err != nil {
		// 编译器不收这一套：与别的毛病一个形状。
		if call, ok := err.(*CallError); ok && call.Status == 422 && call.Problems == nil {
			return RouteSetResult{}, refused([]domain.Problem{{Reason: call.Reason}})
		}
		return RouteSetResult{}, err
	}
	return RouteSetResult{BackendKey: backendKey, ReleaseRef: got.ReleaseRef, State: got.State}, nil
}

func refused(problems []domain.Problem) error {
	return &CallError{Status: 422, Reason: problems[0].Reason, ProblemCount: len(problems),
		Problems: problems[:min(len(problems), maxProblems)]}
}

// RouteSetStatus 给出一个划给 Fabric 的后端的状态；别的后端、出站池，found 为 false。
func (s *Service) RouteSetStatus(ctx context.Context, backendKey string) (RouteSetView, bool, error) {
	if s.ingress == nil || !s.ingress.IsOpened(backendKey) {
		return RouteSetView{}, false, nil
	}
	view := RouteSetView{BackendKey: backendKey}
	err := s.withState(ctx, func(st *ports.State) error {
		view.Generation = st.Generation
		view.Serving = RouteSetServing{Source: SourceHandwritten, RouteCount: len(s.ingress.Routes(backendKey, st.IngressTaken))}
		if current, ok := st.IngressTaken[backendKey]; ok {
			view.Serving.Source, view.Serving.ReleaseRef, view.Serving.TargetID = SourceFabric, current.ReleaseRef, current.TargetID
			if len(current.Routes) == 0 {
				view.Serving.Source = SourceNone
			}
		}
		var newest *ports.Record
		for i := range st.Records {
			if st.Records[i].IntentID == routeSetID(backendKey) && (newest == nil || st.Records[i].CreatedUnixNano >= newest.CreatedUnixNano) {
				newest = &st.Records[i]
			}
		}
		if newest != nil {
			view.Latest = &RouteSetLatest{
				IdempotencyKey: newest.IdempotencyKey, ReleaseRef: newest.ReleaseRef, TargetID: newest.TargetID, State: newest.State,
				DesiredDigest: newest.DesiredDigest, ObservedDigest: newest.ObservedDigest, ReceivedAt: time.Unix(0, newest.CreatedUnixNano).UTC(),
			}
		}
		return errReadOnly
	})
	return view, true, err
}
