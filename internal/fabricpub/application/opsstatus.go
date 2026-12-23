package application

import (
	"context"
	"strings"
	"time"

	"go.idp.xyz/idp-gateway/internal/fabricpub/domain"
	"go.idp.xyz/idp-gateway/internal/fabricpub/ports"
)

// 给运维控制台读的状态（docs/adr/ADR-0032.md 决策 10）：最近一次收到的发布意图、和现在记着的目标。
// 只读，与 Status 一样不改状态目录。「收到」指校验通过、落了记录的意图：被 422 拒在门外的不落记录，这里看不到。

// OpsIntent 是最近一次收到的发布意图。
type OpsIntent struct {
	IntentID   string
	ReleaseRef string
	State      domain.ReleaseState
	// Terminal 为真：已经有结局；为假：还在往前走，或者（UNKNOWN、PARTIAL）等对账。
	Terminal       bool
	ReceivedAt     time.Time
	DesiredDigest  string
	ObservedDigest string
}

// OpsActive 是现在记着的目标里的一条：已经并进有效集的意图。
type OpsActive struct {
	IntentID    string
	OperationID string
	Method      string
	LogicalPath string
}

// OpsStatusView 是运维控制台读到的整份。
type OpsStatusView struct {
	TargetID string
	Pool     string
	// Last 为 nil：这个进程的状态目录里没有收到过任何发布意图。
	Last *OpsIntent
	// Active 是现在记着的目标（有效集），按收到的先后。
	Active []OpsActive
}

// OpsStatus 返回运维控制台要的状态。
func (s *Service) OpsStatus(ctx context.Context) (OpsStatusView, error) {
	view := OpsStatusView{TargetID: s.targetID, Pool: s.base.Pool.Name, Active: []OpsActive{}}
	if s.ingress != nil {
		view.Pool = s.ingress.Name
	}
	err := s.withState(ctx, func(st *ports.State) error {
		var newest *ports.Record
		for i := range st.Records {
			if newest == nil || st.Records[i].CreatedUnixNano >= newest.CreatedUnixNano {
				newest = &st.Records[i]
			}
		}
		if newest != nil {
			view.Last = &OpsIntent{
				IntentID: newest.IntentID, ReleaseRef: newest.ReleaseRef, State: newest.State, Terminal: newest.State.Terminal(),
				ReceivedAt:    time.Unix(0, newest.CreatedUnixNano).UTC(),
				DesiredDigest: newest.DesiredDigest, ObservedDigest: newest.ObservedDigest,
			}
		}
		for _, item := range st.Active {
			view.Active = append(view.Active, OpsActive{IntentID: item.IntentID, OperationID: item.OperationID, Method: item.Method, LogicalPath: item.LogicalPath})
		}
		if s.ingress != nil {
			// 入口的路由没有 operation_id，这里放路由名；路径写成调用方看到的样子（/<后端 key> 加后端自己的路径），几个后端才分得开。
			for _, key := range s.ingress.Opened() {
				for _, item := range s.ingress.Routes(key, st.IngressTaken) {
					view.Active = append(view.Active, OpsActive{IntentID: item.IntentID, OperationID: item.RouteID,
						Method: strings.Join(item.AllowedMethods, " "), LogicalPath: "/" + item.Backend + item.LogicalPath})
				}
			}
		}
		return errReadOnly
	})
	return view, err
}
