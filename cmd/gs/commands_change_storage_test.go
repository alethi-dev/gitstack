package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
)

// TestCommitReviewStopsWhileReviewStorageIsDown pins gs commit --review in
// a checkout that has not synced its branch while the server's review
// storage is down: the branch may carry a stack the server cannot show, so
// it refuses before committing, rather than carving the whole branch as a
// fresh stack.
func TestCommitReviewStopsWhileReviewStorageIsDown(t *testing.T) {
	home := setupFreezeTest(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"code":"review_storage_unavailable","message":"review storage is unavailable, try again"}}`))
	}))
	defer srv.Close()
	dir := filepath.Join(home, ".config", "gs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("server = \""+srv.URL+"\"\ntoken = \"t\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	wd := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", wd}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "feature")
	git("config", "user.email", "test@example.com")
	git("config", "user.name", "test")
	git("remote", "add", "origin", srv.URL+"/acme/api.git")
	if err := os.WriteFile(filepath.Join(wd, "a.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "a.txt")
	git("commit", "-q", "-m", "first")
	head := git("rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(wd, "b.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "b.txt")
	t.Chdir(wd)

	err := newCommand().Run(context.Background(), []string{"gs", "commit", "-m", "second", "--review", "-t", "second"})
	if err == nil || err.Error() != reviewclient.ReviewStorageUnavailableMsg {
		t.Fatalf("gs commit --review = %v, want %q", err, reviewclient.ReviewStorageUnavailableMsg)
	}
	if got := git("rev-parse", "HEAD"); got != head {
		t.Errorf("HEAD moved to %s, want no commit (%s)", got, head)
	}
}
