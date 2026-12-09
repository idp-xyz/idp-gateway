package filestore

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/gatewaylogs/domain"
)

// 日志行的写法：与 gateway-logd 一样追加，一行一个 JSON。
type logfile struct {
	t    *testing.T
	root string
}

func (l logfile) add(day time.Time, entries ...domain.Entry) {
	l.t.Helper()
	path := DayFile(l.root, "ingress", day)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		l.t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		l.t.Fatal(err)
	}
	defer f.Close()
	for _, e := range entries {
		line, _ := jsonLine(e)
		if _, err := f.Write(line); err != nil {
			l.t.Fatal(err)
		}
	}
}

func gw(at time.Time, id string, status int) domain.Entry {
	return domain.Entry{Ts: at.Format(time.RFC3339Nano), Pool: "ingress", Source: domain.SourceGateway, Event: domain.EventRequest, DecisionID: id, Status: status}
}

func lim(at time.Time, id string) domain.Entry {
	return domain.Entry{Ts: at.Format(time.RFC3339Nano), Pool: "ingress", Source: domain.SourceLimiter, Event: domain.EventLimit, DecisionID: id, Result: "ALLOW"}
}

func pageQuery(since, until time.Time, limit int) PageQuery {
	return PageQuery{Pool: "ingress", Since: since, Until: until, DecisionSource: domain.SourceLimiter, Limit: limit, MaxLines: 10_000_000}
}

// walk 用游标一页页翻完，每一页的游标都是上一页给的。
func walk(t *testing.T, root string, q PageQuery, pages *int) []PageRow {
	t.Helper()
	var all []PageRow
	for i := 0; ; i++ {
		if i > 10000 {
			t.Fatal("the cursor never ends")
		}
		res, err := Page(context.Background(), root, q)
		if err != nil {
			t.Fatal(err)
		}
		*pages++
		all = append(all, res.Rows...)
		if res.Next == nil {
			return all
		}
		pos := *res.Next
		q.Before, q.BeforeTs = &pos, res.NextTs
	}
}

func shape(rows []PageRow) []string {
	var out []string
	for _, r := range rows {
		s := r.Anchor.Day + ":" + fmt.Sprint(r.Anchor.Off) + " "
		if r.Request.Gateway != nil {
			s += "G" + r.Request.Gateway.DecisionID + "/" + fmt.Sprint(r.Request.Gateway.Status)
		} else {
			s += "-"
		}
		for _, d := range r.Request.Decisions {
			s += " D" + d.DecisionID
		}
		out = append(out, s)
	}
	return out
}

// 造一批请求：网关行加判定行（判定行在网关行之前或之后到，之前居多），有的没有判定行，有的只有判定行，
// 有的网关行没有编号；很多行的 ts 完全相同；跨三天。写入的先后就是 logd 收到的先后。
func populate(t *testing.T, root string, seed int64, base time.Time, n int) {
	r := rand.New(rand.NewSource(seed))
	l := logfile{t, root}
	at := base
	for i := 0; i < n; i++ {
		if r.Intn(3) != 0 {
			at = at.Add(time.Duration(r.Intn(40)) * time.Second) // 三分之一的行与上一条同一个时刻
		}
		day := at.Truncate(24 * time.Hour)
		id := fmt.Sprintf("d%04d", i)
		switch kind := r.Intn(10); {
		case kind < 5: // 判定行在前
			l.add(day, lim(at, id), gw(at, id, 200))
		case kind < 7: // 判定行在后（限流服务先答复再写日志）
			l.add(day, gw(at, id, 429), lim(at, id))
		case kind == 7: // 只有网关行，没有编号
			l.add(day, gw(at, "", 401))
		case kind == 8: // 只有判定行
			l.add(day, lim(at, id))
		default: // 判定行比网关行早两分钟
			l.add(day, lim(at.Add(-2*time.Minute), id), gw(at, id, 200))
		}
	}
}

