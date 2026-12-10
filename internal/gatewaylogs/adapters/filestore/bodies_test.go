package filestore

import (
	"fmt"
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
	// 索引（<日>.bodies.idx）跟正文文件在一起（工作包 3）
	if len(got) != 3 || got[0] != "egress/2026-12-05.bodies.idx" || got[1] != "egress/2026-12-05.bodies.jsonl" || got[2] != "egress/2026-12-05.jsonl" {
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
	rec := bodiesRec(uuidN(2), strings.Repeat("x", 1000), at)
	for i := 0; i < 3; i++ {
		if err := s.AppendBodies("egress", rec, at); err != nil {
			t.Fatal(err)
		}
	}
	info, _ := os.Stat(BodiesFile(dir, "egress", at))
	idx, _ := os.Stat(filepath.Join(dir, "egress", "2026-12-05.bodies.idx"))
	if s.Total() != info.Size()+idx.Size() || info.Size() < 3000 {
		t.Fatalf("total %d, file %d + index %d", s.Total(), info.Size(), idx.Size())
	}
	s.Close()
	again, err := New(Options{Dir: dir, MaxBytes: 1 << 30, DirMode: 0o750, FileMode: 0o600})
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if again.Total() != info.Size()+idx.Size() {
		t.Fatalf("after restart %d, file %d + index %d", again.Total(), info.Size(), idx.Size())
	}
}

// 工作包 3 的规则（ADR-0033 决策 9、10）：头与正文先走。比今天早的正文文件（连同索引）先删，天文件留着；今天的正文行只许装到
// 上限减 5%，装不下就丢这一行（ErrFull），不删自己正在写的文件。
func TestTheCapEvictsOlderBodiesFilesFirstAndRefusesBodiesLinesWhenOnlyTodayIsLeft(t *testing.T) {
	rec := bodiesRec(uuidN(1), strings.Repeat("x", 500), day(1))
	line, _ := rec.MarshalLine()
	per := int64(len(line)) + idxRecLen
	s, dir := open(t, Options{MaxBytes: per * 40})
	old, today := day(1), day(2)
	if err := s.Append(entry("egress", "a", 200, old), old); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		if err := s.AppendBodies("egress", rec, old); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 28; i++ { // 今天的正文行：装到上限减 5% 为止，更早的天的正文先走
		if err := s.AppendBodies("egress", rec, today); err != nil {
			t.Fatalf("%d: %v", i, err)
		}
	}
	got := names(t, dir)
	for _, n := range got {
		if strings.Contains(n, "2026-12-01.bodies") {
			t.Fatalf("an older bodies file is still there while the cap was reached: %v", got)
		}
	}
	has := func(name string) bool {
		for _, n := range got {
			if n == name {
				return true
			}
		}
		return false
	}
	if !has("egress/2026-12-01.jsonl") || !has("egress/2026-12-02.bodies.jsonl") || !has("egress/2026-12-02.bodies.idx") {
		t.Fatalf("the day file must stay, today's bodies file too: %v", got)
	}
	// 只剩今天的正文文件：新的正文行被丢（ErrFull），文件不删，总量不超过上限减保留
	for i := 0; i < 10; i++ {
		_ = s.AppendBodies("egress", rec, today)
	}
	if err := s.AppendBodies("egress", rec, today); err != ports.ErrFull {
		t.Fatalf("%v", err)
	}
	if s.Total() > s.opts.MaxBytes-s.bodiesReserve() {
		t.Fatalf("bodies lines went into the reserve: %d", s.Total())
	}
	if !has("egress/2026-12-02.bodies.jsonl") {
		t.Fatal("today's bodies file was deleted to make room for a bodies line")
	}
	// 元数据行赢：保留里还有地方，写得进去
	if err := s.Append(entry("egress", "b", 200, today), today); err != nil {
		t.Fatalf("a metadata line was refused with the reserve free: %v", err)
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
	if err != nil || swept.Expired != 1 || swept.BodiesExpired != 1 || len(names(t, dir)) != 0 || s.Total() != 0 {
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

// uuidN 是一个 36 个字符的 req_id（写的一边只认 uuid 的样子；索引的记录定宽 36）。
func uuidN(n int) string {
	return fmt.Sprintf("00000000-0000-4000-8000-%012x", n)
}
