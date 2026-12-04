package githubapp

import (
	"context"
	"slices"
	"testing"
	"time"
)

// A GitHub pull request's branch (gh-pr/<n>) is the PR author's code,
// often from a fork, fetched into GitStack to review. It never becomes a
// branch of the GitHub repo, where its workflows would run with the repo's
// secrets: a resync neither pushes it nor plans anything for it, and leaves
// one GitHub already has (from before this rule) where it is.
func TestResyncNeverPushesPullRequestBranches(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)
	fork := commitChildOn(t, source, base, "fork work")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/gh-pr/7", fork)
	feat := commitChildOn(t, source, base, "feature")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/feature", feat)
	// gh-pr/9 reached GitHub before the rule; GitStack has since pruned it
	// and still holds a status row for it.
	old := commitChildOn(t, source, base, "old pr")
	mustGit(t, "", "--git-dir", source, "push", target, old+":refs/heads/gh-pr/9")
	when := time.Now().UTC().Format(time.RFC3339)
	if err := m.Repos.SetGitHubMirrorRefStatus(context.Background(), "dev", "repo", "refs/heads/gh-pr/9", old, when, ""); err != nil {
		t.Fatal(err)
	}

	plan, err := runResync(m, rec, "gh-pr/7", "gh-pr/9")
	if err != nil {
		t.Fatalf("resync: %v", err)
	}
	if !slices.Equal(plan.Pushing, []string{"feature"}) {
		t.Errorf("pushing = %v; want [feature]", plan.Pushing)
	}
	if len(plan.Skipped) != 0 {
		t.Errorf("skipped = %+v; want none", plan.Skipped)
	}
	if got := mirrorTip(t, target, "refs/heads/feature"); got != feat {
		t.Errorf("GitHub feature = %s; want %s", got, feat)
	}
	if got := mirrorTip(t, target, "refs/heads/gh-pr/7"); got != "" {
		t.Errorf("GitHub got gh-pr/7 at %s", got)
	}
	if got := mirrorTip(t, target, "refs/heads/gh-pr/9"); got != old {
		t.Errorf("GitHub gh-pr/9 = %q; want it left at %s", got, old)
	}
	if _, ok := refRow(t, m, "refs/heads/gh-pr/7"); ok {
		t.Error("gh-pr/7 got a mirror status row")
	}
}

// Every queued mirror push goes through EnqueueRepo (a push, a land, a
// settings change): a pull request's branch gets no ticket there.
func TestEnqueueRepoDropsPullRequestBranches(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)
	fork := commitChildOn(t, source, base, "fork work")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/gh-pr/7", fork)

	tickets := m.EnqueueRepo(context.Background(), rec, []RefUpdate{
		{Old: ZeroSHA, New: fork, Ref: "refs/heads/gh-pr/7"},
		{Old: fork, New: ZeroSHA, Ref: "refs/heads/gh-pr/7"},
	})
	if len(tickets) != 0 {
		t.Fatalf("EnqueueRepo returned %d tickets for gh-pr/7; want none", len(tickets))
	}
	if !m.WaitIdle(context.Background()) {
		t.Fatal("mirror did not go idle")
	}
	if got := mirrorTip(t, target, "refs/heads/gh-pr/7"); got != "" {
		t.Errorf("GitHub got gh-pr/7 at %s", got)
	}
}

// A failing status row left for a pull request's branch (a push the old
// code tried) is not retried: the retry would push the PR's code.
func TestRetryFailingSkipsPullRequestBranches(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)
	fork := commitChildOn(t, source, base, "fork work")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/gh-pr/7", fork)
	when := time.Now().UTC().Format(time.RFC3339)
	if err := m.Repos.SetGitHubMirrorRefStatus(context.Background(), "dev", "repo", "refs/heads/gh-pr/7", ZeroSHA, when, "transient"); err != nil {
		t.Fatal(err)
	}

	tickets, err := m.RetryFailing(context.Background(), rec)
	if err != nil {
		t.Fatalf("RetryFailing: %v", err)
	}
	if len(tickets) != 0 {
		t.Fatalf("RetryFailing queued %d pushes; want none", len(tickets))
	}
	if got := mirrorTip(t, target, "refs/heads/gh-pr/7"); got != "" {
		t.Errorf("GitHub got gh-pr/7 at %s", got)
	}
}
