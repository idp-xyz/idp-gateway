package application

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"time"
)

// ChangesQuery 是改动记录的查询。
type ChangesQuery struct {
	Pool   string // 空：控制台自己的审计加所有入口池的 changes.jsonl
	Source string // "", "console", "limiter"
	Limit  int
}

// ChangesResult 是改动记录的应答。Records 是两份文件的行，各列各的（旧的读法，页面换过去之后再删）；
// Events 是合并之后「一件事一条」的读法（ADR-0032 决策 12）。
type ChangesResult struct {
	Records     []map[string]any
	Events      []ChangeEvent
	Unavailable []string
}

// PairWindow 是控制台那行与限流服务那行的时间最多差多少才算同一件事。
//
// 核实过的（读代码）：限流服务的时间在它收到请求之后、应答之前取（internal/ingresslimit/application/admin.go：
// 加封禁取在写表之前，解封与改规则取在写完之后）；控制台的时间在下游应答回来之后取（Mutate）。所以正常相差几毫秒。
// 唯一会大的是控制台等不到应答而超时（--timeout，默认 5 秒）：限流服务其实做了，控制台记 failed，两行相差最多一个超时。
// 取 10 秒，比默认的超时长，又远小于两次改动之间通常隔的时间；真正把两行认成一对的是下面的 id、sub、理由，时间只是再卡一道。
const PairWindow = 10 * time.Second

// 控制台与限流服务各自的操作名对应：只有这四种经限流服务，别的（出站的撤销与封禁）只有控制台一行。
var limiterOperation = map[string]string{
	"block.add":          "add_block",
	"block.remove":       "remove_block",
	"limits.upsert_rule": "upsert_rule",
	"limits.remove_rule": "remove_rule",
}

// 限流服务的操作名换成控制台那一套（稳定的枚举名）。
var consoleOperation = map[string]string{
	"add_block":    "block.add",
	"remove_block": "block.remove",
	"upsert_rule":  "limits.upsert_rule",
	"remove_rule":  "limits.remove_rule",
}

// 事件的结果。控制台审计的 result 是 ok、refused、failed；forbidden 是为「没有权限」留的：
// 今天查看者调写口在到下游之前就是 403，不记审计行（Mutate），所以现在的文件里没有这种行，读到了就照实说。
const (
	ResultOK        = "ok"
	ResultRefused   = "refused"
	ResultFailed    = "failed"
	ResultForbidden = "forbidden"
	ResultUnknown   = "unknown"
)

// ChangeEvent 是一件事：控制台那一行与限流服务那一行对成一条（只有一边的各自成条）。
type ChangeEvent struct {
	Time string `json:"time"`
	Sub  string `json:"sub"`
	Role string `json:"role,omitempty"`
	Pool string `json:"pool,omitempty"`
	// Operation 是稳定的名字：block.add、block.remove、limits.upsert_rule、limits.remove_rule、account.revoke、
	// account.restore、operation.ban、operation.unban；限流服务那边有、认不得的操作是 other。
	Operation string `json:"operation"`
	Target    string `json:"target,omitempty"`
	Reason    string `json:"reason"`
	Result    string `json:"result"`
	// ViaConsole 为假：只有限流服务那一行，不是经控制台改的（比如装机脚本换了额度文件）。
	ViaConsole bool `json:"via_console"`
	// Before、After 是限流服务那一行里的，原样；没有就不带（没改成的、出站的）。
	Before any `json:"before,omitempty"`
	After  any `json:"after,omitempty"`
	// ConsoleRecord、LimiterRecord 是两边各自的原始行；那一边没有就是 null。
	ConsoleRecord map[string]any `json:"console_record"`
	LimiterRecord map[string]any `json:"limiter_record"`
}

// draft 是还没筛的事件，带着筛要用的东西。
type draft struct {
	event      ChangeEvent
	at         time.Time
	consoleAt  time.Time
	limiterAt  time.Time
	hasConsole bool
	hasLimiter bool
}

