package local

import (
	"context"
	"errors"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// The web forms' creates write a review's record and manifest themselves,
// past the push's merge check, so they refuse a merge in the review's
// commits too: a `git merge -s ours` keeps the reviewed tree, so the diff
// would hide the side commit a land replays in.

// mergeCommit is `git merge -s ours ours side` in the workbench at bare:
// a commit with ours's tree and the parents ours, side.
func mergeCommit(t *testing.T, bare, ours, side string) string {
	t.Helper()
	return runGitT(t, bare, "commit-tree", ours+"^{tree}", "-p", ours, "-p", side, "-m", "merge side")
}

// deltaRepo is acme/site with main at base and feat at tip(base), stored
// on the test's core.
func deltaRepo(t *testing.T, feat func(bare, base string) string) (root string, repo gitserver.RepoID) {
	t.Helper()
	onCore(t)
	root = t.TempDir()
	if err := repotest.Create(root, "acme", "site"); err != nil {
		t.Fatal(err)
	}
	bare := repotest.Path(root, "acme", "site")
	base := gittest.WriteCommits(t, bare, gittest.Commit{Ref: "refs/heads/main", Message: "base", Files: map[string]string{"m.txt": "m\n"}})[0]
	runGitT(t, bare, "update-ref", "refs/heads/feat", feat(bare, base))
	storeOnCore(t, bare)
	return root, repotest.RepoID("acme", "site")
}

// checkMergeInReview fails t unless err is the 409 merge_in_review refusal.
func checkMergeInReview(t *testing.T, what string, err error) {
	t.Helper()
	var se *gitserver.StackError
	if !errors.As(err, &se) || se.Status != 409 || se.Code != "merge_in_review" || se.Details["merge_sha"] == "" {
		t.Fatalf("%s = %v; want 409 merge_in_review naming the merge", what, err)
	}
}

// TestCreateBranchDeltaReviewRefusesAMerge: a compare branch whose tip is
// a merge is refused, by the create and by its preview.
func TestCreateBranchDeltaReviewRefusesAMerge(t *testing.T) {
	root, repo := deltaRepo(t, func(bare, base string) string {
		cs := gittest.WriteCommits(t, bare,
			gittest.Commit{Parent: base, Message: "reviewed", Files: map[string]string{"t.txt": "t\n"}},
			gittest.Commit{Parent: base, Message: "side", Files: map[string]string{"evil.txt": "evil\n"}})
		return mergeCommit(t, bare, cs[0], cs[1])
	})
	ctx := context.Background()
	_, err := NewStacks(root, StacksConfig{}, catchUpCallbacks{&fakeCallbacks{}}).CreateReview(ctx, gitserver.CreateReviewRequest{
		Repo: repo, Branch: "feat", CompareTo: "main", DefaultBranch: "main", Title: "feat"})
	checkMergeInReview(t, "CreateReview", err)
	_, err = New(root).PreviewBranchDelta(ctx, gitserver.BranchDeltaRequest{Repo: repo, Base: "main", Compare: "feat", DefaultBranch: "main"})
	checkMergeInReview(t, "PreviewBranchDelta", err)
}

// TestCreateBranchDeltaReviewAllowsBaseMerges: a merge already on the
// base branch, below the merge-base, is the base's history, not the
// review's.
func TestCreateBranchDeltaReviewAllowsBaseMerges(t *testing.T) {
	root, repo := deltaRepo(t, func(bare, base string) string {
		side := gittest.WriteCommits(t, bare, gittest.Commit{Parent: base, Message: "side", Files: map[string]string{"s.txt": "s\n"}})[0]
		merged := mergeCommit(t, bare, base, side)
		runGitT(t, bare, "update-ref", "refs/heads/main", merged)
		return gittest.WriteCommits(t, bare, gittest.Commit{Parent: merged, Message: "reviewed", Files: map[string]string{"t.txt": "t\n"}})[0]
	})
	if _, err := NewStacks(root, StacksConfig{}, catchUpCallbacks{&fakeCallbacks{}}).CreateReview(context.Background(), gitserver.CreateReviewRequest{
		Repo: repo, Branch: "feat", CompareTo: "main", DefaultBranch: "main", Title: "feat"}); err != nil {
		t.Fatalf("CreateReview over a base with a merge: %v", err)
	}
}

// TestPromoteUncoveredRefusesAMerge: commits above the top review that
// include a merge are refused.
func TestPromoteUncoveredRefusesAMerge(t *testing.T) {
	root, bare, _, tips := unrecordedPush(t)
	cs := gittest.WriteCommits(t, bare,
		gittest.Commit{Parent: tips[1], Message: "above", Files: map[string]string{"u.txt": "u\n"}},
		gittest.Commit{Parent: tips[1], Message: "side", Files: map[string]string{"evil.txt": "evil\n"}})
	runGitT(t, bare, "update-ref", "refs/heads/feat", mergeCommit(t, bare, cs[0], cs[1]))
	sendToCore(t, bare, "refs/heads/feat")
	_, err := NewStacks(root, StacksConfig{}, catchUpCallbacks{&fakeCallbacks{}}).CreateReview(context.Background(), gitserver.CreateReviewRequest{
		Repo: repotest.RepoID("acme", "site"), Branch: "feat", DefaultBranch: "main", Title: "third"})
	checkMergeInReview(t, "CreateReview", err)
}
