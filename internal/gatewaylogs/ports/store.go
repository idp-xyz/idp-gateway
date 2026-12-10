// Package ports 是 gateway-logd 对外部的要求：一行规范过的日志往哪里写，旧的怎么清。
package ports

import (
	"errors"
	"time"

	"go.idp.xyz/idp-gateway/internal/gatewaylogs/domain"
)

// ErrFull 表示目录已经到了大小上限，而且腾不出地方：旧的天都删完了，剩下的是当天的。这一行没有写。
var ErrFull = errors.New("gatewaylogs: the log directory is at its size cap and nothing older can be removed")

// Swept 是一次清理删了什么。
type Swept struct {
	// Expired：过了保留天数的天文件。Evicted：为了大小上限，从最旧的一天起删的。
	Expired, Evicted int
	// BodiesExpired：过了头与正文自己的保留天数的正文文件（和索引）；BodiesEvicted：为了大小上限先删掉的正文文件（ADR-0033 工作包 3：
	// 头与正文先走，没有正文可删了才轮到天文件）。
	BodiesExpired, BodiesEvicted int
}

// Store 是按池、按天存放日志行的地方。
type Store interface {
	// Append 把一行写进它所在的池、at 那一天（UTC）的文件。at 是 logd 收到它的时刻，不是行里自带的时间：
	// 行里的时间是别人写的，凭它决定落在哪个文件，一个乱写的时间就能把文件撒到任意的日子里。
	// 写不下时返回 ErrFull，别的错误是写盘失败。
	Append(entry domain.Entry, at time.Time) error
	// AppendBodies 把一个请求的头与正文写进同一个池、同一天（at 与它的元数据行是同一个）的 <日>.bodies.jsonl（ADR-0033）。
	// 它算进同一个大小上限，写不下时返回 ErrFull。
	AppendBodies(pool string, rec domain.BodiesRecord, at time.Time) error
	// Sweep 按 now 删掉过期的天，再按大小上限从最旧的一天删起。
	Sweep(now time.Time) (Swept, error)
	// Close 关掉打开着的文件。
	Close() error
}
