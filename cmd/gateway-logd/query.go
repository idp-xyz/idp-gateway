package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"time"

	"go.idp.xyz/idp-gateway/internal/gatewaylogs/adapters/filestore"
	"go.idp.xyz/idp-gateway/internal/gatewaylogs/domain"
)

// runQuery 是 gateway-logd query：读 --dir 下一个池的天文件，把命中的行一行一行写到标准输出，
// 摘要（读了多少、有没有略去、缺哪几天）写成一行 JSON 到标准错误。它只读，不要 logd 在跑。
//
// 退出码：0 查完了；2 参数不对；1 读文件出错。
func runQuery(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var (
		dir, since, until string
		join              bool
		q                 filestore.Query
	)
	flags := flag.NewFlagSet("gateway-logd query", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&dir, "dir", "", "日志目录（必填）")
	flags.StringVar(&q.Pool, "pool", "", "池（必填）")
	flags.StringVar(&since, "since", "", "起：RFC 3339 的时刻，或者一段时长（如 2h，表示两小时之前）")
	flags.StringVar(&until, "until", "", "止（不含），写法同 --since；不给读到现在")
	flags.StringVar(&q.Subject, "subject", "", "调用方（主体）")
	flags.StringVar(&q.Tenant, "tenant", "", "租户")
	flags.StringVar(&q.Backend, "backend", "", "后端 key（只有限流服务的行带它）")
	flags.StringVar(&q.Route, "route", "", "路由")
	flags.StringVar(&q.DecisionID, "decision-id", "", "判定编号：网关行的 limit_decision_id 或 authz_decision_id，与对方那一行的 decision_id")
	flags.StringVar(&q.Source, "source", "", "来源：agentgateway、gateway-limiter、gateway-authz")
	flags.StringVar(&q.Result, "result", "", "判定的结果，如 ALLOW、DENY")
	flags.StringVar(&q.Reason, "reason", "", "判定的原因码")
	flags.IntVar(&q.Status, "status", 0, "状态码")
	flags.IntVar(&q.Limit, "limit", 100, fmt.Sprintf("最多返回最新的几行，1 到 %d", filestore.MaxLimit))
	flags.BoolVar(&join, "join", false, "按 decision_id 把一次请求的几行合成一条输出")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if dir == "" || q.Pool == "" || flags.NArg() > 0 {
		fmt.Fprintln(stderr, "gateway-logd query: --dir and --pool are required, and there are no positional arguments")
		return 2
	}
	now := time.Now()
	var err error
	if q.Since, err = parseWhen(since, now); err != nil {
		fmt.Fprintln(stderr, "gateway-logd query: --since:", err)
		return 2
	}
	if q.Until, err = parseWhen(until, now); err != nil {
		fmt.Fprintln(stderr, "gateway-logd query: --until:", err)
		return 2
	}
	q.Now = now

	res, err := filestore.Scan(ctx, dir, q)
	encoder := json.NewEncoder(stdout)
	if join {
		for _, r := range domain.Join(res.Entries) {
			_ = encoder.Encode(r)
		}
	} else {
		for _, e := range res.Entries {
			_ = encoder.Encode(e)
		}
	}
	summary, _ := json.Marshal(map[string]any{
		"matched": res.Matched, "returned": len(res.Entries), "truncated": res.Truncated,
		"files_read": res.FilesRead, "lines_read": res.LinesRead, "missing_days": res.MissingDays,
	})
	fmt.Fprintln(stderr, string(summary))
	if err != nil {
		fmt.Fprintln(stderr, "gateway-logd query:", err)
		return 1
	}
	return 0
}

func parseWhen(s string, now time.Time) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, nil
	}
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return now.Add(-d), nil
	}
	return time.Time{}, fmt.Errorf("%q is neither an RFC 3339 time nor a positive duration such as 2h", s)
}
