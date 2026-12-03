package filestore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/gatewaylogs/domain"
	"go.idp.xyz/idp-gateway/internal/gatewaylogs/ports"
)

func day(d int) time.Time { return time.Date(2026, 12, d, 10, 0, 0, 0, time.UTC) }

func entry(pool, subject string, status int, at time.Time) domain.Entry {
	return domain.Entry{Ts: at.Format(time.RFC3339Nano), Pool: pool, Source: domain.SourceLimiter, Event: domain.EventLimit,
		Status: status, DecisionID: fmt.Sprintf("dec-%s-%d", subject, at.UnixNano()), Subject: subject}
}

func open(t *testing.T, opts Options) (*Store, string) {
	t.Helper()
	if opts.Dir == "" {
		opts.Dir = filepath.Join(t.TempDir(), "logs")
	}
	if opts.MaxBytes == 0 {
		opts.MaxBytes = 1 << 30
	}
	if opts.DirMode == 0 {
		opts.DirMode = 0o750
	}
	if opts.FileMode == 0 {
		opts.FileMode = 0o600
	}
	s, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, opts.Dir
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(dir, path)
			out = append(out, rel)
		}
		return nil
	})
	sort.Strings(out)
	return out
}

func TestNewRefusesUnusableOptions(t *testing.T) {
	good := Options{Dir: t.TempDir(), RetentionDays: 14, MaxBytes: 1 << 20, DirMode: 0o750, FileMode: 0o600}
	tests := []struct {
		name string
		edit func(*Options)
	}{
		{"没有目录", func(o *Options) { o.Dir = "" }},
		{"保留天数是负的", func(o *Options) { o.RetentionDays = -1 }},
		{"没有上限", func(o *Options) { o.MaxBytes = 0 }},
		{"属主读不了目录", func(o *Options) { o.DirMode = 0o050 }},
		{"属主写不了文件", func(o *Options) { o.FileMode = 0o400 }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			o := good
			tc.edit(&o)
			if _, err := New(o); err == nil {
				t.Fatal("该拒绝")
			}
		})
	}
}

func TestDayFilesPerPoolWithTheModesGiven(t *testing.T) {
	s, dir := open(t, Options{FileMode: 0o640, DirMode: 0o750})
	for _, e := range []domain.Entry{entry("ingress", "a", 200, day(1)), entry("ingress", "b", 200, day(1)), entry("wanb", "c", 200, day(1))} {
		if err := s.Append(e, day(1)); err != nil {
			t.Fatal(err)
		}
	}
	// 一天换到下一天：落在 at 那一天的文件里，与行里的 ts 无关（ts 是别人写的）。
	if err := s.Append(entry("ingress", "a", 200, day(1)), day(2)); err != nil {
		t.Fatal(err)
	}
	if got, want := names(t, dir), []string{"ingress/2026-12-01.jsonl", "ingress/2026-12-02.jsonl", "wanb/2026-12-01.jsonl"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("%v", got)
	}
	for rel, mode := range map[string]os.FileMode{"ingress/2026-12-01.jsonl": 0o640, "ingress": 0o750} {
		info, err := os.Stat(filepath.Join(dir, rel))
		if err != nil || info.Mode().Perm() != mode {
			t.Errorf("%s: %v %v", rel, info.Mode().Perm(), err)
		}
	}
	// 旧的一天的句柄在新的一天写入时关掉了。
	if len(s.open) != 2 {
		t.Fatalf("打开着 %d 个文件", len(s.open))
	}
	body, _ := os.ReadFile(filepath.Join(dir, "ingress/2026-12-01.jsonl"))
	if strings.Count(string(body), "\n") != 2 {
		t.Fatalf("%q", body)
	}
}

func TestFilesAreOwnerOnlyByDefaultEvenIfTheyExistedLooser(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "logs")
	if err := os.MkdirAll(filepath.Join(dir, "ingress"), 0o750); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "ingress", "2026-12-01.jsonl")
	if err := os.WriteFile(path, nil, 0o666); err != nil {
		t.Fatal(err)
	}
	s, _ := open(t, Options{Dir: dir})
	if err := s.Append(entry("ingress", "a", 200, day(1)), day(1)); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Fatalf("%v", info.Mode())
	}
}

