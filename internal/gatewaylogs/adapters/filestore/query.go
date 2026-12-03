package filestore

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"go.idp.xyz/idp-gateway/internal/gatewaylogs/domain"
)

// MaxLimit 是一次查询最多返回多少行。控制台的请求查询要有条数上限（ADR-0031 决策 9c）。
const MaxLimit = 10000

// Query 是一次查询。空的字段不参与筛选。
type Query struct {
	// Pool 必填：一个池一个目录，不跨池。
	Pool string
	// Since、Until 按行里的时间（ts）筛。Since 不给时从这个池最早的一天读起，Until 不给时读到 Now 那一天。
	Since, Until time.Time
	// Now 是"今天"，用来算缺的是哪几天。
	Now time.Time

	Subject, Tenant, Backend, Route, DecisionID, Source, Result, Reason string
	Status                                                              int

	// Limit 必填，1 到 MaxLimit：只返回最新的这么多行。
	Limit int
}

// Result 是一次查询的结果。
type Result struct {
	// Entries 是命中的、最新的至多 Limit 行，按时间从早到晚。
	Entries []domain.Entry
	// Truncated：命中的不止这些，更早的被略去了。
	Truncated bool
	// MissingDays 是 Since 到 Until 之间没有文件的那几天（logd 没在听、或者文件已过期被删）。给了 Since 才算。
	MissingDays []string
	// FilesRead、LinesRead、Matched 说明这次读了多少。
	FilesRead, LinesRead, Matched int
}

// Scan 读 dir 下 q.Pool 的天文件，返回命中的行。读文件是顺序的、整天整天读：每行先做子串预筛
// （要找的值在不在这一行的字节里），过了预筛才解码，再核对一遍。2026-12-03 量到：一百万行、463 MB，
// 整行解码扫一遍 2.07 秒，先预筛再解码 0.23 秒。ctx 取消时返回已读到的和 ctx.Err()。
func Scan(ctx context.Context, dir string, q Query) (Result, error) {
	var res Result
	if err := domain.ValidatePool(q.Pool); err != nil {
		return res, err
	}
	if q.Limit < 1 || q.Limit > MaxLimit {
		return res, errors.New("filestore: the limit must be between 1 and " + strconv.Itoa(MaxLimit))
	}
	days, err := daysToRead(dir, q)
	if err != nil {
		return res, err
	}
	if !q.Since.IsZero() {
		res.MissingDays = missing(dir, q, days)
	}
	needles := q.needles()
	for _, day := range days {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		if err := scanDay(ctx, DayFile(dir, q.Pool, day), q, needles, &res); err != nil {
			return res, err
		}
	}
	return res, nil
}

// daysToRead 是要读的几天，从早到晚。
func daysToRead(dir string, q Query) ([]time.Time, error) {
	until := q.Until
	if until.IsZero() {
		until = q.Now
	}
	last := until.UTC().Truncate(24 * time.Hour)
	if q.Since.IsZero() {
		entries, err := os.ReadDir(filepath.Join(dir, q.Pool))
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil, nil
			}
			return nil, err
		}
		var days []time.Time
		for _, e := range entries {
			name, ok := dayOf(e.Name())
			if !ok {
				continue
			}
			d, _ := time.Parse(dayLayout, name)
			if q.Until.IsZero() || !d.After(last) {
				days = append(days, d)
			}
		}
		return days, nil
	}
	var days []time.Time
	for d := q.Since.UTC().Truncate(24 * time.Hour); !d.After(last); d = d.AddDate(0, 0, 1) {
		days = append(days, d)
		if len(days) > 3660 {
			return nil, errors.New("filestore: the time range spans more than ten years")
		}
	}
	return days, nil
}

func missing(dir string, q Query, days []time.Time) []string {
	var out []string
	for _, d := range days {
		if _, err := os.Stat(DayFile(dir, q.Pool, d)); err != nil {
			out = append(out, d.Format(dayLayout))
		}
	}
	return out
}

func scanDay(ctx context.Context, path string, q Query, needles [][]byte, res *Result) error {
	file, err := os.Open(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	defer file.Close()
	res.FilesRead++
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 1<<20)
	for n := 0; scanner.Scan(); n++ {
		if n&0xFFFF == 0xFFFF && ctx.Err() != nil {
			return ctx.Err()
		}
		line := scanner.Bytes()
		res.LinesRead++
		if q.outsideTimeByPrefix(line) {
			continue
		}
		skip := false
		for _, needle := range needles {
			if !bytes.Contains(line, needle) {
				skip = true
				break
			}
		}
		if skip {
			continue
		}
		var e domain.Entry
		if json.Unmarshal(line, &e) != nil || !q.matches(e) {
			continue
		}
		res.Matched++
		res.Entries = append(res.Entries, e)
		if len(res.Entries) > q.Limit {
			res.Entries = res.Entries[1:]
			res.Truncated = true
		}
	}
	return scanner.Err()
}

// needles 是每个筛选条件在落盘的那一行里一定会有的字节：键的写法与先后由 domain.Entry 的 json 标签定死。
func (q Query) needles() [][]byte {
	var out [][]byte
	add := func(key, value string) {
		if value == "" {
			return
		}
		quoted, _ := json.Marshal(value)
		out = append(out, append([]byte(`"`+key+`":`), quoted...))
	}
	add("subject", q.Subject)
	add("tenant", q.Tenant)
	add("backend", q.Backend)
	add("route", q.Route)
	add("decision_id", q.DecisionID)
	add("source", q.Source)
	add("result", q.Result)
	add("reason", q.Reason)
	if q.Status != 0 {
		out = append(out, []byte(`"status":`+strconv.Itoa(q.Status)))
	}
	return out
}

// tsPrefix 是落盘的行开头 {"ts":" 之后的 19 个字节：yyyy-mm-ddThh:mm:ss，UTC，按字典序就是按时间序。
const tsPrefix = `{"ts":"`

// outsideTimeByPrefix 不解码，只比行首的时刻（精确到秒），明显落在 Since 之前或 Until 之后的行直接跳过。
// 同一秒内的、读不出行首的，都留给解码之后的精确比较。
func (q Query) outsideTimeByPrefix(line []byte) bool {
	if q.Since.IsZero() && q.Until.IsZero() {
		return false
	}
	if len(line) < len(tsPrefix)+19 || string(line[:len(tsPrefix)]) != tsPrefix {
		return false
	}
	ts := string(line[len(tsPrefix) : len(tsPrefix)+19])
	if !q.Since.IsZero() && ts < q.Since.UTC().Format("2006-01-02T15:04:05") {
		return true
	}
	return !q.Until.IsZero() && ts > q.Until.UTC().Format("2006-01-02T15:04:05")
}

func (q Query) matches(e domain.Entry) bool {
	if (q.Subject != "" && e.Subject != q.Subject) || (q.Tenant != "" && e.Tenant != q.Tenant) ||
		(q.Backend != "" && e.Backend != q.Backend) || (q.Route != "" && e.Route != q.Route) ||
		(q.DecisionID != "" && e.DecisionID != q.DecisionID) || (q.Source != "" && string(e.Source) != q.Source) ||
		(q.Result != "" && e.Result != q.Result) || (q.Reason != "" && e.Reason != q.Reason) ||
		(q.Status != 0 && e.Status != q.Status) {
		return false
	}
	if q.Since.IsZero() && q.Until.IsZero() {
		return true
	}
	at, err := e.Time()
	if err != nil {
		return false
	}
	return (q.Since.IsZero() || !at.Before(q.Since)) && (q.Until.IsZero() || at.Before(q.Until))
}
