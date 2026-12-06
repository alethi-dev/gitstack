package landing

import (
	"context"
	"os/exec"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// ontoRepo is a repo whose main moved one commit past the base a
// one-review stack was built on, with a side branch one commit past main.
type ontoRepo struct {
	bare                   string
	base, main, side, tip  string
	branch, sideTipRefName string
}

// newOntoRepo builds it with the stack on branch (an owner branch or a
// lane key) and the side branch at sideRef.
func newOntoRepo(t *testing.T, branch, sideRef string) ontoRepo {
	t.Helper()
	bare := t.TempDir() + "/" + repotest.ID("acme", "onto") + ".git" // named for a repo id: its records are on Postgres (reviewdbtest)
	if out, err := exec.Command("git", "init", "--quiet", "--bare", "--initial-branch=main", bare).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	cs := gittest.WriteCommits(t, bare,
		gittest.Commit{Message: "base", Files: map[string]string{"f.txt": "f\n"}},
		gittest.Commit{Ref: "refs/heads/main", Parent: gittest.Mark(1), Message: "main", Files: map[string]string{"g.txt": "g\n"}},
		gittest.Commit{Ref: sideRef, Parent: gittest.Mark(2), Message: "side", Files: map[string]string{".gitstack/policy.toml": "[issues]\nrequire_fixes = false\n"}},
		gittest.Commit{Ref: refs.StackTipRef(branch), Parent: gittest.Mark(1), Message: "a", Files: map[string]string{"a.txt": "a\n"}},
	)
	rec := &store.Review{
		ReviewID: "R1", BranchName: branch, BaseBranch: "main",
		PositionInStack: 1, Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-11-29T10:00:00Z",
		Patchsets: []store.Patchset{{Num: 1, Kind: store.PatchsetKindInitial, TipSHA: cs[3], CommitSHAs: []string{cs[3]}}},
	}
	if _, err := storetest.SaveReview(context.Background(), bare, rec, ""); err != nil {
		t.Fatal(err)
	}
	return ontoRepo{bare: bare, base: cs[0], main: cs[1], side: cs[2], tip: cs[3], branch: branch, sideTipRefName: sideRef}
}

func (r ontoRepo) rebase(t *testing.T, onto, landsInto string) (*RebaseResult, *LandErr) {
	t.Helper()
	return RebaseReview(context.Background(), storetest.MustOpen(t, r.bare), r.bare, "", r.branch, "R1", onto, landsInto, gitcmd.CommitOptions{})
}

func (r ontoRepo) patchsets(t *testing.T) []store.Patchset {
	t.Helper()
	rec, _, err := storetest.LoadReview(context.Background(), r.bare, "R1")
	if err != nil {
		t.Fatal(err)
	}
	return rec.Patchsets
}

// TestRebaseOntoMustBeOnBase pins what a bottom review may be rebased
// onto: the branch its stack lands into, or a commit already on it. A
// commit anywhere else (here one past main on a side branch, so the
// review's tip would still sit on top of main) would hide that commit
// under the review: its diff, approvals and the landing policy start at
// the recorded base, while the land carries the whole tip. A retarget
// names the new base, and the check runs against that branch.
func TestRebaseOntoMustBeOnBase(t *testing.T) {
	lane := refs.LaneStack("01HQABCDEFGHJKMNPQRSTVWXYZ", "fix").Key()
	laneSide := refs.LaneStack("01HQABCDEFGHJKMNPQRSTVWXYZ", "other").TipRef()
	cases := []struct {
		name, branch, sideRef string
		onto                  func(r ontoRepo) string
		landsInto             string
		refused               bool
	}{
		{"a commit off main", "feat", "refs/heads/side", func(r ontoRepo) string { return r.side }, "", true},
		{"another branch, no retarget", "feat", "refs/heads/side", func(ontoRepo) string { return "side" }, "", true},
		{"main by name", "feat", "refs/heads/side", func(ontoRepo) string { return "main" }, "", false},
		{"main's tip by id", "feat", "refs/heads/side", func(r ontoRepo) string { return r.main }, "", false},
		{"retarget onto the other branch", "feat", "refs/heads/side", func(ontoRepo) string { return "side" }, "side", false},
		{"lane: a commit on another lane branch", lane, laneSide, func(r ontoRepo) string { return r.side }, "", true},
		{"lane: main", lane, laneSide, func(ontoRepo) string { return "main" }, "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newOntoRepo(t, c.branch, c.sideRef)
			res, lerr := r.rebase(t, c.onto(r), c.landsInto)
			if c.refused {
				if lerr == nil || lerr.Code != "onto_not_on_base" || lerr.Status != 400 {
					t.Fatalf("rebase = %+v, %+v; want 400 onto_not_on_base", res, lerr)
				}
				if n := len(r.patchsets(t)); n != 1 {
					t.Errorf("a refused rebase left %d patchsets; want the original 1", n)
				}
				if got := strings.TrimSpace(gitOutT(t, r.bare, "rev-parse", refs.StackTipRef(r.branch))); got != r.tip {
					t.Errorf("a refused rebase moved the branch to %s", got)
				}
				return
			}
			if lerr != nil {
				t.Fatalf("rebase refused: %+v", lerr)
			}
			ps := r.patchsets(t)
			if len(ps) != 2 || ps[1].Kind != store.PatchsetKindRebase {
				t.Fatalf("patchsets = %+v; want a rebase patchset 2", ps)
			}
		})
	}
}

func gitOutT(t *testing.T, bare string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"--git-dir", bare}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}
