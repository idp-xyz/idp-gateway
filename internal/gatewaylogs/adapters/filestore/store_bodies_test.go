package filestore

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/gatewaylogs/ports"
)

// 头与正文的保留、腾地方的次序、索引（ADR-0033 工作包 3）。

func intp(n int) *int { return &n }

func bodiesRecN(n int, size int, at time.Time) (rec interface{ MarshalLine() ([]byte, error) }, id string) {
	id = uuidN(n)
	r := bodiesRec(id, strings.Repeat("x", size), at)
	return r, id
}

func appendN(t *testing.T, s *Store, pool string, n, size int, at time.Time) string {
	t.Helper()
	id := uuidN(n)
	if err := s.AppendBodies(pool, bodiesRec(id, strings.Repeat("x", size), at), at); err != nil {
		t.Fatalf("append %d: %v", n, err)
	}
	return id
}

func TestBodiesRetentionIsNeverLongerThanTheLogsAndDeletesOnlyBodies(t *testing.T) {
	if _, err := New(Options{Dir: t.TempDir(), RetentionDays: 7, BodiesRetentionDays: intp(8), MaxBytes: 1 << 20, DirMode: 0o750, FileMode: 0o600}); err == nil || !strings.Contains(err.Error(), "bodies retention") {
		t.Fatalf("a longer bodies retention was accepted: %v", err)
	}
	if _, err := New(Options{Dir: t.TempDir(), RetentionDays: 7, BodiesRetentionDays: intp(-1), MaxBytes: 1 << 20, DirMode: 0o750, FileMode: 0o600}); err == nil {
		t.Fatal("a negative one was accepted")
	}
	var removed []string
	s, dir := open(t, Options{RetentionDays: 14, BodiesRetentionDays: intp(2), Removed: func(p, d, why string) { removed = append(removed, d+" "+why) }})
	for d := 1; d <= 5; d++ { // 12 月 1 日到 5 日，今天是 5 日
		at := day(d)
		if err := s.Append(entry("egress", "a", 200, at), at); err != nil {
			t.Fatal(err)
		}
		appendN(t, s, "egress", d, 100, at)
	}
	swept, err := s.Sweep(day(5))
	if err != nil || swept.BodiesExpired != 2 || swept.Expired != 0 { // 1 日、2 日的正文过了 2 天；天文件都在 14 天以内
		t.Fatalf("%+v %v", swept, err)
	}
	got := strings.Join(names(t, dir), " ")
	for _, gone := range []string{"2026-12-01.bodies.jsonl", "2026-12-01.bodies.idx", "2026-12-02.bodies.jsonl", "2026-12-02.bodies.idx"} {
		if strings.Contains(got, gone) {
			t.Fatalf("%s is still there: %s", gone, got)
		}
	}
	for _, kept := range []string{"2026-12-01.jsonl", "2026-12-02.jsonl", "2026-12-03.bodies.jsonl", "2026-12-03.bodies.idx", "2026-12-05.bodies.jsonl"} {
		if !strings.Contains(got, kept) {
			t.Fatalf("%s is gone: %s", kept, got)
		}
	}
	if c := s.BodiesRemoved(); c.ByAge != 2 || c.BySize != 0 {
		t.Fatalf("%+v", c)
	}
	if len(removed) != 2 || !strings.Contains(removed[0], ".bodies retention") {
		t.Fatalf("%v", removed)
	}
}

