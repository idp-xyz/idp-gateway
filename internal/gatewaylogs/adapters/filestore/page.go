package filestore

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"sort"
	"strconv"
	"time"

	"go.idp.xyz/idp-gateway/internal/gatewaylogs/domain"
)

// 翻页查询（ADR-0032 工作包 2）。与 Scan 不同，它从最新的一行往回读（一页要 50 行，不必读完一整天），
// 并且把「请求」一行行拼出来：网关的行加上与它同一个 decision_id 的判定行；只有判定行的也是一条请求。
//
// 先后。落盘的文件是 gateway-logd 收到一行的先后（追加），行里的 ts 是各个服务自己写的时间。一页里的请求按
// 「锚」的位置从新到旧排：锚是网关的那一行，没有网关行时是判定行里最后收到的那一行；位置是（天，行首的字节偏移），
// 全序，没有「同一时刻」的问题。ts 只用来划范围（since 到 until）和判断「这一条的判定行还会不会来」。
// 与按 ts 排的差别，只在两个服务的时钟相差的那几毫秒里。
//
// 游标就是一个位置。下一页从那个位置之前读起；那个位置之后的、一小段时间内的行（判定行可能比网关行晚到，网关行可能
// 在判定行之后）先读一遍，只为知道「这个判定编号已经有网关行了」与补齐判定行（prime）。所以翻页不丢不重：
// 一条请求只在它的锚被读到的那一页里出现；翻页期间新写进来的行位置在游标之后，不会出现。
const (
	// decisionBefore：判定行最多比它的网关行早多久（网关行是请求结束时写的，限流服务的判定行在请求开始时）。
	decisionBefore = 5 * time.Minute
	// decisionAfter：判定行最多比网关行晚多久（限流服务是先答复再写日志，两个服务的日志到 logd 的先后不定）。
	decisionAfter = time.Minute
	// claimKeep：读过的网关行的编号留多久（按 ts），略长于 decisionBefore。
	claimKeep = decisionBefore + time.Minute
	// maxLine 与 Scan 的 Scanner 缓冲一样：更长的行不是 logd 写出来的。
	maxLine = 1 << 20
)

// Position 是一行在日志里的位置：哪一天的文件、行首的字节偏移。
type Position struct {
	Day string
	Off int64
}

// Less：Day 是 yyyy-mm-dd，按字典序就是按日期。
func (p Position) Less(o Position) bool {
	if p.Day != o.Day {
		return p.Day < o.Day
	}
	return p.Off < o.Off
}

// PageQuery 是一页的查询。
type PageQuery struct {
	Pool string
	// Since、Until 按行里的时间（ts）：网关行（没有网关行时是判定行）在 [Since, Until) 里的请求才算。
	Since, Until time.Time
	// Before 不空时是游标：只读这个位置之前的行，BeforeTs 是游标处那一行的 ts。
	Before   *Position
	BeforeTs time.Time
	// DecisionSource 是这个池的判定行的来源（入口是限流服务，出站是 gateway-authz）；别的来源的判定行不认。
	// 不给（空）时两种都认：一个池里只会有其中一种，gateway-logd 的流量计数不知道池的种类，用这个。
	DecisionSource domain.Source
	// DecisionID 不空时只看带这个编号的行（预筛，同时是条件）。
	DecisionID string
	// Keep 不空时，每个拼好的请求过一遍，返回假的不算。
	Keep func(domain.Request) bool
	// Limit 是一页几条，1 到 MaxLimit。
	Limit int
	// MaxLines 是这一次最多解码多少行；读到了就停下并给出接着读的游标（BudgetHit）。
	MaxLines int
	// Sink 不空时，每个定下来的请求交给它，而不是放进 Rows；Limit 不再限制条数（可以给 1），读完整个范围（流量计数用）。
	// 次序仍是从新到旧；同一个请求只交一次，交出的请求与不带 Sink 时一页页翻出来的是同一批。
	Sink func(PageRow)
}

// PageRow 是一页里的一条请求。
type PageRow struct {
	Anchor Position
	// AnchorTs 是锚那一行的 ts。
	AnchorTs time.Time
	Request  domain.Request
}

