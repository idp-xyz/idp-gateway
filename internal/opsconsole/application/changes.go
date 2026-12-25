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
	// Since、Until 是事件的时间段 [Since, Until)；零值是那一头不限。
	Since, Until time.Time
	Limit        int
	// Offset 是跳过这段时间里最新的几条事件：接着往更早处读。改动记录只追加，配上同一个 Until（应答里带回来的那个），
	// 新来的改动不会把后面的挤动。
	Offset int
}

// covers：这一刻在不在查的时间段里。
func (q ChangesQuery) covers(t time.Time) bool {
	return (q.Since.IsZero() || !t.Before(q.Since)) && (q.Until.IsZero() || t.Before(q.Until))
}

// ChangesResult 是改动记录的应答。Records 是两份文件的行，各列各的（旧的读法，页面换过去之后再删）；
// Events 是合并之后「一件事一条」的读法（ADR-0032 决策 12）。
type ChangesResult struct {
	Records     []map[string]any
	Events      []ChangeEvent
	Unavailable []string
	// Total 是这段时间里（筛过池与来源之后）一共有几条事件，Events 是其中从 Offset 起的至多 Limit 条。
	Total int
	// Until 是这一次用的上界：没有给 Until 时是现在（或者最新那条之后一点，两台机器的钟会差一点）。
	Until time.Time
	// CutShort 是没有读到底的来源：一次读多深是有界的，更早的行不在 Total 与 Events 里。查的时间段够不到那里时不列。
	CutShort []CutShort
}

// CutShort 说一个来源早于 Before 的行这一次没有读。
type CutShort struct {
	Source string    `json:"source"` // console 或 limiter
	Pool   string    `json:"pool,omitempty"`
	Before time.Time `json:"before"`
}

// 每次读多深，与要几条（Limit）无关：先按同一个深度读全、对好，再按时间段挑，这样「一共几条」和翻页才是准的。
//
// auditDepth：控制台审计一行几百字节，一千多字节是上限附近，4000 行正好在 files 的 maxTail（4 MiB）之内，
// 所以先碰到的总是行数，CutShort 说得准。limiterDepth 是限流服务的管理接口一次最多给的行数。
const (
	auditDepth   = 4000
	limiterDepth = 200
)

// PairWindow 是控制台那行与限流服务那行的时间最多差多少才算同一件事。
//
// 核实过的（读代码）：限流服务的时间在它收到请求之后、应答之前取（internal/ingresslimit/application/admin.go：
// 加封禁取在写表之前，解封与改规则取在写完之后）；控制台的时间在下游应答回来之后取（Mutate）。所以正常相差几毫秒。
// 唯一会大的是控制台等不到应答而超时（--timeout，默认 5 秒）：限流服务其实做了，控制台记 failed，两行相差最多一个超时。
// 取 10 秒，比默认的超时长，又远小于两次改动之间通常隔的时间；真正把两行认成一对的是下面的 id、sub、理由，时间只是再卡一道。
const PairWindow = 10 * time.Second

// 控制台与限流服务各自的操作名对应：只有这几种经限流服务，别的（出站的撤销与封禁）只有控制台一行。
var limiterOperation = map[string]string{
	"block.add":          "add_block",
	"block.remove":       "remove_block",
	"limits.upsert_rule": "upsert_rule",
	"limits.remove_rule": "remove_rule",
	"grant.set":          "set_grant",
	"grant.remove":       "remove_grant",
}

// 限流服务的操作名换成控制台那一套（稳定的枚举名）。
var consoleOperation = map[string]string{
	"add_block":    "block.add",
	"remove_block": "block.remove",
	"upsert_rule":  "limits.upsert_rule",
	"remove_rule":  "limits.remove_rule",
	"set_grant":    "grant.set",
	"remove_grant": "grant.remove",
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
	// Operation 是稳定的名字：block.add、block.remove、limits.upsert_rule、limits.remove_rule、grant.set、grant.remove、account.revoke、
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
	limiterAt  time.Time
	hasConsole bool
	hasLimiter bool
}