// Changes 合并读控制台审计与各入口池限流服务的改动记录，新的在前。控制台审计只读文件末尾 Limit 行；
// 限流服务的记录经它的管理接口读（GET /v1/ops/changes?limit=），文件是 0600、属池的账号，控制台读不了。
// 总量有界：每个来源至多 Limit 行。某个池的限流服务答不出来时，这个池记入 Unavailable，别的来源照常给，
// 页面不会因为一个池停了就整页打不开。
//
// Events 由同一批行对出来。对的规则在 pairChanges；两边各只读了末尾一段，一段的最旧处对不上的事件说不准是真的没有另一行，
// 还是另一行落在读到的范围之外，这样的事件不给（见下面的 reliable），所以事件在最旧处可能比 Limit 少几条。
func (s *Service) Changes(ctx context.Context, q ChangesQuery) (ChangesResult, error) {
	if q.Limit == 0 {
		q.Limit = DefaultChanges
	}
	if q.Limit < 1 || q.Limit > MaxChanges {
		return ChangesResult{}, fmt.Errorf("%w: limit must be 1 to %d", ErrBadRequest, MaxChanges)
	}
	if q.Source != "" && q.Source != "console" && q.Source != "limiter" {
		return ChangesResult{}, fmt.Errorf("%w: source", ErrBadRequest)
	}
	var result ChangesResult

	// 控制台的审计。限流服务的事件要对它，所以 source=limiter 也读。
	var consoleRows []map[string]any
	consoleTruncated := false
	var consoleHorizon time.Time
	{
		n := q.Limit
		if q.Pool != "" {
			n = MaxChanges * 5
		}
		raw, err := s.Journal.Recent(s.Journal.ConsoleAuditPath(), n)
		if err != nil {
			return ChangesResult{}, err
		}
		if len(raw) >= n && len(raw) > 0 {
			consoleTruncated, consoleHorizon = true, timeOf(raw[len(raw)-1])
		}
		for _, r := range raw {
			if q.Pool == "" || r["pool"] == q.Pool {
				consoleRows = append(consoleRows, r)
			}
		}
	}
	if q.Source != "limiter" {
		for _, r := range consoleRows {
			result.Records = append(result.Records, tagged(r, "source", "console"))
		}
	}

	// 各入口池限流服务的改动记录。
	limiterRows := map[string][]map[string]any{}
	limiterHorizon := map[string]time.Time{}
	if q.Source != "console" {
		for _, p := range s.Config.Pools {
			if p.Limiter == nil || (q.Pool != "" && q.Pool != p.Name) {
				continue
			}
			records, ok := s.limiterChanges(ctx, p.Name, q.Limit)
			if !ok {
				result.Unavailable = append(result.Unavailable, p.Name)
				continue
			}
			limiterRows[p.Name] = records
			if len(records) >= q.Limit {
				limiterHorizon[p.Name] = timeOf(records[len(records)-1])
			}
			for _, r := range records {
				result.Records = append(result.Records, tagged(r, "source", "limiter", "pool", p.Name))
			}
		}
	}
	sort.SliceStable(result.Records, func(i, j int) bool { return timeOf(result.Records[i]).After(timeOf(result.Records[j])) })
	if len(result.Records) > q.Limit {
		result.Records = result.Records[:q.Limit]
	}
	if result.Records == nil {
		result.Records = []map[string]any{}
	}

	// 事件。
	drafts := pairChanges(consoleRows, limiterRows)
	var events []draft
	for _, d := range drafts {
		if q.Source == "limiter" && !d.hasLimiter {
			continue
		}
		if q.Source != "console" && !reliable(d, consoleTruncated, consoleHorizon, limiterHorizon) {
			continue
		}
		events = append(events, d)
	}
	sort.SliceStable(events, func(i, j int) bool { return events[i].at.After(events[j].at) })
	if len(events) > q.Limit {
		events = events[:q.Limit]
	}
	result.Events = make([]ChangeEvent, len(events))
	for i, d := range events {
		result.Events[i] = d.event
	}
	return result, nil
}

