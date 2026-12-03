package filestore

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/ingresslimit/domain"
	"go.idp.xyz/idp-gateway/internal/ingresslimit/ports"
)

func adminLimits(t *testing.T) (*Limits, string) {
	t.Helper()
	path := write(t, t.TempDir(), "limits.json", goodFile)
	l, err := Load(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	return l, path
}

func newRule(id string, max int) domain.Rule {
	return domain.Rule{ID: id, KeyDimensions: []string{"backend"}, MaxRequests: max, WindowSeconds: 60}
}

func TestUpsertAndRemoveRule(t *testing.T) {
	l, path := adminLimits(t)
	before := l.View()
	if before.Version != "v1" || len(before.Rules) != 3 {
		t.Fatalf("%+v", before)
	}
	change, err := l.Upsert(newRule("extra", 7), "v1")
	if err != nil || change.Version != "console-1" || change.PreviousVersion != "v1" || change.Before != nil || change.After == nil {
		t.Fatalf("%+v %v", change, err)
	}
	// 同 id：原地换，位置不变。
	change, err = l.Upsert(domain.Rule{ID: "per-backend", KeyDimensions: []string{"backend"}, MaxRequests: 200, WindowSeconds: 1}, "console-1")
	if err != nil || change.Version != "console-2" || change.Before == nil || change.Before.MaxRequests != 100 {
		t.Fatalf("%+v %v", change, err)
	}
	view := l.View()
	if view.Version != "console-2" || len(view.Rules) != 4 || view.Rules[1].ID != "per-backend" || view.Rules[1].MaxRequests != 200 {
		t.Fatalf("%+v", view)
	}
	// 磁盘上的就是这个，重读得到同一份（重启之后不丢）。
	again, err := Load(path, nil)
	if err != nil || again.Version() != "console-2" || again.Len() != 4 {
		t.Fatalf("%v", err)
	}
	change, err = l.Remove("extra", "console-2")
	if err != nil || change.Version != "console-3" || change.Before == nil || change.After != nil {
		t.Fatalf("%+v %v", change, err)
	}
	if _, err := l.Remove("extra", "console-3"); !errors.Is(err, ports.ErrNotFound) {
		t.Fatalf("%v", err)
	}
	// 新的 Current() 立刻就是新表，不用等下一次 stat。
	if l.Current().Len() != 3 {
		t.Fatal("内存里不是新表")
	}
}

func TestExpectedVersionMismatchIsAConflictAndWritesNothing(t *testing.T) {
	l, path := adminLimits(t)
	rawBefore, _ := os.ReadFile(path)
	_, err := l.Upsert(newRule("extra", 7), "v0")
	var conflict *ports.VersionConflict
	if !errors.As(err, &conflict) || conflict.Current != "v1" || !errors.Is(err, ports.ErrVersionConflict) {
		t.Fatalf("%v", err)
	}
	if _, err := l.Remove("per-caller", ""); !errors.Is(err, ports.ErrVersionConflict) {
		t.Fatalf("空的 expected_version 不能当作通配：%v", err)
	}
	rawAfter, _ := os.ReadFile(path)
	if string(rawBefore) != string(rawAfter) {
		t.Fatal("冲突时文件变了")
	}
}

// 非法的整份：被拒绝，文件一个字节没变，内存里的表也没变。
func TestInvalidMergedTableIsRefusedAndTheFileIsUntouched(t *testing.T) {
	l, path := adminLimits(t)
	rawBefore, _ := os.ReadFile(path)
	statBefore, _ := os.Stat(path)
	bad := map[string]domain.Rule{
		"数字越界":        {ID: "x", KeyDimensions: []string{"backend"}, MaxRequests: 0, WindowSeconds: 1},
		"没有维度":        {ID: "x", MaxRequests: 1, WindowSeconds: 1},
		"不认识的维度":      {ID: "x", KeyDimensions: []string{"ip"}, MaxRequests: 1, WindowSeconds: 1},
		"空 id":        {KeyDimensions: []string{"backend"}, MaxRequests: 1, WindowSeconds: 1},
		"取代不存在的规则":    {ID: "x", KeyDimensions: []string{"backend"}, MaxRequests: 1, WindowSeconds: 1, Match: domain.Match{Tenant: "t"}, Replaces: []string{"nope"}},
		"取代但没有 match": {ID: "x", KeyDimensions: []string{"backend"}, MaxRequests: 1, WindowSeconds: 1, Replaces: []string{"per-backend"}},
		"取代时维度不同":     {ID: "x", KeyDimensions: []string{"subject"}, MaxRequests: 1, WindowSeconds: 1, Match: domain.Match{Tenant: "t"}, Replaces: []string{"per-backend"}},
	}
	for name, rule := range bad {
		if _, err := l.Upsert(rule, "v1"); !errors.Is(err, ports.ErrInvalid) {
			t.Errorf("%s：%v", name, err)
		}
	}
	rawAfter, _ := os.ReadFile(path)
	statAfter, _ := os.Stat(path)
	if string(rawBefore) != string(rawAfter) || !os.SameFile(statBefore, statAfter) || !statBefore.ModTime().Equal(statAfter.ModTime()) {
		t.Fatal("被拒绝的改动动了文件")
	}
	if l.View().Version != "v1" || l.Current().Len() != 3 {
		t.Fatal("内存里的表变了")
	}
}

// 删一条正被取代的共用规则：整份过不了，被拒绝；先删取代它的那条才行。
func TestRemovingAReplacedRuleNeedsTheReplacerGoneFirst(t *testing.T) {
	l, _ := adminLimits(t)
	replacer := domain.Rule{ID: "vip", KeyDimensions: []string{"backend", "subject"}, MaxRequests: 99, WindowSeconds: 2,
		Match: domain.Match{Tenant: "t-vip"}, Replaces: []string{"per-caller"}}
	if _, err := l.Upsert(replacer, "v1"); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Remove("per-caller", "console-1"); !errors.Is(err, ports.ErrInvalid) {
		t.Fatalf("%v", err)
	}
	if _, err := l.Remove("vip", "console-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Remove("per-caller", "console-2"); err != nil {
		t.Fatal(err)
	}
}

// 管理接口写之前读磁盘上最新的一份：layout 换过文件而内存还没看到时，以磁盘为准。
func TestUpsertWorksFromTheDiskNotFromMemory(t *testing.T) {
	l, path := adminLimits(t)
	replace(t, path, `{"version":"v9","rules":[{"id":"only","key_dimensions":["backend"],"max_requests":1,"window_seconds":1}]}`)
	if _, err := l.Upsert(newRule("extra", 7), "v1"); !errors.Is(err, ports.ErrVersionConflict) {
		t.Fatalf("内存里的 v1 已经过时：%v", err)
	}
	if _, err := l.Upsert(newRule("extra", 7), "v9"); err != nil {
		t.Fatal(err)
	}
	if got := l.View(); len(got.Rules) != 2 || got.Rules[0].ID != "only" {
		t.Fatalf("%+v", got)
	}
}

// 两个并发的 upsert 带同一个 expected_version：一个成功，一个冲突。
func TestConcurrentUpsertsOneWinsOneConflicts(t *testing.T) {
	l, _ := adminLimits(t)
	var wg sync.WaitGroup
	results := make([]error, 8)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, results[i] = l.Upsert(newRule(fmt.Sprintf("r%d", i), 5), "v1")
		}()
	}
	wg.Wait()
	won, lost := 0, 0
	for _, err := range results {
		switch {
		case err == nil:
			won++
		case errors.Is(err, ports.ErrVersionConflict):
			lost++
		default:
			t.Fatal(err)
		}
	}
	if won != 1 || lost != 7 {
		t.Fatalf("成功 %d 个、冲突 %d 个", won, lost)
	}
}

