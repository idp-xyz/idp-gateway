package application

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
	"go.idp.xyz/idp-gateway/internal/opsconsole/ports"
)

// 在页面上建客户账号（docs/adr/ADR-0044.md 决定 3，缺省没有）。控制台没有 Gatekeeper 的管理密钥：它只把「给谁、叫什么、能调哪几个应用」
// 递给本机的代建程序，那边自己再核对一遍准不准。这里管的是：谁能发（操作员）、理由、应用换成受众、审计。
// 客户端密钥只在应答里过一次手，不记日志、不进审计。

// maxCustomerName 与代建程序、名单文件的上限一致（字节）。
const maxCustomerName = 128

// Onboarding 是这一个用例。
type Onboarding struct {
	pools   map[string]domain.Pool
	detail  *PoolDetail
	helper  ports.Onboarder
	journal ports.Journal
	clock   ports.Clock
	log     *slog.Logger
}

// NewOnboarding 构造它。
func NewOnboarding(pools []domain.Pool, detail *PoolDetail, helper ports.Onboarder, journal ports.Journal, clock ports.Clock, log *slog.Logger) *Onboarding {
	o := &Onboarding{pools: map[string]domain.Pool{}, detail: detail, helper: helper, journal: journal, clock: clock, log: log}
	for _, p := range pools {
		o.pools[p.Name] = p
	}
	if o.log == nil {
		o.log = slog.New(slog.NewTextHandler(discard{}, nil))
	}
	return o
}

// Tenant 是一个客户公司（Gatekeeper 里的组织）。
type Tenant struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type helperAnswer struct {
	Result       string   `json:"result"`
	Error        string   `json:"error"`
	Detail       string   `json:"detail"`
	Tenants      []Tenant `json:"tenants"`
	NewTenants   bool     `json:"new_tenants"`
	TenantID     string   `json:"tenant_id"`
	TenantName   string   `json:"tenant_name"`
	ClientID     string   `json:"client_id"`
	ClientSecret string   `json:"client_secret"`
	Audiences    []string `json:"audiences"`
	Listed       *bool    `json:"listed"`
}

func (o *Onboarding) ask(ctx context.Context, request map[string]any) (helperAnswer, error) {
	request["v"] = 1
	raw, _ := json.Marshal(request)
	var out helperAnswer
	answer, err := o.helper.Ask(ctx, raw)
	if err != nil {
		return out, err
	}
	if json.Unmarshal(answer, &out) != nil || out.Result == "" {
		return helperAnswer{}, fmt.Errorf("the onboarding helper's answer is not understood")
	}
	return out, nil
}

// Choices 是能在哪些公司下建、能不能新建一个公司。
type Choices struct {
	Tenants    []Tenant `json:"tenants"`
	NewTenants bool     `json:"new_tenants"`
}

// Choices 问代建程序。只有操作员用得着。
func (o *Onboarding) Choices(ctx context.Context, p Principal) (Choices, error) {
	if !p.Role.CanWrite() {
		return Choices{}, ErrForbidden
	}
	got, err := o.ask(ctx, map[string]any{"op": "list"})
	if err != nil {
		return Choices{}, err
	}
	if got.Result != "ok" {
		return Choices{}, fmt.Errorf("the onboarding helper refused to list: %s", got.Error)
	}
	return Choices{Tenants: append([]Tenant{}, got.Tenants...), NewTenants: got.NewTenants}, nil
}

// NewClient 是页面发来的。Tenant 与 NewTenant 恰好给一个。
type NewClient struct {
	Pool, Tenant, NewTenant, Name, Reason string
	Apps                                  []string
}

