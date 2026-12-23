package domain_test

import (
	"strings"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
	"go.idp.xyz/idp-gateway/internal/opsconsole/domain/tokentest"
)

var now = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

func TestVerifyTable(t *testing.T) {
	good, other := tokentest.New("k1"), tokentest.New("k1") // other 同 kid、不同密钥：签名对不上
	keys, err := domain.ParseKeySet(good.JWKS())
	if err != nil {
		t.Fatal(err)
	}
	v := domain.Verifier{Issuer: "https://gk.example", Audience: "idp-ops-console"}
	claims := func(mod func(map[string]any)) map[string]any {
		c := map[string]any{"iss": "https://gk.example", "aud": []string{"idp-ops-console"}, "sub": "alice",
			"exp": now.Add(10 * time.Minute).Unix(), "nbf": now.Add(-time.Minute).Unix()}
		if mod != nil {
			mod(c)
		}
		return c
	}
	cases := map[string]struct {
		token string
		ok    bool
	}{
		"good":                  {good.Sign(claims(nil)), true},
		"aud as string":         {good.Sign(claims(func(c map[string]any) { c["aud"] = "idp-ops-console" })), true},
		"aud among several":     {good.Sign(claims(func(c map[string]any) { c["aud"] = []string{"x", "idp-ops-console"} })), true},
		"expired beyond leeway": {good.Sign(claims(func(c map[string]any) { c["exp"] = now.Add(-domain.Leeway - time.Second).Unix() })), false},
		"expired within leeway": {good.Sign(claims(func(c map[string]any) { c["exp"] = now.Add(-domain.Leeway + time.Second).Unix() })), true},
		"not before in future":  {good.Sign(claims(func(c map[string]any) { c["nbf"] = now.Add(domain.Leeway + time.Minute).Unix() })), false},
		"no exp":                {good.Sign(claims(func(c map[string]any) { delete(c, "exp") })), false},
		"wrong audience":        {good.Sign(claims(func(c map[string]any) { c["aud"] = []string{"idp-egress-gateway"} })), false},
		"no audience":           {good.Sign(claims(func(c map[string]any) { delete(c, "aud") })), false},
		"other issuer":          {good.Sign(claims(func(c map[string]any) { c["iss"] = "https://evil.example" })), false},
		"bad signature":         {other.Sign(claims(nil)), false},
		"alg none":              {good.SignWith("none", claims(nil)), false},
		"alg HS256":             {good.SignWith("HS256", claims(nil)), false},
		"no sub":                {good.Sign(claims(func(c map[string]any) { delete(c, "sub") })), false},
		"control char in sub":   {good.Sign(claims(func(c map[string]any) { c["sub"] = "a\nb" })), false},
		"not a token":           {"abc", false},
		"empty":                 {"", false},
		"too large":             {strings.Repeat("a", domain.MaxTokenBytes+1), false},
		"unknown kid":           {tokentest.New("k2").Sign(claims(nil)), false},
		"tampered payload":      {tamper(good.Sign(claims(nil))), false},
	}
	for name, c := range cases {
		got, err := v.Verify(c.token, keys, now)
		if (err == nil) != c.ok {
			t.Errorf("%s: err=%v want ok=%t", name, err, c.ok)
		}
		if c.ok && got.Subject != "alice" {
			t.Errorf("%s: sub %q", name, got.Subject)
		}
	}
	// 空密钥集（sync-jwks 失败关闭写出的 {"keys":[]}）：谁的令牌都不认。
	empty, err := domain.ParseKeySet([]byte(`{"keys":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.Verify(good.Sign(claims(nil)), empty, now); err == nil {
		t.Fatal("an empty key set accepted a token")
	}
}

func tamper(token string) string {
	parts := strings.Split(token, ".")
	parts[1] = parts[1][:len(parts[1])-2] + "AA"
	return strings.Join(parts, ".")
}

func TestRoles(t *testing.T) {
	r, err := domain.ParseRoles([]byte(`{"operators":["owner"],"viewers":["v1"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if r.Of("owner") != domain.RoleOperator || r.Of("v1") != domain.RoleViewer || r.Of("stranger") != domain.RoleNone {
		t.Fatal("roles")
	}
	if !r.Of("owner").CanWrite() || r.Of("v1").CanWrite() || r.Of("stranger").CanRead() {
		t.Fatal("capabilities")
	}
	for name, raw := range map[string]string{
		"both lists":      `{"operators":["a"],"viewers":["a"]}`,
		"missing viewers": `{"operators":["a"]}`,
		"unknown field":   `{"operators":[],"viewers":[],"admins":["a"]}`,
		"trailing":        `{"operators":[],"viewers":[]} {}`,
		"empty sub":       `{"operators":[""],"viewers":[]}`,
		"empty name":      `{"operators":["a"],"viewers":[],"names":{"a":""}}`,
		"blank name":      `{"operators":["a"],"viewers":[],"names":{"a":" "}}`,
		"control in name": `{"operators":["a"],"viewers":[],"names":{"a":"x\ny"}}`,
		"long name":       `{"operators":["a"],"viewers":[],"names":{"a":"` + strings.Repeat("a", 129) + `"}}`,
		"empty named sub": `{"operators":["a"],"viewers":[],"names":{"":"x"}}`,
		"names is a list": `{"operators":["a"],"viewers":[],"names":["x"]}`,
	} {
		if _, err := domain.ParseRoles([]byte(raw)); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

// 名字只影响显示：写了名字、没有列进名单的编号，什么都不许看。
func TestANameGivesNoRole(t *testing.T) {
	r, err := domain.ParseRoles([]byte(`{"operators":["owner"],"viewers":["v1"],"names":{"owner":"甲","gone-2":"检查账号","gone-1":"以前的同事"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if r.Of("gone-1") != domain.RoleNone || r.Of("gone-1").CanRead() || r.Len() != 2 {
		t.Fatal("a name must not put anybody on the list")
	}
	list := r.List()
	if len(list) != 2 || list[0].Name != "甲" || list[1].Name != "" {
		t.Fatalf("%+v", list)
	}
	former := r.Former()
	if len(former) != 2 || former[0] != (domain.Person{Sub: "gone-1", Name: "以前的同事"}) || former[1].Sub != "gone-2" {
		t.Fatalf("%+v", former)
	}
}

func TestReason(t *testing.T) {
	for reason, ok := range map[string]bool{"": false, "  ": false, "a": true, strings.Repeat("a", 512): true,
		strings.Repeat("a", 513): false, "bad\x00": false, "line\nbreak": false, "封禁": true} {
		if (domain.ValidateReason(reason) == nil) != ok {
			t.Errorf("%q: ok=%t", reason, ok)
		}
	}
}

func TestBound(t *testing.T) {
	cases := map[string]struct {
		q  domain.LogQuery
		ok bool
	}{
		"defaults":      {domain.LogQuery{}, true},
		"7 days":        {domain.LogQuery{Since: now.Add(-domain.MaxRequestRange), Until: now}, true},
		"8 days":        {domain.LogQuery{Since: now.Add(-domain.MaxRequestRange - time.Second), Until: now}, false},
		"since>until":   {domain.LogQuery{Since: now, Until: now.Add(-time.Hour)}, false},
		"rows 200":      {domain.LogQuery{Limit: 200}, true},
		"rows 201":      {domain.LogQuery{Limit: 201}, false},
		"rows negative": {domain.LogQuery{Limit: -1}, false},
		"long filter":   {domain.LogQuery{Subject: strings.Repeat("s", 257)}, false},
	}
	for name, c := range cases {
		got, err := c.q.Bound(now)
		if (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
		if c.ok && (got.Limit == 0 || got.Until.After(now) || got.Since.IsZero()) {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

func TestKeeperMetrics(t *testing.T) {
	full := `# HELP x y
idp_gateway_pool_condition{condition="whole"} 1
idp_gateway_pool_condition{condition="down"} 0
idp_gateway_pool_reconcile_outcome{outcome="unchanged"} 1
idp_gateway_pool_last_reconcile_timestamp_seconds 1796299000
idp_gateway_keeper_last_look_timestamp_seconds 1796299190
idp_gateway_keeper_look_interval_seconds 10
idp_gateway_keeper_last_look_failed 0
idp_gateway_pool_release_info{id="7",snapshot="abcdef012345",activated_at="2026-12-01T10:00:00Z"} 1
`
	at := time.Unix(1796299200, 0)
	s := domain.ParseKeeperMetrics([]byte(full), at)
	if s.Health != domain.HealthHealthy || s.Release == nil || s.Release.ID != "7" || s.ReconcileOutcome != "unchanged" {
		t.Fatalf("%+v", s)
	}
	// 历史读不成：发布项缺失，不是旧值。
	history := strings.Replace(full, `idp_gateway_pool_release_info{id="7",snapshot="abcdef012345",activated_at="2026-12-01T10:00:00Z"} 1`+"\n", "", 1)
	if s := domain.ParseKeeperMetrics([]byte(history), at); s.Release != nil || s.Health != domain.HealthHealthy {
		t.Fatalf("history-less: %+v", s)
	}
	if s := domain.ParseKeeperMetrics([]byte(full), at.Add(time.Hour)); s.Health != domain.HealthStale {
		t.Fatalf("stale: %+v", s)
	}
	if s := domain.ParseKeeperMetrics([]byte(strings.Replace(full, `condition="whole"} 1`, `condition="whole"} 0`, 1)), at); s.Health != domain.HealthUnknown {
		t.Fatalf("no condition holds: %+v", s)
	}
	down := strings.Replace(strings.Replace(full, `condition="whole"} 1`, `condition="whole"} 0`, 1), `condition="down"} 0`, `condition="down"} 1`, 1)
	if s := domain.ParseKeeperMetrics([]byte(down), at); s.Health != domain.HealthUnhealthy {
		t.Fatalf("down: %+v", s)
	}
}

func TestPools(t *testing.T) {
	ok := `[{"name":"ingress","kind":"ingress","limiter":{"admin_url":"https://127.0.0.1:9446","server_name":"limiter"}},{"name":"w","kind":"egress"}]`
	if p, err := domain.ParsePools([]byte(ok)); err != nil || len(p) != 2 {
		t.Fatal(err)
	}
	for name, raw := range map[string]string{
		"ingress without limiter": `[{"name":"i","kind":"ingress"}]`,
		"duplicate":               `[{"name":"w","kind":"egress"},{"name":"w","kind":"egress"}]`,
		"bad kind":                `[{"name":"w","kind":"x"}]`,
		"path in name":            `[{"name":"../w","kind":"egress"}]`,
		"empty":                   `[]`,
		"unknown field":           `[{"name":"w","kind":"egress","x":1}]`,
		"test backend twice":      `[{"name":"i","kind":"ingress","limiter":{"admin_url":"https://x","server_name":"l"},"test_backends":["a","a"]}]`,
		"empty test backend":      `[{"name":"i","kind":"ingress","limiter":{"admin_url":"https://x","server_name":"l"},"test_backends":[""]}]`,
		"egress test backends":    `[{"name":"w","kind":"egress","test_backends":["a"]}]`,
		"plain http limiter":      `[{"name":"i","kind":"ingress","limiter":{"admin_url":"http://x","server_name":"l"}}]`,
	} {
		if _, err := domain.ParsePools([]byte(raw)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestKeeperSignals(t *testing.T) {
	text := `idp_gateway_keeper_start_time_seconds 1796290000.000
idp_gateway_keeper_look_interval_seconds 5
idp_gateway_keeper_last_look_timestamp_seconds 1796299190.000
idp_gateway_pool_condition{condition="whole"} 0
idp_gateway_pool_condition{condition="down"} 1
idp_gateway_pool_busy 1
idp_gateway_pool_unrepaired_attempts 4
idp_gateway_pool_starts_total 3
idp_gateway_pool_snapshots_put_back_total 2
idp_gateway_pool_tended_running{service="sync-jwks",pinned="false"} 0
idp_gateway_pool_tended_running{service="signer",pinned="true"} 1
idp_gateway_pool_unfollowed_addresses 2
`
	sig := domain.ParseKeeperMetrics([]byte(text), time.Unix(1796299200, 0)).Signals
	if sig.StartedAt == nil || sig.StartedAt.Unix() != 1796290000 || sig.LastLookUnix == nil || *sig.LastLookUnix != 1796299190 || sig.LookIntervalSeconds != 5 ||
		sig.Whole == nil || *sig.Whole || sig.Busy == nil || !*sig.Busy || *sig.UnrepairedAttempts != 4 || *sig.StartsTotal != 3 ||
		*sig.SnapshotsPutBackTotal != 2 || *sig.UnfollowedAddresses != 2 {
		t.Fatalf("%+v", sig)
	}
	if len(sig.Tended) != 2 || sig.Tended[0].Name != "signer" || !sig.Tended[0].Running || sig.Tended[1].Name != "sync-jwks" || sig.Tended[1].Running {
		t.Fatalf("%+v", sig.Tended)
	}
	// 没有的项是 nil，不是 0：没有这个序列的告警表达式不成立。
	empty := domain.ParseKeeperMetrics([]byte("idp_gateway_keeper_info{project=\"p\"} 1\n"), time.Unix(1796299200, 0)).Signals
	if empty.Whole != nil || empty.StartsTotal != nil || empty.UnfollowedAddresses != nil || empty.LastLookUnix != nil || len(empty.Tended) != 0 {
		t.Fatalf("%+v", empty)
	}
}
