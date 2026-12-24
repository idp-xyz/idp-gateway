package domain

import (
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"
)

// Text 是一件事说给人听的话。Title 说出了什么事，Why 说后果和从哪里查起，List 是几个对象各自的情况，Over 是过去之后说的那一句。
type Text struct {
	Title string
	Why   string
	List  []string
	Over  string
}

// KindConsoleSilent 是告警程序自己加的一种：控制台没有在更新状态文件。别的种类都来自控制台。
const KindConsoleSilent = "console_silent"

// maxList 是一件事里最多列几个对象，maxName 是一个名字最多几个字：一条消息有字节上限，名字来自机器上的配置和文件名。
const (
	maxList = 5
	maxName = 64
)

// 每一种情况的话。意思与控制台页面上的相同（console/src/wording.ts），说法不用内部的叫法：
// 池旁边那个自动拉起容器、核对配置的进程，这里叫「守护程序」。cmd/gateway-alert 的测试核对控制台的每一种都在这里。
// 只取下面点名的事实，别的键一概不看：消息会离开这台机器，状态文件里以后多了什么也不会跟着出去。
var texts = map[string]func(Item, *time.Location) Text{
	KindConsoleSilent: func(i Item, loc *time.Location) Text {
		why := "它停了，或者写不出状态文件。在它恢复之前，网关出了别的问题这里不会提醒。经过网关的请求不受影响。"
		if at := clock(i.Facts["last_written_at"], loc); at != "" {
			why += "最后一次更新是 " + at + "。"
		}
		return Text{Title: "运维控制台没有在更新网关的状态", Why: why, Over: "运维控制台又在更新网关的状态了"}
	},
	"keeper_down": func(i Item, loc *time.Location) Text {
		why := maintainerStops
		if at := clock(i.Facts["last_reachable_at"], loc); at != "" {
			why += "最后一次有回应是 " + at + "。"
		}
		return Text{Title: i.pool() + "：守护程序没有回应", Why: why, Over: i.pool() + "：守护程序又有回应了"}
	},
	"keeper_stalled": func(i Item, _ *time.Location) Text {
		return Text{Title: i.pool() + "：守护程序已经 " + seconds(i.Facts["seconds_since_last_look"]) + "没有查完一遍",
			Why: maintainerStops + "多半是 docker 没有回应。", Over: i.pool() + "：守护程序又在正常检查了"}
	},
	"keeper_look_failing": func(i Item, _ *time.Location) Text {
		return Text{Title: i.pool() + "：守护程序连着 2 分钟没有查成",
			Why: maintainerStops + "原因在它的日志里。", Over: i.pool() + "：守护程序又在正常检查了"}
	},
	"keeper_stale": func(i Item, _ *time.Location) Text {
		return Text{Title: i.pool() + "：状态已经 " + seconds(i.Facts["seconds_since_last_look"]) + "没有更新",
			Why: "控制台上这个池的状态是之前的，现在是什么样不知道。", Over: i.pool() + "：状态又在更新了"}
	},
	"pool_not_whole": func(i Item, _ *time.Location) Text {
		what := map[string]string{"down": "有常驻容器没在跑", "orphaned": "有容器接在已经不存在的网络上，要先停掉再起", "unknown": "没有查成，不知道容器在不在跑"}[text(i.Facts["condition"])]
		if what == "" {
			what = "常驻的容器没有都在跑"
		}
		why := "这时候请求可能进不来，或者得到 502。"
		if busy, _ := i.Facts["busy"].(bool); busy {
			why += "一次发布正在进行。"
		}
		if n := number(i.Facts["unrepaired_attempts"]); n > 0 {
			why += fmt.Sprintf("已经自动试过 %d 次，没有起来。", n)
		}
		return Text{Title: i.pool() + "：" + what, Why: why, Over: i.pool() + "：常驻容器都在跑了"}
	},
	"pool_not_confirmed": func(i Item, _ *time.Location) Text {
		why := "读不到网关，或者确认过的那一份放回去之后没有生效。"
		if text(i.Facts["outcome"]) == "UNCONFIRMED" {
			why = "这个池还没有确认过任何发布，或者那次确认是在网关的另一个版本上做的，要再发布一次。"
		}
		return Text{Title: i.pool() + "：没能确认网关正在用哪一份配置", Why: why, Over: i.pool() + "：网关正在用的配置确认了"}
	},
	"pool_restart_pending": func(i Item, _ *time.Location) Text {
		return Text{Title: i.pool() + "：网关要重启一次，配置才能全部生效",
			Why: "不会自动重启：重启会中断这个池，什么时候做由人定。", Over: i.pool() + "：网关不再等着重启了"}
	},
	"pool_brought_back": func(i Item, _ *time.Location) Text {
		why := "有容器停过，或者开机时没有起来。要查它为什么停。"
		if n := number(i.Facts["increase_in_window"]); n > 0 {
			why += fmt.Sprintf("最近 15 分钟拉起了 %d 次。", n)
		}
		return Text{Title: i.pool() + "：有容器停过，已经自动拉起来", Why: why, Over: i.pool() + "：最近 15 分钟没有容器再停"}
	},
	"pool_snapshot_put_back": func(i Item, _ *time.Location) Text {
		return Text{Title: i.pool() + "：网关的配置被换过，已经自动换回确认过的那一份",
			Why:  "池的目录里放过一份没人确认过的配置：一次发布停在半路，或者有人绕过发布直接改了文件。要查是谁改的；要那一份生效，就再发布一次。",
			Over: i.pool() + "：最近 15 分钟网关的配置没有再被换过"}
	},
	"upstream_unfollowed": func(i Item, _ *time.Location) Text {
		return Text{Title: fmt.Sprintf("%s：有 %d 个后端换了地址，网关还没有跟上", i.pool(), number(i.Facts["count"])),
			Why: "转到那里的请求可能失败。", Over: i.pool() + "：网关跟上了后端的新地址"}
	},
	"tended_service_down": func(i Item, _ *time.Location) Text {
		names := i.Parts()
		var said, why []string
		for _, n := range names {
			switch n {
			case "gateway-limiter":
				said, why = append(said, "限流服务"), append(why, "限流服务停着，经这个池的请求会被拒绝（503）。")
			case "gateway-authz":
				said, why = append(said, "出站授权服务"), append(why, "出站授权服务停着，出站请求会被拒绝（503）。")
			default:
				said = append(said, plain(n))
			}
		}
		what := join(said)
		if what == "" {
			what = "有服务"
		}
		return Text{Title: i.pool() + "：" + what + "没在跑", Why: strings.Join(why, ""), Over: i.pool() + "：停着的服务都在跑了"}
	},
	"certificate_expiring": func(i Item, _ *time.Location) Text {
		certs := objectsOf(i.Facts["certificates"])
		var lines []string
		for _, c := range certs {
			left := fmt.Sprintf("%d 天后到期", number(c["days_left"]))
			if expired, _ := c["expired"].(bool); expired || number(c["days_left"]) < 0 {
				left = "已经过期"
			}
			lines = append(lines, plain(text(c["file"]))+"："+left+certConsequence[text(c["file"])])
		}
		t := Text{Title: fmt.Sprintf("%s：有 %d 张证书快到期", i.pool(), len(certs)), List: lines, Over: i.pool() + "：快到期的证书换好了"}
		if len(certs) == 1 {
			t.Title = i.pool() + "：有一张证书快到期"
		}
		return t
	},
	"certificates_unreadable": func(i Item, _ *time.Location) Text {
		t := Text{Title: fmt.Sprintf("%s：有 %d 个证书文件读不出来", i.pool(), len(textsOf(i.Facts["files"]))),
			Why: "读不出来的证书不知道什么时候到期。", Over: i.pool() + "：证书都读得出来了"}
		if gone, _ := i.Facts["directory_unreadable"].(bool); gone {
			t.Title = i.pool() + "：证书目录读不了"
		}
		for _, f := range textsOf(i.Facts["files"]) {
			t.List = append(t.List, plain(f))
		}
		return t
	},
	"limiter_unreachable": func(i Item, _ *time.Location) Text {
		return Text{Title: i.pool() + "：限流服务没有回应",
			Why:  "封禁和额度读不到，也改不了。如果是它整个停了，经这个池的请求会被拒绝（503）。",
			Over: i.pool() + "：限流服务又有回应了"}
	},
	"limiter_limits_load_failed": func(i Item, _ *time.Location) Text {
		return Text{Title: i.pool() + "：新改的额度没有生效", Why: "额度文件读不成，限流服务还在用上一份。", Over: i.pool() + "：额度文件读成了"}
	},
	"blocks_stale": func(i Item, _ *time.Location) Text {
		return Text{Title: fmt.Sprintf("%s：有 %d 条封禁超过 %d 天了", i.pool(), number(i.Facts["count"]), number(i.Facts["older_than_days"])),
			Why: "它们一直在拦截，看一眼还要不要封。", Over: i.pool() + "：没有封了很久的封禁了"}
	},
	"log_collection_down": func(i Item, loc *time.Location) Text {
		why := "流量数字和请求查询看不到最近的请求，看到 0 不等于没有流量。请求照常转发。"
		if at := clock(i.Facts["last_alive_at"], loc); at != "" {
			why += "最后一次有动静是 " + at + "。"
		}
		t := Text{Title: "请求日志的收集停了", Why: why, Over: "请求日志又在收集了"}
		var pools []string
		for _, p := range textsOf(i.Facts["pools"]) {
			pools = append(pools, plain(p))
		}
		if len(pools) > 0 {
			t.Title += "，影响 " + join(pools)
		}
		return t
	},
	"docs_stale": func(i Item, _ *time.Location) Text {
		why := docsReason[text(i.Facts["reason"])]
		switch {
		case text(i.Facts["problem"]) == "stopped":
			why = "更新它的程序停了"
		case why == "":
			why = "原因不明，看控制台的「发布接口」页"
		case text(i.Facts["app"]) != "":
			why = "应用 " + plain(text(i.Facts["app"])) + "：" + why
		}
		page := "网上还没有写过。"
		if n := number(i.Facts["release"]); n > 0 {
			page = fmt.Sprintf("网上还是发布 #%d 的那一页。", n)
		}
		return Text{Title: "客户文档没有跟上", Why: why + "。" + page + "接口照常能调。", Over: "客户文档又跟上了"}
	},
	"backend_errors": func(i Item, _ *time.Location) Text {
		bad := objectsOf(i.Facts["backends"])
		minutes := number(i.Facts["window_seconds"]) / 60
		if minutes <= 0 {
			minutes = 15
		}
		var lines []string
		for _, b := range bad {
			ratio, _ := b["ratio"].(float64)
			lines = append(lines, fmt.Sprintf("%s：%s 出错或超时（转过去 %d 个，%d 个没成）", plain(text(b["backend"])), percent(ratio), number(b["forwarded"]), number(b["errors"])))
		}
		t := Text{Title: fmt.Sprintf("%s：有 %d 个后端在出错", i.pool(), len(bad)), List: lines,
			Why:  fmt.Sprintf("最近 %d 分钟的数。请求已经转过去了，是后端答不上来或太慢，不是网关拦的。", minutes),
			Over: i.pool() + "：后端不再大量出错"}
		if len(bad) == 1 {
			t.Title = i.pool() + "：后端 " + plain(text(bad[0]["backend"])) + " 在出错"
		}
		return t
	},
}