// 到上限时：先删最旧的正文文件（和它的索引），天文件和计数文件在没有正文可删之后才轮到。
func TestSizeCapDeletesBodiesBeforeAnyDayFile(t *testing.T) {
	var removed []string
	line := bodiesRec(uuidN(1), strings.Repeat("x", 400), day(1))
	l, _ := line.MarshalLine()
	per := int64(len(l)) + idxRecLen
	s, dir := open(t, Options{MaxBytes: per * 30, Removed: func(p, d, why string) { removed = append(removed, d+" "+why) }})
	// 最旧的一天只有天文件（比所有的正文都旧）；中间两天有天文件和正文
	for d := 1; d <= 3; d++ {
		at := day(d)
		for i := 0; i < 3; i++ {
			if err := s.Append(entry("egress", "a", 200, at), at); err != nil {
				t.Fatal(err)
			}
		}
		if d > 1 {
			for i := 0; i < 6; i++ {
				appendN(t, s, "egress", d*100+i, 400, at)
			}
		}
	}
	today := day(4)
	n := 0
	for ; ; n++ { // 把今天写到上限
		if err := s.AppendBodies("egress", bodiesRec(uuidN(900+n), strings.Repeat("x", 400), today), today); err != nil {
			break
		}
	}
	got := strings.Join(names(t, dir), " ")
	for _, d := range []string{"2026-12-01", "2026-12-02", "2026-12-03"} {
		if !strings.Contains(got, d+".jsonl") {
			t.Fatalf("a day file (%s) was deleted while bodies could still go: %s", d, got)
		}
	}
	for _, d := range []string{"2026-12-02", "2026-12-03"} {
		if strings.Contains(got, d+".bodies") {
			t.Fatalf("%s's bodies are still there although the cap was reached: %s", d, got)
		}
	}
	if len(removed) < 2 || !strings.HasPrefix(removed[0], "2026-12-02.bodies") || !strings.HasSuffix(removed[0], "size cap") {
		t.Fatalf("oldest bodies first: %v", removed)
	}
	if c := s.BodiesRemoved(); c.BySize < 2 || c.ByAge != 0 {
		t.Fatalf("%+v", c)
	}
	// 元数据行一直写：保留的 5% 里写得进去，写满之后先删今天的正文文件（元数据行赢），天文件在那之前一个也不动
	gone := false
	for i := 0; i < 5000 && !gone; i++ {
		if err := s.Append(entry("egress", "m", 200, today), today); err != nil {
			t.Fatalf("metadata line %d refused: %v", i, err)
		}
		got = strings.Join(names(t, dir), " ")
		gone = !strings.Contains(got, "2026-12-04.bodies")
		if !gone {
			for _, d := range []string{"2026-12-01", "2026-12-02", "2026-12-03"} {
				if !strings.Contains(got, d+".jsonl") {
					t.Fatalf("a day file (%s) went before today's bodies file: %s", d, got)
				}
			}
		}
	}
	if !gone {
		t.Fatal("today's bodies file was never given up for metadata lines")
	}
	if c := s.BodiesRemoved(); c.BySize < 3 {
		t.Fatalf("%+v", c)
	}
}

func TestOnlyTodayLeftBodiesAreDroppedBeforeMetadata(t *testing.T) {
	l, _ := bodiesRec(uuidN(1), strings.Repeat("x", 300), day(1)).MarshalLine()
	s, _ := open(t, Options{MaxBytes: (int64(len(l)) + idxRecLen) * 50})
	today := day(3)
	dropped := 0
	for i := 0; i < 200; i++ {
		if err := s.AppendBodies("egress", bodiesRec(uuidN(i+1), strings.Repeat("x", 300), today), today); errors.Is(err, ports.ErrFull) {
			dropped++
		}
		if err := s.Append(entry("egress", "m", 200, today), today); err != nil && i < 20 {
			t.Fatalf("metadata line %d refused while only bodies were filling the directory: %v", i, err)
		}
	}
	if dropped == 0 {
		t.Fatal("bodies lines were never dropped")
	}
}

// ---- 索引 ----

func scanOnly(t *testing.T, dir, pool string, at time.Time, id string) error {
	t.Helper()
	idx := filepath.Join(dir, pool, at.Format("2006-01-02")+".bodies.idx")
	hidden := idx + ".hidden"
	if err := os.Rename(idx, hidden); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	_, err := FindBodies(context.Background(), dir, pool, at, id)
	_ = os.Rename(hidden, idx)
	return err
}

func TestIndexIsWrittenAsLinesAreAppendedAndFindsTheRightLine(t *testing.T) {
	s, dir := open(t, Options{})
	at := day(5)
	var ids []string
	for i := 1; i <= 50; i++ {
		ids = append(ids, appendN(t, s, "egress", i, 50+i, at))
	}
	data, _ := os.ReadFile(filepath.Join(dir, "egress", "2026-12-05.bodies.idx"))
	if len(data) != 50*idxRecLen {
		t.Fatalf("index is %d bytes", len(data))
	}
	f, _ := os.Open(filepath.Join(dir, "egress", "2026-12-05.bodies.idx"))
	records, end, whole, err := idxChain(f)
	bi, _ := os.Stat(BodiesFile(dir, "egress", at))
	if err != nil || records != 50 || !whole || end != bi.Size() {
		t.Fatalf("chain: %d %d %v %v, bodies file %d", records, end, whole, err, bi.Size())
	}
	for _, i := range []int{0, 17, 49} {
		got, err := FindBodies(context.Background(), dir, "egress", at, ids[i])
		if err != nil || got.ReqID != ids[i] || len(got.Req.Body) != 50+i+1 {
			t.Fatalf("%d: %+v %v", i, got.ReqID, err)
		}
	}
	if _, err := FindBodies(context.Background(), dir, "egress", at, uuidN(999)); !errors.Is(err, ErrBodiesNotFound) {
		t.Fatalf("a request that is not there: %v", err)
	}
}