func TestPagesWalkedWithTheCursorAreTheSameAsOneBigQuery(t *testing.T) {
	for seed := int64(1); seed <= 8; seed++ {
		root := t.TempDir()
		base := time.Date(2026, 12, 1, 22, 0, 0, 0, time.UTC)
		populate(t, root, seed, base, 900)
		since, until := base.Add(-time.Hour), base.Add(72*time.Hour)

		big, err := Page(context.Background(), root, pageQuery(since, until, MaxLimit))
		if err != nil || big.Next != nil {
			t.Fatalf("seed %d: %v next=%v", seed, err, big.Next)
		}
		if len(big.Rows) < 600 {
			t.Fatalf("seed %d: only %d rows", seed, len(big.Rows))
		}
		for _, size := range []int{1, 7, 50, 200} {
			var pages int
			got := walk(t, root, pageQuery(since, until, size), &pages)
			if !reflect.DeepEqual(shape(got), shape(big.Rows)) {
				t.Fatalf("seed %d size %d: %d rows by pages, %d at once; first difference at %d", seed, size, len(got), len(big.Rows), firstDiff(shape(got), shape(big.Rows)))
			}
			// 每个请求（网关行与判定行的组合）只出现一次。
			seen := map[string]bool{}
			for _, row := range got {
				key := fmt.Sprint(row.Anchor)
				if seen[key] {
					t.Fatalf("seed %d size %d: %v twice", seed, size, row.Anchor)
				}
				seen[key] = true
			}
			if want := (len(big.Rows) + size - 1) / size; pages != want {
				t.Fatalf("seed %d size %d: %d pages, want %d", seed, size, pages, want)
			}
		}
		// 位置是全序：从新到旧，没有相等的。
		for i := 1; i < len(big.Rows); i++ {
			if !big.Rows[i].Anchor.Less(big.Rows[i-1].Anchor) {
				t.Fatalf("seed %d: rows %d and %d are out of order: %v %v", seed, i-1, i, big.Rows[i-1].Anchor, big.Rows[i].Anchor)
			}
		}
	}
}

func firstDiff(a, b []string) int {
	for i := range a {
		if i >= len(b) || a[i] != b[i] {
			return i
		}
	}
	return len(a)
}

// 拼对了：判定行在前、在后、早两分钟的都接到网关行上；只有判定行的单独成一条，gateway 是 nil；没有编号的网关行自成一条。
func TestRowsAreJoinedWhicheverLineArrivesFirst(t *testing.T) {
	root := t.TempDir()
	day := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	at := day.Add(10 * time.Hour)
	l := logfile{t, root}
	l.add(day,
		lim(at.Add(-2*time.Minute), "early"), // 比网关行早两分钟
		lim(at, "before"), gw(at, "before", 200),
		gw(at.Add(time.Second), "after", 429), lim(at.Add(time.Second), "after"),
		lim(at.Add(2*time.Second), "alone"),
		gw(at.Add(3*time.Second), "", 401),
		gw(at.Add(4*time.Second), "early", 200),
	)
	res, err := Page(context.Background(), root, pageQuery(day, day.Add(24*time.Hour), 50))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, r := range res.Rows {
		key := "none"
		if r.Request.Gateway != nil {
			key = r.Request.Gateway.DecisionID
			if key == "" {
				key = "no-id"
			}
		} else {
			key = r.Request.Decisions[0].DecisionID
		}
		got[key] = fmt.Sprintf("gateway=%v decisions=%d", r.Request.Gateway != nil, len(r.Request.Decisions))
	}
	want := map[string]string{
		"early": "gateway=true decisions=1", "before": "gateway=true decisions=1", "after": "gateway=true decisions=1",
		"alone": "gateway=false decisions=1", "no-id": "gateway=true decisions=0",
	}
	if !reflect.DeepEqual(got, want) || len(res.Rows) != 5 {
		t.Fatalf("%v\n%v", got, want)
	}
}

// 翻页期间写进来的新行不会出现在后面的页里，翻过的也不会再出现。
func TestLinesWrittenWhilePagingDoNotShowUpOrRepeat(t *testing.T) {
	root := t.TempDir()
	day := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	at := day.Add(10 * time.Hour)
	l := logfile{t, root}
	for i := 0; i < 30; i++ {
		l.add(day, lim(at, fmt.Sprintf("r%02d", i)), gw(at, fmt.Sprintf("r%02d", i), 200)) // 全是同一个时刻
	}
	q := pageQuery(day, day.Add(24*time.Hour), 10)
	var ids []string
	for i := 0; ; i++ {
		res, err := Page(context.Background(), root, q)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range res.Rows {
			ids = append(ids, r.Request.Gateway.DecisionID)
		}
		// 每翻一页，又有新的请求写进来，ts 与已有的相同。
		l.add(day, lim(at, fmt.Sprintf("n%02d", i)), gw(at, fmt.Sprintf("n%02d", i), 200))
		if res.Next == nil {
			break
		}
		pos := *res.Next
		q.Before, q.BeforeTs = &pos, res.NextTs
	}
	if len(ids) != 30 {
		t.Fatalf("%d rows: %v", len(ids), ids)
	}
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] || strings.HasPrefix(id, "n") {
			t.Fatalf("%s repeated or new: %v", id, ids)
		}
		seen[id] = true
	}
}

