//go:build integration

package integration_test

import (
	"strings"
	"testing"
)

// A repo renamed with an open stack keeps working through its old name
// (gs says it moved), the stack lands after the rename, an archive refuses
// pushes while fetches go on, and once a new repo takes the old name an old
// clone's push of unrelated history is refused until the clone is pointed
// at the renamed repo (docs/design/2026-12-01-repo-rename.md).
func TestRepoRenameArchiveAndReuse(t *testing.T) {
	t.Parallel()
	repo, clone := buildSingleReviewBranch(t, "feat", "feat: two files")
	name := strings.TrimPrefix(repo, "alice/")
	renamed := name + "-archive"

	// Renamed from outside the clone, which keeps the old URL.
	if out := mustGS(t, "", "repo", "rename", "--force", renamed, repo); !strings.Contains(out, repo+" is now alice/"+renamed) {
		t.Fatalf("rename output:\n%s", out)
	}
	mustGitIn(t, clone, "fetch", "origin") // the old name still serves the repo
	out, err := runGS(clone, "stack")
	if err != nil || !strings.Contains(out, repo+" is now alice/"+renamed) || !strings.Contains(out, "gs remote set-url origin") {
		t.Fatalf("gs stack through the old name: %v\n%s", err, out)
	}

	// The stack opened before the rename lands after it.
	if out, err := runGS(clone, "submit", "R1"); err != nil {
		t.Fatalf("submit after the rename: %v\n%s", err, out)
	}

	// Archived: a push is refused, a fetch is not.
	mustGS(t, "", "repo", "archive", "--force", "alice/"+renamed)
	mustGitIn(t, clone, "checkout", "-q", "-b", "after-archive", "origin/main")
	commitNewFile(t, clone, "c.txt", "c\n", "C")
	if out, err := runGS(clone, "push"); err == nil || !strings.Contains(out, "is archived, so it is read-only") {
		t.Fatalf("push to the archived repo: %v\n%s", err, out)
	}
	mustGitIn(t, clone, "fetch", "origin")
	mustGS(t, "", "repo", "unarchive", "alice/"+renamed)

	// A new repo takes the old name: the redirect stops, and the old
	// clone's push of its own history is refused as unrelated.
	mustGS(t, "", "repo", "create", "--seed", "--first-review", "5000", name)
	out, err = runGS(clone, "push")
	if err == nil || !strings.Contains(out, "shares no history") || !strings.Contains(out, "gs remote set-url origin "+serverURL+"/alice/"+renamed+".git") {
		t.Fatalf("old clone's push to the reused name: %v\n%s", err, out)
	}

	// The new repo numbers its first review from 5000.
	fresh := t.TempDir()
	mustGS(t, "", "clone", repo, fresh)
	mustGitIn(t, fresh, "config", "user.email", "alice@gitstack.test")
	mustGitIn(t, fresh, "config", "user.name", "alice")
	mustGitIn(t, fresh, "checkout", "-q", "-b", "first")
	commitNewFile(t, fresh, "f.txt", "f\n", "F")
	if out := mustGS(t, fresh, "review", "create", "-t", "first"); !strings.Contains(out, "created R5000") {
		t.Fatalf("first review of the new repo:\n%s", out)
	}

	// Pointed at the renamed repo, the clone pushes again.
	mustGS(t, clone, "remote", "set-url", "origin", serverURL+"/alice/"+renamed+".git")
	if out, err := runGS(clone, "push"); err != nil {
		t.Fatalf("push after set-url: %v\n%s", err, out)
	}
}
