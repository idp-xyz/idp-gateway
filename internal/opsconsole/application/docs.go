package application

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
	"go.idp.xyz/idp-gateway/internal/opsconsole/ports"
)

// 客户文档页的自动更新（docs/adr/ADR-0044.md）：在用的发布或限额变了，就把「现在对外开放了什么」写进一个文件，
// 由另一个没有任何凭证的程序照它写网页。控制台自己不写网页，也不读应用的接口说明。

// DocsSourceVersion 是那份接口清单的格式号；读它的是 deploy/install/install/docs_site.py。
const DocsSourceVersion = 1

// docsStaleAfter：写网页的程序每两分钟看一次，这么久没有动静就是停了。docsFailingAfter：应用重启那一会儿读不到它的接口说明不算事。
const (
	docsStaleAfter   = 15 * time.Minute
	docsFailingAfter = 15 * time.Minute
)

// Docs 是一个入口池的客户文档页。
type Docs struct {
	pool    domain.Pool
	detail  *PoolDetail
	limiter ports.Limiter
	files   ports.DocsFiles

	release uint64
	routes  docsRoutes
	last    []byte
}

// NewDocs 构造它。只有入口池有客户文档。
func NewDocs(pools []domain.Pool, name string, detail *PoolDetail, limiter ports.Limiter, files ports.DocsFiles) (*Docs, error) {
	for _, p := range pools {
		if p.Name != name {
			continue
		}
		if p.Kind != domain.KindIngress {
			return nil, fmt.Errorf("docs: pool %q is not an ingress pool", name)
		}
		if p.KeeperOps == nil {
			return nil, fmt.Errorf("docs: pool %q has no keeper_ops, the interfaces in force cannot be read", name)
		}
		return &Docs{pool: p, detail: detail, limiter: limiter, files: files}, nil
	}
	return nil, fmt.Errorf("docs: pool %q is not in the pool list", name)
}

// docsRoutes 是看守给的一条发布的应用与路由。每一项原样带过去，只看是哪个应用的。
type docsRoutes struct {
	Apps   []json.RawMessage `json:"apps"`
	Routes []json.RawMessage `json:"routes"`
}

func (d *Docs) read(ctx context.Context, what string, surfaced Surfaced, err error, into any) error {
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	if surfaced.Status != http.StatusOK || json.Unmarshal(surfaced.Body, into) != nil {
		return fmt.Errorf("%s: not readable (status %d)", what, surfaced.Status)
	}
	return ctx.Err()
}

// Look 看一次，有变化才写。读不到哪一样就什么也不写：网上那一页照旧。
func (d *Docs) Look(ctx context.Context) error {
	var releases struct {
		Current *uint64 `json:"current"`
	}
	surfaced, err := d.detail.Releases(ctx, d.pool.Name, 1)
	if err := d.read(ctx, "releases", surfaced, err, &releases); err != nil {
		return err
	}
	if releases.Current == nil || *releases.Current == 0 {
		return nil // 还没有生效过的发布
	}
	if *releases.Current != d.release {
		var routes docsRoutes
		surfaced, err := d.detail.ReleaseRoutes(ctx, d.pool.Name, *releases.Current)
		if err := d.read(ctx, "routes", surfaced, err, &routes); err != nil {
			return err
		}
		if len(routes.Apps) == 0 {
			return errors.New("routes: the keeper does not say which applications there are")
		}
		if routes.Apps, err = d.public(routes.Apps); err != nil {
			return err
		}
		if routes.Routes, err = d.public(routes.Routes); err != nil {
			return err
		}
		d.release, d.routes = *releases.Current, routes
	}
	var table struct {
		Rules []json.RawMessage `json:"rules"`
	}
	reply, err := d.limiter.Call(ctx, d.pool.Name, http.MethodGet, "/v1/ops/limits", nil)
	if err := d.read(ctx, "limits", Surface(reply, err), nil, &table); err != nil {
		return err
	}
	rules, err := forEveryone(table.Rules)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(map[string]any{
		"v": DocsSourceVersion, "pool": d.pool.Name, "release": d.release,
		"apps": d.routes.Apps, "routes": d.routes.Routes, "rules": rules,
	})
	if err != nil {
		return err
	}
	if bytes.Equal(raw, d.last) {
		return nil
	}
	if err := d.files.WriteSource(raw); err != nil {
		return errors.New("the interface list was not written")
	}
	d.last = raw
	return nil
}

