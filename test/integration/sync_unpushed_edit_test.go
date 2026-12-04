//go:build integration

package integration_test

import (
	"slices"
	"strings"
	"testing"
)

// buildSplittableStack builds feat off origin/main with R1 = {A} and
// R2 = {B, C}, pushed, so R2 can be split at B.
func buildSplittableStack(t *testing.T, clone string) {
	t.Helper()
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "a.txt", "a\n", "A")
	commitNewFile(t, clone, "b.txt", "b\n", "B")
	commitNewFile(t, clone, "c.txt", "c\n", "C")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~3..HEAD~2", "R1 = A")
	reviewCreate(t, clone, "HEAD~2..HEAD", "R2 = B-C")
}

// storedManifestIDs lists the review ids of feat's stored server manifest.
func storedManifestIDs(t *testing.T, repo string) []string {
	t.Helper()
	var ids []string
	for _, r := range serverManifest(t, repo, "feat").Reviews {
		ids = append(ids, r.ReviewID)
	}
	return ids
}

func manifestIDs(t *testing.T, dir string) []string {
	t.Helper()
	var ids []string
	for _, r := range loadManifest(t, dir).Reviews {
		ids = append(ids, r.ReviewID)
	}
	return ids
}

// TestSplitThenSyncKeepsSplit is the reported flow: split a review, then
// gs sync onto a moved main before any gs push. The split must survive the
// rebase on both sides, and the new review must not be left open on the
// server with no commits and no manifest row.
func TestSplitThenSyncKeepsSplit(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	buildSplittableStack(t, clone)

	out := mustGS(t, clone, "review", "split", "R2", "--at", revParse(t, clone, "HEAD~1"), "-t", "R3 = C")
	if !strings.Contains(out, "split R2") {
		t.Fatalf("split output:\n%s", out)
	}
	landOnMainFromSecondClone(t, repo, "main-only.txt")

	out = mustGS(t, clone, "sync")
	if !strings.Contains(out, "rebased R1 R2 R3 onto main") {
		t.Errorf("sync did not rebase the split stack:\n%s", out)
	}
	want := []string{"R1", "R2", "R3"}
	if got := manifestIDs(t, clone); !slices.Equal(got, want) {
		t.Errorf("local manifest after sync = %v; want %v\n%s", got, want, out)
	}
	if got := serverManifestRows(t, repo, "feat"); !slices.Equal(got, want) {
		t.Errorf("server manifest after sync = %v; want %v\n%s", got, want, out)
	}
	if _, commits := serverReviewBase(t, repo, "R3"); len(commits) != 1 {
		t.Errorf("R3 commits on the server = %v; want its one commit", commits)
	}
}

// TestSyncCarriesUnpushedManifestEdits covers the local-only stack edits
// (split and fold with --no-push): gs sync must carry each through the
// rebase onto a moved main and push it, not adopt the server's older stack.
func TestSyncCarriesUnpushedManifestEdits(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		edit func(t *testing.T, clone string) string
		want []string
	}{
		{
			name: "split",
			edit: func(t *testing.T, clone string) string {
				return mustGS(t, clone, "review", "split", "R2", "--at", revParse(t, clone, "HEAD~1"), "-t", "R3 = C", "--no-push")
			},
			want: []string{"R1", "R2", "R3"},
		},
		{
			name: "fold",
			edit: func(t *testing.T, clone string) string {
				return mustGS(t, clone, "review", "fold", "R1", "R2", "--no-push")
			},
			want: []string{"R1"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo, clone := newRepoAndClone(t)
			buildSplittableStack(t, clone)
			out := tc.edit(t, clone)
			if !strings.Contains(out, "next: gs push") {
				t.Errorf("--no-push edit should point at gs push:\n%s", out)
			}
			// The stored manifest is still the pushed one. (The API view of a
			// fold already leaves out the closed upper review.)
			if got := storedManifestIDs(t, repo); slices.Equal(got, tc.want) {
				t.Fatalf("--no-push edit reached the server manifest: %v", got)
			}
			landOnMainFromSecondClone(t, repo, "main-only.txt")

			out = mustGS(t, clone, "sync")
			if !strings.Contains(out, "rebased "+strings.Join(tc.want, " ")+" onto main") {
				t.Errorf("sync did not rebase the edited stack:\n%s", out)
			}
			if got := manifestIDs(t, clone); !slices.Equal(got, tc.want) {
				t.Errorf("local manifest after sync = %v; want %v\n%s", got, tc.want, out)
			}
			if got := storedManifestIDs(t, repo); !slices.Equal(got, tc.want) {
				t.Errorf("server manifest after sync = %v; want %v\n%s", got, tc.want, out)
			}
			if local, server := loadManifest(t, clone).BranchTip, serverManifest(t, repo, "feat").BranchTip; local != server || local != revParse(t, clone, "HEAD") {
				t.Errorf("branch tips: local manifest %s, server %s, HEAD %s; want all equal", local, server, revParse(t, clone, "HEAD"))
			}
		})
	}
}

