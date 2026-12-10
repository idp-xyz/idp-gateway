package filestore

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/gatewaylogs/domain"
	"go.idp.xyz/idp-gateway/internal/gatewaylogs/ports"
)

func bodiesRec(id, body string, at time.Time) domain.BodiesRecord {
	size := int64(len(body))
	return domain.BodiesRecord{V: 1, ReqID: id, Ts: at.Format(time.RFC3339Nano),
		Req:  domain.Side{HeadersState: domain.StateRecorded, Headers: map[string]string{"a": "b"}, Masked: []domain.MaskedHeader{}, BodyState: domain.StateRecorded, Body: body, BodySize: &size},
		Resp: domain.Side{HeadersState: domain.StateNotRecorded, Headers: map[string]string{}, Masked: []domain.MaskedHeader{}, BodyState: domain.StateEmpty}}
}

func TestBodiesFileIsWrittenNextToTheDayFileWithTheSameModesAndDay(t *testing.T) {
	s, dir := open(t, Options{FileMode: 0o640, DirMode: 0o750})
	at := day(5)
	if err := s.Append(entry("egress", "a", 200, at), at); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendBodies("egress", bodiesRec("id-1", "hello", at), at); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendBodies("egress", bodiesRec("id-2", "world", at), at); err != nil {
		t.Fatal(err)
	}
	got := names(t, dir)
	if len(got) != 2 || got[0] != "egress/2026-12-05.bodies.jsonl" || got[1] != "egress/2026-12-05.jsonl" {
		t.Fatalf("%v", got)
	}
	info, _ := os.Stat(filepath.Join(dir, "egress", "2026-12-05.bodies.jsonl"))
	if info.Mode().Perm() != 0o640 {
		t.Fatalf("mode %v", info.Mode())
	}
	data, _ := os.ReadFile(BodiesFile(dir, "egress", at))
	if lines := strings.Split(strings.TrimSpace(string(data)), "\n"); len(lines) != 2 || !strings.Contains(lines[0], `"req_id":"id-1"`) {
		t.Fatalf("%q", data)
	}
	// 天文件里的行不因此变样：没有 bodies 的字段。
	day1, _ := os.ReadFile(DayFile(dir, "egress", at))
	if strings.Contains(string(day1), "body") {
		t.Fatal(string(day1))
	}
}

func TestBodiesBytesCountTowardsTheCapAndSurviveARestart(t *testing.T) {
	s, dir := open(t, Options{})
	at := day(5)
	rec := bodiesRec("id", strings.Repeat("x", 1000), at)
	for i := 0; i < 3; i++ {
		if err := s.AppendBodies("egress", rec, at); err != nil {
			t.Fatal(err)
		}
	}
	info, _ := os.Stat(BodiesFile(dir, "egress", at))
	if s.Total() != info.Size() || info.Size() < 3000 {
		t.Fatalf("total %d, file %d", s.Total(), info.Size())
	}
	s.Close()
	again, err := New(Options{Dir: dir, MaxBytes: 1 << 30, DirMode: 0o750, FileMode: 0o600})
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if again.Total() != info.Size() {
		t.Fatalf("after restart %d, file %d", again.Total(), info.Size())
	}
}

func TestTheCapEvictsOldDaysIncludingTheirBodiesFileAndRefusesWhenOnlyTodayIsLeft(t *testing.T) {
	rec := bodiesRec("id", strings.Repeat("x", 500), day(1))
	line, _ := rec.MarshalLine()
	s, dir := open(t, Options{MaxBytes: int64(len(line)) * 3})
	old, today := day(1), day(2)
	for i := 0; i < 2; i++ {
		if err := s.AppendBodies("egress", rec, old); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.AppendBodies("egress", rec, today); err != nil { // 总量 3 行，刚好装下
		t.Fatal(err)
	}
	if err := s.AppendBodies("egress", rec, today); err != nil { // 装不下：最旧的一天（连同它的 bodies 文件）走
		t.Fatal(err)
	}
	if got := names(t, dir); len(got) != 1 || got[0] != "egress/2026-12-02.bodies.jsonl" {
		t.Fatalf("%v", got)
	}
	for i := 0; i < 5; i++ { // 只剩今天：丢新来的，不删今天
		_ = s.AppendBodies("egress", rec, today)
	}
	if err := s.AppendBodies("egress", rec, today); err != ports.ErrFull {
		t.Fatalf("%v", err)
	}
	if s.Total() > int64(len(line))*3 {
		t.Fatalf("over the cap: %d", s.Total())
	}
}

func TestSweepExpiresABodiesFileWithItsDay(t *testing.T) {
	var removed []string
	s, dir := open(t, Options{RetentionDays: 1, Removed: func(pool, day, why string) { removed = append(removed, pool+"/"+day+" "+why) }})
	old := day(1)
	if err := s.Append(entry("egress", "a", 200, old), old); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendBodies("egress", bodiesRec("id", "x", old), old); err != nil {
		t.Fatal(err)
	}
	swept, err := s.Sweep(day(5))
	if err != nil || swept.Expired != 2 || len(names(t, dir)) != 0 || s.Total() != 0 {
		t.Fatalf("%+v %v %v total %d", swept, err, names(t, dir), s.Total())
	}
	if len(removed) != 2 || !strings.Contains(strings.Join(removed, ";"), "2026-12-01.bodies retention") {
		t.Fatalf("%v", removed)
	}
}

func TestQueryAndPagesIgnoreTheBodiesFile(t *testing.T) {
	// 请求列表只读天文件；<日>.bodies.jsonl 不是天文件，dayOf 认不出它。
	if _, ok := dayOf("2026-12-05.bodies.jsonl"); ok {
		t.Fatal("a bodies file must not be read as a day file")
	}
	if day, kind, ok := fileOf("2026-12-05.bodies.jsonl"); !ok || day != "2026-12-05" || kind != kindBodies {
		t.Fatalf("%v %v %v", day, kind, ok)
	}
	if _, _, ok := fileOf("garbage.bodies.jsonl"); ok {
		t.Fatal("not a day")
	}
}

// not_read：网关在读请求正文之前就答复了，body_size 是 content-length 说的。
func TestFindBodiesNotRead(t *testing.T) {
	dir := writeBodies(t, "2026-12-10", bodiesLine(idA, func(m map[string]any) {
		m["req"] = map[string]any{"headers_state": "recorded", "body_state": "not_recorded", "why": "not_read", "body_size": 249}
	}))
	got, err := filestore.FindBodies(context.Background(), dir, "wan", ts, idA)
	if err != nil || got.Req.Why != domain.WhyNotRead || got.Req.BodySize == nil || *got.Req.BodySize != 249 {
		t.Fatalf("%+v %v", got.Req, err)
	}
}
