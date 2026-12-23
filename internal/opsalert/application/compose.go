package application

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"go.idp.xyz/idp-gateway/internal/opsalert/domain"
)

// MaxMessageBytes 是一条 markdown 消息的字节上限（企业微信「消息推送配置说明」，2025-08-07 的版本：最长不超过 4096 个字节，UTF-8）。
const MaxMessageBytes = 4096

// maxDailyList 是小结里最多列几件没解决的事。
const maxDailyList = 10

// 企业微信的 markdown 只有三种字色：info 绿、comment 灰、warning 橙红。
func colour(name, s string) string { return `<font color="` + name + `">` + s + `</font>` }

func badge(n domain.Notice) string {
	switch {
	case n.Change == domain.ChangeOver:
		return colour("info", "已恢复")
	case n.Change == domain.ChangeStill:
		return colour("warning", "仍要处理")
	case n.Item.Severity == domain.SeverityAction:
		return colour("warning", "要处理")
	}
	return colour("comment", "要留意")
}

func entry(n domain.Notice, now time.Time) string {
	loc := now.Location()
	t := domain.TextOf(n.Item, loc)
	var b strings.Builder
	if n.Change == domain.ChangeOver {
		fmt.Fprintf(&b, "%s **%s**\n> %s", badge(n), t.Over, colour("comment", "前后 "+strings.TrimSpace(domain.Span(n.Ended.Sub(n.Since)))+"，"+domain.Clock(n.Ended, loc)+" 起恢复"))
		if n.Late {
			fmt.Fprintf(&b, "\n> 当时没能发出提醒：%s", t.Title)
		}
		return b.String()
	}
	fmt.Fprintf(&b, "%s **%s**", badge(n), t.Title)
	for _, line := range t.List {
		b.WriteString("\n> " + line)
	}
	if t.Why != "" {
		b.WriteString("\n> " + t.Why)
	}
	from := "从 " + domain.Clock(n.Since, loc) + " 开始"
	if n.AtLeast {
		from = "不晚于 " + domain.Clock(n.Since, loc) + " 开始"
	}
	if lasted := now.Sub(n.Since); lasted >= time.Minute {
		from += "，已经 " + strings.TrimSpace(domain.Span(lasted))
	}
	b.WriteString("\n> " + colour("comment", from))
	return b.String()
}

func link(consoleURL string) string {
	if consoleURL == "" {
		return ""
	}
	return "\n\n[打开控制台](" + consoleURL + ")"
}

// composeNotices 把该说的拼成一条消息，返回放进去了前几件；放不下的留给下一条。
func composeNotices(due []domain.Notice, now time.Time, consoleURL string) (string, int) {
	// 开头一行和「还有几件」最多占这么多。
	const reserve = 200
	room := MaxMessageBytes - reserve - len(link(consoleURL))
	var parts []string
	size := 0
	for _, n := range due {
		e := entry(n, now)
		if len(parts) == 0 {
			e = cut(e, room)
		}
		if size+len(e)+2 > room && len(parts) > 0 {
			break
		}
		parts = append(parts, e)
		size += len(e) + 2
	}
	used := len(parts)
	msg := heading(due[:used]) + "\n\n" + strings.Join(parts, "\n\n")
	if left := len(due) - used; left > 0 {
		msg += fmt.Sprintf("\n\n还有 %d 件，接着发。", left)
	}
	return cut(msg+link(consoleURL), MaxMessageBytes), used
}

func heading(notices []domain.Notice) string {
	var action, watch, over int
	for _, n := range notices {
		switch {
		case n.Change == domain.ChangeOver:
			over++
		case n.Item.Severity == domain.SeverityAction:
			action++
		default:
			watch++
		}
	}
	var said []string
	for _, c := range []struct {
		n    int
		what string
	}{{action, "要处理"}, {watch, "要留意"}, {over, "恢复了"}} {
		if c.n > 0 {
			said = append(said, fmt.Sprintf("%d 件%s", c.n, c.what))
		}
	}
	return "### 网关：" + strings.Join(said, "，")
}

// composeDaily 是每天一条的小结。没有事也发：哪天没收到，就知道是告警程序自己停了。
func composeDaily(s *domain.State, hello bool, pools []string, dailyAt string, now time.Time, consoleURL string) string {
	open := s.Open()
	var b strings.Builder
	if hello {
		b.WriteString("### 网关告警已接上\n\n")
	} else {
		b.WriteString("### 网关每日小结 " + now.Format("01-02") + "\n\n")
	}
	switch {
	case s.Blind:
		b.WriteString(colour("warning", "运维控制台没有在更新状态") + "，现在的情况不知道。\n")
	case len(open) == 0:
		b.WriteString(colour("info", "现在没有要处理的事。") + "\n")
	default:
		fmt.Fprintf(&b, "现在有 %d 件没解决：\n", len(open))
		for n, item := range open {
			if n == maxDailyList {
				fmt.Fprintf(&b, "> 另外还有 %d 件\n", len(open)-maxDailyList)
				break
			}
			b.WriteString("> " + badge(domain.Notice{Item: item}) + " " + domain.TextOf(item, now.Location()).Title + "\n")
		}
	}
	if !hello {
		fmt.Fprintf(&b, "> 上一次小结以来：新出现 %d 件，恢复 %d 件", s.Raised, s.Cleared)
		if s.Failures > 0 {
			fmt.Fprintf(&b, "，有 %d 次没发出去", s.Failures)
		}
		b.WriteString("\n")
	}
	if len(pools) > 0 {
		fmt.Fprintf(&b, "> 看着 %d 个池\n", len(pools))
	}
	b.WriteString("\n" + colour("comment", "每天 "+dailyAt+" 发一条小结。哪天没收到，就是告警程序自己停了，要上机器看。"))
	return cut(b.String()+link(consoleURL), MaxMessageBytes)
}

// TestMessage 是 --test 发的那一条。
func TestMessage(now time.Time, consoleURL string) string {
	return "### 网关告警：测试\n\n这是一条测试消息，收到它说明告警送得到这里。网关没有出事。\n> " +
		colour("comment", domain.Clock(now, now.Location())) + link(consoleURL)
}

// cut 把一段文字切到不超过 max 字节，不切断一个字；切过的末尾是省略号。
func cut(s string, max int) string {
	if len(s) <= max {
		return s
	}
	const more = "…"
	end := max - len(more)
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end] + more
}
