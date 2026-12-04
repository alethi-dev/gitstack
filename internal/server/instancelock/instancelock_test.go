package instancelock

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// flock conflicts between distinct open file descriptions even within one
// process, so a second in-process Acquire faithfully models a second server.
func TestAcquireRefusesSecondInstance(t *testing.T) {
	dir := t.TempDir()
	first, err := Acquire(dir)
	if err != nil {
		t.Fatalf("first Acquire: %v", err)
	}
	defer first.Release()

	second, err := Acquire(dir)
	if err == nil {
		second.Release()
		t.Fatal("second Acquire succeeded; want refusal")
	}
	msg := err.Error()
	for _, want := range []string{
		"exactly one active instance",
		filepath.Join(dir, FileName),
		fmt.Sprintf("pid=%d", os.Getpid()), // names the live holder
		"docs/operations/production.md",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("refusal message missing %q\ngot: %s", want, msg)
		}
	}
}

func TestReleaseAllowsReacquire(t *testing.T) {
	dir := t.TempDir()
	first, err := Acquire(dir)
	if err != nil {
		t.Fatalf("first Acquire: %v", err)
	}
	if err := first.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
	second, err := Acquire(dir)
	if err != nil {
		t.Fatalf("Acquire after Release: %v", err)
	}
	if err := second.Release(); err != nil {
		t.Fatalf("second Release: %v", err)
	}
}

// A crashed process leaves the lock file behind but the kernel has already
// dropped its flock. Startup over that leftover must succeed without any
// manual cleanup.
func TestStaleLockFileFromCrashDoesNotBlockStartup(t *testing.T) {
	dir := t.TempDir()
	stale := "pid=999999 host=dead-node started=2026-01-01T00:00:00Z\n"
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(stale), 0o600); err != nil {
		t.Fatalf("seed stale lock file: %v", err)
	}
	l, err := Acquire(dir)
	if err != nil {
		t.Fatalf("Acquire over stale lock file: %v", err)
	}
	defer l.Release()

	// The holder metadata now names the live process, not the dead one.
	content, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatalf("read lock file: %v", err)
	}
	if strings.Contains(string(content), "pid=999999") {
		t.Errorf("lock file still carries the dead holder: %s", content)
	}
	if !strings.Contains(string(content), fmt.Sprintf("pid=%d", os.Getpid())) {
		t.Errorf("lock file does not name the live holder: %s", content)
	}
}

func TestReleaseIsIdempotentAndNilSafe(t *testing.T) {
	var nilLock *Lock
	if err := nilLock.Release(); err != nil {
		t.Fatalf("nil Release: %v", err)
	}
	l, err := Acquire(t.TempDir())
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	if err := l.Release(); err != nil {
		t.Fatalf("first Release: %v", err)
	}
	if err := l.Release(); err != nil {
		t.Fatalf("second Release: %v", err)
	}
}

func TestAcquireFailsWhenTheFolderIsMissing(t *testing.T) {
	_, err := Acquire(filepath.Join(t.TempDir(), "does-not-exist"))
	if err == nil {
		t.Fatal("Acquire in a missing folder succeeded; want error")
	}
}