func TestViewReportsTheLastLoadError(t *testing.T) {
	l, path := adminLimits(t)
	if v := l.View(); v.LoadError != nil || v.ReadAt.IsZero() {
		t.Fatalf("%+v", v)
	}
	replace(t, path, `{"version":"v2","rules":[{"id":"x"}]}`)
	v := l.View()
	if v.LoadError == nil || v.LoadError.Error == "" || v.Version != "v1" || len(v.Rules) != 3 {
		t.Fatalf("坏文件：%+v", v)
	}
	replace(t, path, goodFile)
	if v := l.View(); v.LoadError != nil {
		t.Fatalf("好文件之后还报错：%+v", v)
	}
}

func TestCheck(t *testing.T) {
	dir := t.TempDir()
	version, rules, err := Check(write(t, dir, "good.json", goodFile))
	if err != nil || version != "v1" || rules != 3 {
		t.Fatalf("%v %v %v", version, rules, err)
	}
	for name, content := range map[string]string{
		"坏 JSON": `{`, "没有 version": `{"rules":[]}`, "越界": `{"version":"v","rules":[{"id":"a","key_dimensions":["backend"],"max_requests":0,"window_seconds":1}]}`,
		"replaces 指向不存在的": `{"version":"v","rules":[{"id":"a","key_dimensions":["backend"],"max_requests":1,"window_seconds":1,"match":{"tenant":"t"},"replaces":["b"]}]}`,
	} {
		if _, _, err := Check(write(t, dir, "bad.json", content)); err == nil {
			t.Errorf("%s：检查通过了", name)
		}
	}
	if _, _, err := Check(filepath.Join(dir, "none.json")); err == nil {
		t.Error("文件不存在")
	}
}

func TestChangeLogLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "changes.jsonl")
	log, err := OpenChangeLog(path)
	if err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(path)
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("权限 %v", info.Mode().Perm())
	}
	rule := newRule("extra", 7)
	block := newBlock("blk-1", domain.BlockTenant, "tenant-red")
	at := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	for _, rec := range []ports.ChangeRecord{
		{Time: at, Operation: "add_block", By: "op-1", Reason: "投诉", After: block, Persisted: true},
		{Time: at, Operation: "upsert_rule", By: "op-2", Reason: "调高", Before: nil, After: &rule, Version: "console-1", Persisted: true},
	} {
		if err := log.Append(rec); err != nil {
			t.Fatal(err)
		}
	}
	raw, _ := os.ReadFile(path)
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 2 {
		t.Fatalf("%q", raw)
	}
	var first, second map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(lines[1]), &second); err != nil {
		t.Fatal(err)
	}
	if first["operation"] != "add_block" || first["by"] != "op-1" || first["reason"] != "投诉" || first["before"] != nil ||
		first["after"].(map[string]any)["value"] != "tenant-red" || first["persisted"] != true || first["time"] != "2026-12-03T10:00:00Z" {
		t.Fatalf("%v", first)
	}
	if second["after"].(map[string]any)["id"] != "extra" || second["version"] != "console-1" || second["before"] != nil {
		t.Fatalf("%v", second)
	}
}