// Changes 合并读控制台审计与各入口池限流服务的改动记录，新的在前。控制台审计只读文件末尾 auditDepth 行；
// 限流服务的记录经它的管理接口读（GET /v1/ops/changes?limit=），文件是 0600、属池的账号，控制台读不了，一次至多 limiterDepth 行。
// 某个池的限流服务答不出来时，这个池记入 Unavailable，别的来源照常给，页面不会因为一个池停了就整页打不开。
//
// Events 由同一批行对出来，对的规则在 pairChanges；对完再按时间段挑，所以时间段的边切不开同一件事的两行。
// 两边各只读了末尾一段：控制台有而限流服务那边没读到那么早的，照样给（它确实是经控制台改的，只是少了改前改后）；
// 限流服务有而控制台那边没读到那么早的，说不准是不是经控制台改的，不给（见下面的 reliable）。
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
	if q.Offset < 0 {
		return ChangesResult{}, fmt.Errorf("%w: offset", ErrBadRequest)
	}
	if !q.Since.IsZero() && !q.Until.IsZero() && !q.Since.Before(q.Until) {
		return ChangesResult{}, fmt.Errorf("%w: since must be before until", ErrBadRequest)
	}
	var result ChangesResult
	// 早于 horizon 的没有读：查的时间段够得到那里才算。
	cut := func(source, pool string, horizon time.Time) {
		if q.Since.IsZero() || q.Since.Before(horizon) {
			result.CutShort = append(result.CutShort, CutShort{Source: source, Pool: pool, Before: horizon.UTC()})
		}
	}

	// 控制台的审计。限流服务的事件要对它，所以 source=limiter 也读。
	var consoleRows []map[string]any
	consoleTruncated := false
	var consoleHorizon time.Time
	{
		raw, err := s.Journal.Recent(s.Journal.ConsoleAuditPath(), auditDepth)
		if err != nil {
			return ChangesResult{}, err
		}
		if len(raw) >= auditDepth {
			consoleTruncated, consoleHorizon = true, timeOf(raw[len(raw)-1])
			cut("console", "", consoleHorizon)
		}
		for _, r := range raw {
			if q.Pool == "" || r["pool"] == q.Pool {
				consoleRows = append(consoleRows, r)
			}
		}
	}
	// 原始行：时间段之内的，先排、先截，留下来的再加字段（加字段要抄一份）。
	type rawRow struct {
		at   time.Time
		row  map[string]any
		tags []string
	}
	var rawRows []rawRow
	keep := func(r map[string]any, tags ...string) {
		if t := timeOf(r); q.covers(t) {
			rawRows = append(rawRows, rawRow{t, r, tags})
		}
	}
	if q.Source != "limiter" {
		for _, r := range consoleRows {
			keep(r, "source", "console")
		}
	}

	// 各入口池限流服务的改动记录。
	limiterRows := map[string][]map[string]any{}
	if q.Source != "console" {
		for _, p := range s.Config.Pools {
			if p.Limiter == nil || (q.Pool != "" && q.Pool != p.Name) {
				continue
			}
			records, ok := s.limiterChanges(ctx, p.Name, limiterDepth)
			if !ok {
				result.Unavailable = append(result.Unavailable, p.Name)
				continue
			}
			limiterRows[p.Name] = records
			if len(records) >= limiterDepth {
				cut("limiter", p.Name, timeOf(records[len(records)-1]))
			}
			for _, r := range records {
				keep(r, "source", "limiter", "pool", p.Name)
			}
		}
	}
	sort.SliceStable(rawRows, func(i, j int) bool { return rawRows[i].at.After(rawRows[j].at) })
	rawRows = rawRows[:min(len(rawRows), q.Limit, MaxChangeRecords)]
	result.Records = make([]map[string]any, len(rawRows))
	for i, r := range rawRows {
		result.Records[i] = tagged(r.row, r.tags...)
	}

	// 事件。
	drafts := pairChanges(consoleRows, limiterRows)
	var events []draft
	result.Until = q.Until
	if q.Until.IsZero() {
		result.Until = s.Clock.Now()
	}
	for _, d := range drafts {
		if q.Source == "limiter" && !d.hasLimiter {
			continue
		}
		if !q.covers(d.at) || !reliable(d, consoleTruncated, consoleHorizon) {
			continue
		}
		if q.Until.IsZero() && !d.at.Before(result.Until) {
			result.Until = d.at.Add(time.Nanosecond)
		}
		events = append(events, d)
	}
	sort.SliceStable(events, func(i, j int) bool { return events[i].at.After(events[j].at) })
	result.Total = len(events)
	events = events[min(q.Offset, len(events)):]
	if len(events) > q.Limit {
		events = events[:q.Limit]
	}
	result.Events = make([]ChangeEvent, len(events))
	for i, d := range events {
		result.Events[i] = d.event
	}
	return result, nil
}

// reliable：只有限流服务一行的事件会被说成「不是经控制台改的」。控制台的审计只读了末尾一段时，那一行如果有可能落在读到的范围之外
// （离读到的最旧一行不到 PairWindow，或者更旧），就说不准，不给。控制台那一行在的事件没有这个问题：它就是经控制台改的。
func reliable(d draft, consoleTruncated bool, consoleHorizon time.Time) bool {
	return d.hasConsole || !consoleTruncated || !d.limiterAt.Add(-PairWindow).Before(consoleHorizon)
}

// pairChanges 把控制台的行和限流服务的行对成事件。规则：
//
//  1. 控制台那行的 ref（封禁 id，或新的限额 version）等于限流服务那行的 after.id（加封禁）、before.id（解封）或 version（改规则、
//     删规则、改接口权限）；操作对得上（block.add 对 add_block 等）；池相同；by 等于控制台的 sub；理由相同；时间相差不超过 PairWindow。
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
	consoleAt := make([]time.Time, len(consoleRows))
	for ci, c := range consoleRows {
		consoleAt[ci] = timeOf(c)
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
				// 时间先比：两边各有几千行、几百行，绝大多数在这里就过去了
				gap := consoleAt[ci].Sub(l.at)
				if gap < 0 {
					gap = -gap
				}
				if gap > PairWindow || limiterClaimed[li] || !eligible(c, l) {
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
		d := draft{at: consoleAt[ci], hasConsole: true, event: ChangeEvent{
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

// ScopeTarget 是审计里写「管谁、哪个应用」的样子：kind:value[@backend]。接口权限的默认没有 value，写成 default@backend。
func ScopeTarget(kind, value, backend string) string {
	target := kind
	if value != "" {
		target += ":" + value
	}
	if backend != "" {
		target += "@" + backend
	}
	return target
}

// limiterTarget 把限流服务那行里的对象写成控制台审计的 target 那样：封禁和接口权限是 kind:value[@backend]，规则是规则的 id。
func limiterTarget(row map[string]any) string {
	switch str(row, "operation") {
	case "add_block", "remove_block", "set_grant", "remove_grant":
		b, _ := row["after"].(map[string]any)
		if b == nil {
			b, _ = row["before"].(map[string]any)
		}
		if str(b, "kind") == "" {
			return ""
		}
		return ScopeTarget(str(b, "kind"), str(b, "value"), str(b, "backend"))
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