// public 留下给客户看的：只用来测试的后端不写进文档。
func (d *Docs) public(items []json.RawMessage) ([]json.RawMessage, error) {
	out := []json.RawMessage{}
	for _, raw := range items {
		var one struct {
			App string `json:"app"`
		}
		if json.Unmarshal(raw, &one) != nil {
			return nil, errors.New("routes: not the expected JSON")
		}
		if one.App != "" && !d.pool.IsTestBackend(one.App) {
			out = append(out, raw)
		}
	}
	return out, nil
}

// forEveryone 留下对谁都一样的限额：只管某个租户、某个调用方的不写进这份清单，那是别人的事。
func forEveryone(rules []json.RawMessage) ([]json.RawMessage, error) {
	out := []json.RawMessage{}
	for _, raw := range rules {
		var one struct {
			Match struct {
				Subject string `json:"subject"`
				Tenant  string `json:"tenant"`
			} `json:"match"`
		}
		if json.Unmarshal(raw, &one) != nil {
			return nil, errors.New("limits: not the expected JSON")
		}
		if one.Match.Subject == "" && one.Match.Tenant == "" {
			out = append(out, raw)
		}
	}
	return out, nil
}

// DocsView 是 GET /v1/docs 的应答。
type DocsView struct {
	Pool       string             `json:"pool"`
	Configured bool               `json:"configured"`
	Status     *domain.DocsStatus `json:"status"`
}

// DocsOf 给一个池的客户文档换到哪了。没有接上自动更新的池是 configured 为假，与别的可选口一样。
func (s *Service) DocsOf(pool string) (any, error) {
	p, ok := s.pools[pool]
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrUnknownPool, pool)
	}
	if s.Config.Docs == nil || s.Config.Docs.pool.Name != p.Name {
		return map[string]any{"pool": p.Name, "configured": false}, nil
	}
	view := DocsView{Pool: p.Name, Configured: true}
	status, ok, err := s.Config.Docs.files.Status()
	if err != nil {
		return nil, err
	}
	if ok {
		view.Status = &status
	}
	return view, nil
}

// docsItems：客户文档一直没换成，或者写它的程序停了。请求照常转发，所以只是「要留意」；pool 为空：池是好的，坏的是网页。
// 从来没有写过结果的不报：那是刚装上，页面上写着「还没写过」。
func (s *Service) docsItems(now time.Time) []AttentionItem {
	if s.Config.Docs == nil {
		return nil
	}
	item := AttentionItem{Kind: KindDocsStale, Severity: SeverityWatch, Facts: map[string]any{"pool": s.Config.Docs.pool.Name}}
	status, ok, err := s.Config.Docs.files.Status()
	switch {
	case err != nil:
		item.Facts["problem"] = "unreadable"
		return []AttentionItem{item}
	case !ok:
		return nil
	}
	if status.Release != 0 {
		item.Facts["release"] = status.Release
	}
	since := func(at string, after time.Duration) bool {
		t, err := time.Parse(time.RFC3339, at)
		item.Since = at
		return err == nil && now.Sub(t) > after
	}
	switch {
	case since(status.CheckedAt, docsStaleAfter):
		item.Facts["problem"] = "stopped"
	case status.State == "failed" && since(status.Since, docsFailingAfter):
		item.Facts["problem"], item.Facts["reason"] = "failed", status.Reason
		if status.App != "" {
			item.Facts["app"] = status.App
		}
	default:
		return nil
	}
	return []AttentionItem{item}
}
