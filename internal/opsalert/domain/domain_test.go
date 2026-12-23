package domain

import (
	"strings"
	"testing"
	"time"
)

var (
	t0     = time.Date(2026, 12, 23, 2, 0, 0, 0, time.UTC)
	policy = Policy{Hold: time.Minute, ClearAfter: 5 * time.Minute, Repeat: 4 * time.Hour}
)

func at(d time.Duration) time.Time { return t0.Add(d) }

func limiterDown(sev Severity) Item {
	return Item{Kind: "limiter_unreachable", Pool: "ingress", Severity: sev}
}

func erring(names ...string) Item {
	var list []any
	for _, n := range names {
		list = append(list, map[string]any{"backend": n, "forwarded": 100.0, "errors": 30.0, "ratio": 0.3})
	}
	return Item{Kind: "backend_errors", Pool: "ingress", Severity: SeverityAction, Facts: map[string]any{"window_seconds": 900.0, "backends": list}}
}

// step 看一眼，说掉所有该说的，返回说了什么。
func step(s *State, now time.Time, items ...Item) []Change {
	s.Observe(items, false, now, policy)
	var out []Change
	for _, n := range s.Due(now, policy) {
		out = append(out, n.Change)
		s.Confirm(n, now)
	}
	return out
}

func want(t *testing.T, what string, got []Change, expected ...Change) {
	t.Helper()
	if len(got) != len(expected) {
		t.Fatalf("%s: got %v, want %v", what, got, expected)
	}
	for i := range got {
		if got[i] != expected[i] {
			t.Fatalf("%s: got %v, want %v", what, got, expected)
		}
	}
}

func TestAProblemIsAnnouncedOnceAfterTheHoldAndAgainWhenItIsOver(t *testing.T) {
	s := NewState()
	want(t, "first sight", step(&s, at(0), limiterDown(SeverityAction)))
	want(t, "still inside the hold", step(&s, at(45*time.Second), limiterDown(SeverityAction)))
	want(t, "held", step(&s, at(time.Minute), limiterDown(SeverityAction)), ChangeNew)
	want(t, "said already", step(&s, at(2*time.Minute), limiterDown(SeverityAction)))
	want(t, "gone, not yet over", step(&s, at(3*time.Minute)))
	want(t, "gone for the whole time", step(&s, at(8*time.Minute)), ChangeOver)
	want(t, "nothing left", step(&s, at(9*time.Minute)))
	if len(s.Incidents) != 0 || s.Raised != 1 || s.Cleared != 1 {
		t.Fatalf("state after: %+v", s)
	}
}

func TestABlipIsNotAnnounced(t *testing.T) {
	s := NewState()
	want(t, "seen", step(&s, at(0), limiterDown(SeverityAction)))
	want(t, "gone", step(&s, at(15*time.Second)))
	want(t, "forgotten", step(&s, at(6*time.Minute)))
	if len(s.Incidents) != 0 {
		t.Fatalf("a blip is still tracked: %+v", s.Incidents)
	}
}

func TestSomethingThatComesAndGoesIsStillAnnouncedAndOnlyOnce(t *testing.T) {
	s := NewState()
	said := 0
	for i := range 40 { // 十分钟，15 秒一次，时有时无
		var items []Item
		if i%2 == 0 {
			items = append(items, limiterDown(SeverityAction))
		}
		said += len(step(&s, at(time.Duration(i)*15*time.Second), items...))
	}
	if said != 1 {
		t.Fatalf("said %d times, want 1", said)
	}
}

func TestARiseInSeverityIsAnnouncedAndADropIsNot(t *testing.T) {
	s := NewState()
	step(&s, at(0), limiterDown(SeverityWatch))
	want(t, "watch", step(&s, at(time.Minute), limiterDown(SeverityWatch)), ChangeNew)
	want(t, "rise, inside the hold", step(&s, at(2*time.Minute), limiterDown(SeverityAction)))
	want(t, "rise", step(&s, at(3*time.Minute), limiterDown(SeverityAction)), ChangeWorse)
	want(t, "drop", step(&s, at(4*time.Minute), limiterDown(SeverityWatch)))
	want(t, "back up soon: the same thing", step(&s, at(6*time.Minute), limiterDown(SeverityAction)))
	want(t, "still up", step(&s, at(8*time.Minute), limiterDown(SeverityAction)))
	step(&s, at(9*time.Minute), limiterDown(SeverityWatch))
	want(t, "down long enough", step(&s, at(15*time.Minute), limiterDown(SeverityWatch)))
	step(&s, at(16*time.Minute), limiterDown(SeverityAction))
	want(t, "up again", step(&s, at(17*time.Minute), limiterDown(SeverityAction)), ChangeWorse)
}

func TestAnotherBackendInTheSameProblemIsAnnounced(t *testing.T) {
	s := NewState()
	step(&s, at(0), erring("shop"))
	want(t, "the first", step(&s, at(time.Minute), erring("shop")), ChangeNew)
	want(t, "the second, inside the hold", step(&s, at(2*time.Minute), erring("shop", "orders")))
	want(t, "the second", step(&s, at(3*time.Minute), erring("shop", "orders")), ChangeWorse)
	want(t, "one leaves", step(&s, at(4*time.Minute), erring("shop")))
	step(&s, at(5*time.Minute), erring("shop", "orders"))
	want(t, "and is back: said before", step(&s, at(7*time.Minute), erring("shop", "orders")))
}

