// Package application 是告警程序的用例：隔一阵看一眼控制台写的状态，该说的说一次，说不成就过一会儿再说。
package application

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"go.idp.xyz/idp-gateway/internal/opsalert/domain"
	"go.idp.xyz/idp-gateway/internal/opsalert/ports"
)

// minGap 是两条消息至少隔多久。企业微信一个机器人每分钟最多 20 条；每次看最多发一条、两条至少隔 10 秒，所以一分钟不超过 6 条，
// 重启也绕不过去（上一条的时刻记在状态里）。
const minGap = 10 * time.Second

// 发送失败之后隔多久再试：从 30 秒起每次加倍，最多 10 分钟。
const (
	firstRetry = 30 * time.Second
	maxRetry   = 10 * time.Minute
)

// Config 是装配进来的东西。
type Config struct {
	Source ports.Source
	Store  ports.Store
	Sender ports.Sender
	Clock  ports.Clock
	Log    *slog.Logger
	Policy domain.Policy
	// StaleAfter：控制台的状态文件多久没更新就算它停了。
	StaleAfter time.Duration
	// DailyAt 是每天发小结的时刻，"09:00" 这样，本机时间。
	DailyAt    string
	ConsoleURL string
}

// Service 是跑着的告警程序。只有一个 goroutine 用它。
type Service struct {
	Config
	state   domain.State
	saved   string
	started time.Time
	pools   []string
	lastBad string
	unsaved bool
}

// New 读回上次的状态并马上存一次：存不下就不该启动，否则每次重启都会把说过的再说一遍。
func New(c Config) (*Service, error) {
	if _, err := time.Parse("15:04", c.DailyAt); err != nil {
		return nil, fmt.Errorf("the daily time must look like 09:00, got %q", c.DailyAt)
	}
	state, err := c.Store.Load()
	if err != nil {
		c.Log.Error("the previous alert state is unusable; starting from an empty one, so open problems are announced again", "error", err.Error())
	}
	s := &Service{Config: c, state: state, started: c.Clock.Now()}
	if err := s.save(); err != nil {
		return nil, fmt.Errorf("cannot write the alert state: %w", err)
	}
	return s, nil
}

func day(t time.Time) string { return t.Format("2006-01-02") }

func (s *Service) pastDaily(now time.Time) bool { return now.Format("15:04") >= s.DailyAt }

// Tick 看一眼，最多发一条消息。
func (s *Service) Tick(ctx context.Context) {
	now := s.Clock.Now()
	s.observe(now)
	defer s.keep()
	due := s.state.Due(now, s.Policy)
	// 第一次装上，看满 StaleAfter 之后报一声：这条是跑着的单元自己发的，收到它才说明装好了（--test 不经过单元的沙箱）。
	hello := !s.state.Greeted && now.Sub(s.started) >= s.StaleAfter
	daily := s.state.Greeted && s.pastDaily(now) && s.state.LastDaily != day(now)
	if len(due) == 0 && !hello && !daily {
		return
	}
	if now.Before(s.state.RetryAt) || (now.Sub(s.state.LastSent) < minGap && !now.Before(s.state.LastSent)) {
		return
	}
	if len(due) == 0 {
		if !s.send(ctx, now, composeDaily(&s.state, hello, s.pools, s.DailyAt, now, s.ConsoleURL)) {
			return
		}
		s.Log.Info("summary sent", "first", hello)
		s.state.Greeted, s.state.Raised, s.state.Cleared, s.state.Failures = true, 0, 0, 0
		if s.pastDaily(now) {
			s.state.LastDaily = day(now)
		}
		return
	}
	message, used := composeNotices(due, now, s.ConsoleURL)
	if !s.send(ctx, now, message) {
		return
	}
	for _, n := range due[:used] {
		s.state.Confirm(n, now)
		s.Log.Info("alert sent", "change", string(n.Change), "kind", n.Item.Kind, "pool", n.Item.Pool, "severity", string(n.Item.Severity))
	}
}

// observe 读状态文件。读不到、读不懂、太久没更新（或时刻在很远的将来），都是「不知道」，不是「一切正常」。
func (s *Service) observe(now time.Time) {
	report, err := s.Source.Read()
	bad, last := "", ""
	switch {
	case err != nil:
		bad = err.Error()
	case now.Sub(report.WrittenAt) > s.StaleAfter, report.WrittenAt.Sub(now) > s.StaleAfter:
		bad, last = "the console has not written it for too long", report.WrittenAt.UTC().Format(time.RFC3339)
	}
	if bad != s.lastBad {
		if bad != "" {
			s.Log.Warn("the console state file is not usable", "error", bad)
		} else {
			s.Log.Info("the console state file is usable again")
		}
		s.lastBad = bad
	}
	if bad == "" {
		s.pools = report.Pools
		s.state.Observe(report.Items, false, now, s.Policy)
		return
	}
	// 刚启动时给控制台一点时间：开机后它要等登录用的密钥同步好才起来。
	if now.Sub(s.started) < s.StaleAfter {
		var items []domain.Item
		if inc := s.state.Incidents[domain.KindConsoleSilent+"|"]; inc != nil && inc.GoneSince.IsZero() {
			items = append(items, inc.Item)
		}
		s.state.Observe(items, true, now, s.Policy)
		return
	}
	item := domain.Item{Kind: domain.KindConsoleSilent, Severity: domain.SeverityAction, Facts: map[string]any{}}
	if last != "" {
		item.Since, item.Facts["last_written_at"] = last, last
	}
	s.state.Observe([]domain.Item{item}, true, now, s.Policy)
}

func (s *Service) send(ctx context.Context, now time.Time, message string) bool {
	s.state.LastSent = now
	s.keep()
	if err := s.Sender.Send(ctx, message); err != nil {
		wait := maxRetry
		if n := s.state.FailedInARow; n < 5 {
			wait = min(firstRetry<<n, maxRetry)
		}
		s.state.FailedInARow++
		s.state.Failures++
		s.state.RetryAt = now.Add(wait)
		s.Log.Error("alert not sent, trying again later", "error", err.Error(), "failed_in_a_row", s.state.FailedInARow, "retry_in", wait.String())
		return false
	}
	s.state.FailedInARow, s.state.RetryAt = 0, time.Time{}
	return true
}

// keep 存状态。运行中存不下也照样提醒，只记一条日志（接连存不下只记第一次）。
func (s *Service) keep() {
	err := s.save()
	if err != nil && !s.unsaved {
		s.Log.Error("cannot write the alert state; after a restart the same problems may be announced again", "error", err.Error())
	}
	s.unsaved = err != nil
}

// save 只在有变化时写。
func (s *Service) save() error {
	raw, err := json.Marshal(s.state)
	if err != nil {
		return err
	}
	if string(raw) == s.saved {
		return nil
	}
	if err := s.Store.Save(s.state); err != nil {
		return err
	}
	s.saved = string(raw)
	return nil
}