func TestRetentionDeletesFilesOlderThanTheLimit(t *testing.T) {
	// 文件的天是 1、6、7、20 号；年龄 = 今天减它的天，年龄大于保留天数的删。
	tests := []struct {
		name      string
		retention int
		now       time.Time
		kept      []string
	}{
		{"14 天，20 号：1 号（19 天）走，6 号（14 天）留", 14, day(20), []string{"2026-12-06", "2026-12-07", "2026-12-20"}},
		{"0 天：只留今天", 0, day(20), []string{"2026-12-20"}},
		{"都没过期，晚于今天的也不动", 14, day(8), []string{"2026-12-01", "2026-12-06", "2026-12-07", "2026-12-20"}},
		{"3 天，7 号：1 号走，6 号留", 3, day(7), []string{"2026-12-06", "2026-12-07", "2026-12-20"}},
		{"一天中的几点不影响", 3, time.Date(2026, 12, 7, 23, 59, 59, 0, time.UTC), []string{"2026-12-06", "2026-12-07", "2026-12-20"}},
		{"别的时区的今天按 UTC", 3, time.Date(2026, 12, 8, 2, 0, 0, 0, time.FixedZone("x", 8*3600)), []string{"2026-12-06", "2026-12-07", "2026-12-20"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "logs")
			s, _ := open(t, Options{Dir: dir, RetentionDays: tc.retention})
			for _, d := range []int{1, 6, 7, 20} {
				if err := s.Append(entry("ingress", "a", 200, day(d)), day(d)); err != nil {
					t.Fatal(err)
				}
			}
			swept, err := s.Sweep(tc.now)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, n := range names(t, dir) {
				got = append(got, strings.TrimSuffix(strings.TrimPrefix(n, "ingress/"), ".jsonl"))
			}
			if strings.Join(got, ",") != strings.Join(tc.kept, ",") {
				t.Fatalf("留下 %v，要的是 %v（删了 %+v）", got, tc.kept, swept)
			}
			if swept.Expired != 4-len(tc.kept) || swept.Evicted != 0 {
				t.Fatalf("%+v", swept)
			}
		})
	}
}

func TestRetentionNumbers(t *testing.T) {
	// 与上面互补：年龄恰好等于保留天数的留，多一天的走；总量随之减少。
	s, dir := open(t, Options{RetentionDays: 2})
	for _, d := range []int{1, 2, 3, 4, 5} {
		_ = s.Append(entry("p", "a", 200, day(d)), day(d))
	}
	before := s.Total()
	swept, err := s.Sweep(day(5))
	if err != nil || swept.Expired != 2 {
		t.Fatalf("%+v %v", swept, err)
	}
	if got := names(t, dir); len(got) != 3 || got[0] != "p/2026-12-03.jsonl" {
		t.Fatalf("%v", got)
	}
	if s.Total() >= before || s.Total() <= 0 {
		t.Fatalf("总量 %d -> %d", before, s.Total())
	}
}

func TestSizeCapEvictsTheOldestDayFirstAndNeverToday(t *testing.T) {
	probe := entry("ingress", "a", 200, day(1))
	one := int64(len(mustLine(t, probe)))
	// 装得下 4 行。
	s, dir := open(t, Options{MaxBytes: 4 * one, RetentionDays: 365})
	write := func(pool string, d int) error { return s.Append(entry(pool, "a", 200, day(d)), day(d)) }

	for _, step := range []struct {
		pool string
		d    int
	}{{"ingress", 1}, {"wanbexp", 1}, {"ingress", 2}, {"ingress", 2}} {
		if err := write(step.pool, step.d); err != nil {
			t.Fatal(err)
		}
	}
	if s.Total() != 4*one {
		t.Fatalf("总量 %d，要的是 %d", s.Total(), 4*one)
	}
	// 第 5 行：从最旧的一天（12-01，池名小的先：ingress）删起，只删够用的那一个文件。
	if err := write("ingress", 3); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(names(t, dir), ","); got != "ingress/2026-12-02.jsonl,ingress/2026-12-03.jsonl,wanbexp/2026-12-01.jsonl" {
		t.Fatalf("%s", got)
	}
	// 再写一行：最旧的是 wanbexp 的 12-01（一行，腾出的够了），ingress 的 12-02 还在。
	if err := write("ingress", 3); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(names(t, dir), ","); got != "ingress/2026-12-02.jsonl,ingress/2026-12-03.jsonl" {
		t.Fatalf("%s", got)
	}
	// 再写一行：12-02（两行）走，12-03 只剩今天这一个。
	if err := write("ingress", 3); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(names(t, dir), ","); got != "ingress/2026-12-03.jsonl" {
		t.Fatalf("%s", got)
	}
	// 再写一行装得下（4 行），再下一行：只剩今天，不删今天，满了就拒绝，已有的不少。
	if err := write("ingress", 3); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if err := write("ingress", 3); !errors.Is(err, ports.ErrFull) {
			t.Fatalf("满了该是 ErrFull：%v", err)
		}
	}
	if body, _ := os.ReadFile(filepath.Join(dir, "ingress/2026-12-03.jsonl")); strings.Count(string(body), "\n") != 4 {
		t.Fatalf("今天的文件被动了：%q", body)
	}
	if s.Total() > 4*one {
		t.Fatalf("总量 %d 超过了上限 %d", s.Total(), 4*one)
	}
	// 磁盘上的真实大小也不超过上限。
	var disk int64
	for _, n := range names(t, dir) {
		info, _ := os.Stat(filepath.Join(dir, n))
		disk += info.Size()
	}
	if disk > 4*one {
		t.Fatalf("磁盘上 %d", disk)
	}
}

