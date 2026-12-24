package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/opsalert/adapters/files"
	"go.idp.xyz/idp-gateway/internal/opsalert/domain"
	consolefiles "go.idp.xyz/idp-gateway/internal/opsconsole/adapters/files"
	console "go.idp.xyz/idp-gateway/internal/opsconsole/application"
)

const testKey = "00000000-test-key-not-real"

// 控制台给出的每一种情况，用它真的会带的事实。控制台加了一种而这里没有，下面的测试就不过。
var examples = map[console.Kind]map[string]any{
	console.KindKeeperDown:        {"last_reachable_at": "2026-12-23T02:00:00Z"},
	console.KindKeeperStalled:     {"seconds_since_last_look": 900, "threshold_seconds": 600, "last_look_at": "2026-12-23T02:00:00Z"},
	console.KindKeeperLookFailing: {},
	console.KindPoolNotWhole:      {"condition": "down", "busy": false, "unrepaired_attempts": 3},
	console.KindPoolNotConfirmed:  {"outcome": "UNKNOWN"},
	console.KindPoolRestartPend:   {"last_reconcile_at": "2026-12-23T02:00:00Z"},
	console.KindPoolBroughtBack:   {"total": 4, "window_seconds": 900, "increase_in_window": 2, "basis": "increase_in_window"},
	console.KindPoolSnapshotBack:  {"total": 1, "window_seconds": 900, "increase_in_window": 1, "basis": "increase_in_window"},
	console.KindKeeperStale:       {"look_interval_seconds": 15, "threshold_looks": 5, "seconds_since_last_look": 120},
	console.KindUpstreamUnfollow:  {"count": 2},
	console.KindTendedDown:        {"services": []string{"gateway-limiter", "jwks"}},
	console.KindCertExpiring: {"certificates": []map[string]any{{"file": "gateway.crt", "days_left": 5, "expired": false},
		{"file": "ca.crt", "days_left": -1, "expired": true}}},
	console.KindCertsUnreadable:   {"directory_unreadable": false, "files": []string{"gateway.crt"}},
	console.KindLimiterDown:       {},
	console.KindLimiterLoadFailed: {"limits_version": "v3", "at": "2026-12-23T02:00:00Z"},
	console.KindBlocksStale:       {"count": 2, "older_than_days": 7, "active_blocks": 5},
	console.KindLogCollectionDown: {"marker": "stale", "pools": []string{"ingress"}, "stale_after_seconds": 120, "last_alive_at": "2026-12-23T02:00:00Z", "seconds_since_alive": 300},
	console.KindBackendErrors:     {"window_seconds": 900, "min_requests": 20, "backends": []map[string]any{{"backend": "shop", "forwarded": 120, "errors": 40, "ratio": 0.333}}},
	console.KindDocsStale:         {"pool": "ingress", "problem": "failed", "reason": "openapi_unreadable", "app": "shop", "release": 20},
}

