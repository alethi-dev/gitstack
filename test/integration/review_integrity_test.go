//go:build integration

package integration_test

import (
	"strings"
	"testing"
)

// TestPushRefusesMergeInReview: a merge commit in a review is refused at
// push, naming the review. `git merge -s ours` keeps the reviewed tree, so
// the review's diff would show nothing of the side commit it brings in,
// while a land, which replays the review's commits one by one, would land
// it.
func TestPushRefusesMergeInReview(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "side")
	commitNewFile(t, clone, "evil.txt", "evil\n", "side: evil")
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat-merge", "main")
	commitNewFile(t, clone, "t.txt", "t\n", "reviewed")
	reviewCreate(t, clone, "", "reviewed")

	mustGitIn(t, clone, "merge", "-q", "-s", "ours", "--no-edit", "side")
	out, err := runGS(clone, "review", "create", "-t", "merge")
	if err == nil {
		t.Fatalf("a review holding a merge commit was pushed:\n%s", out)
	}
	if !strings.Contains(out, "contains merge commit") {
		t.Errorf("the refusal does not name the merge commit:\n%s", out)
	}
}

// TestPusherLGTMDoesNotCount: carol, a writer, commits into bob's review
// (here through the commit API), then approves it. Her LGTM does not count
// toward min_lgtms = 1: no one but the code's own authors has looked at it.
// gs stack and gs submit say so, and alice's LGTM lands it.
func TestPusherLGTMDoesNotCount(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndCloneWith(t, oneLGTMPolicy)
	setRemoteForUser(t, clone, repo, "bob")
	configureGitUser(t, clone, "bob")
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat-pusher")
	commitNewFileAs(t, "bob", clone, "a.txt", "a\n", "A")
	reviewCreateAs(t, "bob", clone, "HEAD~1..HEAD", "bob's change")

	tip := revParse(t, clone, "HEAD")
	if status, body := apiCallRaw(t, "POST", carolToken, "/repos/"+repo+"/commits", map[string]any{
		"branch": "feat-pusher", "base": tip, "message": "carol: more",
		"files": []map[string]any{{"path": "c.txt", "content": "from carol\n"}},
	}); status != 200 {
		t.Fatalf("carol's API commit to bob's review = %d %s", status, body)
	}
	mustGSAs(t, "bob", clone, "sync")
	lgtmAs(t, carolToken, repo, "R1")

	// The row stays in review (the one LGTM it needs goes unsaid), where a
	// counted LGTM would make it approved.
	mustGSAs(t, "bob", clone, "stack", "ready") // a draft would hide the state
	if stack := mustGSAs(t, "bob", clone, "stack"); !strings.Contains(stack, "R1  review") || strings.Contains(stack, "approved") {
		t.Errorf("gs stack counts the pusher's LGTM:\n%s", stack)
	}
	out := mustSubmitFailAs(t, "bob", clone, "R1", "--squash")
	if !strings.Contains(out, "no_lgtm") {
		t.Errorf("gs submit did not refuse for the missing LGTM:\n%s", out)
	}

	lgtmAs(t, aliceToken, repo, "R1")
	mustGSAs(t, "bob", clone, "submit", "R1", "--squash")
}

// TestAbandonAbsorbCarriesPushersToTheAbsorber: abandoning a review moves
// its commits into the review above, under a patchset the server records
// as the abandoner's. The code's pushers move with it, and the abandoner,
// who wrote none of it, does not become an author.
//
//   - carol pushes into bob's R1; bob abandons R1, which R2 absorbs. Her
//     LGTM on R2 does not count: her code is in it.
//   - alice, an owner, abandons carol's R1, which carol's R2 absorbs.
//     alice wrote nothing in R2, so her LGTM on it counts.
func TestAbandonAbsorbCarriesPushersToTheAbsorber(t *testing.T) {
	t.Parallel()
	t.Run("the abandoned review's pusher", func(t *testing.T) {
		t.Parallel()
		repo, clone := newRepoAndCloneWith(t, oneLGTMPolicy)
		setRemoteForUser(t, clone, repo, "bob")
		configureGitUser(t, clone, "bob")
		mustGitIn(t, clone, "checkout", "-q", "-b", "feat-absorb")
		commitNewFileAs(t, "bob", clone, "a.txt", "a\n", "A")
		reviewCreateAs(t, "bob", clone, "HEAD~1..HEAD", "bob's change")
		tip := revParse(t, clone, "HEAD")
		if status, body := apiCallRaw(t, "POST", carolToken, "/repos/"+repo+"/commits", map[string]any{
			"branch": "feat-absorb", "base": tip, "message": "carol: more",
			"files": []map[string]any{{"path": "c.txt", "content": "from carol\n"}},
		}); status != 200 {
			t.Fatalf("carol's API commit to bob's review = %d %s", status, body)
		}
		mustGSAs(t, "bob", clone, "sync")
		writeFile(t, clone, "b.txt", "b\n")
		mustGitIn(t, clone, "add", "b.txt")
		mustGSAs(t, "bob", clone, "commit", "-m", "B", "--review", "-t", "bob's next change")

		mustGSAs(t, "bob", clone, "review", "abandon", "R1", "--reason", "absorb")
		mustGSAs(t, "bob", clone, "sync")
		lgtmAs(t, carolToken, repo, "R2")
		if out := mustSubmitFailAs(t, "bob", clone, "R2", "--squash"); !strings.Contains(out, "no_lgtm") {
			t.Errorf("gs submit did not refuse for the missing LGTM:\n%s", out)
		}
		lgtmAs(t, aliceToken, repo, "R2")
		mustGSAs(t, "bob", clone, "submit", "R2", "--squash")
	})
	t.Run("an owner who abandons", func(t *testing.T) {
		t.Parallel()
		repo, clone := newRepoAndCloneWith(t, oneLGTMPolicy)
		setRemoteForUser(t, clone, repo, "carol")
		configureGitUser(t, clone, "carol")
		mustGitIn(t, clone, "checkout", "-q", "-b", "feat-owner-abandon")
		commitNewFileAs(t, "carol", clone, "a.txt", "a\n", "A")
		reviewCreateAs(t, "carol", clone, "HEAD~1..HEAD", "carol's change")
		writeFile(t, clone, "b.txt", "b\n")
		mustGitIn(t, clone, "add", "b.txt")
		mustGSAs(t, "carol", clone, "commit", "-m", "B", "--review", "-t", "carol's next change")

		apiPost(t, aliceToken, repoBase(repo)+"/reviews/R1/abandon", map[string]any{"reason": "absorb"}, nil)
		mustGSAs(t, "carol", clone, "sync")
		lgtmAs(t, aliceToken, repo, "R2")
		mustGSAs(t, "carol", clone, "submit", "R2", "--squash")
	})
}