func TestSweepAppliesTheCapToWhatWasThereBeforeStart(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "logs")
	s, _ := open(t, Options{Dir: dir, MaxBytes: 1 << 20})
	for d := 1; d <= 3; d++ {
		for i := 0; i < 10; i++ {
			_ = s.Append(entry("p", "a", 200, day(d)), day(d))
		}
	}
	total := s.Total()
	s.Close()
	// 重启，上限比现有的小：第一次清理从最旧的一天删起。
	s2, _ := open(t, Options{Dir: dir, MaxBytes: total - 1, RetentionDays: 365})
	if s2.Total() != total {
		t.Fatalf("重启后数到 %d，要的是 %d", s2.Total(), total)
	}
	swept, err := s2.Sweep(day(3))
	if err != nil || swept.Evicted != 1 || s2.Total() > total-1 {
		t.Fatalf("%+v %v %d", swept, err, s2.Total())
	}
	if got := names(t, dir); len(got) != 2 || got[0] != "p/2026-12-02.jsonl" {
		t.Fatalf("%v", got)
	}
}

func TestStrangeFilesAreIgnoredAndNeverDeleted(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "logs")
	_ = os.MkdirAll(filepath.Join(dir, "p"), 0o750)
	_ = os.MkdirAll(filepath.Join(dir, "not a pool!"), 0o750)
	for _, f := range []string{"p/notes.txt", "p/2026-13-45.jsonl", "p/2026-12-01.jsonl.bak", "not a pool!/2020-01-01.jsonl", "top.jsonl"} {
		_ = os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o600)
	}
	s, _ := open(t, Options{Dir: dir, RetentionDays: 0, MaxBytes: 1})
	if _, err := s.Sweep(day(20)); err != nil {
		t.Fatal(err)
	}
	if len(names(t, dir)) != 5 {
		t.Fatalf("动了不属于它的文件：%v", names(t, dir))
	}
}

func TestSymlinkedDayFileIsRefused(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "logs")
	_ = os.MkdirAll(filepath.Join(dir, "p"), 0o750)
	target := filepath.Join(t.TempDir(), "elsewhere")
	_ = os.WriteFile(target, nil, 0o600)
	if err := os.Symlink(target, filepath.Join(dir, "p", "2026-12-01.jsonl")); err != nil {
		t.Skip("没有符号链接")
	}
	s, _ := open(t, Options{Dir: dir})
	if err := s.Append(entry("p", "a", 200, day(1)), day(1)); err == nil {
		t.Fatal("该拒绝写符号链接")
	}
	if b, _ := os.ReadFile(target); len(b) != 0 {
		t.Fatal("写进了链接指向的文件")
	}
}