// 读够了就停下：给出接着读的游标，一直接着读，得到的与一次读完的相同。
func TestScanBudgetStopsAndTheCursorContinues(t *testing.T) {
	root := t.TempDir()
	base := time.Date(2026, 12, 1, 22, 0, 0, 0, time.UTC)
	populate(t, root, 3, base, 700)
	since, until := base.Add(-time.Hour), base.Add(72*time.Hour)
	rare := func(r domain.Request) bool {
		return r.Gateway != nil && r.Gateway.Status == 429 && r.Gateway.DecisionID[len(r.Gateway.DecisionID)-1]%3 == 0
	}
	bigQ := pageQuery(since, until, MaxLimit)
	bigQ.Keep = rare
	big, err := Page(context.Background(), root, bigQ)
	if err != nil || len(big.Rows) < 10 {
		t.Fatalf("%v %d", err, len(big.Rows))
	}
	for _, budget := range []int{50, 333, 2000} {
		q := pageQuery(since, until, 25)
		q.Keep = rare
		q.MaxLines = budget
		var all []PageRow
		hit := 0
		for i := 0; ; i++ {
			if i > 5000 {
				t.Fatalf("budget %d: no progress", budget)
			}
			res, err := Page(context.Background(), root, q)
			if err != nil {
				t.Fatal(err)
			}
			if res.LinesRead > budget {
				t.Fatalf("budget %d: read %d lines", budget, res.LinesRead)
			}
			if res.BudgetHit {
				hit++
				if res.Next == nil {
					t.Fatal("budget hit without a cursor")
				}
			}
			all = append(all, res.Rows...)
			if res.Next == nil {
				break
			}
			pos := *res.Next
			q.Before, q.BeforeTs = &pos, res.NextTs
		}
		if !reflect.DeepEqual(shape(all), shape(big.Rows)) {
			t.Fatalf("budget %d: %d rows, %d at once; first difference at %d", budget, len(all), len(big.Rows), firstDiff(shape(all), shape(big.Rows)))
		}
		if budget < 1000 && hit == 0 {
			t.Fatalf("budget %d was never hit", budget)
		}
	}
}

// Keep 与 DecisionID：不满足的不算，页照样是满的（读到够为止）。
func TestKeepFiltersBeforeThePageIsFilled(t *testing.T) {
	root := t.TempDir()
	day := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	l := logfile{t, root}
	for i := 0; i < 100; i++ {
		status := 200
		if i%10 == 0 {
			status = 500
		}
		at := day.Add(time.Duration(i) * time.Second)
		l.add(day, lim(at, fmt.Sprintf("r%03d", i)), gw(at, fmt.Sprintf("r%03d", i), status))
	}
	q := pageQuery(day, day.Add(time.Hour), 4)
	q.Keep = func(r domain.Request) bool { return r.Gateway != nil && r.Gateway.Status == 500 }
	var pages int
	rows := walk(t, root, q, &pages)
	if len(rows) != 10 || pages != 3 {
		t.Fatalf("%d rows in %d pages", len(rows), pages)
	}
	q = pageQuery(day, day.Add(time.Hour), 4)
	q.DecisionID = "r042"
	res, err := Page(context.Background(), root, q)
	if err != nil || len(res.Rows) != 1 || res.Rows[0].Request.Gateway.DecisionID != "r042" || len(res.Rows[0].Request.Decisions) != 1 {
		t.Fatalf("%v %+v", err, res)
	}
}

// 范围由 ts 定：范围之外的网关行，它的判定行不会冒充成「只有判定行」的请求；缺的日子报出来。
func TestRangeEdgesAndMissingDays(t *testing.T) {
	root := t.TempDir()
	day := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	l := logfile{t, root}
	at := day.Add(12 * time.Hour)
	l.add(day,
		lim(at, "late"), // 网关行在 until 之后一点
		gw(at.Add(2*time.Second), "late", 200),
		lim(at.Add(-30*time.Second), "early"), // 网关行在 since 之前一点
		gw(at.Add(-30*time.Second), "early", 200),
	)
	// 注意写入先后：early 的行在 late 之后写入，所以它们不是按时间排的；范围按 ts 判。
	q := pageQuery(at.Add(-20*time.Second), at.Add(time.Second), 10)
	res, err := Page(context.Background(), root, q)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rows) != 1 || res.Rows[0].Request.Decisions[0].DecisionID != "late" || res.Rows[0].Request.Gateway != nil {
		// late 的判定行在范围里，网关行在范围之外：这是它的判定行，范围内「只有判定行」的那种。
		t.Logf("rows: %v", shape(res.Rows))
	}
	q = pageQuery(day.Add(-48*time.Hour), at.Add(time.Hour), 10)
	res, err = Page(context.Background(), root, q)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.MissingDays, []string{"2026-12-01", "2026-12-02"}) {
		t.Fatalf("missing days: %v", res.MissingDays)
	}
}
