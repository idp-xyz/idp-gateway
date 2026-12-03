package filestore

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/ingresslimit/adapters/wire"
	"go.idp.xyz/idp-gateway/internal/ingresslimit/domain"
	"go.idp.xyz/idp-gateway/internal/ingresslimit/ports"
)

var base = time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

func newBlock(id, kind, value string) domain.Block {
	return domain.Block{ID: id, Kind: kind, Value: value, Reason: "滥用", By: "op-1", At: base}
}

func blocksFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "blocks.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func req(subject, tenant string) domain.Request {
	return domain.Request{Backend: "shipment", Subject: subject, Tenant: tenant, Route: "shipment-get"}
}

func skipIfRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root 不受目录权限限制")
	}
}

func TestLoadBlocksRefusesUnusableFiles(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string, mode os.FileMode) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	tests := map[string]string{
		"文件不在（丢了不等于全部解封）": filepath.Join(dir, "missing.json"),
		"别人可读":       write("open.json", `{"entries":[]}`, 0o644),
		"不是 JSON":    write("bad.json", `{`, 0o600),
		"没有 entries": write("noentries.json", `{}`, 0o600),
		"不认识的字段":     write("unknown.json", `{"entries":[],"x":1}`, 0o600),
		"表项不合格":      write("badentry.json", `{"entries":[{"id":"b1","kind":"route","value":"x","reason":"r","by":"u","at":"2026-12-03T10:00:00Z"}]}`, 0o600),
		"后面还有内容":     write("trailing.json", `{"entries":[]} {}`, 0o600),
	}
	for name, path := range tests {
		if _, err := LoadBlocks(path, nil); err == nil {
			t.Errorf("%s：读成了", name)
		}
	}
}

