package mirrorgit

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// FetchBranch brings GitHub's tip of one branch and its objects into the
// forge without moving any forge branch or leaving a tracking ref behind.
func TestFetchBranchLeavesForgeBranchesAlone(t *testing.T) {
	gs, gh, base := pullRepos(t)
	ahead := commitOnParent(t, gh, base, "made on github")
	mustGit(t, "", "--git-dir", gh, "update-ref", "refs/heads/main", ahead)

	tip, err := FetchBranch(context.Background(), gs, gh, "main")
	if err != nil {
		t.Fatal(err)
	}
	if tip != ahead {
		t.Fatalf("tip = %s; want GitHub's %s", tip, ahead)
	}
	if got := localTip(t, gs, "main"); got != base {
		t.Fatalf("forge main = %s; want it left at %s", got, base)
	}
	if got := strings.TrimSpace(gitCapture(t, gs, "cat-file", "-t", ahead)); got != "commit" {
		t.Fatalf("fetched commit is a %q in the forge", got)
	}
	if refs := strings.TrimSpace(gitCapture(t, gs, "for-each-ref", incomingRefPrefix)); refs != "" {
		t.Fatalf("incoming refs left behind: %s", refs)
	}
}

// A branch GitHub lacks, or a remote that is not there, is an error.
func TestFetchBranchErrors(t *testing.T) {
	gs, gh, _ := pullRepos(t)
	if _, err := FetchBranch(context.Background(), gs, gh, "release"); err == nil {
		t.Error("fetch of a branch GitHub lacks: want an error")
	}
	if _, err := FetchBranch(context.Background(), gs, filepath.Join(t.TempDir(), "gone.git"), "main"); err == nil {
		t.Error("fetch from a missing remote: want an error")
	}
}
