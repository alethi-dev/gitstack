package mirrorgit

import (
	"context"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// A GitHub pull request's branch (gh-pr/<n>) holds the PR author's code,
// often from a fork. The last step before git push refuses it like a lane,
// whatever queued it, creation or deletion: as a branch of the base repo
// its workflows would run with the repo's secrets.
func TestPushMirrorMoveRefusesPullRequestBranches(t *testing.T) {
	gs, gh, base := pullRepos(t)
	fork := commitOnParent(t, gs, base, "fork work")
	mustGit(t, "", "--git-dir", gs, "update-ref", "refs/heads/gh-pr/7", fork)

	for _, mv := range []gitserver.MirrorMove{
		{Branch: "gh-pr/7", New: fork},
		{Branch: "gh-pr/7", New: fork, Force: true},
		{Branch: "gh-pr/7", New: ""},
	} {
		err := PushMirrorMove(context.Background(), gs, gh, mv)
		if err == nil || !strings.Contains(err.Error(), "refusing to mirror pull request branch") {
			t.Fatalf("PushMirrorMove(%+v) err = %v; want the pull request refusal", mv, err)
		}
	}
	if got := ghHas(t, gh, "gh-pr/7"); got != "" {
		t.Fatalf("GitHub got gh-pr/7 at %s", got)
	}
}

// A gh-pr/<n> branch on GitHub (leaked before the mirror stopped sending
// them, or made there by hand) never reaches the forge's pull request
// branches: the pull neither creates one nor moves one, since only the
// materializer writes them.
func TestPullSkipsPullRequestBranches(t *testing.T) {
	gs, gh, base := pullRepos(t)
	mustGit(t, "", "--git-dir", gh, "update-ref", "refs/heads/gh-pr/9", commitOnParent(t, gh, base, "github only"))
	mustGit(t, "", "--git-dir", gs, "update-ref", "refs/heads/gh-pr/3", base)
	mustGit(t, "", "--git-dir", gh, "update-ref", "refs/heads/gh-pr/3", commitOnParent(t, gh, base, "github ahead"))

	rep, err := PullFromGitHub(context.Background(), gs, gh, PullOptions{})
	if err != nil {
		t.Fatalf("pull: %v", err)
	}
	for _, b := range []string{"gh-pr/9", "gh-pr/3"} {
		if a := actionFor(rep, b); a.Action != "<absent>" {
			t.Errorf("pull acted on %s: %+v", b, a)
		}
	}
	if refs := gitCapture(t, gs, "for-each-ref", "--format=%(refname)", "refs/heads/gh-pr/9"); refs != "" {
		t.Errorf("forge got %s", refs)
	}
	if got := localTip(t, gs, "gh-pr/3"); got != base {
		t.Errorf("forge gh-pr/3 = %s; want it left at %s", got, base)
	}
}