func mustLine(t *testing.T, e domain.Entry) []byte {
	t.Helper()
	b, err := jsonLine(e)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestScanFiltersLimitsAndReportsGaps(t *testing.T) {
	s, dir := open(t, Options{RetentionDays: 365})
	mk := func(d int, subject string, status int, minute int) domain.Entry {
		at := time.Date(2026, 12, d, 10, minute, 0, 0, time.UTC)
		e := entry("ingress", subject, status, at)
		return e
	}
	rows := []domain.Entry{
		mk(1, "alice", 200, 0), mk(1, "bob", 429, 1), mk(1, "alice", 429, 2),
		mk(3, "alice", 429, 3), mk(3, "alice", 200, 4), mk(3, "bob", 200, 5),
	}
	rows[1].Source, rows[1].Tenant = domain.SourceGateway, "t-b"
	for _, e := range rows {
		at, _ := e.Time()
		if err := s.Append(e, at); err != nil {
			t.Fatal(err)
		}
	}
	// 另一个池的行不会出现。
	_ = s.Append(entry("other", "alice", 429, day(3)), day(3))

	now := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name    string
		q       Query
		subj    []string // 返回的行的主体与状态，从早到晚
		trunc   bool
		missing []string
	}{
		{"按主体", Query{Subject: "alice", Limit: 100}, []string{"alice200", "alice429", "alice429", "alice200"}, false, nil},
		{"主体加状态", Query{Subject: "alice", Status: 429, Limit: 100}, []string{"alice429", "alice429"}, false, nil},
		{"只要最新的 2 行", Query{Subject: "alice", Limit: 2}, []string{"alice429", "alice200"}, true, nil},
		{"按来源", Query{Source: "agentgateway", Limit: 100}, []string{"bob429"}, false, nil},
		{"按租户", Query{Tenant: "t-b", Limit: 100}, []string{"bob429"}, false, nil},
		{"按时间", Query{Since: time.Date(2026, 12, 1, 10, 2, 0, 0, time.UTC), Until: time.Date(2026, 12, 3, 10, 4, 0, 0, time.UTC), Limit: 100},
			[]string{"alice429", "alice429"}, false, []string{"2026-12-02"}},
		{"缺的那一天", Query{Since: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), Subject: "alice", Limit: 100},
			[]string{"alice200", "alice429", "alice429", "alice200"}, false, []string{"2026-12-02", "2026-12-04"}},
		{"没有命中", Query{Subject: "carol", Limit: 100}, []string{}, false, nil},
		{"判定编号", Query{DecisionID: rows[2].DecisionID, Limit: 100}, []string{"alice429"}, false, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			q := tc.q
			q.Pool, q.Now = "ingress", now
			res, err := Scan(context.Background(), dir, q)
			if err != nil {
				t.Fatal(err)
			}
			got := []string{}
			for _, e := range res.Entries {
				got = append(got, fmt.Sprintf("%s%d", e.Subject, e.Status))
			}
			if strings.Join(got, ",") != strings.Join(tc.subj, ",") || res.Truncated != tc.trunc || strings.Join(res.MissingDays, ",") != strings.Join(tc.missing, ",") {
				t.Fatalf("%v truncated=%v missing=%v", got, res.Truncated, res.MissingDays)
			}
		})
	}
}

func TestScanRefusesBadArguments(t *testing.T) {
	_, dir := open(t, Options{})
	for name, q := range map[string]Query{
		"没有池":   {Limit: 1},
		"池名不合法": {Pool: "../x", Limit: 1},
		"没有上限":  {Pool: "p"},
		"上限太大":  {Pool: "p", Limit: MaxLimit + 1},
	} {
		if _, err := Scan(context.Background(), dir, Query(q)); err == nil {
			t.Errorf("%s：该拒绝", name)
		}
	}
	// 池目录不存在不是错，是没有行。
	res, err := Scan(context.Background(), dir, Query{Pool: "p", Limit: 1, Now: day(1)})
	if err != nil || len(res.Entries) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestScanStopsWhenTheContextIsCancelled(t *testing.T) {
	s, dir := open(t, Options{})
	_ = s.Append(entry("p", "a", 200, day(1)), day(1))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Scan(ctx, dir, Query{Pool: "p", Limit: 1, Now: day(1)}); !errors.Is(err, context.Canceled) {
		t.Fatalf("%v", err)
	}
}

// 子串预筛要靠落盘的写法：键与值的写法变了，预筛会漏行。这一条把写法钉住。
func TestTheLineFormatTheProfilterReliesOn(t *testing.T) {
	e := domain.Entry{Ts: "2026-12-03T00:00:00Z", Pool: "p", Source: domain.SourceGateway, Event: domain.EventRequest, Status: 429, Subject: `a"b<c`}
	line := string(mustLine(t, e))
	for _, needle := range [][]byte{[]byte(`"status":429`), []byte(`"source":"agentgateway"`)} {
		if !strings.Contains(line, string(needle)) {
			t.Fatalf("%s 不在 %s 里", needle, line)
		}
	}
	for _, n := range (Query{Subject: e.Subject, Status: 429}).needles() {
		if !strings.Contains(line, string(n)) {
			t.Fatalf("%s 不在 %s 里", n, line)
		}
	}
}

func TestRemovedCallbackSaysWhyEveryDayFileWentAway(t *testing.T) {
	var got []string
	one := int64(len(mustLine(t, entry("ingress", "a", 200, day(1)))))
	s, _ := open(t, Options{RetentionDays: 3, MaxBytes: 2 * one, Removed: func(pool, d, why string) { got = append(got, pool+" "+d+" "+why) }})
	_ = s.Append(entry("ingress", "a", 200, day(1)), day(1))
	_ = s.Append(entry("ingress", "a", 200, day(2)), day(2))
	_ = s.Append(entry("ingress", "a", 200, day(3)), day(3)) // 为了上限，从写入路径里删 12-01
	if _, err := s.Sweep(day(6)); err != nil {               // 12-02 已是 4 天前，12-03 是 3 天前，留
		t.Fatal(err)
	}
	if want := "ingress 2026-12-01 size cap,ingress 2026-12-02 retention"; strings.Join(got, ",") != want {
		t.Fatalf("%v", got)
	}
}
