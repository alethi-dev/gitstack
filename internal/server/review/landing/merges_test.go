package landing

import (
	"context"
	"errors"
	"os/exec"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// mergeRepo is a repo whose review slice hides a commit behind a merge:
// rv is the reviewed commit on base, x a side commit on base that adds
// evil.txt, and m = `git merge -s ours rv x`, with rv's tree. A diff of
// base..m shows only rv's change; a commit-by-commit replay of base..m
// (git drops the merge) carries x, and evil.txt, in. moved is base plus an
// unrelated commit: main after the stack was pushed.
type mergeRepo struct {
	*trailerRepo
	base, rv, x, m, moved string
}

func newMergeRepo(t *testing.T) mergeRepo {
	t.Helper()
	bare := t.TempDir() + "/" + repotest.ID("acme", "merges") + ".git" // named for a repo id: its records are on Postgres (reviewdbtest)
	if out, err := exec.Command("git", "init", "--bare", "--initial-branch=main", bare).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	r := mergeRepo{trailerRepo: &trailerRepo{t: t, bare: bare}}
	r.base = r.commit("", "seed", map[string]string{"a": "1\n"})
	r.rv = r.commit(r.base, "reviewed", map[string]string{"a": "1\n", "t.txt": "t\n"})
	r.x = r.commit(r.base, "side", map[string]string{"a": "1\n", "evil.txt": "evil\n"})
	r.m = r.git("", "commit-tree", r.git("", "rev-parse", r.rv+"^{tree}"), "-p", r.rv, "-p", r.x, "-m", "merge side")
	r.moved = r.commit(r.base, "main moved", map[string]string{"a": "2\n"})
	return r
}

// save records a review of slice base..tip as the push recorded it.
func (r mergeRepo) save(id string, pos int, base, tip string, commits ...string) {
	r.t.Helper()
	rec := &store.Review{
		ReviewID: id, Title: id, BranchName: "feat", BaseBranch: "main",
		PositionInStack: pos, Status: store.StatusOpen, DefaultMergeKind: store.MergeKindSquash,
		CreatedAt: "2026-11-30T10:00:00Z",
		Patchsets: []store.Patchset{{Num: 1, Kind: store.PatchsetKindInitial, BaseSHA: base, TipSHA: tip,
			TipTreeSHA: r.git("", "rev-parse", tip+"^{tree}"), CommitSHAs: commits}},
	}
	if _, err := storetest.SaveReview(context.Background(), r.bare, rec, ""); err != nil {
		r.t.Fatal(err)
	}
}

// TestBuildPlanRefusesMergeInLandingReview pins the land-time backstop for
// a slice that holds a merge commit (one pushed before the push refused
// them): the land refuses with merge_in_review, whether or not main moved
// and whichever landing review holds it. A merge on main below the stack is
// main's history, never the stack's.
func TestBuildPlanRefusesMergeInLandingReview(t *testing.T) {
	cases := []struct {
		name    string
		main    func(r mergeRepo) string
		stack   func(r mergeRepo)
		target  string
		refused string
	}{
		{"bottom, main not moved", func(r mergeRepo) string { return r.base },
			func(r mergeRepo) { r.save("R1", 1, "", r.m, r.rv, r.x, r.m) }, "R1", "R1"},
		{"bottom, main moved", func(r mergeRepo) string { return r.moved },
			func(r mergeRepo) { r.save("R1", 1, "", r.m, r.rv, r.x, r.m) }, "R1", "R1"},
		{"upper", func(r mergeRepo) string { return r.base },
			func(r mergeRepo) { r.save("R1", 1, "", r.rv, r.rv); r.save("R2", 2, r.rv, r.m, r.x, r.m) }, "R2", "R2"},
		{"merge below the stack, on main", func(r mergeRepo) string { return r.m },
			func(r mergeRepo) {
				c := r.commit(r.m, "on merged main", map[string]string{"a": "1\n", "t.txt": "t\n", "c.txt": "c\n"})
				r.save("R1", 1, "", c, c)
			}, "R1", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newMergeRepo(t)
			r.git("", "update-ref", "refs/heads/main", c.main(r))
			c.stack(r)
			_, lerr := BuildPlan(context.Background(), storetest.MustOpen(t, r.bare), r.bare, "", "feat", c.target)
			if c.refused == "" {
				if lerr != nil {
					t.Fatalf("plan refused: %+v", lerr)
				}
				return
			}
			if lerr == nil || lerr.Status != 409 || lerr.Code != "merge_in_review" || lerr.Details["review_id"] != c.refused || lerr.Details["merge_sha"] != r.m {
				t.Fatalf("plan = %+v; want 409 merge_in_review for %s naming %s", lerr, c.refused, r.m)
			}
		})
	}
}

