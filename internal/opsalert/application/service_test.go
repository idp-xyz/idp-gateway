package application

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"go.idp.xyz/idp-gateway/internal/opsalert/domain"
)

// world 是一个假的外面：时刻、控制台的文件、存下来的状态、群里收到的消息。
type world struct {
	now     time.Time
	items   []domain.Item
	silent  bool // 控制台不再写
	written time.Time
	missing bool

	stored   []byte
	storeErr error

	sent    []string
	sentAt  []time.Time
	sendErr error
	tries   int
}

func (w *world) Now() time.Time { return w.now }

func (w *world) Read() (domain.Report, error) {
	if w.missing {
		return domain.Report{}, errors.New("no such file")
	}
	if !w.silent {
		w.written = w.now
	}
	return domain.Report{V: 1, WrittenAt: w.written, Pools: []string{"ingress", "sfintl"}, Items: w.items}, nil
}

func (w *world) Load() (domain.State, error) {
	if w.stored == nil {
		return domain.NewState(), nil
	}
	var s domain.State
	err := json.Unmarshal(w.stored, &s)
	return s, err
}

func (w *world) Save(s domain.State) error {
	if w.storeErr != nil {
		return w.storeErr
	}
	w.stored, _ = json.Marshal(s)
	return nil
}

func (w *world) Send(_ context.Context, message string) error {
	w.tries++
	if w.sendErr != nil {
		return w.sendErr
	}
	w.sent, w.sentAt = append(w.sent, message), append(w.sentAt, w.now)
	return nil
}