// TestFoldNoPushThenPush: the server closes the upper review as soon as the
// fold runs, so its manifest view already differs from the clone's last
// push. That difference is the clone's own fold, so a later gs push must
// publish it instead of refusing as "diverged" and sending the user to a
// sync that used to drop the folded commits.
func TestFoldNoPushThenPush(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	buildSplittableStack(t, clone)
	mustGS(t, clone, "review", "fold", "R1", "R2", "--no-push")

	out := mustGS(t, clone, "push")
	if !strings.Contains(out, "R1 patchset 2") {
		t.Errorf("push should publish the fold as R1 patchset 2:\n%s", out)
	}
	if got := storedManifestIDs(t, repo); !slices.Equal(got, []string{"R1"}) {
		t.Errorf("server manifest after push = %v; want [R1]", got)
	}
	if got, head := serverManifest(t, repo, "feat").BranchTip, revParse(t, clone, "HEAD"); got != head {
		t.Errorf("server branch tip %s; want HEAD %s", got, head)
	}
}

// TestReviewRebasePushesUnpushedSplitFirst: a split made with --no-push sits
// mid-stack when the user asks the server to rebase the stack. The server
// rebases by its own manifest, so the rebase must publish the split first;
// otherwise the refreshed manifest drops the split and its review is left
// open with no commits.
func TestReviewRebasePushesUnpushedSplitFirst(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "a.txt", "a\n", "A")
	commitNewFile(t, clone, "b.txt", "b\n", "B")
	commitNewFile(t, clone, "c.txt", "c\n", "C")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~3..HEAD~1", "R1 = A-B")
	reviewCreate(t, clone, "HEAD~1..HEAD", "R2 = C")
	mustGS(t, clone, "review", "split", "R1", "--at", revParse(t, clone, "HEAD~2"), "-t", "R3 = B", "--no-push")
	landOnMainFromSecondClone(t, repo, "main-only.txt")

	out, err := runGS(clone, "review", "rebase", "--stack", "--onto", "main")
	if err != nil {
		t.Fatalf("review rebase --stack: %v\n%s", err, out)
	}
	want := []string{"R1", "R3", "R2"}
	if got := manifestIDs(t, clone); !slices.Equal(got, want) {
		t.Errorf("local manifest after rebase = %v; want %v\n%s", got, want, out)
	}
	if got := storedManifestIDs(t, repo); !slices.Equal(got, want) {
		t.Errorf("server manifest after rebase = %v; want %v\n%s", got, want, out)
	}
	for _, id := range want {
		if _, commits := serverReviewBase(t, repo, id); len(commits) != 1 {
			t.Errorf("%s commits on the server = %v; want one", id, commits)
		}
	}
}

// TestReviewRebaseRefusesUnpushedSplitWhenServerMoved: when the server's
// stack also changed since the split (here the bottom review landed from
// another clone), the split cannot be published as is. The rebase refuses,
// names the split, and leaves the local stack alone.
func TestReviewRebaseRefusesUnpushedSplitWhenServerMoved(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	buildSplittableStack(t, clone)
	mustGS(t, clone, "review", "split", "R2", "--at", revParse(t, clone, "HEAD~1"), "-t", "R3 = C", "--no-push")
	other := cloneExistingRepo(t, repo)
	mustGitIn(t, other, "checkout", "-q", "feat")
	mustGS(t, other, "submit", "R1")

	out, err := runGS(clone, "review", "rebase", "--stack", "--onto", "main")
	if err == nil {
		t.Fatalf("review rebase over an unpublishable split succeeded:\n%s", out)
	}
	for _, w := range []string{"adds R3", "next: gs sync"} {
		if !strings.Contains(out, w) {
			t.Errorf("refusal does not mention %q:\n%s", w, out)
		}
	}
	if got, want := manifestIDs(t, clone), []string{"R1", "R2", "R3"}; !slices.Equal(got, want) {
		t.Errorf("local manifest after refusal = %v; want it untouched %v", got, want)
	}
}
