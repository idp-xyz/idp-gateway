package binaryvalidator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/routecompile/ports"
)

func TestLockMismatchDoesNotRunTheBinary(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "agentgateway")
	if err := os.WriteFile(bin, []byte("not-a-real-gateway"), 0o755); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("not-a-real-gateway"))
	lock := filepath.Join(dir, "lock.json")
	body := `{"version":"1.7.0","sha256":{"probe":"deadbeef"}}`
	if err := os.WriteFile(lock, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	err := (Validator{Binary: bin, LockFile: lock}).Validate(context.Background(), []byte("config: {}\n"), "", "")
	if !errors.Is(err, ports.ErrRefused) || err == nil {
		t.Fatal(err)
	}
	matched := filepath.Join(dir, "lock-ok.json")
	okBody := `{"sha256":{"probe":"` + hex.EncodeToString(sum[:]) + `"}}`
	if err := os.WriteFile(matched, []byte(okBody), 0o644); err != nil {
		t.Fatal(err)
	}
	err = (Validator{Binary: bin, LockFile: matched}).Validate(context.Background(), []byte("config: {}\n"), "", "")
	if errors.Is(err, ports.ErrRefused) {
		t.Fatal("hash matched, but the failure was reported as a lock refusal")
	}
	if err == nil {
		t.Fatal("a fake binary should not validate")
	}
}

func fakeBinary(t *testing.T, script string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "agentgateway")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestBinaryThatDoesNotReturnIsReportedInWords(t *testing.T) {
	bin := fakeBinary(t, "exec sleep 30")
	start := time.Now()
	err := (Validator{Binary: bin, RunTimeout: 300 * time.Millisecond}).Validate(context.Background(), []byte("config: {}\n"), "", "")
	if time.Since(start) > 10*time.Second {
		t.Fatalf("took %s", time.Since(start))
	}
	if !errors.Is(err, ports.ErrRefused) {
		t.Fatalf("not a refusal: %v", err)
	}
	for _, want := range []string{"did not return within 300ms", "deadlock", "more than 42 routes carry extAuthz"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("message lacks %q: %v", want, err)
		}
	}
	if strings.Contains(err.Error(), "signal: killed") {
		t.Fatalf("message still says signal: killed: %v", err)
	}
}

func TestBinaryRefusalKeepsItsOwnMessage(t *testing.T) {
	bin := fakeBinary(t, "echo 'Error: routes[3]: bad thing' >&2; exit 1")
	err := (Validator{Binary: bin}).Validate(context.Background(), []byte("config: {}\n"), "", "")
	if !errors.Is(err, ports.ErrRefused) || !strings.Contains(err.Error(), "routes[3]: bad thing") {
		t.Fatal(err)
	}
}

func TestCancelledContextIsNotTheBinaryDeadlock(t *testing.T) {
	bin := fakeBinary(t, "exec sleep 30")
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	err := (Validator{Binary: bin, RunTimeout: time.Minute}).Validate(ctx, []byte("config: {}\n"), "", "")
	if err == nil || errors.Is(err, ports.ErrRefused) || strings.Contains(err.Error(), "deadlock") {
		t.Fatal(err)
	}
}

func TestRelativeBinaryPathIsResolvedAgainstTheWorkingDirectory(t *testing.T) {
	bin := fakeBinary(t, "exit 0")
	t.Chdir(filepath.Dir(bin))
	for _, rel := range []string{"./agentgateway"} {
		if err := (Validator{Binary: rel}).Validate(context.Background(), []byte("config: {}\n"), "", ""); err != nil {
			t.Fatalf("%s: %v", rel, err)
		}
	}
}

func TestRelativeBinaryPathWithLockFile(t *testing.T) {
	bin := fakeBinary(t, "exit 0")
	data, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	lock := filepath.Join(filepath.Dir(bin), "lock.json")
	if err := os.WriteFile(lock, []byte(`{"sha256":{"x":"`+hex.EncodeToString(sum[:])+`"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(filepath.Dir(bin))
	if err := (Validator{Binary: "./agentgateway", LockFile: "lock.json"}).Validate(context.Background(), []byte("config: {}\n"), "", ""); err != nil {
		t.Fatal(err)
	}
}

func TestMissingRelativeBinaryNamesThePathGiven(t *testing.T) {
	t.Chdir(t.TempDir())
	err := (Validator{Binary: "some/relative/path"}).Validate(context.Background(), []byte("config: {}\n"), "", "")
	if err == nil || !strings.Contains(err.Error(), `"some/relative/path"`) {
		t.Fatalf("error does not name the given path: %v", err)
	}
}

func TestBareBinaryNameIsFoundOnPath(t *testing.T) {
	bin := fakeBinary(t, "exit 0")
	t.Setenv("PATH", filepath.Dir(bin)+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := (Validator{Binary: "agentgateway"}).Validate(context.Background(), []byte("config: {}\n"), "", ""); err != nil {
		t.Fatal(err)
	}
}
