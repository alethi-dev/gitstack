package mirrorgit

import (
	"context"
	"testing"
)

// A GitHub branch whose name starts with "@" is never pulled onto the
// forge: "@<ulid>/<branch>" is how GitStack names a lane, and such an
// owner branch would collide with one.
func TestPullSkipsLaneShapedGitHubBranches(t *testing.T) {
	gs, gh, base := pullRepos(t)
	odd := "@" + laneULID + "/fix"
	mustGit(t, "", "--git-dir", gh, "update-ref", "refs/heads/"+odd, base)
	rep, err := PullFromGitHub(context.Background(), gs, gh, PullOptions{})
	if err != nil {
		t.Fatalf("pull: %v", err)
	}
	for _, a := range rep.Actions {
		if a.Branch == odd {
			t.Errorf("pull acted on %s: %+v", odd, a)
		}
	}
	if refs := gitCapture(t, gs, "for-each-ref", "--format=%(refname)", "refs/heads/@"); refs != "" {
		t.Errorf("forge got %s", refs)
	}
	if _, err := FetchBranch(context.Background(), gs, gh, odd); err == nil {
		t.Error("FetchBranch fetched an @-branch")
	}
}
