package domain

import (
	"errors"
	"fmt"
	"sort"
	"time"
)

// 接口权限的一项管谁（ADR-0045）。subject 是一个调用方，tenant 是一家公司名下的所有调用方，
// default 是这个应用上没有单独设过的所有人。
const (
	GrantSubject = "subject"
	GrantTenant  = "tenant"
	GrantDefault = "default"
)

// 一项里最多写多少个接口、整张表最多多少项。超过的多半是写错了。
const (
	MaxGrantRoutes  = 2000
	MaxGrantEntries = 5000
)

// 方法只认这几个：网关的入口规格里也只有它们（ingress-compile-spec.schema.json 的 allowed_methods）。
var grantMethods = map[string]bool{"GET": true, "HEAD": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true, "OPTIONS": true}

// Grant 是一项接口权限：谁，在哪个应用上，能调哪些接口。Routes 是接口编号（网关写进 x-idp-route-id 的那个）到方法；
// 空的 Routes 是一个也不能调，与没有这一项不同。
type Grant struct {
	Kind    string
	Value   string
	Backend string
	Routes  map[string][]string
	Reason  string
	By      string
	At      time.Time
}

// GrantKey 认出一项：同一个对象在同一个应用上只有一项。
type GrantKey struct{ Kind, Value, Backend string }

// Key 是这一项的键。
func (g Grant) Key() GrantKey { return GrantKey{g.Kind, g.Value, g.Backend} }

// Allows 报告这一项许不许用 method 调 route。
func (g Grant) Allows(route, method string) bool {
	for _, m := range g.Routes[route] {
		if m == method {
			return true
		}
	}
	return false
}

// ValidateGrantKey 守住「谁、哪个应用」的形状，和封禁一样：写进去的必须是判定里可能出现的那种，否则它永远对不上。
func ValidateGrantKey(k GrantKey) error {
	switch k.Kind {
	case GrantSubject:
		if !reSubject.MatchString(k.Value) {
			return errors.New("grant value is not a well-formed subject")
		}
	case GrantTenant:
		if k.Value == "" || !plainTenant(k.Value) {
			return errors.New("grant value is not a well-formed tenant")
		}
	case GrantDefault:
		if k.Value != "" {
			return errors.New("the default grant has no value")
		}
	default:
		return fmt.Errorf("grant kind must be %q, %q or %q", GrantSubject, GrantTenant, GrantDefault)
	}
	if !reBackend.MatchString(k.Backend) {
		return errors.New("grant backend is missing or malformed")
	}
	return nil
}

// ValidateGrant 守住一项的形状。
func ValidateGrant(g Grant) error {
	if err := ValidateGrantKey(g.Key()); err != nil {
		return err
	}
	if len(g.Routes) > MaxGrantRoutes {
		return fmt.Errorf("a grant lists at most %d routes", MaxGrantRoutes)
	}
	for route, methods := range g.Routes {
		if !reRoute.MatchString(route) {
			return errors.New("a route id is malformed")
		}
		if len(methods) == 0 {
			return fmt.Errorf("route %q has no method", route)
		}
		seen := map[string]bool{}
		for _, m := range methods {
			if !grantMethods[m] {
				return fmt.Errorf("route %q: unknown method", route)
			}
			if seen[m] {
				return fmt.Errorf("route %q lists %s twice", route, m)
			}
			seen[m] = true
		}
	}
	if err := ValidateAudit(g.By, g.Reason); err != nil {
		return err
	}
	if g.At.IsZero() {
		return errors.New("grant time is missing")
	}
	return nil
}

// GrantTable 是一组接口权限，构造之后不变；换表就是换一个新的。
type GrantTable struct{ entries map[GrantKey]Grant }

// NewGrantTable 校验每一项，拒绝同一个对象在同一个应用上有两项。
func NewGrantTable(entries []Grant) (*GrantTable, error) {
	if len(entries) > MaxGrantEntries {
		return nil, fmt.Errorf("more than %d grants", MaxGrantEntries)
	}
	t := &GrantTable{entries: make(map[GrantKey]Grant, len(entries))}
	for _, g := range entries {
		if err := ValidateGrant(g); err != nil {
			return nil, fmt.Errorf("grant %s %q on %q: %w", g.Kind, g.Value, g.Backend, err)
		}
		if _, ok := t.entries[g.Key()]; ok {
			return nil, fmt.Errorf("grant %s %q on %q is there twice", g.Kind, g.Value, g.Backend)
		}
		t.entries[g.Key()] = copyGrant(g)
	}
	return t, nil
}

func copyGrant(g Grant) Grant {
	routes := make(map[string][]string, len(g.Routes))
	for route, methods := range g.Routes {
		sorted := append([]string(nil), methods...)
		sort.Strings(sorted)
		routes[route] = sorted
	}
	g.Routes = routes
	return g
}

// Entries 是全部表项的副本：按应用、种类、对象排，每次都一样。
func (t *GrantTable) Entries() []Grant {
	if t == nil {
		return nil
	}
	out := make([]Grant, 0, len(t.entries))
	for _, g := range t.entries {
		out = append(out, copyGrant(g))
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Backend != b.Backend {
			return a.Backend < b.Backend
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		return a.Value < b.Value
	})
	return out
}

// Len 是表项数。
func (t *GrantTable) Len() int {
	if t == nil {
		return 0
	}
	return len(t.entries)
}

// Find 找管这次请求的那一项：调用方自己的，没有就看公司的，再没有就看这个应用的默认。
// 只有一项算数，不叠加：单独设过的不再看更宽的那一项。三样都没有就是没有限制（ok 为假）。
func (t *GrantTable) Find(req Request) (Grant, bool) {
	if t == nil || len(t.entries) == 0 {
		return Grant{}, false
	}
	if g, ok := t.entries[GrantKey{GrantSubject, req.Subject, req.Backend}]; ok {
		return g, true
	}
	if req.Tenant != "" {
		if g, ok := t.entries[GrantKey{GrantTenant, req.Tenant, req.Backend}]; ok {
			return g, true
		}
	}
	g, ok := t.entries[GrantKey{GrantDefault, "", req.Backend}]
	return g, ok
}
