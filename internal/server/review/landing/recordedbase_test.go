package landing

import (
	"context"
	"os/exec"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// TestBuildPlanRefusesForeignRecordedBase pins the land-time backstop for
// a review whose latest patchset records a base with commits that are
// neither on the base branch nor under the review below it: the review's
// diff and approvals start at that base, so those commits are in no
// review, and a land would carry them in with the review's tip. A record
// made before the rebase check (or by any other writer) must not land.
func TestBuildPlanRefusesForeignRecordedBase(t *testing.T) {
	type row struct{ base, tip int }
	cases := []struct {
		name    string
		reviews []row // bottom first; commit numbers below, 0 = no recorded base
		refused string
	}{
		{"bottom on a commit off main", []row{{3, 4}}, "R1"},
		{"bottom on main's tip", []row{{2, 5}}, ""},
		{"bottom with the merge-base sentinel", []row{{0, 5}}, ""},
		{"bottom on an older main commit", []row{{1, 9}}, ""},
		{"upper on its lower's tip", []row{{2, 5}, {5, 8}}, ""},
		{"upper on a commit above its lower", []row{{2, 5}, {6, 7}}, "R2"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			bare := t.TempDir() + "/" + repotest.ID("acme", "base") + ".git" // named for a repo id: its records are on Postgres (reviewdbtest)
			if out, err := exec.Command("git", "init", "--quiet", "--bare", "--initial-branch=main", bare).CombinedOutput(); err != nil {
				t.Fatalf("git init: %v\n%s", err, out)
			}
			file := func(name string) map[string]string { return map[string]string{name: name + "\n"} }
			cs := gittest.WriteCommits(t, bare,
				gittest.Commit{Message: "base", Files: file("f")},                                                  // 1
				gittest.Commit{Ref: "refs/heads/main", Parent: gittest.Mark(1), Message: "main", Files: file("g")}, // 2 main
				gittest.Commit{Parent: gittest.Mark(2), Message: "side", Files: file("s")},                         // 3 off main
				gittest.Commit{Parent: gittest.Mark(3), Message: "a on side", Files: file("a")},                    // 4
				gittest.Commit{Parent: gittest.Mark(2), Message: "a", Files: file("a")},                            // 5
				gittest.Commit{Parent: gittest.Mark(5), Message: "x", Files: file("x")},                            // 6 above R1, in no review
				gittest.Commit{Parent: gittest.Mark(6), Message: "c on x", Files: file("c")},                       // 7
				gittest.Commit{Parent: gittest.Mark(5), Message: "c", Files: file("c")},                            // 8
				gittest.Commit{Parent: gittest.Mark(1), Message: "a on old main", Files: file("a")},                // 9
			)
			sha := func(n int) string {
				if n == 0 {
					return ""
				}
				return cs[n-1]
			}
			ctx := context.Background()
			target := ""
			for i, r := range c.reviews {
				target = "R" + string(rune('1'+i))
				rec := &store.Review{
					ReviewID: target, BranchName: "feat", BaseBranch: "main",
					PositionInStack: i + 1, Status: store.StatusOpen, DefaultMergeKind: "squash",
					CreatedAt: "2026-11-29T10:00:00Z",
					Patchsets: []store.Patchset{{Num: 1, Kind: store.PatchsetKindRebase, BaseSHA: sha(r.base), TipSHA: sha(r.tip), CommitSHAs: []string{sha(r.tip)}}},
				}
				if _, err := storetest.SaveReview(ctx, bare, rec, ""); err != nil {
					t.Fatal(err)
				}
			}
			_, lerr := BuildPlan(ctx, storetest.MustOpen(t, bare), bare, "", "feat", target)
			if c.refused == "" {
				if lerr != nil {
					t.Fatalf("plan refused: %+v", lerr)
				}
				return
			}
			if lerr == nil || lerr.Code != "foreign_base" || lerr.Status != 409 || lerr.Details["review_id"] != c.refused {
				t.Fatalf("plan = %+v; want 409 foreign_base for %s", lerr, c.refused)
			}
		})
	}
}
