package application_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"go.idp.xyz/idp-gateway/internal/opsconsole/application"
	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
	"go.idp.xyz/idp-gateway/internal/opsconsole/ports"
)

type recordingJournal struct {
	journalStub
	appended []domain.AuditRecord
}

func (j *recordingJournal) Append(r domain.AuditRecord) error {
	j.appended = append(j.appended, r)
	return nil
}

type countingKeeper struct{ calls int }

func (c *countingKeeper) Post(context.Context, string, string, []byte) (ports.Reply, error) {
	c.calls++
	return ports.Reply{Status: 200, Body: []byte(`{"result":"done","release":5}`)}, nil
}

// 池回滚这一层自己的守卫（http 层在它前面还有一道）：不是操作员、没有理由、Fabric 的池、没配口的池，都在发给看守之前被拒，也不记审计。
func TestPoolRollbackRefusesBeforeSendingAnythingWhateverTheCallerIs(t *testing.T) {
	pools := []domain.Pool{
		{Name: "hand", Kind: domain.KindEgress, KeeperOps: &domain.OpsTarget{Address: "127.0.0.1:1", ServerName: "k"}},
		{Name: "fab", Kind: domain.KindEgress, KeeperOps: &domain.OpsTarget{Address: "127.0.0.1:2", ServerName: "k"}, FabricStatus: &domain.OpsTarget{Address: "127.0.0.1:3", ServerName: "f"}},
		{Name: "bare", Kind: domain.KindEgress},
	}
	operator := application.Principal{Sub: "op", Role: domain.RoleOperator}
	viewer := application.Principal{Sub: "view", Role: domain.RoleViewer}
	good := application.RollbackRequest{Pool: "hand", To: 1, ExpectCurrent: 2, Reason: "because"}
	with := func(change func(*application.RollbackRequest)) application.RollbackRequest {
		r := good
		change(&r)
		return r
	}
	cases := map[string]struct {
		who  application.Principal
		req  application.RollbackRequest
		want error
		code string
	}{
		"a viewer":                            {viewer, good, application.ErrForbidden, ""},
		"no role":                             {application.Principal{Sub: "x"}, good, application.ErrForbidden, ""},
		"no reason":                           {operator, with(func(r *application.RollbackRequest) { r.Reason = "" }), application.ErrBadRequest, ""},
		"a blank reason":                      {operator, with(func(r *application.RollbackRequest) { r.Reason = "  " }), application.ErrBadRequest, ""},
		"no target":                           {operator, with(func(r *application.RollbackRequest) { r.To = 0 }), application.ErrBadRequest, ""},
		"no expect_current":                   {operator, with(func(r *application.RollbackRequest) { r.ExpectCurrent = 0 }), application.ErrBadRequest, ""},
		"no pool":                             {operator, with(func(r *application.RollbackRequest) { r.Pool = "" }), application.ErrBadRequest, ""},
		"an unknown pool":                     {operator, with(func(r *application.RollbackRequest) { r.Pool = "nope" }), application.ErrUnknownPool, ""},
		"a sub with a newline":                {application.Principal{Sub: "a\nb", Role: domain.RoleOperator}, good, application.ErrBadRequest, ""},
		"a sub that is too long":              {application.Principal{Sub: strings.Repeat("s", 129), Role: domain.RoleOperator}, good, application.ErrBadRequest, ""},
		"a reason that does not fit the note": {operator, with(func(r *application.RollbackRequest) { r.Reason = strings.Repeat("x", 500) }), application.ErrBadRequest, ""},
		"a Fabric pool":                       {operator, with(func(r *application.RollbackRequest) { r.Pool = "fab" }), nil, "fabric_published"},
		"a pool with no port":                 {operator, with(func(r *application.RollbackRequest) { r.Pool = "bare" }), nil, "not_configured"},
	}
	for name, c := range cases {
		keeper, journal := &countingKeeper{}, &recordingJournal{}
		rollback := application.NewPoolRollback(pools, keeper, journal, &clock{now: t0}, nil)
		reply, err := rollback.Rollback(context.Background(), c.who, c.req)
		if c.want != nil && !errors.Is(err, c.want) || c.want == nil && err != nil {
			t.Errorf("%s: error %v, want %v", name, err, c.want)
		}
		if c.code != "" && (reply.Status != 422 || !strings.Contains(string(reply.Body), c.code)) {
			t.Errorf("%s: %d %s", name, reply.Status, reply.Body)
		}
		if keeper.calls != 0 || len(journal.appended) != 0 {
			t.Errorf("%s: reached the keeper %d times and wrote %d audit rows", name, keeper.calls, len(journal.appended))
		}
	}
	// 对照：同一个请求，操作员发，就发出去了，记一行
	keeper, journal := &countingKeeper{}, &recordingJournal{}
	reply, err := application.NewPoolRollback(pools, keeper, journal, &clock{now: t0}, nil).Rollback(context.Background(), operator, good)
	if err != nil || reply.Status != 200 || keeper.calls != 1 || len(journal.appended) != 1 {
		t.Fatalf("%v %d calls %d rows %d", err, reply.Status, keeper.calls, len(journal.appended))
	}
}

type answeringKeeper struct {
	sawCancelled bool
}

func (k *answeringKeeper) Post(ctx context.Context, _ string, _ string, _ []byte) (ports.Reply, error) {
	k.sawCancelled = ctx.Err() != nil
	if ctx.Err() != nil {
		return ports.Reply{}, ctx.Err()
	}
	return ports.Reply{Status: 200, Body: []byte(`{"result":"done","release":7}`)}, nil
}

// 操作员的浏览器在回滚中途断开：看守照样做完，审计行记的是做成了和新的发布编号，不是「连不上」。
func TestPoolRollbackFinishedIsAuditedAsDoneEvenWhenTheBrowserWentAway(t *testing.T) {
	pools := []domain.Pool{{Name: "hand", Kind: domain.KindEgress, KeeperOps: &domain.OpsTarget{Address: "127.0.0.1:1", ServerName: "k"}}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	keeper, journal := &answeringKeeper{}, &recordingJournal{}
	reply, err := application.NewPoolRollback(pools, keeper, journal, &clock{now: t0}, nil).Rollback(ctx,
		application.Principal{Sub: "op", Role: domain.RoleOperator}, application.RollbackRequest{Pool: "hand", To: 1, ExpectCurrent: 6, Reason: "because"})
	if err != nil || reply.Status != 200 || keeper.sawCancelled {
		t.Fatalf("%v %d cancelled=%v", err, reply.Status, keeper.sawCancelled)
	}
	if len(journal.appended) != 1 || journal.appended[0].Result != "ok" || journal.appended[0].Ref != "7" {
		t.Fatalf("%+v", journal.appended)
	}
}
