package repolocktest

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
)

func lock(t *testing.T, bare string) repolock.Write {
	t.Helper()
	w, err := Folders.Acquire(context.Background(), repolock.Repo{Bare: bare})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// One write at a time per folder.
func TestFoldersSerializeOneFolder(t *testing.T) {
	var active, maxActive int
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := lock(t, "/repo/a.git")
			defer w.End(context.Background())
			mu.Lock()
			active++
			maxActive = max(maxActive, active)
			mu.Unlock()
			time.Sleep(time.Millisecond)
			mu.Lock()
			active--
			mu.Unlock()
		}()
	}
	wg.Wait()
	if maxActive != 1 {
		t.Fatalf("expected serialized access (maxActive=1), got %d", maxActive)
	}
}

func TestFoldersDoNotSerializeTwoFolders(t *testing.T) {
	a := lock(t, "/repo/a.git")
	defer a.End(context.Background())
	done := make(chan struct{})
	go func() { b := lock(t, "/repo/b.git"); b.End(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("a write on another folder blocked")
	}
}

// A folder's write runs git in the folder, with the caller's context, and
// ends once.
func TestFolderWriteIsTheFolder(t *testing.T) {
	type key struct{}
	ctx := context.WithValue(context.Background(), key{}, 1)
	w := lock(t, "/repo/c.git")
	if w.Dir() != "/repo/c.git" {
		t.Fatalf("Dir = %q", w.Dir())
	}
	if w.Context(ctx) != ctx {
		t.Fatal("Context changed the write's context")
	}
	if err := w.End(ctx); err != nil {
		t.Fatal(err)
	}
	// A second End is a no-op, not a double unlock.
	if err := w.End(ctx); err != nil {
		t.Fatal(err)
	}
	lock(t, "/repo/c.git").End(ctx)
}

func TestFoldersNeedAFolder(t *testing.T) {
	if _, err := Folders.Acquire(context.Background(), repolock.Repo{ID: "01J"}); err == nil {
		t.Fatal("the folder lock took a repo with no folder")
	}
}