func (w *world) start(t *testing.T) *Service {
	t.Helper()
	s, err := New(Config{Source: w, Store: w, Sender: w, Clock: w, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Policy:     domain.Policy{Hold: time.Minute, ClearAfter: 5 * time.Minute, Repeat: 4 * time.Hour},
		StaleAfter: 2 * time.Minute, DailyAt: "09:00", ConsoleURL: "https://gw.example/ops/"})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// run 走 d 那么久，15 秒看一次。
func (w *world) run(s *Service, d time.Duration) {
	for end := w.now.Add(d); w.now.Before(end); w.now = w.now.Add(15 * time.Second) {
		s.Tick(context.Background())
	}
}

// firstInstall 是 12-23 十点，从来没跑过。
func firstInstall() *world {
	return &world{now: time.Date(2026, 12, 23, 10, 0, 0, 0, time.FixedZone("CST", 8*3600))}
}

// newWorld 是早就装好、今天的小结已经发过的。
func newWorld() *world {
	w := firstInstall()
	s := domain.NewState()
	s.Greeted, s.LastDaily = true, "2026-12-23"
	w.stored, _ = json.Marshal(s)
	return w
}

var down = domain.Item{Kind: "limiter_unreachable", Pool: "ingress", Severity: domain.SeverityAction}

func TestAProblemReachesTheGroupOnceAndSoDoesItsEnd(t *testing.T) {
	w := newWorld()
	s := w.start(t)
	w.items = []domain.Item{down}
	w.run(s, 30*time.Minute)
	if len(w.sent) != 1 || !strings.Contains(w.sent[0], "ingress：限流服务没有回应") || !strings.Contains(w.sent[0], "1 件要处理") ||
		!strings.Contains(w.sent[0], "[打开控制台](https://gw.example/ops/)") {
		t.Fatalf("sent: %q", w.sent)
	}
	w.items = nil
	w.run(s, 30*time.Minute)
	if len(w.sent) != 2 || !strings.Contains(w.sent[1], "已恢复") || !strings.Contains(w.sent[1], "限流服务又有回应了") {
		t.Fatalf("sent: %q", w.sent)
	}
}

func TestARestartDoesNotRepeatWhatWasSaid(t *testing.T) {
	w := newWorld()
	w.items = []domain.Item{down}
	w.run(w.start(t), 5*time.Minute)
	for range 10 {
		w.run(w.start(t), 2*time.Minute)
	}
	if len(w.sent) != 1 {
		t.Fatalf("sent %d messages: %q", len(w.sent), w.sent)
	}
}

func TestAFailedSendIsRetriedWithGrowingPausesAndNothingIsLost(t *testing.T) {
	w := newWorld()
	s := w.start(t)
	w.items, w.sendErr = []domain.Item{down}, errors.New("errcode 45009")
	w.run(s, time.Hour)
	// 30 秒、1、2、4、8、10、10… 分钟：一小时里八九次，不是 240 次。
	if w.tries < 6 || w.tries > 12 {
		t.Fatalf("%d attempts in an hour", w.tries)
	}
	// 事情在发成之前就过去了：补一句，写明当时没发出去。
	w.items = nil
	w.run(s, 10*time.Minute)
	w.sendErr = nil
	w.run(s, 15*time.Minute)
	if len(w.sent) != 1 || !strings.Contains(w.sent[0], "当时没能发出提醒：ingress：限流服务没有回应") {
		t.Fatalf("sent: %q", w.sent)
	}
}

func TestTheConsoleGoingSilentIsItselfAnAlert(t *testing.T) {
	for name, stop := range map[string]func(*world){
		"the file stays old":  func(w *world) { w.silent = true },
		"the file is missing": func(w *world) { w.missing = true },
		"the clock of the file is far ahead": func(w *world) {
			w.silent, w.written = true, w.now.Add(24*time.Hour)
		},
	} {
		w := newWorld()
		s := w.start(t)
		w.run(s, 5*time.Minute)
		stop(w)
		began := w.now
		w.run(s, 10*time.Minute)
		if len(w.sent) != 1 || !strings.Contains(w.sent[0], "运维控制台没有在更新网关的状态") {
			t.Fatalf("%s: sent %q", name, w.sent)
		}
		if late := w.sentAt[0].Sub(began); late > 4*time.Minute {
			t.Errorf("%s: said after %s", name, late)
		}
		w.silent, w.missing = false, false
		w.run(s, 10*time.Minute)
		if len(w.sent) != 2 || !strings.Contains(w.sent[1], "又在更新网关的状态了") {
			t.Fatalf("%s: sent %q", name, w.sent)
		}
	}
}

func TestAfterABootTheConsoleGetsTimeToStart(t *testing.T) {
	w := newWorld()
	w.run(w.start(t), 5*time.Minute)
	w.now = w.now.Add(3 * time.Hour) // 机器关了三小时，文件是三小时前的
	w.silent = true
	s := w.start(t)
	w.run(s, 90*time.Second)
	w.silent = false
	w.run(s, 10*time.Minute)
	if len(w.sent) != 0 {
		t.Fatalf("sent: %q", w.sent)
	}
}

func TestTheDailySummaryComesOnceADayEvenWhenAllIsWell(t *testing.T) {
	w := newWorld()
	s := w.start(t)
	w.run(s, 10*time.Hour)
	if len(w.sent) != 0 {
		t.Fatalf("a second summary on the same day: %q", w.sent)
	}
	w.run(s, 13*time.Hour+2*time.Minute) // 到第二天 09:02
	if len(w.sent) != 1 || !strings.Contains(w.sent[0], "每日小结 12-24") || !strings.Contains(w.sent[0], "现在没有要处理的事") ||
		!strings.Contains(w.sent[0], "看着 2 个池") || !strings.Contains(w.sent[0], "哪天没收到") {
		t.Fatalf("sent: %q", w.sent)
	}
	s = w.start(t) // 重启不重发
	w.items = []domain.Item{down}
	w.run(s, 24*time.Hour)
	last := w.sent[len(w.sent)-1]
	if !strings.Contains(last, "每日小结 12-25") || !strings.Contains(last, "现在有 1 件没解决") || !strings.Contains(last, "ingress：限流服务没有回应") ||
		!strings.Contains(last, "新出现 1 件，恢复 0 件") {
		t.Fatalf("last: %q", last)
	}
	n := 0
	for _, m := range w.sent {
		if strings.Contains(m, "每日小结") {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("%d summaries in two days", n)
	}
}

// 装好之后群里要有一声，而且是跑着的单元自己发的；只有一声，也不和当天的小结重复。
func TestTheFirstStartSaysThatItWorksOnce(t *testing.T) {
	w := firstInstall()
	w.items = []domain.Item{down}
	w.sendErr = errors.New("HTTP status 500")
	w.run(w.start(t), 3*time.Minute) // 头三分钟发不出去，又重启了：那一声不会丢
	w.sendErr = nil
	for range 3 {
		w.run(w.start(t), 10*time.Minute)
	}
	if len(w.sent) != 2 || !strings.Contains(w.sent[0], "限流服务没有回应") || !strings.Contains(w.sent[1], "网关告警已接上") ||
		!strings.Contains(w.sent[1], "现在有 1 件没解决") || !strings.Contains(w.sent[1], "看着 2 个池") {
		t.Fatalf("sent: %q", w.sent)
	}
	w.items = nil
	w.run(w.start(t), 22*time.Hour) // 到第二天八点多
	for _, m := range w.sent {
		if strings.Contains(m, "每日小结") {
			t.Fatalf("a summary on the day of the first message: %q", m)
		}
	}
}

func TestAStormStaysFarBelowTheRobotsLimitAndEveryMessageFits(t *testing.T) {
	w := newWorld()
	s := w.start(t)
	for i := range 60 {
		w.items = append(w.items, domain.Item{Kind: "pool_not_whole", Pool: fmt.Sprintf("pool-%02d", i), Severity: domain.SeverityAction,
			Facts: map[string]any{"condition": "down", "unrepaired_attempts": 3.0}})
	}
	w.run(s, 20*time.Minute)
	all := strings.Join(w.sent, "")
	for i := range 60 {
		if strings.Count(all, fmt.Sprintf("pool-%02d：", i)) != 1 {
			t.Errorf("pool-%02d is not there exactly once", i)
		}
	}
	for n, m := range w.sent {
		if len(m) > MaxMessageBytes || !utf8.ValidString(m) {
			t.Errorf("message %d: %d bytes, valid UTF-8 %t", n, len(m), utf8.ValidString(m))
		}
		in := 0
		for _, at := range w.sentAt[n:] {
			if at.Sub(w.sentAt[n]) < time.Minute {
				in++
			}
		}
		if in > 6 {
			t.Errorf("%d messages within a minute", in)
		}
	}
	if !strings.Contains(w.sent[0], "件，接着发") {
		t.Errorf("the first message does not say that more follow: %q", w.sent[0])
	}
}

func TestQuickRestartsCannotSendFasterThanTheGap(t *testing.T) {
	w := newWorld()
	w.sendErr = nil
	for i := range 40 {
		w.items = append(w.items, domain.Item{Kind: "pool_not_whole", Pool: fmt.Sprintf("p%02d", i), Severity: domain.SeverityAction})
	}
	w.run(w.start(t), time.Minute)
	for range 120 { // 每秒重启一次，两分钟
		w.start(t).Tick(context.Background())
		w.now = w.now.Add(time.Second)
	}
	for n := range w.sentAt {
		in := 0
		for _, at := range w.sentAt[n:] {
			if at.Sub(w.sentAt[n]) < time.Minute {
				in++
			}
		}
		if in > 7 {
			t.Fatalf("%d messages within a minute", in)
		}
	}
}

func TestItDoesNotStartWhenItCannotRemember(t *testing.T) {
	w := newWorld()
	w.storeErr = errors.New("read-only file system")
	if _, err := New(Config{Source: w, Store: w, Sender: w, Clock: w, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), DailyAt: "09:00"}); err == nil {
		t.Fatal("started without a place to keep what was said")
	}
}

func TestCutNeverSplitsACharacter(t *testing.T) {
	s := strings.Repeat("网关a", 100)
	for max := 3; max < 60; max++ {
		if got := cut(s, max); len(got) > max || !utf8.ValidString(got) {
			t.Fatalf("max %d: %d bytes, %q", max, len(got), got)
		}
	}
	if cut("短", 100) != "短" {
		t.Fatal("a short text was changed")
	}
}
