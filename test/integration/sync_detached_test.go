//go:build integration

package integration_test

import (
	"os/exec"
	"strings"
	"testing"
)

// TestSyncFromCheckedOutReview: after gs checkout of a review, HEAD is
// detached, and gs sync used to skip the rebase and print "already in sync"
// while main had moved. It must rebase the stack, push it, and leave HEAD
// detached on the same review of the rebased stack, for the top review and
// for one mid-stack.
func TestSyncFromCheckedOutReview(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "a.txt", "a\n", "lower adds a")
	commitNewFile(t, clone, "b.txt", "b\n", "upper adds b")
	commitNewFile(t, clone, "c.txt", "c\n", "upper adds c")
	reviewCreate(t, clone, "HEAD~3..HEAD~2", "lower")
	reviewCreate(t, clone, "HEAD~2..HEAD", "upper")
	ids := manifestIDs(t, clone)
	if len(ids) != 2 {
		t.Fatalf("stack = %v; want two reviews", ids)
	}

	for i, tc := range []struct{ name, review, file string }{
		{"top review", ids[1], "main1.txt"},
		{"mid-stack review", ids[0], "main2.txt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mainTip := landOnMainFromFreshClone(t, repo, tc.file)
			mustGS(t, clone, "checkout", tc.review)

			out := mustGS(t, clone, "sync")
			if strings.Contains(out, "already in sync") {
				t.Fatalf("sync #%d said already in sync with main moved:\n%s", i+1, out)
			}
			if !strings.Contains(out, "rebased "+ids[0]+" "+ids[1]+" onto main") {
				t.Errorf("sync did not report the rebase:\n%s", out)
			}
			if !strings.Contains(out, "back at "+tc.review) {
				t.Errorf("sync did not say where HEAD is:\n%s", out)
			}
			if !isAncestorIn(clone, mainTip, "refs/heads/feat") {
				t.Fatal("feat is not on the moved main")
			}
			if exec.Command("git", "-C", clone, "symbolic-ref", "-q", "HEAD").Run() == nil {
				t.Error("HEAD is attached after sync; want it detached on the review")
			}
			if got, want := revParse(t, clone, "HEAD"), reviewTip(t, clone, tc.review); got != want {
				t.Errorf("HEAD = %s; want %s's rebased tip %s", got, tc.review, want)
			}
			feat := revParse(t, clone, "refs/heads/feat")
			if got := serverManifest(t, repo, "feat").BranchTip; got != feat {
				t.Errorf("server manifest tip = %s; want the pushed feat %s", got, feat)
			}
			if out := mustGS(t, clone, "sync"); !strings.Contains(out, "already in sync") {
				t.Errorf("second sync should be a no-op:\n%s", out)
			}
		})
	}

	mustGS(t, clone, "top")
	if got := strings.TrimSpace(mustGitIn(t, clone, "symbolic-ref", "--short", "HEAD")); got != "feat" {
		t.Errorf("gs top left HEAD on %q; want feat", got)
	}
}

// TestSyncFromDetachedCommitOffStackRefuses: HEAD detached at a commit
// that belongs to no review cannot be synced in place; sync refuses with
// detached_head and points at gs top.
func TestSyncFromDetachedCommitOffStackRefuses(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "a.txt", "a\n", "adds a")
	reviewCreate(t, clone, "HEAD~1..HEAD", "adds a")
	mustGS(t, clone, "checkout", "HEAD~1")

	out, err := runGS(clone, "sync", "--json")
	if err == nil {
		t.Fatalf("sync from a detached commit off the stack succeeded:\n%s", out)
	}
	if !strings.Contains(out, `"code":"detached_head"`) || !strings.Contains(out, "gs top") {
		t.Errorf("want the detached_head envelope pointing at gs top:\n%s", out)
	}
}

// landOnMainFromFreshClone lands a new file on main from a clone of its
// own, so the test's clone sees only a moved origin/main.
func landOnMainFromFreshClone(t *testing.T, repo, file string) string {
	t.Helper()
	other := t.TempDir()
	if out, err := exec.Command("git", "clone", "-q", serverURL+"/"+repo+".git", other).CombinedOutput(); err != nil {
		t.Fatalf("git clone: %v\n%s", err, out)
	}
	mustGitIn(t, other, "config", "user.email", "alice@gitstack.test")
	mustGitIn(t, other, "config", "user.name", "alice")
	return landOnMain(t, other, "mainwork-"+strings.TrimSuffix(file, ".txt"), file)
}
