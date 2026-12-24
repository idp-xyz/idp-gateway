package domain

import "testing"

func TestDocsStatusIsTakenOnlyWhenEveryPartIsWellFormed(t *testing.T) {
	good := `{"state":"ok","checked_at":"2026-12-24T06:00:00Z","written_at":"2026-12-24T05:00:00Z","release":23,"operations":152,"bare":["billing"]}`
	s, err := ParseDocsStatus([]byte(good))
	if err != nil || s.Release != 23 || s.Operations != 152 || len(s.Bare) != 1 {
		t.Fatalf("%+v %v", s, err)
	}
	if _, err := ParseDocsStatus([]byte(`{"state":"failed","checked_at":"2026-12-24T06:00:00Z","since":"2026-12-24T05:00:00Z","reason":"openapi_unreadable","app":"orders"}`)); err != nil {
		t.Fatal(err)
	}
	for name, bad := range map[string]string{
		"not json":            `x`,
		"unknown field":       `{"state":"ok","checked_at":"2026-12-24T06:00:00Z","html":"<b>"}`,
		"unknown state":       `{"state":"fine","checked_at":"2026-12-24T06:00:00Z"}`,
		"no time":             `{"state":"ok"}`,
		"bad time":            `{"state":"ok","checked_at":"yesterday"}`,
		"reason without fail": `{"state":"ok","checked_at":"2026-12-24T06:00:00Z","reason":"write_failed"}`,
		"fail without reason": `{"state":"failed","checked_at":"2026-12-24T06:00:00Z","since":"2026-12-24T05:00:00Z"}`,
		"fail without since":  `{"state":"failed","checked_at":"2026-12-24T06:00:00Z","reason":"write_failed"}`,
		"unknown reason":      `{"state":"failed","checked_at":"2026-12-24T06:00:00Z","since":"2026-12-24T05:00:00Z","reason":"<script>"}`,
		"bad application":     `{"state":"ok","checked_at":"2026-12-24T06:00:00Z","bare":["../x"]}`,
	} {
		if _, err := ParseDocsStatus([]byte(bad)); err == nil {
			t.Errorf("%s was taken", name)
		}
	}
}