// TestTryRebaseSliceRefusesMerge: the replay every land, restack and
// server rebase goes through never linearizes a slice with a merge.
func TestTryRebaseSliceRefusesMerge(t *testing.T) {
	r := newMergeRepo(t)
	ps := &store.Patchset{BaseSHA: r.base, TipSHA: r.m, CommitSHAs: []string{r.rv, r.x, r.m}}
	tip, conflicts, err := TryRebaseSliceWithOptions(context.Background(), r.bare, ps, r.moved, gitcmd.CommitOptions{})
	var me *MergeInSliceError
	if !errors.As(err, &me) || me.Merge != r.m {
		t.Fatalf("TryRebaseSlice = %q, %v, %v; want a MergeInSliceError naming %s", tip, conflicts, err, r.m)
	}
}

// TestRestackUppersFlagsMergeSlice: a land restacks the reviews above it,
// recording a rebase patchset that keeps their LGTMs. An upper whose slice
// holds a merge is flagged needs_rebase instead, with every upper above
// it, as a conflict is, so it never gets the merged-in commits under its
// approvals.
func TestRestackUppersFlagsMergeSlice(t *testing.T) {
	r := newMergeRepo(t)
	above := r.commit(r.m, "above", map[string]string{"a": "1\n", "t.txt": "t\n", "u.txt": "u\n"})
	review := func(id string, pos int, base, tip string) *store.Review {
		return &store.Review{ReviewID: id, PositionInStack: pos, Patchsets: []store.Patchset{{Num: 1, BaseSHA: base, TipSHA: tip}}}
	}
	plan := &Plan{Uppers: []*store.Review{review("R2", 2, r.rv, r.m), review("R3", 3, r.m, above)}}
	restacked, flagged, err := RestackUppersWithOptions(context.Background(), r.bare, plan, r.moved, 1, gitcmd.CommitOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(restacked) != 0 {
		t.Errorf("restacked = %+v; want none", restacked)
	}
	if len(flagged) != 2 || flagged[0].ReviewID != "R2" || flagged[1].ReviewID != "R3" || flagged[0].Onto != r.moved {
		t.Fatalf("flagged = %+v; want R2 and R3 onto %s", flagged, r.moved)
	}
}

// TestRebaseReviewRefusesMerge: a server rebase (gs review rebase) of a
// review whose slice holds a merge refuses and records nothing, instead of
// replaying the merged-in commits under a rebase patchset that keeps the
// review's LGTMs.
func TestRebaseReviewRefusesMerge(t *testing.T) {
	r := newMergeRepo(t)
	r.git("", "update-ref", "refs/heads/main", r.moved)
	r.git("", "update-ref", "refs/heads/feat", r.m)
	r.save("R1", 1, "", r.m, r.rv, r.x, r.m)
	h := storetest.MustOpen(t, r.bare)
	res, lerr := RebaseReview(context.Background(), h, r.bare, "", "feat", "R1", "main", "", gitcmd.CommitOptions{})
	if lerr == nil || lerr.Status != 409 || lerr.Code != "merge_in_review" || lerr.Details["merge_sha"] != r.m {
		t.Fatalf("rebase = %+v, %+v; want 409 merge_in_review naming %s", res, lerr, r.m)
	}
	rec, _, err := storetest.LoadReview(context.Background(), r.bare, "R1")
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Patchsets) != 1 || rec.NeedsRebase {
		t.Errorf("a refused rebase changed the review: %+v", rec)
	}
	if got := r.git("", "rev-parse", "refs/heads/feat"); got != r.m {
		t.Errorf("a refused rebase moved the branch to %s", got)
	}
}
