package application

import (
	"errors"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/gatewaylogs/domain"
	"go.idp.xyz/idp-gateway/internal/gatewaylogs/ports"
)

type fakeStore struct {
	entries []domain.Entry
	at      []time.Time
	err     error
	swept   []time.Time
}

func (f *fakeStore) Append(e domain.Entry, at time.Time) error {
	if f.err != nil {
		return f.err
	}
	f.entries, f.at = append(f.entries, e), append(f.at, at)
	return nil
}
func (f *fakeStore) Sweep(now time.Time) (ports.Swept, error) {
	f.swept = append(f.swept, now)
	return ports.Swept{Expired: 1}, nil
}
func (f *fakeStore) Close() error { return nil }

func syslog(app, text string) []byte {
	return []byte("<30>1 2026-12-03T19:28:51+08:00 tops " + app + " 1 " + app + " - " + text)
}

const limitLine = `{"time":"2026-12-03T11:28:51Z","level":"INFO","msg":"ingress limit","decision_id":"d1","status":429,"result":"DENY","reason":"RATE_LIMITED","subject":"s","tenant":"t"}`

func TestHandleKeepsDropsAndCounts(t *testing.T) {
	arrival := time.Date(2026, 12, 3, 11, 28, 52, 0, time.UTC)
	tests := []struct {
		name     string
		in       []byte
		storeErr error
		kept     bool
		dropped  domain.Dropped
		cut      uint64
		redacted uint64
	}{
		{"留下", syslog("ingress.gateway-limiter", limitLine), nil, true, "", 0, 0},
		{"不是 syslog", []byte("hello"), nil, false, domain.DropMalformed, 0, 0},
		{"不认识的 tag", syslog("ingress.front", "x"), nil, false, domain.DropUnknownTag, 0, 0},
		{"不认识的池", syslog("other.gateway-limiter", limitLine), nil, false, domain.DropUnknownPool, 0, 0},
		{"不是要留的行", syslog("ingress.gateway-limiter", `{"time":"2026-12-03T11:28:51Z","msg":"gateway-limiter listening"}`), nil, false, domain.DropNotWanted, 0, 0},
		{"满了", syslog("ingress.gateway-limiter", limitLine), ports.ErrFull, false, domain.DropOverCap, 0, 0},
		{"写盘失败", syslog("ingress.gateway-limiter", limitLine), errors.New("disk"), false, domain.DropWriteError, 0, 0},
		{"守卫动了手也留下", syslog("ingress.agentgateway", "2026-12-03T11:28:51Z\tinfo\trequest http.status=200 http.path=\"/a?x=1\""), nil, true, "", 1, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := &fakeStore{err: tc.storeErr}
			ingest, err := NewIngest(store, []string{"ingress"}, func() time.Time { return arrival })
			if err != nil {
				t.Fatal(err)
			}
			ingest.Handle(tc.in)
			s := ingest.Stats()
			if s.Received != 1 || (s.Kept == 1) != tc.kept || s.QueryCut != tc.cut || s.Redacted != tc.redacted {
				t.Fatalf("%+v", s)
			}
			if tc.dropped != "" && s.Dropped[tc.dropped] != 1 {
				t.Fatalf("要计在 %s 上：%+v", tc.dropped, s.Dropped)
			}
			if tc.kept {
				// 落在哪一天由收到的时刻定，不由行里的时间。
				if len(store.entries) != 1 || !store.at[0].Equal(arrival) {
					t.Fatalf("%+v %v", store.entries, store.at)
				}
			}
		})
	}
}

func TestNewIngestRefusesWhatWouldLetAnyoneCreateDirectories(t *testing.T) {
	now := func() time.Time { return time.Time{} }
	for name, tc := range map[string]struct {
		store ports.Store
		pools []string
		now   func() time.Time
	}{
		"没有池":   {&fakeStore{}, nil, now},
		"池名不合法": {&fakeStore{}, []string{"../x"}, now},
		"没有存储":  {nil, []string{"a"}, now},
		"没有时钟":  {&fakeStore{}, []string{"a"}, nil},
		"空池名":   {&fakeStore{}, []string{""}, now},
	} {
		if _, err := NewIngest(tc.store, tc.pools, tc.now); err == nil {
			t.Errorf("%s：该拒绝", name)
		}
	}
}

func TestSweepUsesTheClock(t *testing.T) {
	store := &fakeStore{}
	at := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	ingest, _ := NewIngest(store, []string{"p"}, func() time.Time { return at })
	if swept, err := ingest.Sweep(); err != nil || swept.Expired != 1 || len(store.swept) != 1 || !store.swept[0].Equal(at) {
		t.Fatalf("%+v %v %v", swept, err, store.swept)
	}
}
