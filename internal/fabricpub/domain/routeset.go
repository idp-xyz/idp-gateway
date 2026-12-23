package domain

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"sort"
	"strings"
)

// 一个应用的全部路由作为一套发布（ADR-0039）：多的加上，少的关掉，在池上一次换完。空的一套是把这个应用从入口上拿下。

const maxSetRoutes = 1000

// 入口路由没有别的来源时用的授权档和策略包，与 mkroutes.py 的缺省相同；后端的 fabric 里可以改。
const (
	defaultAuthzProfile = "public-oidc-jwt-v1"
	defaultPolicyBundle = "policy:ingress-standard-v1"
)

// 方法在路由里的次序，与 mkroutes.py 相同。
var methodOrder = []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"}

// SetRoute 是一套里的一条：路径照应用的 OpenAPI 契约写，不带 /<key>。
type SetRoute struct {
	Path    string
	Methods []string
}

// RouteSet 是一次整套发布。
type RouteSet struct {
	BackendKey         string
	IdempotencyKey     string
	ReleaseRef         string
	TargetID           string
	GatewayPool        string
	Environment        string
	PublicHostname     string
	BackendServiceRef  string
	APIAssetRef        string
	ApprovalRef        string
	ExpectedGeneration int
	Acknowledged       []string
	Routes             []SetRoute
	Hash               string
}

var (
	setBodyFields  = []string{"idempotency_key", "release_ref", "target_id", "route_set"}
	setFields      = []string{"gateway_pool", "environment", "public_hostname", "backend_service_ref", "api_asset_ref", "approval_ref", "expected_generation", "acknowledged_closures", "routes"}
	setRouteFields = []string{"path", "methods"}
)

// ParseRouteSet 严格读正文。不认得的字段、重复键、类型不对，一律 schema。backend_key 在路径里。
func ParseRouteSet(backendKey string, data []byte) (RouteSet, error) {
	set := RouteSet{BackendKey: backendKey}
	// 不用 parseDocument：它见到 ${ 就整份拒绝，而路径里写了这种东西要算那一条路由表达不了，与别的问题一起报。
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	value, err := parseValue(dec)
	if err != nil {
		return set, invalid("schema")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return set, invalid("schema")
	}
	p := &setParser{}
	body := p.object(value, setBodyFields)
	inner := p.object(body["route_set"], setFields)
	if p.bad {
		return set, invalid("schema")
	}
	if set.IdempotencyKey, set.ReleaseRef, set.TargetID, err = envelopeHead(body); err != nil {
		return set, invalid("schema")
	}
	set.GatewayPool = p.text(inner["gateway_pool"])
	set.Environment = p.text(inner["environment"])
	set.PublicHostname = p.text(inner["public_hostname"])
	set.BackendServiceRef = p.text(inner["backend_service_ref"])
	set.APIAssetRef = p.text(inner["api_asset_ref"])
	set.ApprovalRef = p.text(inner["approval_ref"])
	generation, ok := asInt(inner["expected_generation"])
	if !ok || generation < 0 || !reAPIAsset.MatchString(set.APIAssetRef) || len(set.ApprovalRef) < 4 || len(set.ApprovalRef) > 128 {
		p.bad = true
	}
	set.ExpectedGeneration = generation
	for _, head := range []string{set.ReleaseRef, set.TargetID, set.ApprovalRef} {
		p.bad = p.bad || envReference.MatchString(head)
	}
	if raw, ok := inner["acknowledged_closures"]; ok {
		for _, item := range p.list(raw) {
			set.Acknowledged = append(set.Acknowledged, p.str(item))
		}
	}
	routes := p.list(inner["routes"])
	if len(routes) > maxSetRoutes {
		p.bad = true
	}
	for _, raw := range routes {
		if p.bad {
			break
		}
		one := p.object(raw, setRouteFields)
		route := SetRoute{Path: p.str(one["path"])}
		for _, item := range p.list(one["methods"]) {
			method := p.str(item)
			if !contains(methodOrder, method) || contains(route.Methods, method) {
				p.bad = true
			}
			route.Methods = append(route.Methods, method)
		}
		p.bad = p.bad || len(route.Methods) == 0
		set.Routes = append(set.Routes, route)
	}
	if p.bad {
		return set, invalid("schema")
	}
	// 摘要里带上动作和后端：同一把键拿到另一个后端上用，不是重放。
	sum := sha256.Sum256([]byte("route-set\n" + backendKey + "\n" + string(canonicalJSON(value))))
	set.Hash = hex.EncodeToString(sum[:])
	return set, nil
}

// setParser 记下头一处类型不对，之后照常往下读，最后看一次。
type setParser struct{ bad bool }

func (p *setParser) object(v any, known []string) map[string]any {
	obj, ok := asObject(v)
	if !ok {
		p.bad = true
		return nil
	}
	for key := range obj {
		if !contains(known, key) {
			p.bad = true
		}
	}
	return obj
}

func (p *setParser) list(v any) []any {
	list, ok := v.([]any)
	p.bad = p.bad || !ok
	return list
}

func (p *setParser) str(v any) string {
	text, ok := asString(v)
	p.bad = p.bad || !ok
	return text
}

// text 是头上那几项用的字符串：不许空，不许控制字符。
func (p *setParser) text(v any) string {
	text := p.str(v)
	p.bad = p.bad || text == "" || !plainText(text)
	return text
}

// Problem 是一套里的一处毛病；整套的毛病 Path、Method 是空串。
type Problem struct {
	Reason string `json:"reason"`
	Path   string `json:"path"`
	Method string `json:"method"`
}

