package application

import (
	"context"
	"errors"
	"strings"
	"testing"

	"go.idp.xyz/idp-gateway/internal/gatewayconfig/domain"
)

type driverIs struct {
	driver string
	err    error
	asked  int
}

func (d *driverIs) GatewayLogDriver(context.Context) (string, error) {
	d.asked++
	return d.driver, d.err
}

func guardSnap(t *testing.T, text string) domain.Snapshot {
	t.Helper()
	s, err := domain.NewSnapshot([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

const (
	plainConfig = "gateways:\n  main:\n    accessLog:\n      add:\n        a: b\n"
	otlpConfig  = "gateways:\n  main:\n    accessLog:\n      otlp:\n        host: 172.17.0.1:4318\n      add:\n        a: b\n"
)

func TestRecordGuardRule(t *testing.T) {
	cases := []struct {
		name            string
		target, live    string
		hasLive         bool
		driver          string
		driverErr       error
		noProbe         bool
		override        bool
		refuse, warn    bool
		wantDriverAsked bool
	}{
		{"local, target without otlp, live with: refused", plainConfig, otlpConfig, true, "local", nil, false, false, true, false, true},
		{"none: refused", plainConfig, otlpConfig, true, "none", nil, false, false, true, false, true},
		{"json-file: refused", plainConfig, otlpConfig, true, "json-file", nil, false, false, true, false, true},
		{"syslog: allowed", plainConfig, otlpConfig, true, "syslog", nil, false, false, false, false, true},
		{"driver unreadable: refused", plainConfig, otlpConfig, true, "", errors.New("no such container"), false, false, true, false, true},
		{"no probe at all: refused", plainConfig, otlpConfig, true, "", nil, true, false, true, false, false},
		{"target has otlp: allowed, driver not asked", otlpConfig, otlpConfig, true, "local", nil, false, false, false, false, false},
		{"live has no otlp: nothing to lose, driver not asked", plainConfig, plainConfig, true, "local", nil, false, false, false, false, false},
		{"nothing in place: allowed", plainConfig, "", false, "local", nil, false, false, false, false, false},
		{"override: allowed with a warning", plainConfig, otlpConfig, true, "local", nil, false, true, false, true, true},
		{"override, unreadable: allowed with a warning", plainConfig, otlpConfig, true, "", errors.New("x"), false, true, false, true, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			probe := &driverIs{driver: c.driver, err: c.driverErr}
			guard := RecordGuard{Override: c.override}
			if !c.noProbe {
				guard.Driver = probe
			}
			var live domain.Snapshot
			if c.hasLive {
				live = guardSnap(t, c.live)
			}
			reason, warning := guard.LosesRecords(context.Background(), guardSnap(t, c.target), live, c.hasLive)
			if (reason != "") != c.refuse || (warning != "") != c.warn {
				t.Fatalf("reason %q warning %q", reason, warning)
			}
			if c.refuse && !strings.Contains(reason, "syslog driver first") {
				t.Errorf("the refusal should say what to do instead: %q", reason)
			}
			if (probe.asked > 0) != (c.wantDriverAsked && !c.noProbe) {
				t.Errorf("driver asked %d times", probe.asked)
			}
		})
	}
}

func TestSnapshotHasOTLP(t *testing.T) {
	for text, want := range map[string]bool{
		plainConfig: false, otlpConfig: true,
		"x:\n  # otlp: not this\n": false,
		"a:\n  nototlp: 1\n":       false,
		"{\n  \"otlp\": {}\n}":     true,
	} {
		if got := guardSnap(t, text).HasOTLP(); got != want {
			t.Errorf("%q: %v", text, got)
		}
	}
}