// Create 建一个客户账号。错误只有 ErrForbidden、ErrBadRequest、ErrUnknownPool，都在递出去之前，什么也没发生，也不记审计。
// 递出去之后无论结果怎样都追加一行审计，操作名 client.create：target 是客户端编号（没建成时是要建的名字），ref 是公司的编号或原因码。
//
//	created  200  client_id、client_secret（只有这一次）、公司、受众
//	refused  422  原因码：什么也没建
//	failed   502  not_created（建了一半，已经清掉）或 maybe_created（不知道留下了什么）；没有应答是 downstream_unreachable
func (o *Onboarding) Create(ctx context.Context, p Principal, req NewClient) (RollbackReply, error) {
	if !p.Role.CanWrite() {
		return RollbackReply{}, ErrForbidden
	}
	if err := domain.ValidateReason(req.Reason); err != nil {
		return RollbackReply{}, fmt.Errorf("%w: %s", ErrBadRequest, err)
	}
	name := func(s string) bool {
		return s != "" && len(s) <= maxCustomerName && plain(s) && s == strings.TrimSpace(s)
	}
	if !name(req.Name) || (req.Tenant == "") == (req.NewTenant == "") || (req.NewTenant != "" && !name(req.NewTenant)) || len(req.Tenant) > maxCustomerName {
		return RollbackReply{}, fmt.Errorf("%w: a name and either tenant or new_tenant are required", ErrBadRequest)
	}
	pool, ok := o.pools[req.Pool]
	if !ok {
		return RollbackReply{}, fmt.Errorf("%w: %q", ErrUnknownPool, req.Pool)
	}
	if pool.Kind != domain.KindIngress {
		return RollbackReply{}, fmt.Errorf("%w: customers come in through an ingress pool", ErrBadRequest)
	}
	audiences, err := o.audiencesOf(ctx, pool, req.Apps)
	if err != nil {
		return RollbackReply{}, err
	}
	request := map[string]any{"op": "create", "name": req.Name, "audiences": audiences}
	if req.Tenant != "" {
		request["tenant"] = req.Tenant
	} else {
		request["new_tenant"] = req.NewTenant
	}
	// 浏览器断开不取消这一次：那边会做完，审计不能因此记成「不知道」。
	got, err := o.ask(context.WithoutCancel(ctx), request)
	reply, record := RollbackReply{}, domain.AuditRecord{
		Time: o.clock.Now().UTC().Format(time.RFC3339Nano), Sub: p.Sub, Role: string(p.Role), Operation: "client.create",
		Pool: pool.Name, Target: req.Name, Reason: req.Reason,
	}
	body := map[string]any{}
	switch {
	case err != nil:
		reply.Status, record.Result, record.Ref = http.StatusBadGateway, "failed", "downstream_unreachable"
		body["error"] = "downstream_unreachable"
	case got.Result == "created" && got.ClientID != "" && got.ClientSecret != "":
		reply.Status, record.Result, record.Ref, record.Target = http.StatusOK, "ok", got.TenantID, got.ClientID
		body = map[string]any{"client_id": got.ClientID, "client_secret": got.ClientSecret, "tenant_id": got.TenantID, "tenant_name": got.TenantName,
			"audiences": audiences, "listed": got.Listed == nil || *got.Listed}
	case got.Result == "refused":
		reply.Status, record.Result, record.Ref = http.StatusUnprocessableEntity, "refused", got.Error
		body["error"], body["detail"] = got.Error, got.Detail
	default:
		code := "maybe_created"
		if got.Error == "not_created" {
			code = got.Error
		}
		reply.Status, record.Result, record.Ref = http.StatusBadGateway, "failed", code
		body["error"], body["detail"] = code, got.Detail
	}
	if err := o.journal.Append(record); err != nil {
		o.log.Error("console audit line not written", "operation", "client.create", "pool", pool.Name, "error", err.Error())
		reply.AuditFailed = true
		// 密钥只有这一次：审计没写成也要交出去，页面照实说
		body["audit_written"] = false
	}
	reply.Body, _ = json.Marshal(body)
	return reply, nil
}

// audiencesOf 把应用换成它们认的受众：照在用的发布，不信页面。
func (o *Onboarding) audiencesOf(ctx context.Context, pool domain.Pool, apps []string) ([]string, error) {
	if len(apps) == 0 {
		return nil, fmt.Errorf("%w: at least one application is required", ErrBadRequest)
	}
	var releases struct {
		Current uint64 `json:"current"`
	}
	surfaced, err := o.detail.Releases(ctx, pool.Name, 1)
	if err != nil {
		return nil, err
	}
	if surfaced.Status != http.StatusOK || json.Unmarshal(surfaced.Body, &releases) != nil || releases.Current == 0 {
		return nil, fmt.Errorf("%w: the applications of this pool cannot be read", ErrBadRequest)
	}
	var routes struct {
		Apps []struct {
			App       string   `json:"app"`
			Audiences []string `json:"audiences"`
		} `json:"apps"`
	}
	if surfaced, err = o.detail.ReleaseRoutes(ctx, pool.Name, releases.Current); err != nil {
		return nil, err
	}
	if surfaced.Status != http.StatusOK || json.Unmarshal(surfaced.Body, &routes) != nil {
		return nil, fmt.Errorf("%w: the applications of this pool cannot be read", ErrBadRequest)
	}
	var out []string
	for _, app := range apps {
		found := false
		for _, a := range routes.Apps {
			if a.App != app {
				continue
			}
			found = true
			for _, audience := range a.Audiences {
				if !slices.Contains(out, audience) {
					out = append(out, audience)
				}
			}
		}
		if !found {
			return nil, fmt.Errorf("%w: %q is not an application of this pool", ErrBadRequest, app)
		}
	}
	return out, nil
}
