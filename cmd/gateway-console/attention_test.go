package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const attentionPool = `[{"name":"egress-a","kind":"egress","keeper_metrics_url":"http://127.0.0.1:1/metrics","pki_dir":"$DIR"}]`

// 写给告警程序的状态文件（ADR-0037）：给了参数才写，写的是「需要处理」那一份。
func TestTheAttentionFileIsWrittenOnlyWhenAsked(t *testing.T) {
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	r := newRig(t, attentionPool, nil)
	service, _, err := assemble(r.opts, quiet)
	if err != nil {
		t.Fatal(err)
	}
	before := names(t, r.dir)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	sampleKeepers(ctx, service, "", quiet)
	cancel()
	if after := names(t, r.dir); after != before {
		t.Fatalf("without the option something was written: %s, before %s", after, before)
	}

	path := filepath.Join(r.dir, "attention.json")
	ctx, cancel = context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	sampleKeepers(ctx, service, path, quiet)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		V         int       `json:"v"`
		WrittenAt time.Time `json:"written_at"`
		Pools     []string  `json:"pools"`
		Attention []struct {
			Kind, Pool, Severity string
		} `json:"attention"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.V != 1 || time.Since(doc.WrittenAt) > time.Minute || len(doc.Pools) != 1 || doc.Pools[0] != "egress-a" {
		t.Fatalf("%s", raw)
	}
	found := false
	for _, a := range doc.Attention {
		found = found || (a.Kind == "keeper_down" && a.Pool == "egress-a" && a.Severity == "action")
	}
	if !found {
		t.Fatalf("the unreachable keeper is not in the file: %s", raw)
	}
	if strings.Contains(names(t, r.dir), ".tmp") {
		t.Fatalf("a temporary file is left: %s", names(t, r.dir))
	}
}

func TestAnAttentionFileThatCannotBeWrittenIsLoggedOnceAndHurtsNothing(t *testing.T) {
	r := newRig(t, attentionPool, nil)
	var out bytes.Buffer
	log := slog.New(slog.NewTextHandler(&out, nil))
	service, _, err := assemble(r.opts, log)
	if err != nil {
		t.Fatal(err)
	}
	look := attentionWriter(service, filepath.Join(r.dir, "nowhere", "attention.json"), log)
	for range 3 {
		look(context.Background())
	}
	if n := strings.Count(out.String(), "was not written"); n != 1 {
		t.Fatalf("logged %d times: %s", n, out.String())
	}
}

func names(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return strings.Join(out, " ")
}