func TestOnlyWhatMustBeHandledIsRepeated(t *testing.T) {
	s := NewState()
	watch := Item{Kind: "blocks_stale", Pool: "ingress", Severity: SeverityWatch}
	step(&s, at(0), limiterDown(SeverityAction), watch)
	want(t, "both, the one to handle first", step(&s, at(time.Minute), limiterDown(SeverityAction), watch), ChangeNew, ChangeNew)
	want(t, "before the interval", step(&s, at(4*time.Hour), limiterDown(SeverityAction), watch))
	want(t, "after it", step(&s, at(4*time.Hour+time.Minute), limiterDown(SeverityAction), watch), ChangeStill)
	want(t, "and not at once again", step(&s, at(4*time.Hour+2*time.Minute), limiterDown(SeverityAction), watch))
}

func TestWhatCouldNotBeSentIsOwedEvenWhenItIsOver(t *testing.T) {
	s := NewState()
	s.Observe([]Item{limiterDown(SeverityAction)}, false, at(0), policy)
	s.Observe([]Item{limiterDown(SeverityAction)}, false, at(time.Minute), policy)
	if len(s.Due(at(time.Minute), policy)) != 1 { // 发送失败：没有 Confirm
		t.Fatal("nothing due")
	}
	s.Observe(nil, false, at(2*time.Minute), policy)
	s.Observe(nil, false, at(8*time.Minute), policy)
	due := s.Due(at(8*time.Minute), policy)
	if len(due) != 1 || due[0].Change != ChangeOver || !due[0].Late {
		t.Fatalf("due: %+v", due)
	}
}

func TestWhileTheConsoleIsSilentNothingElseIsConcluded(t *testing.T) {
	s := NewState()
	step(&s, at(0), limiterDown(SeverityAction))
	step(&s, at(time.Minute), limiterDown(SeverityAction))
	silent := Item{Kind: KindConsoleSilent, Severity: SeverityAction}
	for m := 2; m < 600; m++ { // 十个小时：既不说恢复，也不催
		s.Observe([]Item{silent}, true, at(time.Duration(m)*time.Minute), policy)
		for _, n := range s.Due(at(time.Duration(m)*time.Minute), policy) {
			if n.Item.Kind != KindConsoleSilent {
				t.Fatalf("minute %d: %+v", m, n)
			}
			s.Confirm(n, at(time.Duration(m)*time.Minute))
		}
	}
	// 控制台回来，那件事已经没有了：各自等 ClearAfter，再说恢复。
	want(t, "back", step(&s, at(600*time.Minute)))
	want(t, "both over", step(&s, at(606*time.Minute)), ChangeOver, ChangeOver)
}

func TestTheLogCollectionItemHasNoPoolAndIsToldApartByWhatItAffects(t *testing.T) {
	one := Item{Kind: "log_collection_down", Severity: SeverityWatch, Facts: map[string]any{"pools": []any{"a"}}}
	two := Item{Kind: "log_collection_down", Severity: SeverityWatch, Facts: map[string]any{"pools": []any{"b"}}}
	if one.Key() == two.Key() {
		t.Fatal("two collectors share one key")
	}
}

func TestAStateItCannotReadIsAnErrorNotAllClear(t *testing.T) {
	for _, bad := range []string{``, `{`, `{}`, `{"v":2,"written_at":"2026-12-23T00:00:00Z"}`, `{"v":1}`,
		`{"v":1,"written_at":"2026-12-23T00:00:00Z","attention":[{"kind":"","severity":"action"}]}`,
		`{"v":1,"written_at":"2026-12-23T00:00:00Z","attention":[{"kind":"keeper_down","severity":"loud"}]}`} {
		if r, err := ParseReport([]byte(bad)); err == nil {
			t.Errorf("%s was read as %+v", bad, r)
		}
	}
}

func TestNamesCannotBecomeMarkupMentionsOrLinks(t *testing.T) {
	item := Item{Kind: "certificate_expiring", Pool: "in<@all>gress", Severity: SeverityWatch, Facts: map[string]any{
		"certificates": []any{map[string]any{"file": "[x](http://evil)\n# big.crt", "days_left": 3.0}}}}
	text := TextOf(item, time.UTC)
	said := text.Title + strings.Join(text.List, "") + text.Over
	if strings.ContainsAny(said, "<>[]*`#@\n") {
		t.Fatalf("markup got through: %q", said)
	}
	if long := plain(strings.Repeat("长", 500)); len([]rune(long)) > maxName+1 {
		t.Fatalf("a long name is not shortened: %d", len([]rune(long)))
	}
}

func TestAKindItDoesNotKnowIsStillAnnounced(t *testing.T) {
	text := TextOf(Item{Kind: "something_new", Pool: "ingress", Severity: SeverityAction}, time.UTC)
	if !strings.Contains(text.Title, "ingress") || !strings.Contains(text.Title, "something_new") || text.Over == "" {
		t.Fatalf("%+v", text)
	}
}

func TestSpan(t *testing.T) {
	for d, want := range map[time.Duration]string{20 * time.Second: "不到 1 分钟 ", 3 * time.Minute: "3 分钟 ", 2 * time.Hour: "2 小时 ",
		125 * time.Minute: "2 小时 5 分钟 ", 72 * time.Hour: "3 天 ", 76 * time.Hour: "3 天 4 小时 "} {
		if got := Span(d); got != want {
			t.Errorf("%s: %q, want %q", d, got, want)
		}
	}
}