// Publication 是一个后端由 Fabric 发布、现在生效的那一套。
type Publication struct {
	TargetID   string         `json:"target_id"`
	ReleaseRef string         `json:"release_ref"`
	Routes     []IngressRoute `json:"routes"`
}

// Plan 把一套变成这个后端的路由，同时找出它的全部毛病；有毛病时 Publication 不能用。
// served 是已经由 Fabric 发布过的后端：不在里面的还走手写路由，这一套关掉它们的哪个方法都要点名认下。
func (b IngressBase) Plan(set RouteSet, served map[string]Publication) (Publication, []Problem) {
	var problems []Problem
	add := func(reason, path, method string) { problems = append(problems, Problem{reason, path, method}) }
	if set.GatewayPool != b.Name || set.Environment != b.Environment {
		add("pool_mismatch", "", "")
	}
	backend, known := b.backends[set.BackendKey]
	switch {
	case !known:
		add("backend_unknown", "", "")
	case backend.Fabric == nil:
		add("backend_not_opened_to_fabric", "", "")
	case set.PublicHostname != backend.Hostname || set.BackendServiceRef != backend.BackendServiceRef:
		add("backend_mismatch", "", "")
	}
	current, published := served[set.BackendKey]
	opened := backend.Fabric != nil
	if opened && len(current.Routes) > 0 && current.TargetID != set.TargetID {
		add("backend_held_by_another_target", "", "")
	}

	type entry struct {
		path, logical, shape string
		methods              []string
		hand                 int
	}
	var entries []entry
	seenPath := map[string]bool{}
	serves := map[string]bool{} // "<方法> <形状>"
	for _, route := range set.Routes {
		if seenPath[route.Path] {
			add("duplicate_route", route.Path, "")
			continue
		}
		seenPath[route.Path] = true
		logical, ok := LogicalPath(route.Path)
		if !ok {
			add("path_not_expressible", route.Path, "")
			continue
		}
		if opened {
			if !backend.Fabric.coversPath(logical) {
				add("path_not_opened", route.Path, "")
			}
			for _, method := range route.Methods {
				if len(backend.Fabric.Methods) > 0 && !contains(backend.Fabric.Methods, method) {
					add("method_not_opened", route.Path, method)
				}
			}
		}
		e := entry{path: route.Path, logical: logical, shape: shapeOf(logical), hand: -1}
		for _, method := range methodOrder {
			if !contains(route.Methods, method) {
				continue
			}
			if serves[method+" "+e.shape] {
				add("duplicate_route", route.Path, method)
			}
			serves[method+" "+e.shape] = true
			e.methods = append(e.methods, method)
		}
		entries = append(entries, e)
	}

	var hand []IngressRoute
	if opened {
		hand = b.handwritten(set.BackendKey)
	}
	if opened && !published {
		acknowledged := map[string]bool{}
		for _, item := range set.Acknowledged {
			if method, path, ok := strings.Cut(item, " "); ok {
				acknowledged[method+" "+shapeOf(path)] = true
			}
		}
		for _, route := range hand {
			for _, method := range route.AllowedMethods {
				key := method + " " + shapeOf(route.LogicalPath)
				if !serves[key] && !acknowledged[key] {
					add("handwritten_route_would_close", route.LogicalPath, method)
				}
			}
		}
	}

	// 形状相同的手写路由，名字接着用。一个手写名字只给一条：先给路径原文就是它那一条的，再按方法重合得多的。
	type pair struct {
		entry, hand, score int
	}
	var pairs []pair
	for i, e := range entries {
		_, generated := RouteNames(set.BackendKey, e.path)
		for j, route := range hand {
			if shapeOf(route.LogicalPath) != e.shape {
				continue
			}
			score := 0
			for _, method := range e.methods {
				if contains(route.AllowedMethods, method) {
					score++
				}
			}
			if route.RouteID == generated {
				score += len(methodOrder) + 1
			}
			pairs = append(pairs, pair{i, j, score})
		}
	}
	sort.SliceStable(pairs, func(i, j int) bool { return pairs[i].score > pairs[j].score })
	used := make([]bool, len(hand))
	for _, p := range pairs {
		if entries[p.entry].hand < 0 && !used[p.hand] {
			entries[p.entry].hand, used[p.hand] = p.hand, true
		}
	}

	// 次序与 mkroutes.py 相同：同一套不论 Fabric 怎么排，编出来的配置一样。
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].logical != entries[j].logical {
			return entries[i].logical < entries[j].logical
		}
		return entries[i].path < entries[j].path
	})
	out := Publication{TargetID: set.TargetID, ReleaseRef: set.ReleaseRef, Routes: []IngressRoute{}}
	for _, e := range entries {
		route := IngressRoute{Backend: set.BackendKey, LogicalPath: e.logical, AllowedMethods: e.methods,
			APIAssetRef: set.APIAssetRef, ApprovalRef: set.ApprovalRef, ExpectedGeneration: set.ExpectedGeneration, Transport: "HTTP",
			AuthzProfile: defaultAuthzProfile, PolicyBundleRef: defaultPolicyBundle}
		if opened {
			if backend.Fabric.AuthzProfile != "" {
				route.AuthzProfile = backend.Fabric.AuthzProfile
			}
			if backend.Fabric.PolicyBundleRef != "" {
				route.PolicyBundleRef = backend.Fabric.PolicyBundleRef
			}
		}
		route.IntentID, route.RouteID = RouteNames(set.BackendKey, e.path)
		if e.hand >= 0 {
			h := hand[e.hand]
			route.IntentID, route.RouteID, route.AuthzProfile, route.PolicyBundleRef = h.IntentID, h.RouteID, h.AuthzProfile, h.PolicyBundleRef
		}
		out.Routes = append(out.Routes, route)
	}
	return out, slices.Clip(problems)
}