// 客户文档没换成的原因，与 console/src/wording.ts 的 DOCS_REASON 说的是同一回事。
var docsReason = map[string]string{
	"source_unreadable":  "读不到控制台写的接口清单",
	"openapi_unreadable": "读不到应用自己的接口说明，应用可能没在跑",
	"openapi_invalid":    "应用给的接口说明读不懂",
	"nothing_matched":    "应用给的接口说明和网关开放的一个也对不上",
	"inside_address":     "应用的接口说明里写着内部地址，要应用先改掉",
	"write_failed":       "写不进网站的目录",
}

const maintainerStops = "它停着的时候，池里的容器停了没有谁拉起来。"

// 证书到期的后果只写核实过的几张，与 console/src/wording.ts 的 CERT_CONSEQUENCE 是同一批。
var certConsequence = map[string]string{
	"gateway.crt":         "，到期后这个池的请求会被拒绝（503）",
	"gateway-authz.crt":   "，到期后出站请求会被拒绝（503）",
	"gateway-limiter.crt": "，到期后这个池的请求会被拒绝（503）",
}

// Known 是有话的种类。
func Known() []string {
	var out []string
	for k := range texts {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// TextOf 给出一件事的话。控制台比告警程序新、多了一种时仍要提醒，只是说不细。
func TextOf(i Item, loc *time.Location) Text {
	f, ok := texts[i.Kind]
	if !ok {
		where := i.pool()
		return Text{Title: where + "：有一件新的情况（" + plain(i.Kind) + "）", Why: "告警程序还不认得这一种，详情在控制台的总览里。", Over: where + "：" + plain(i.Kind) + " 已经过去"}
	}
	t := f(i, loc)
	if len(t.List) > maxList {
		more := len(t.List) - maxList
		t.List = append(append([]string(nil), t.List[:maxList]...), fmt.Sprintf("另外还有 %d 个", more))
	}
	return t
}

func (i Item) pool() string {
	if i.Pool == "" {
		return "网关"
	}
	return plain(i.Pool)
}

// plain 把一个来自配置或文件名的名字变成能放进消息里的普通文字：去掉控制字符和会变成格式、链接或 @ 人的符号，太长的截短。
func plain(s string) string {
	out := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || !unicode.IsPrint(r) || strings.ContainsRune("<>*[]`#@", r) {
			return -1
		}
		return r
	}, s)
	if runes := []rune(out); len(runes) > maxName {
		out = string(runes[:maxName]) + "…"
	}
	if out == "" {
		return "（没有名字）"
	}
	return out
}

