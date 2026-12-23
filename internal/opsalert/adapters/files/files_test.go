package files

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/opsalert/domain"
)

func TestTheStateSurvivesARestartAndIsPrivate(t *testing.T) {
	dir := t.TempDir()
	store := State{Path: filepath.Join(dir, "state.json")}
	if s, err := store.Load(); err != nil || s.Incidents == nil {
		t.Fatalf("no file yet: %+v %v", s, err)
	}
	state := domain.NewState()
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	state.Observe([]domain.Item{{Kind: "keeper_down", Pool: "p", Severity: domain.SeverityAction}}, false, now, domain.Policy{})
	state.LastDaily = "2026-12-23"
	if err := store.Save(state); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(store.Path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", info.Mode(), err)
	}
	back, err := store.Load()
	if err != nil || back.LastDaily != "2026-12-23" || back.Incidents["keeper_down|p"] == nil || !back.Incidents["keeper_down|p"].FirstSeen.Equal(now) {
		t.Fatalf("%+v %v", back, err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".state-*")); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
	for _, broken := range []string{"", "{", `{"v":9}`} {
		if err := os.WriteFile(store.Path, []byte(broken), 0o600); err != nil {
			t.Fatal(err)
		}
		if s, err := store.Load(); err == nil || s.Incidents == nil {
			t.Errorf("%q: %+v %v", broken, s, err)
		}
	}
}

func TestTheAddressFileMustBePrivate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "webhook")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for mode, ok := range map[os.FileMode]bool{0o400: true, 0o600: true, 0o640: true, 0o440: true, 0o644: false, 0o660: false, 0o604: false} {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		if _, err := Secret(path); (err == nil) != ok {
			t.Errorf("%04o: %v", mode, err)
		}
	}
	link := path + ".link"
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Secret(link); err == nil {
		t.Error("a link was followed")
	}
}