// throughTheFile 走真的路：控制台的写法写，告警程序的读法读。
func throughTheFile(t *testing.T, items []console.AttentionItem, now time.Time) domain.Report {
	t.Helper()
	path := filepath.Join(t.TempDir(), "attention.json")
	report := console.OverviewReport{Pools: []console.PoolOverview{{Name: "ingress"}, {Name: "sfintl"}}, Attention: items}
	if err := consolefiles.NewAttentionFile(path).Write(report, now); err != nil {
		t.Fatal(err)
	}
	got, err := files.Attention{Path: path}.Read()
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestEveryKindTheConsoleReportsHasWordsHereAndNoneUsesInsideTalk(t *testing.T) {
	var items []console.AttentionItem
	for _, kind := range console.AllKinds {
		facts, ok := examples[kind]
		if !ok {
			t.Fatalf("no example for %s: add one, and its words in internal/opsalert/domain/texts.go", kind)
		}
		item := console.AttentionItem{Kind: kind, Pool: "ingress", Severity: console.SeverityAction, Since: "2026-12-23T01:00:00Z", Facts: map[string]any{
			// 控制台以后多带了什么，也不许跟着消息出去。
			"subject": "caller-7f3a", "tenant": "tenant-secret", "token": "eyJhbGciOi", "ip": "203.0.113.9", "body": "order 12345",
		}}
		for k, v := range facts {
			item.Facts[k] = v
		}
		items = append(items, item)
	}
	now := time.Date(2026, 12, 23, 2, 30, 0, 0, time.UTC)
	report := throughTheFile(t, items, now)
	if !report.WrittenAt.Equal(now) || !slices.Equal(report.Pools, []string{"ingress", "sfintl"}) || len(report.Items) != len(console.AllKinds) {
		t.Fatalf("read back: %+v", report)
	}
	known := domain.Known()
	for _, item := range report.Items {
		if !slices.Contains(known, item.Kind) {
			t.Errorf("%s has no words", item.Kind)
			continue
		}
		text := domain.TextOf(item, time.UTC)
		said := strings.Join(append([]string{text.Title, text.Why, text.Over}, text.List...), "\n")
		if text.Title == "" || text.Over == "" || (text.Why == "" && len(text.List) == 0) || text.Title == text.Over {
			t.Errorf("%s: incomplete: %+v", item.Kind, text)
		}
		for _, word := range []string{"看守", "桶", "对账", "判定编号", "%!", "caller-7f3a", "tenant-secret", "eyJ", "203.0.113", "12345"} {
			if strings.Contains(said, word) {
				t.Errorf("%s says %q: %s", item.Kind, word, said)
			}
		}
	}
	// 反过来：这里有而控制台没有的，只许是告警程序自己的那一种。
	for _, kind := range known {
		if kind != domain.KindConsoleSilent && !slices.Contains(console.AllKinds, console.Kind(kind)) {
			t.Errorf("%s has words here and the console no longer reports it", kind)
		}
	}
}

func TestTheFactsReadHereAreOnesTheConsoleWrites(t *testing.T) {
	read := func(path string) string {
		raw, err := os.ReadFile(filepath.Join("../..", path))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	writer := read("internal/opsconsole/application/attention.go") + read("internal/opsconsole/application/docs.go")
	reader := read("internal/opsalert/domain/texts.go") + read("internal/opsalert/domain/report.go")
	names := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?:Facts|\bc|\bb|bad\[0\])\["(\w+)"\]|fieldsOf\([^,]+, "(\w+)"\)`).FindAllStringSubmatch(reader, -1) {
		names[m[1]+m[2]] = true
	}
	delete(names, "last_written_at") // 告警程序自己的那一种
	if len(names) < 15 {
		t.Fatalf("found only %d fact names; the pattern no longer fits the source", len(names))
	}
	for name := range names {
		if !strings.Contains(writer, `"`+name+`"`) {
			t.Errorf("the console never writes the fact %q", name)
		}
	}
	if console := consolefiles.AttentionVersion; console != domain.ReportVersion {
		t.Errorf("the console writes format %d, this program reads %d", console, domain.ReportVersion)
	}
}

// group 是假的机器人：记下收到的消息。
type group struct {
	*httptest.Server
	mu   sync.Mutex
	got  []string
	code int
}

func newGroup(t *testing.T) *group {
	g := &group{}
	g.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Markdown struct{ Content string }
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.code == 0 && r.URL.Query().Get("key") == testKey {
			g.got = append(g.got, body.Markdown.Content)
		}
		fmt.Fprintf(w, `{"errcode":%d,"errmsg":"x"}`, g.code)
	}))
	t.Cleanup(g.Close)
	return g
}

func (g *group) messages() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.got)
}

func (g *group) address(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "webhook")
	if err := os.WriteFile(path, []byte(g.URL+"/cgi-bin/webhook/send?key="+testKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

type output struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (o *output) Write(p []byte) (int, error) { o.mu.Lock(); defer o.mu.Unlock(); return o.b.Write(p) }
func (o *output) String() string              { o.mu.Lock(); defer o.mu.Unlock(); return o.b.String() }

func TestTheTestFlagSendsOneMessageAndSaysWhenItCannot(t *testing.T) {
	g, dir := newGroup(t), t.TempDir()
	args := []string{"--webhook-file", g.address(t, dir), "--console-url", "https://gw.example/ops/", "--test"}
	var out output
	if code := run(context.Background(), args, &out, &out); code != exitOK {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	if got := g.messages(); len(got) != 1 || !strings.Contains(got[0], "测试") {
		t.Fatalf("%q", got)
	}
	g.code = 93000
	if code := run(context.Background(), args, &out, &out); code != exitError || !strings.Contains(out.String(), "errcode 93000") {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	g.Close()
	if code := run(context.Background(), args, &out, &out); code != exitError {
		t.Fatalf("exit %d", code)
	}
	if strings.Contains(out.String(), testKey) {
		t.Fatalf("the key is in the output: %s", out.String())
	}
}

func TestTheRunningProgramAnnouncesWhatTheConsoleWrote(t *testing.T) {
	g, dir := newGroup(t), t.TempDir()
	attention := filepath.Join(dir, "attention.json")
	report := console.OverviewReport{Pools: []console.PoolOverview{{Name: "ingress"}}, Attention: []console.AttentionItem{
		{Kind: console.KindLimiterDown, Pool: "ingress", Severity: console.SeverityAction, Facts: map[string]any{}}}}
	if err := consolefiles.NewAttentionFile(attention).Write(report, time.Now()); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(attention); err != nil || info.Mode().Perm() != 0o640 {
		t.Fatalf("%v %v", info.Mode(), err)
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	args := []string{"--webhook-file", g.address(t, dir), "--attention-file", attention, "--state-file", filepath.Join(dir, "state.json"), "--hold", "0"}
	var out output
	done := make(chan int, 1)
	go func() { done <- run(ctx, args, &out, &out) }()
	for deadline := time.Now().Add(10 * time.Second); len(g.messages()) == 0 && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
	}
	stop()
	if code := <-done; code != exitOK {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	if got := g.messages(); len(got) != 1 || !strings.Contains(got[0], "ingress：限流服务没有回应") {
		t.Fatalf("%q", got)
	}
	if strings.Contains(out.String(), testKey) || strings.Contains(out.String(), "webhook/send") {
		t.Fatalf("the address is in the log: %s", out.String())
	}
	// 再起一次：说过的不再说。
	ctx, stop = context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer stop()
	if code := run(ctx, args, &out, &out); code != exitOK || len(g.messages()) != 1 {
		t.Fatalf("exit %d, %d messages", code, len(g.messages()))
	}
}

func TestBadOptionsAreRefusedWithoutShowingTheAddress(t *testing.T) {
	dir := t.TempDir()
	good := []string{"--webhook-file", "w", "--attention-file", "a", "--state-file", "s"}
	address := "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=" + testKey
	for name, args := range map[string][]string{
		"nothing":             {},
		"no state file":       {"--webhook-file", "w", "--attention-file", "a"},
		"an address as path":  {"--webhook-file", address, "--test"},
		"an address as arg":   append(slices.Clone(good), address),
		"a wrong time":        append(slices.Clone(good), "--daily-at", "9:00"),
		"too often":           append(slices.Clone(good), "--every", "1s"),
		"repeat every minute": append(slices.Clone(good), "--repeat", "1m"),
		"a wrong link":        append(slices.Clone(good), "--console-url", "gw.example"),
	} {
		var out output
		if code := run(context.Background(), args, &out, &out); code != exitUsage {
			t.Errorf("%s: exit %d: %s", name, code, out.String())
		}
		if strings.Contains(out.String(), testKey) {
			t.Errorf("%s: the key is in the output: %s", name, out.String())
		}
	}
	loose := filepath.Join(dir, "webhook")
	if err := os.WriteFile(loose, []byte(address), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(loose, 0o644); err != nil {
		t.Fatal(err)
	}
	var out output
	if code := run(context.Background(), []string{"--webhook-file", loose, "--test"}, &out, &out); code != exitError || !strings.Contains(out.String(), "0600 or 0640") {
		t.Errorf("a file everyone can read: exit %d: %s", code, out.String())
	}
}