func join(names []string) string {
	if len(names) > maxList {
		return strings.Join(names[:maxList], "、") + fmt.Sprintf(" 等 %d 个", len(names))
	}
	return strings.Join(names, "、")
}

func text(v any) string {
	s, _ := v.(string)
	return s
}

// number 取 JSON 里的数；没有就是 0。
func number(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	}
	return 0
}

func percent(v float64) string {
	if v < 0.1 {
		return fmt.Sprintf("%.1f%%", v*100)
	}
	return fmt.Sprintf("%.0f%%", v*100)
}

func clock(v any, loc *time.Location) string {
	at, err := time.Parse(time.RFC3339, text(v))
	if err != nil {
		return ""
	}
	return Clock(at, loc)
}

// Clock 是消息里时刻的写法：月-日 时:分，本机时间。
func Clock(at time.Time, loc *time.Location) string { return at.In(loc).Format("01-02 15:04") }

func seconds(v any) string { return Span(time.Duration(number(v)) * time.Second) }

// Span 把一段时间写成人读的样子，最多两级，末尾带一个空格好接着写字。
func Span(d time.Duration) string {
	minutes := int(d / time.Minute)
	switch {
	case d < time.Minute:
		return "不到 1 分钟 "
	case minutes < 60:
		return fmt.Sprintf("%d 分钟 ", minutes)
	case minutes < 24*60:
		if minutes%60 == 0 {
			return fmt.Sprintf("%d 小时 ", minutes/60)
		}
		return fmt.Sprintf("%d 小时 %d 分钟 ", minutes/60, minutes%60)
	}
	hours := minutes / 60
	if hours%24 == 0 {
		return fmt.Sprintf("%d 天 ", hours/24)
	}
	return fmt.Sprintf("%d 天 %d 小时 ", hours/24, hours%24)
}