// reliable：两边只读了末尾一段。只有一边的事件，如果另一边那一行有可能落在读到的范围之外（离那一边读到的最旧一行不到 PairWindow
// 或者更旧），就说不准它是不是真的只有一边，不给。已经对成一对的，两行都在，没有这个问题。
func reliable(d draft, consoleTruncated bool, consoleHorizon time.Time, limiterHorizon map[string]time.Time) bool {
	switch {
	case d.hasConsole && d.hasLimiter:
		return true
	case d.hasConsole:
		if _, backed := limiterOperation[str(d.event.ConsoleRecord, "operation")]; !backed {
			return true // 出站的撤销与封禁，本来就只有控制台一行
		}
		if horizon, ok := limiterHorizon[d.event.Pool]; ok {
			return !d.consoleAt.Add(-PairWindow).Before(horizon)
		}
		return true
	default:
		if consoleTruncated {
			return !d.limiterAt.Add(-PairWindow).Before(consoleHorizon)
		}
		return true
	}
}

// pairChanges 把控制台的行和限流服务的行对成事件。规则：
//
//  1. 控制台那行的 ref（封禁 id，或新的限额 version）等于限流服务那行的 after.id（加封禁）、before.id（解封）或 version（改规则、
//     删规则）；操作对得上（block.add 对 add_block 等）；池相同；by 等于控制台的 sub；理由相同；时间相差不超过 PairWindow。
//  2. 一行能对上不止一行（或一行被不止一行对上）时，按时间最近的一对一对，剩下的各自成条。
//  3. 第二轮，只给控制台记 failed 的行：下游没有给出能认的 ref（超时、或者「封禁生效了但没存盘」这样的 500，ref 是错误名），
//     限流服务可能其实做了。不看 ref，只看操作、池、by、理由、时间，对第一轮剩下的限流服务的行，同样按最近一对一。
//     不这样做，这样的限流服务的行会被误标成「不是经控制台改的」。
//  4. 对不上的：控制台一行（没改成的；出站的撤销与封禁）是一条；限流服务一行（不是经控制台改的）是一条，via_console 为假。
//
// 结果新的在前。
func pairChanges(consoleRows []map[string]any, limiterRows map[string][]map[string]any) []draft {
	type lrow struct {
		pool string
		row  map[string]any
		at   time.Time
	}
	var ls []lrow
	pools := make([]string, 0, len(limiterRows))
	for name := range limiterRows {
		pools = append(pools, name)
	}
	sort.Strings(pools)
	for _, name := range pools {
		for _, r := range limiterRows[name] {
			ls = append(ls, lrow{name, r, timeOf(r)})
		}
	}
	consoleClaimed := make([]int, len(consoleRows)) // 对上的限流服务行的下标加 1；0 是没对上
	limiterClaimed := make([]bool, len(ls))

	type pair struct {
		c, l int
		gap  time.Duration
	}
	run := func(eligible func(c map[string]any, l lrow) bool, only func(c map[string]any) bool) {
		var pairs []pair
		for ci, c := range consoleRows {
			if consoleClaimed[ci] != 0 || !only(c) {
				continue
			}
			for li, l := range ls {
				if limiterClaimed[li] || !eligible(c, l) {
					continue
				}
				gap := timeOf(c).Sub(l.at)
				if gap < 0 {
					gap = -gap
				}
				if gap > PairWindow {
					continue
				}
				pairs = append(pairs, pair{ci, li, gap})
			}
		}
		sort.SliceStable(pairs, func(i, j int) bool { return pairs[i].gap < pairs[j].gap })
		for _, p := range pairs {
			if consoleClaimed[p.c] == 0 && !limiterClaimed[p.l] {
				consoleClaimed[p.c], limiterClaimed[p.l] = p.l+1, true
			}
		}
	}
	same := func(c map[string]any, l lrow) bool {
		return limiterOperation[str(c, "operation")] == str(l.row, "operation") && str(c, "pool") == l.pool &&
			str(c, "sub") != "" && str(c, "sub") == str(l.row, "by") && str(c, "reason") == str(l.row, "reason")
	}
	run(func(c map[string]any, l lrow) bool {
		ref := str(c, "ref")
		return ref != "" && same(c, l) && ref == limiterRowID(str(l.row, "operation"), l.row)
	}, func(c map[string]any) bool { return limiterOperation[str(c, "operation")] != "" })
	run(same, func(c map[string]any) bool {
		return limiterOperation[str(c, "operation")] != "" && str(c, "result") == ResultFailed
	})

	var out []draft
	for ci, c := range consoleRows {
		d := draft{at: timeOf(c), consoleAt: timeOf(c), hasConsole: true, event: ChangeEvent{
			Time: str(c, "time"), Sub: str(c, "sub"), Role: str(c, "role"), Pool: str(c, "pool"), Operation: str(c, "operation"),
			Target: str(c, "target"), Reason: str(c, "reason"), Result: resultOf(str(c, "result")), ViaConsole: true, ConsoleRecord: c,
		}}
		if li := consoleClaimed[ci]; li != 0 {
			l := ls[li-1]
			d.hasLimiter, d.limiterAt = true, l.at
			d.event.LimiterRecord, d.event.Before, d.event.After = l.row, l.row["before"], l.row["after"]
		}
		out = append(out, d)
	}
	for li, l := range ls {
		if limiterClaimed[li] {
			continue
		}
		op := consoleOperation[str(l.row, "operation")]
		if op == "" {
			op = "other"
		}
		out = append(out, draft{at: l.at, limiterAt: l.at, hasLimiter: true, event: ChangeEvent{
			Time: str(l.row, "time"), Sub: str(l.row, "by"), Pool: l.pool, Operation: op, Target: limiterTarget(l.row),
			Reason: str(l.row, "reason"), Result: ResultOK, ViaConsole: false, Before: l.row["before"], After: l.row["after"],
			LimiterRecord: l.row,
		}})
	}
	return out
}

