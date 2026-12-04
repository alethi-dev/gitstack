package store_test

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// pinnedRepo is an empty bare repo with an empty commit at refs/heads/main.
func pinnedRepo(t *testing.T) (bare, commit string) {
	t.Helper()
	bare = filepath.Join(t.TempDir(), "pinned.git")
	gitRun(t, "", "init", "--bare", "--initial-branch=main", bare)
	tree := gitRun(t, "", "--git-dir", bare, "mktree")
	commit = gitRun(t, "", "--git-dir", bare, "-c", "user.name=t", "-c", "user.email=t@x", "commit-tree", tree, "-m", "base")
	gitRun(t, "", "--git-dir", bare, "update-ref", "refs/heads/main", commit)
	return bare, commit
}

// gitRun runs git with stdin and returns its trimmed output.
func gitRun(t *testing.T, stdin string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

// manifestRef points branch's manifest ref at a blob holding body.
func manifestRef(t *testing.T, bare, branch, body string) {
	t.Helper()
	blob := gitRun(t, body, "--git-dir", bare, "hash-object", "-w", "--stdin")
	gitRun(t, "", "--git-dir", bare, "update-ref", "refs/gitstack/branches/"+branch+"/manifest", blob)
}

// The floor is the highest review number a pin or a manifest row names;
// a manifest that does not parse still counts by the ids its text names,
// and one that names none fails the read rather than lower the floor.
func TestPinnedReviewNumber(t *testing.T) {
	ctx := context.Background()
	bare, commit := pinnedRepo(t)
	if n, err := store.PinnedReviewNumber(ctx, bare); err != nil || n != 0 {
		t.Fatalf("an empty repo = %d, %v; want 0", n, err)
	}
	gitRun(t, "", "--git-dir", bare, "update-ref", "refs/gitstack/reviews/R7/patchsets/1", commit)
	if n, err := store.PinnedReviewNumber(ctx, bare); err != nil || n != 7 {
		t.Fatalf("with R7's pin = %d, %v; want 7", n, err)
	}
	manifestRef(t, bare, "feat", `{"branch":"feat","reviews":[{"review_id":"R3"},{"review_id":"R9"}]}`)
	if n, err := store.PinnedReviewNumber(ctx, bare); err != nil || n != 9 {
		t.Fatalf("with a manifest naming R9 = %d, %v; want 9", n, err)
	}
	manifestRef(t, bare, "broken", `{"branch":"broken","reviews":[{"review_id":"R12"}`)
	if n, err := store.PinnedReviewNumber(ctx, bare); err != nil || n != 12 {
		t.Fatalf("with a manifest that does not parse naming R12 = %d, %v; want 12", n, err)
	}
	manifestRef(t, bare, "junk", `not a manifest`)
	if n, err := store.PinnedReviewNumber(ctx, bare); err == nil {
		t.Fatalf("with a manifest naming nothing readable = %d; want an error", n)
	}
}
