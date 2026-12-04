package reviewdbtest

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

func TestMain(m *testing.M) { Main(m) }

// A unit of work whose function never returns (t.FailNow's
// runtime.Goexit, or a panic) rolls its Postgres transaction back on the
// way out, so it holds neither its connection nor the repo's row: the next
// write to the repo goes through at once, and the aborted write is gone.
func TestApplyThatDoesNotReturnRollsBack(t *testing.T) {
	for _, tc := range []struct {
		name  string
		abort func()
	}{
		{"goexit", runtime.Goexit},
		{"panic", func() { panic("boom") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bare := filepath.Join(t.TempDir(), repotest.ID("acme", "abort-"+tc.name)+".git")
			if out, err := exec.Command("git", "init", "--bare", bare).CombinedOutput(); err != nil {
				t.Fatalf("git init: %v\n%s", err, out)
			}
			h := storetest.MustOpen(t, bare)
			ctx := context.Background()
			rec := &store.Review{ReviewID: "R1", Status: store.StatusOpen, BranchName: "b", CreatedAt: "2026-10-21T00:00:00Z"}
			var wg sync.WaitGroup
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { _ = recover() }()
				_ = store.Apply(ctx, h, func(w store.Writer) error {
					if _, err := w.SaveReview(ctx, rec, ""); err != nil {
						t.Errorf("save: %v", err)
						return err
					}
					tc.abort()
					return nil
				})
			}()
			wg.Wait()

			wctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			if _, _, err := h.LoadReview(wctx, "R1"); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("the aborted unit's record: err = %v, want ErrNotFound", err)
			}
			if _, err := store.SaveReview(wctx, h, rec, ""); err != nil {
				t.Errorf("a write after the aborted unit: %v (its transaction still holds the repo)", err)
			}
		})
	}
}

// A handle opened without the repo's id is refused, as the server
// refuses it: the id keys the repo's rows.
func TestIDlessOpenIsRefused(t *testing.T) {
	bare := filepath.Join(t.TempDir(), repotest.ID("acme", "idless")+".git")
	if out, err := exec.Command("git", "init", "--bare", bare).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	h, err := store.Open(context.Background(), store.Repo{Bare: bare})
	if err == nil {
		h.Close()
	}
	if !errors.Is(err, store.ErrUnavailable) {
		t.Errorf("Open with no id: err = %v, want ErrUnavailable", err)
	}
}

// A handle opened by a goroutine that holds one is a leak; one opened after
// the first is closed, or by another goroutine, is not.
func TestNestedOpenIsALeak(t *testing.T) {
	// The package's own leaks are kept for Run's report.
	leaks.mu.Lock()
	saved := leaks.nested
	leaks.nested = nil
	leaks.mu.Unlock()
	t.Cleanup(func() {
		leaks.mu.Lock()
		leaks.nested = saved
		leaks.mu.Unlock()
	})
	closeOuter := watchOpen(1, "outer")
	closeOther := watchOpen(2, "other goroutine")
	closeOther()
	if len(leaks.nested) != 0 {
		t.Fatalf("another goroutine's open was a leak: %v", leaks.nested)
	}
	closeOuter()
	closeAgain := watchOpen(1, "after")
	closeAgain()
	if len(leaks.nested) != 0 {
		t.Fatalf("an open after the first closed was a leak: %v", leaks.nested)
	}
	closeOuter = watchOpen(1, "outer")
	closeInner := watchOpen(1, "inner")
	closeInner()
	closeOuter()
	if len(leaks.nested) != 1 {
		t.Fatalf("nested open: leaks = %v, want one", leaks.nested)
	}
	if holding.open[1] != nil {
		t.Errorf("goroutine 1 still holds %v", holding.open[1])
	}
}

// The lock-order check notes a repo lock taken by a goroutine that holds a
// counted handle, and nothing else: a goroutine holding none, or another
// goroutine's handle, is fine.
func TestLockOrderCheck(t *testing.T) {
	leaks.mu.Lock()
	saved := leaks.nested
	leaks.nested = nil
	leaks.mu.Unlock()
	t.Cleanup(func() {
		leaks.mu.Lock()
		leaks.nested = saved
		leaks.mu.Unlock()
	})
	lockOrderCheck("/repo.git")
	other := watchOpen(goroutineID()+1_000_000, "another goroutine's operation")
	lockOrderCheck("/repo.git")
	other()
	if len(leaks.nested) != 0 {
		t.Fatalf("a repo lock with no handle held was noted: %v", leaks.nested)
	}
	mine := watchOpen(goroutineID(), "this goroutine's operation")
	lockOrderCheck("/repo.git")
	mine()
	if len(leaks.nested) != 1 {
		t.Fatalf("a repo lock taken holding a handle: leaks = %v, want one", leaks.nested)
	}
	for what := range leaks.nested {
		if !strings.Contains(what, "this goroutine's operation") || !strings.Contains(what, "TestLockOrderCheck") {
			t.Errorf("the note names neither the handle's opener nor the lock's taker: %s", what)
		}
	}
}