func TestBlockSurvivesARestart(t *testing.T) {
	path := blocksFile(t, `{"entries":[]}`)
	b, err := LoadBlocks(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Add(newBlock("blk-1", domain.BlockSubject, "client-a")); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(path)
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("文件权限 %v", info.Mode().Perm())
	}
	again, err := LoadBlocks(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := again.Current().Find(base, req("client-a", "")); !ok {
		t.Fatal("重启之后封禁不在了")
	}
}

func TestBlockAddRemoveAndDuplicates(t *testing.T) {
	b, err := LoadBlocks(blocksFile(t, `{"entries":[]}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Add(newBlock("blk-1", domain.BlockSubject, "client-a")); err != nil {
		t.Fatal(err)
	}
	existing, err := b.Add(newBlock("blk-2", domain.BlockSubject, "client-a"))
	if !errors.Is(err, ports.ErrDuplicate) || existing.ID != "blk-1" {
		t.Fatalf("同一个对象再封：%v %v", existing.ID, err)
	}
	if _, err := b.Remove("nope"); !errors.Is(err, ports.ErrNotFound) {
		t.Fatalf("%v", err)
	}
	removed, err := b.Remove("blk-1")
	if err != nil || removed.Value != "client-a" {
		t.Fatalf("%v %v", removed, err)
	}
	if _, ok := b.Current().Find(base, req("client-a", "")); ok {
		t.Fatal("解封之后还在拦")
	}
	// 文件也是空的：重启之后不会回来。
	again, err := LoadBlocks(b.path, nil)
	if err != nil || again.Current().Len() != 0 {
		t.Fatalf("%v", err)
	}
}

// 收紧先在内存里生效再落盘：落盘失败时封禁仍然有效，答 ErrNotPersisted；
// 放宽先落盘：写不成就什么也不改。
func TestTightenFirstAndLoosenOnlyAfterTheDiskWrite(t *testing.T) {
	skipIfRoot(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "blocks.json")
	if err := os.WriteFile(path, []byte(`{"entries":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	b, err := LoadBlocks(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Add(newBlock("blk-1", domain.BlockSubject, "client-a")); err != nil {
		t.Fatal(err)
	}
	// 目录变成只读：锁文件已经在，临时文件建不成。
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700)

	added, err := b.Add(newBlock("blk-2", domain.BlockSubject, "client-b"))
	if !errors.Is(err, ports.ErrNotPersisted) || added.ID != "blk-2" {
		t.Fatalf("落盘失败要答「已生效，没有落盘」：%v %v", added.ID, err)
	}
	if _, ok := b.Current().Find(base, req("client-b", "")); !ok {
		t.Fatal("收紧没有先在内存里生效")
	}
	// 没落盘的收紧不被文件盖掉：文件里只有 blk-1，内存里有两项。
	if b.Current().Len() != 2 {
		t.Fatalf("内存里 %d 项", b.Current().Len())
	}
	// 放宽写不成：什么也没改。
	if _, err := b.Remove("blk-1"); !errors.Is(err, ports.ErrNotWritten) {
		t.Fatalf("%v", err)
	}
	if _, ok := b.Current().Find(base, req("client-a", "")); !ok {
		t.Fatal("没写成的解封已经放行了")
	}
	// 目录恢复之后，下一次改动把没落盘的那项一并写下去。
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Add(newBlock("blk-3", domain.BlockTenant, "tenant-red")); err != nil {
		t.Fatal(err)
	}
	again, err := LoadBlocks(path, nil)
	if err != nil || again.Current().Len() != 3 {
		t.Fatalf("重启之后 %d 项：%v", again.Current().Len(), err)
	}
}

func TestUnreadableFileAtRunTimeKeepsThePreviousOne(t *testing.T) {
	var logs bytes.Buffer
	path := blocksFile(t, `{"entries":[]}`)
	b, err := LoadBlocks(path, slog.New(slog.NewJSONHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Add(newBlock("blk-1", domain.BlockSubject, "client-a")); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"坏 JSON": `{`, "表项不合格": `{"entries":[{"id":"x"}]}`} {
		swap(t, path, content, 0o600)
		for i := 0; i < 3; i++ {
			if _, ok := b.Current().Find(base, req("client-a", "")); !ok {
				t.Fatalf("%s：运行中读不成，没有沿用上一份", name)
			}
		}
	}
	// 权限被放宽也算读不成。
	swap(t, path, `{"entries":[]}`, 0o644)
	if _, ok := b.Current().Find(base, req("client-a", "")); !ok {
		t.Fatal("别人可读的文件替换了上一份")
	}
	if n := strings.Count(logs.String(), "did not load"); n != 3 {
		t.Fatalf("同一份坏文件只记一次，三份坏文件记 3 次，实际 %d：%s", n, logs.String())
	}
	// 之后换上好文件，就用新的。
	swap(t, path, `{"entries":[]}`, 0o600)
	if _, ok := b.Current().Find(base, req("client-a", "")); ok {
		t.Fatal("好文件没有被读进来")
	}
}

func swap(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	tmp := path + ".new"
	if err := os.WriteFile(tmp, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(tmp, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
}

// 另一个写手（另一个进程或人手）在磁盘上加了一项：这个实例写的时候把它并进来，不盖掉。
func TestAddMergesWhatSomeoneElseWroteToDisk(t *testing.T) {
	path := blocksFile(t, `{"entries":[]}`)
	b, err := LoadBlocks(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	other, err := wire.MarshalBlocks([]domain.Block{newBlock("blk-x", domain.BlockSubject, "client-x")})
	if err != nil {
		t.Fatal(err)
	}
	swap(t, path, string(other), 0o600)
	if _, err := b.Add(newBlock("blk-1", domain.BlockSubject, "client-a")); err != nil {
		t.Fatal(err)
	}
	for _, who := range []string{"client-x", "client-a"} {
		if _, ok := b.Current().Find(base, req(who, "")); !ok {
			t.Fatalf("%s 的封禁丢了", who)
		}
	}
}

func TestExpiredBlockIsListedButNotApplied(t *testing.T) {
	entry := newBlock("blk-1", domain.BlockSubject, "client-a")
	entry.ExpiresAt = base.Add(time.Minute)
	b, err := LoadBlocks(blocksFile(t, `{"entries":[]}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Add(entry); err != nil {
		t.Fatal(err)
	}
	if _, ok := b.Current().Find(base, req("client-a", "")); !ok {
		t.Fatal("到期之前不拦")
	}
	if _, ok := b.Current().Find(base.Add(time.Minute), req("client-a", "")); ok {
		t.Fatal("到期之后还在拦")
	}
	if len(b.List()) != 1 {
		t.Fatal("到期的项应当仍在列表里，等人删")
	}
	// 到期之后可以对同一个对象再封（不算重复）。
	again := newBlock("blk-2", domain.BlockSubject, "client-a")
	again.At = base.Add(2 * time.Minute)
	if _, err := b.Add(again); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentAddsAllLand(t *testing.T) {
	b, err := LoadBlocks(blocksFile(t, `{"entries":[]}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := b.Add(newBlock(fmt.Sprintf("blk-%d", i), domain.BlockSubject, fmt.Sprintf("client-%d", i))); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	again, err := LoadBlocks(b.path, nil)
	if err != nil || again.Current().Len() != 20 {
		t.Fatalf("%d 项：%v", again.Current().Len(), err)
	}
}