// PageResult 是一页。
type PageResult struct {
	// Rows 从新到旧。
	Rows []PageRow
	// Next 不空：还有更早的，或者这一次没读完（BudgetHit）；把它和 NextTs 放进下一次的 Before、BeforeTs。
	Next   *Position
	NextTs time.Time
	// BudgetHit：因为读够了 MaxLines 行而停下，Rows 可能不满一页。
	BudgetHit bool
	// MissingDays 是 Since 到 Until 之间没有文件的那几天。
	MissingDays []string
	// LinesRead 是解码了多少行（预筛过的不算），FilesRead 是打开了几个文件。
	LinesRead, FilesRead int
}

type located struct {
	pos Position
	e   domain.Entry
}

// pending 是还没拼完的一条请求，或者「也许是只有判定行的请求」。
type pending struct {
	id       string
	isGW     bool
	gateway  *domain.Entry
	anchor   Position
	nextOff  int64 // 锚那一行之后一行的行首
	ts       time.Time
	lines    []located // 判定行（以及同一个编号的第二条网关行），读到的先后（从新到旧）
	dead     bool
	suppress bool // 只有判定行，而同一个编号在游标之后已有行：那一条在前一页，这里不出
}

type pager struct {
	q      PageQuery
	res    PageResult
	queue  []*pending
	head   int
	byGW   map[string]*pending // 还在等的、带编号的网关请求
	byDec  map[string]*pending // 还在等的、只有判定行的候选
	claims map[string]struct{} // 已经知道有网关行的编号
	claimQ []claim
	claimH int
	after  map[string][]located // 游标之后的判定行
	hz     time.Time            // 最近解码的一行的 ts
	done   bool
	stop   Position // 读够了停下的那一行之后
}

type claim struct {
	ts time.Time
	id string
}

