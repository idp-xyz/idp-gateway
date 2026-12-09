package ports

import (
	"context"
	"time"

	"go.idp.xyz/idp-gateway/internal/gatewaylogs/domain"
)

// StatsFiles 是流量计数要的东西：从天文件里一条条拿出请求（拼请求的是读日志的那一份代码，与请求查询同一份），
// 读、写计数文件，写存活标记。
type StatsFiles interface {
	// Each 把锚落在 [since, until) 里的每一条请求交给 fn，从新到旧。锚是网关行的 ts，没有网关行时是判定行的。
	// 拼法与 GET /v1/requests 同一份代码：一个请求在范围里算几条，两边相同。
	Each(ctx context.Context, pool string, since, until time.Time, fn func(anchor time.Time, r domain.Request)) error
	// LogDays 是某池有天文件的日期，从早到晚。
	LogDays(pool string) ([]string, error)
	// LastLineOfDay 是某天的天文件里最后一行的 ts。
	LastLineOfDay(pool, day string) (time.Time, bool)
	// LastLine 是某池最新的天文件里最后一行的 ts。
	LastLine(pool string) (time.Time, bool)
	ReadStats(pool, day string) (domain.StatsDay, error)
	// AppendStats 追加几行，写不下时是 ErrFull。
	AppendStats(pool, day string, lines []domain.StatsLine) error
	// ReplaceStats 整个换掉一天的计数文件。
	ReplaceStats(pool, day string, lines []domain.StatsLine) error
	// WriteAux 写 AuxDir 里的存活标记与未定下的计数；ReadAux 读（文件不在时是 fs.ErrNotExist）。
	WriteAux(name string, v any) error
	ReadAux(name string, into any) error
}