func resultOf(result string) string {
	switch result {
	case ResultOK, ResultRefused, ResultFailed, ResultForbidden:
		return result
	}
	return ResultUnknown
}

// limiterRowID 是限流服务那行里能与控制台的 ref 对上的标记。
func limiterRowID(operation string, row map[string]any) string {
	switch operation {
	case "add_block":
		return idOf(row["after"])
	case "remove_block":
		return idOf(row["before"])
	}
	return str(row, "version")
}

func idOf(v any) string {
	m, _ := v.(map[string]any)
	return str(m, "id")
}

// limiterTarget 把限流服务那行里的对象写成控制台审计的 target 那样：封禁是 kind:value[@backend]，规则是规则的 id。
func limiterTarget(row map[string]any) string {
	switch str(row, "operation") {
	case "add_block", "remove_block":
		b, _ := row["after"].(map[string]any)
		if str(row, "operation") == "remove_block" {
			b, _ = row["before"].(map[string]any)
		}
		target := str(b, "kind") + ":" + str(b, "value")
		if backend := str(b, "backend"); backend != "" {
			target += "@" + backend
		}
		if target == ":" {
			return ""
		}
		return target
	}
	if id := idOf(row["after"]); id != "" {
		return id
	}
	return idOf(row["before"])
}

func str(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

// tagged 给一行加字段（键、值成对），不动原来的那一行：事件里要的是两边各自的原始行。
func tagged(row map[string]any, kv ...string) map[string]any {
	out := make(map[string]any, len(row)+len(kv)/2)
	for k, v := range row {
		out[k] = v
	}
	for i := 0; i+1 < len(kv); i += 2 {
		out[kv[i]] = kv[i+1]
	}
	return out
}

// limiterChanges 经管理接口读一个池的改动记录。答不成（连不上、非 200、读不懂）就是 false。
func (s *Service) limiterChanges(ctx context.Context, pool string, limit int) ([]map[string]any, bool) {
	reply, err := s.Limiter.Call(ctx, pool, "GET", "/v1/ops/changes?limit="+strconv.Itoa(limit), nil)
	if err != nil || reply.Status != 200 {
		return nil, false
	}
	var body struct {
		Records []map[string]any `json:"records"`
	}
	if json.Unmarshal(reply.Body, &body) != nil || body.Records == nil {
		return nil, false
	}
	return body.Records, true
}

func timeOf(row map[string]any) time.Time {
	s, _ := row["time"].(string)
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}