// Page 读一页。dir 是日志根目录。ctx 取消时返回 ctx.Err()。
func Page(ctx context.Context, dir string, q PageQuery) (PageResult, error) {
	var zero PageResult
	if err := domain.ValidatePool(q.Pool); err != nil {
		return zero, err
	}
	if q.Sink == nil && (q.Limit < 1 || q.Limit > MaxLimit) {
		return zero, errors.New("filestore: the limit must be between 1 and " + strconv.Itoa(MaxLimit))
	}
	if q.Sink != nil && q.Limit < 1 {
		q.Limit = 1
	}
	if q.MaxLines < 1 {
		return zero, errors.New("filestore: MaxLines must be positive")
	}
	if q.Since.IsZero() || q.Until.IsZero() || !q.Since.Before(q.Until) {
		return zero, errors.New("filestore: Since and Until are required")
	}
	if q.Before != nil {
		if _, err := time.Parse(dayLayout, q.Before.Day); err != nil || q.Before.Off < 0 {
			return zero, errors.New("filestore: the cursor is not a position")
		}
	}
	p := &pager{q: q, byGW: map[string]*pending{}, byDec: map[string]*pending{}, claims: map[string]struct{}{}, after: map[string][]located{}}
	p.res.MissingDays = missing(dir, Query{Pool: q.Pool}, daysBetween(q.Since, q.Until))

	hiDay := q.Until.Add(decisionBefore).UTC().Truncate(24 * time.Hour)
	loDay := q.Since.Add(-decisionBefore).UTC().Truncate(24 * time.Hour)
	if q.Before != nil {
		if err := p.prime(ctx, dir, hiDay); err != nil {
			return zero, err
		}
	}
	for d := hiDay; !d.Before(loDay) && !p.done; d = d.AddDate(0, 0, -1) {
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		day := d.Format(dayLayout)
		if q.Before != nil && day > q.Before.Day {
			continue
		}
		if err := p.scanDay(ctx, dir, day); err != nil {
			return zero, err
		}
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if p.res.BudgetHit {
		p.finishBudget()
	} else if len(p.res.Rows) <= q.Limit {
		p.drain(true) // 读到头了：还在等的都当作齐了
	}
	return p.finish(), nil
}

func daysBetween(since, until time.Time) []time.Time {
	var days []time.Time
	for d := since.UTC().Truncate(24 * time.Hour); !d.After(until.UTC()); d = d.AddDate(0, 0, 1) {
		days = append(days, d)
		if len(days) > 3660 {
			break
		}
	}
	return days
}

func (p *pager) finish() PageResult {
	res := p.res
	if len(res.Rows) > p.q.Limit {
		last := res.Rows[p.q.Limit-1]
		res.Rows = res.Rows[:p.q.Limit]
		pos := last.Anchor
		res.Next, res.NextTs = &pos, last.AnchorTs
	}
	return res
}

// ---- 读文件 ----

const tsLen = 19

func tsKey(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05") }

// linePrefix 取行首的时刻（精确到秒）；格式不对时 ok 为假，那样的行交给解码去判断。
func linePrefix(line []byte) (string, bool) {
	if len(line) < len(tsPrefix)+tsLen || string(line[:len(tsPrefix)]) != tsPrefix {
		return "", false
	}
	return string(line[len(tsPrefix) : len(tsPrefix)+tsLen]), true
}

// scanDay 从后往前读一天的文件。
func (p *pager) scanDay(ctx context.Context, dir, day string) error {
	d, _ := time.Parse(dayLayout, day)
	file, err := os.Open(DayFile(dir, p.q.Pool, d))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	end := info.Size()
	if p.q.Before != nil && day == p.q.Before.Day && p.q.Before.Off < end {
		end = p.q.Before.Off
	}
	p.res.FilesRead++
	hi, lo := tsKey(p.q.Until.Add(decisionBefore)), tsKey(p.q.Since.Add(-decisionBefore))
	var needle []byte
	if p.q.DecisionID != "" {
		quoted, _ := json.Marshal(p.q.DecisionID)
		needle = append([]byte(`"decision_id":`), quoted...)
	}
	n := 0
	return reverseLines(file, end, func(off int64, line []byte) (stop bool) {
		if n++; n&0xFFFF == 0 && ctx.Err() != nil {
			p.done = true
			return true
		}
		if key, ok := linePrefix(line); ok {
			if key > hi {
				return false
			}
			if key < lo {
				p.done = true
				return true
			}
		}
		if needle != nil && !bytes.Contains(line, needle) {
			return false
		}
		if p.res.LinesRead >= p.q.MaxLines {
			p.budgetStop(day, off, int64(len(line)))
			return true
		}
		var e domain.Entry
		if json.Unmarshal(line, &e) != nil {
			return false
		}
		t, err := e.Time()
		if err != nil {
			return false
		}
		p.res.LinesRead++
		p.take(Position{day, off}, off+int64(len(line))+1, e, t)
		if len(p.res.Rows) > p.q.Limit {
			p.done = true
			return true
		}
		return false
	})
}

// budgetStop：读够了，记下停在哪一行（它还没有处理）。游标在 finishBudget 里定。
func (p *pager) budgetStop(day string, off, length int64) {
	p.res.BudgetHit = true
	p.done = true
	p.stop = Position{day, off + length + 1}
}

// finishBudget 定接着读的游标。还在等的最早那一条（队首）的网关行或判定行已经读过了，但它的判定行可能还在更早的地方，
// 所以游标放在队首的锚之后，下一次重读那一小段（最多 decisionBefore 那么长的 ts）。如果这样下一次不会比这一次走得更远
// （一段 decisionBefore 里的行比预算还多），就把还在等的当作齐了，游标放在停下的那一行：宁可少一两条判定行，也不原地踏步。
func (p *pager) finishBudget() {
	for p.head < len(p.queue) && p.queue[p.head].dead {
		p.head++
	}
	if p.head < len(p.queue) {
		h := p.queue[p.head]
		pos := Position{h.anchor.Day, h.nextOff}
		if p.q.Before == nil || pos.Less(*p.q.Before) {
			p.res.Next, p.res.NextTs = &pos, h.ts
			return
		}
		p.drain(true)
	}
	pos := p.stop
	p.res.Next, p.res.NextTs = &pos, p.hz
	if p.hz.IsZero() {
		p.res.NextTs = p.q.BeforeTs
		if p.q.Before == nil {
			p.res.NextTs = p.q.Until
		}
	}
}

// reverseLines 从 end 往回，一行一行交给 fn（行首偏移，行的字节，不含换行；空行不给）。fn 返回真就停。
// 文件末尾没有换行的那一截（正在写的半行）也当作一行给出，解码不了的会被丢掉。
func reverseLines(f *os.File, end int64, fn func(off int64, line []byte) bool) error {
	const block = 1 << 20
	var carry []byte
	pos := end
	buf := make([]byte, 0, block+4096)
	for pos > 0 {
		start := pos - block
		if start < 0 {
			start = 0
		}
		size := int(pos-start) + len(carry)
		if cap(buf) < size {
			buf = make([]byte, size)
		}
		data := buf[:size]
		if _, err := f.ReadAt(data[:pos-start], start); err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		copy(data[pos-start:], carry)
		endIdx := len(data)
		for {
			j := bytes.LastIndexByte(data[:endIdx], '\n')
			if j < 0 {
				break
			}
			if line := data[j+1 : endIdx]; len(line) > 0 && fn(start+int64(j)+1, line) {
				return nil
			}
			endIdx = j
		}
		if start == 0 {
			if line := data[:endIdx]; len(line) > 0 {
				fn(0, line)
			}
			return nil
		}
		if endIdx > maxLine {
			return bufio.ErrTooLong
		}
		carry = append(carry[:0], data[:endIdx]...)
		pos = start
	}
	return nil
}

// forwardLines 从 from 往后读到文件尾，一行一行交给 fn（行首偏移，行的字节）。fn 返回真就停。
func forwardLines(f *os.File, from int64, fn func(off int64, line []byte) bool) error {
	reader := bufio.NewReaderSize(io.NewSectionReader(f, from, 1<<62), 1<<20)
	off := from
	for {
		line, err := reader.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			return bufio.ErrTooLong
		}
		if len(line) > 0 {
			body := bytes.TrimSuffix(line, []byte{'\n'})
			if len(body) > 0 && fn(off, body) {
				return nil
			}
			off += int64(len(line))
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

// prime 读游标之后一小段时间里的行：网关行的编号记作「已有网关行」，判定行留着，等它的网关行在游标之前出现时补进去。
func (p *pager) prime(ctx context.Context, dir string, hiDay time.Time) error {
	b := *p.q.Before
	limit := tsKey(p.q.BeforeTs.Add(decisionBefore))
	var claims []claim
	stop := false
	first, _ := time.Parse(dayLayout, b.Day)
	for d := first; !d.After(hiDay) && !stop; d = d.AddDate(0, 0, 1) {
		if err := ctx.Err(); err != nil {
			return err
		}
		day := d.Format(dayLayout)
		file, err := os.Open(DayFile(dir, p.q.Pool, d))
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return err
		}
		from := int64(0)
		if day == b.Day {
			from = b.Off
		}
		err = forwardLines(file, from, func(off int64, line []byte) bool {
			if key, ok := linePrefix(line); ok && key > limit {
				stop = true
				return true
			}
			var e domain.Entry
			if json.Unmarshal(line, &e) != nil || e.DecisionID == "" {
				return false
			}
			t, err := e.Time()
			if err != nil {
				return false
			}
			switch {
			case e.Source == domain.SourceGateway:
				p.claims[e.DecisionID] = struct{}{}
				claims = append(claims, claim{t, e.DecisionID})
			case p.isDecision(e.Source):
				p.after[e.DecisionID] = append(p.after[e.DecisionID], located{Position{day, off}, e})
			}
			return false
		})
		file.Close()
		if err != nil {
			return err
		}
	}
	for i := len(claims) - 1; i >= 0; i-- { // 驱逐队列里从新到旧
		p.claimQ = append(p.claimQ, claims[i])
	}
	return nil
}

// ---- 拼请求 ----

// isDecision：这一行的来源是不是这个池的判定行的来源。
func (p *pager) isDecision(s domain.Source) bool {
	if p.q.DecisionSource == "" {
		return s == domain.SourceLimiter || s == domain.SourceAuthz
	}
	return s == p.q.DecisionSource
}

func (p *pager) inRange(t time.Time) bool {
	return !t.Before(p.q.Since) && t.Before(p.q.Until)
}

// take 处理一行（从新到旧的顺序）。
func (p *pager) take(pos Position, nextOff int64, e domain.Entry, t time.Time) {
	p.hz = t
	p.evictClaims()
	loc := located{pos, e}
	switch {
	case e.Source == domain.SourceGateway:
		p.takeGateway(pos, nextOff, e, t)
	case p.isDecision(e.Source):
		p.takeDecision(pos, nextOff, loc, t)
	}
	p.drain(false)
}

func (p *pager) takeGateway(pos Position, nextOff int64, e domain.Entry, t time.Time) {
	id := e.DecisionID
	if id != "" {
		if row, ok := p.byGW[id]; ok { // 同一个编号的第二条网关行：与旧的 Join 一样，算作这条请求的另一行
			row.lines = append(row.lines, located{pos, e})
			return
		}
		p.claim(id, t)
	}
	var waiting *pending
	if id != "" {
		waiting = p.byDec[id]
		delete(p.byDec, id)
	}
	if !p.inRange(t) {
		if waiting != nil {
			waiting.dead = true
		}
		return
	}
	ge := e
	row := &pending{id: id, isGW: true, gateway: &ge, anchor: pos, nextOff: nextOff, ts: t}
	if waiting != nil {
		row.lines = append(row.lines, waiting.lines...)
		waiting.dead = true
	}
	if id != "" {
		row.lines = append(row.lines, p.after[id]...)
		p.byGW[id] = row
	}
	p.queue = append(p.queue, row)
}

func (p *pager) takeDecision(pos Position, nextOff int64, loc located, t time.Time) {
	id := loc.e.DecisionID
	if id == "" {
		return
	}
	if row, ok := p.byGW[id]; ok {
		row.lines = append(row.lines, loc)
		return
	}
	if _, ok := p.claims[id]; ok {
		return // 网关行已经读过了（在这一页之前，或者在范围之外）
	}
	if row, ok := p.byDec[id]; ok {
		row.lines = append(row.lines, loc)
		return
	}
	row := &pending{id: id, anchor: pos, nextOff: nextOff, ts: t, lines: []located{loc}}
	if _, ok := p.after[id]; ok {
		row.suppress = true
	}
	p.byDec[id] = row
	p.queue = append(p.queue, row)
}

func (p *pager) claim(id string, t time.Time) {
	p.claims[id] = struct{}{}
	p.claimQ = append(p.claimQ, claim{t, id})
}

// evictClaims：读到的网关行的编号，过了 claimKeep 就不会再有它的判定行来了。
func (p *pager) evictClaims() {
	for p.claimH < len(p.claimQ) && p.claimQ[p.claimH].ts.Sub(p.hz) > claimKeep {
		delete(p.claims, p.claimQ[p.claimH].id)
		p.claimH++
	}
	if p.claimH > 4096 && p.claimH*2 > len(p.claimQ) {
		p.claimQ = append([]claim(nil), p.claimQ[p.claimH:]...)
		p.claimH = 0
	}
}

// complete：队首这一条还会不会有行来：网关请求的判定行最多早 decisionBefore；只有判定行的那条，网关行最多晚来 decisionAfter。
func (p *pager) complete(r *pending) bool {
	if r.isGW {
		return r.ts.Sub(p.hz) > decisionBefore
	}
	return r.ts.Sub(p.hz) > decisionAfter
}

// drain 从队首起，把齐了的请求定下来。force：读到头了，剩下的都齐了。
func (p *pager) drain(force bool) {
	for p.head < len(p.queue) && len(p.res.Rows) <= p.q.Limit {
		r := p.queue[p.head]
		if !r.dead && !force && !p.complete(r) {
			break
		}
		p.queue[p.head] = nil
		p.head++
		if r.dead {
			continue
		}
		p.settle(r)
	}
	if p.head > 4096 && p.head*2 > len(p.queue) {
		p.queue = append([]*pending(nil), p.queue[p.head:]...)
		p.head = 0
	}
}

func (p *pager) settle(r *pending) {
	if r.isGW {
		if r.id != "" {
			delete(p.byGW, r.id)
		}
	} else {
		delete(p.byDec, r.id)
		if r.suppress || !p.inRange(r.ts) {
			return
		}
	}
	lines := r.lines
	sort.SliceStable(lines, func(i, j int) bool { return lines[i].pos.Less(lines[j].pos) })
	req := domain.Request{Gateway: r.gateway}
	for _, l := range lines {
		req.Decisions = append(req.Decisions, l.e)
	}
	if p.q.Keep != nil && !p.q.Keep(req) {
		return
	}
	row := PageRow{Anchor: r.anchor, AnchorTs: r.ts, Request: req}
	if p.q.Sink != nil {
		p.q.Sink(row)
		return
	}
	p.res.Rows = append(p.res.Rows, row)
}
