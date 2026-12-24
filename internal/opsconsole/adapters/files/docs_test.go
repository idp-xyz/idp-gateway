package files

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDocsFilesReplaceTheSourceAndReadOnlyARegularStatusFile(t *testing.T) {
	dir := t.TempDir()
	source, status := filepath.Join(dir, "source.json"), filepath.Join(dir, "status.json")
	f := NewDocsFiles(source, status)
	for _, body := range []string{`{"v":1}`, `{"v":1,"release":2}`} {
		if err := f.WriteSource([]byte(body)); err != nil {
			t.Fatal(err)
		}
		raw, _ := os.ReadFile(source)
		info, _ := os.Stat(source)
		if string(raw) != body+"\n" || info.Mode().Perm() != 0o640 {
			t.Fatalf("%s %v", raw, info.Mode())
		}
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatalf("a temporary file is left: %v", entries)
	}
	if _, ok, err := f.Status(); ok || err != nil {
		t.Fatalf("no file yet: %v %v", ok, err)
	}
	good := `{"state":"ok","checked_at":"2026-12-24T06:00:00Z","release":23}`
	if err := os.WriteFile(status, []byte(good), 0o640); err != nil {
		t.Fatal(err)
	}
	if s, ok, err := f.Status(); !ok || err != nil || s.Release != 23 {
		t.Fatalf("%+v %v %v", s, ok, err)
	}
	// 写它的是另一个账号：放一个符号链接、一个过大的文件，都不读
	elsewhere := filepath.Join(dir, "elsewhere")
	if err := os.Rename(status, elsewhere); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, status); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := f.Status(); ok || err == nil {
		t.Fatal("a symlink was followed")
	}
	_ = os.Remove(status)
	if err := os.WriteFile(status, []byte(good+strings.Repeat(" ", maxDocsStatusBytes)), 0o640); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := f.Status(); ok || err == nil {
		t.Fatal("an oversized file was read")
	}
}