// 索引指错了行（偏移处是别的请求）：退回顺着读，找到对的那个；永远不返回别的请求的正文。
func TestAWrongOffsetFallsBackToTheScanAndNeverReturnsAnotherBody(t *testing.T) {
	s, dir := open(t, Options{})
	at := day(5)
	a := appendN(t, s, "egress", 1, 80, at)
	b := appendN(t, s, "egress", 2, 90, at)
	appendN(t, s, "egress", 3, 100, at)
	p := filepath.Join(dir, "egress", "2026-12-05.bodies.idx")
	data, _ := os.ReadFile(p)
	// 记录 0（a）的偏移和长度换成记录 1（b）的：a 的记录指向 b 的行
	rec1 := append([]byte(nil), data[idxRecLen:2*idxRecLen]...)
	copy(data[0:idxRecLen], append([]byte(a), rec1[idxIDLen:]...))
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := FindBodies(context.Background(), dir, "egress", at, a)
	if err != nil || got.ReqID != a || len(got.Req.Body) != 80 {
		t.Fatalf("got %q (%d bytes of body), want %s with 80: %v", got.ReqID, len(got.Req.Body), a, err)
	}
	if got, err := FindBodies(context.Background(), dir, "egress", at, b); err != nil || got.ReqID != b || len(got.Req.Body) != 90 {
		t.Fatalf("b: %+v %v", got.ReqID, err)
	}
}

func TestADamagedIndexIsNeverTrustedForAbsence(t *testing.T) {
	s, dir := open(t, Options{})
	at := day(5)
	var ids []string
	for i := 1; i <= 20; i++ {
		ids = append(ids, appendN(t, s, "egress", i, 60, at))
	}
	p := filepath.Join(dir, "egress", "2026-12-05.bodies.idx")
	data, _ := os.ReadFile(p)
	copy(data[5*idxRecLen:], []byte("garbage garbage garbage garbage garbage garbage garbage garbage")) // 第 5 条之后的链断了
	_ = os.WriteFile(p, data, 0o600)
	for _, i := range []int{3, 12, 19} {
		got, err := FindBodies(context.Background(), dir, "egress", at, ids[i])
		if err != nil || got.ReqID != ids[i] {
			t.Fatalf("%d: %v %v", i, got.ReqID, err)
		}
	}
	if _, err := FindBodies(context.Background(), dir, "egress", at, uuidN(500)); !errors.Is(err, ErrBodiesNotFound) {
		t.Fatalf("%v", err)
	}
	// 索引是一堆垃圾、或是空的：照样找得到
	_ = os.WriteFile(p, []byte("not an index at all\n"), 0o600)
	if got, err := FindBodies(context.Background(), dir, "egress", at, ids[7]); err != nil || got.ReqID != ids[7] {
		t.Fatalf("%v %v", got.ReqID, err)
	}
	_ = os.WriteFile(p, nil, 0o600)
	if got, err := FindBodies(context.Background(), dir, "egress", at, ids[7]); err != nil || got.ReqID != ids[7] {
		t.Fatalf("%v %v", got.ReqID, err)
	}
}

// 索引比正文文件短（最后几行还没记进去）：找得到，靠读索引没盖到的末尾。
func TestAnIndexShorterThanTheFileStillFindsTheTail(t *testing.T) {
	s, dir := open(t, Options{})
	at := day(5)
	var ids []string
	for i := 1; i <= 10; i++ {
		ids = append(ids, appendN(t, s, "egress", i, 70, at))
	}
	p := filepath.Join(dir, "egress", "2026-12-05.bodies.idx")
	data, _ := os.ReadFile(p)
	_ = os.WriteFile(p, data[:6*idxRecLen+20], 0o600) // 少了 4 条，还留了半条
	for _, i := range []int{2, 7, 9} {
		if got, err := FindBodies(context.Background(), dir, "egress", at, ids[i]); err != nil || got.ReqID != ids[i] {
			t.Fatalf("%d: %v %v", i, got.ReqID, err)
		}
	}
	if _, err := FindBodies(context.Background(), dir, "egress", at, uuidN(77)); !errors.Is(err, ErrBodiesNotFound) {
		t.Fatalf("%v", err)
	}
}

