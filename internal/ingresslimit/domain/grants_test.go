package domain

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

var grantT0 = time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)

func grant(kind, value, backend string, routes map[string][]string) Grant {
	return Grant{Kind: kind, Value: value, Backend: backend, Routes: routes, Reason: "只查订单", By: "ops-user-1", At: grantT0}
}

func TestGrantFindTakesTheClosestEntryOnly(t *testing.T) {
	table, err := NewGrantTable([]Grant{
		grant(GrantDefault, "", "shop", map[string][]string{"shop-items": {"GET"}}),
		grant(GrantTenant, "acme", "shop", map[string][]string{"shop-orders": {"GET", "POST"}}),
		grant(GrantSubject, "client-a", "shop", map[string][]string{"shop-orders": {"GET"}}),
		grant(GrantSubject, "client-z", "shop", map[string][]string{}),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name            string
		subject, tenant string
		backend         string
		route, method   string
		restricted, ok  bool
	}{
		{"own entry", "client-a", "acme", "shop", "shop-orders", "GET", true, true},
		{"own entry is not widened by the company's", "client-a", "acme", "shop", "shop-orders", "POST", true, false},
		{"own entry is not widened by the default", "client-a", "acme", "shop", "shop-items", "GET", true, false},
		{"company entry", "client-b", "acme", "shop", "shop-orders", "POST", true, true},
		{"company entry replaces the default", "client-b", "acme", "shop", "shop-items", "GET", true, false},
		{"default", "client-c", "other", "shop", "shop-items", "GET", true, true},
		{"default without a tenant", "client-c", "", "shop", "shop-orders", "GET", true, false},
		{"method is part of it", "client-c", "other", "shop", "shop-items", "DELETE", true, false},
		{"an empty entry allows nothing", "client-z", "other", "shop", "shop-items", "GET", true, false},
		{"another application has no entry", "client-a", "acme", "stock", "stock-items", "DELETE", false, false},
	} {
		g, restricted := table.Find(Request{Subject: c.subject, Tenant: c.tenant, Backend: c.backend, Route: c.route})
		if restricted != c.restricted || (restricted && g.Allows(c.route, c.method) != c.ok) {
			t.Errorf("%s: restricted %v, allows %v", c.name, restricted, g.Allows(c.route, c.method))
		}
	}
	var none *GrantTable
	if _, ok := none.Find(Request{Subject: "client-a", Backend: "shop"}); ok || none.Len() != 0 || none.Entries() != nil {
		t.Error("a nil table restricts somebody")
	}
}

func TestGrantTableRefuses(t *testing.T) {
	many := map[string][]string{}
	for i := range MaxGrantRoutes + 1 {
		many[fmt.Sprintf("r-%05d", i)] = []string{"GET"}
	}
	good := map[string][]string{"shop-items": {"GET"}}
	for name, entries := range map[string][]Grant{
		"unknown kind":            {grant("everyone", "", "shop", good)},
		"subject without a value": {grant(GrantSubject, "", "shop", good)},
		"malformed subject":       {grant(GrantSubject, "a b", "shop", good)},
		"tenant without a value":  {grant(GrantTenant, "", "shop", good)},
		"default with a value":    {grant(GrantDefault, "x", "shop", good)},
		"no backend":              {grant(GrantSubject, "client-a", "", good)},
		"malformed backend":       {grant(GrantSubject, "client-a", "Shop", good)},
		"malformed route":         {grant(GrantSubject, "client-a", "shop", map[string][]string{"/api/items": {"GET"}})},
		"route without a method":  {grant(GrantSubject, "client-a", "shop", map[string][]string{"shop-items": {}})},
		"unknown method":          {grant(GrantSubject, "client-a", "shop", map[string][]string{"shop-items": {"get"}})},
		"a method twice":          {grant(GrantSubject, "client-a", "shop", map[string][]string{"shop-items": {"GET", "GET"}})},
		"no reason":               {{Kind: GrantSubject, Value: "client-a", Backend: "shop", Routes: good, By: "x", At: grantT0}},
		"no time":                 {{Kind: GrantSubject, Value: "client-a", Backend: "shop", Routes: good, By: "x", Reason: "y"}},
		"too many routes":         {grant(GrantSubject, "client-a", "shop", many)},
		"the same target twice":   {grant(GrantSubject, "client-a", "shop", good), grant(GrantSubject, "client-a", "shop", nil)},
	} {
		if _, err := NewGrantTable(entries); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// 表给出去的和收进来的都是副本：外面改了自己那一份，表不变。
func TestGrantTableCopies(t *testing.T) {
	routes := map[string][]string{"shop-items": {"POST", "GET"}}
	table, err := NewGrantTable([]Grant{grant(GrantSubject, "client-a", "shop", routes)})
	if err != nil {
		t.Fatal(err)
	}
	routes["shop-orders"] = []string{"GET"}
	out := table.Entries()
	if len(out[0].Routes) != 1 || strings.Join(out[0].Routes["shop-items"], " ") != "GET POST" {
		t.Fatalf("entries: %v", out[0].Routes)
	}
	delete(out[0].Routes, "shop-items")
	if g, _ := table.Find(Request{Subject: "client-a", Backend: "shop"}); !g.Allows("shop-items", "GET") {
		t.Error("the table changed with the copy")
	}
}