// 重启：已有的文件和索引接着用；索引缺了、坏了、落后，Sweep 把它补好，之后新行照样记进去。
func TestRestartReusesTheIndexAndSweepRebuildsABrokenOne(t *testing.T) {
	s, dir := open(t, Options{})
	at := time.Now().UTC()
	for i := 1; i <= 30; i++ {
		appendN(t, s, "egress", i, 80, at)
	}
	s.Close()
	idxPath := filepath.Join(dir, "egress", at.Format("2006-01-02")+".bodies.idx")
	want, _ := os.ReadFile(idxPath)

	for name, damage := range map[string]func(){
		"missing":   func() { _ = os.Remove(idxPath) },
		"garbage":   func() { _ = os.WriteFile(idxPath, []byte("xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx\n"), 0o600) },
		"shorter":   func() { _ = os.WriteFile(idxPath, want[:10*idxRecLen], 0o600) },
		"halfwrite": func() { _ = os.WriteFile(idxPath, want[:10*idxRecLen+31], 0o600) },
		"intact":    func() {},
	} {
		t.Run(name, func(t *testing.T) {
			_ = os.WriteFile(idxPath, want, 0o600)
			damage()
			again, err := New(Options{Dir: dir, RetentionDays: 14, MaxBytes: 1 << 30, DirMode: 0o750, FileMode: 0o600})
			if err != nil {
				t.Fatal(err)
			}
			defer again.Close()
			if _, err := again.Sweep(at); err != nil {
				t.Fatal(err)
			}
			got, _ := os.ReadFile(idxPath)
			if string(got) != string(want) {
				t.Fatalf("the index was not rebuilt to what it was (%d bytes, want %d)", len(got), len(want))
			}
			// 新行接在后面，索引跟着
			id := appendN(t, again, "egress", 31, 80, at)
			got, _ = os.ReadFile(idxPath)
			if len(got) != 31*idxRecLen || !strings.HasPrefix(string(got[30*idxRecLen:]), id) {
				t.Fatalf("a line appended after the restart is not in the index (%d bytes)", len(got))
			}
			if again.Total() < int64(len(got)) {
				t.Fatalf("the index is not counted: %d", again.Total())
			}
			if g, err := FindBodies(context.Background(), dir, "egress", at, id); err != nil || g.ReqID != id {
				t.Fatalf("%v %v", g.ReqID, err)
			}
			// 把加的那一行去掉，下一个子测试从同样的起点开始
			_ = os.WriteFile(idxPath, want, 0o600)
			bp := BodiesFile(dir, "egress", at)
			bd, _ := os.ReadFile(bp)
			_ = os.WriteFile(bp, bd[:len(bd)-func() int { l, _ := bodiesRec(id, strings.Repeat("x", 80), at).MarshalLine(); return len(l) }()], 0o600)
		})
	}
}

// 重启之后接着写之前，索引落后正文文件的那一小段当场补上（崩溃发生在两次写之间）。
func TestARestartCatchesUpALaggingIndexBeforeAppending(t *testing.T) {
	s, dir := open(t, Options{})
	at := time.Now().UTC()
	for i := 1; i <= 8; i++ {
		appendN(t, s, "egress", i, 60, at)
	}
	s.Close()
	p := filepath.Join(dir, "egress", at.Format("2006-01-02")+".bodies.idx")
	data, _ := os.ReadFile(p)
	_ = os.WriteFile(p, data[:5*idxRecLen], 0o600)
	again, err := New(Options{Dir: dir, RetentionDays: 14, MaxBytes: 1 << 30, DirMode: 0o750, FileMode: 0o600})
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	appendN(t, again, "egress", 9, 60, at)
	got, _ := os.ReadFile(p)
	if len(got) != 9*idxRecLen {
		t.Fatalf("%d bytes, want %d: caught up and appended", len(got), 9*idxRecLen)
	}
	f, _ := os.Open(p)
	if records, _, whole, _ := idxChain(f); records != 9 || !whole {
		t.Fatalf("%d %v", records, whole)
	}
}

// 旧版 logd 的重扫只认 .jsonl：索引的后缀不是它的，数不进去、删不掉（fileOf 是旧版里就有的那一段的样子）。
func TestTheIndexSuffixIsNotADayFileOrAStatsFile(t *testing.T) {
	if _, ok := dayOf("2026-12-05.bodies.idx"); ok {
		t.Fatal("an index must not be read as a day file")
	}
	if _, _, ok := fileOf("2026-12-05.bodies.idx"); !ok {
		t.Fatal("this version must know its own index")
	}
}
