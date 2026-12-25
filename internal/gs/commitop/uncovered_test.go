package commitop

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// Commits above the top review that no review covers yet ("uncovered") sit
// between the manifest's branch_tip (the top review's tip) and the branch
// ref. A rewrite must keep them above the stack: every review keeps its own
// commits, and branch_tip stays the top review's tip.

// stackWithUncovered is buildStack plus c3, a commit on feature above R2
// that no review covers. The manifest still ends at c2.
func stackWithUncovered(t *testing.T) (wd, c1, c2, c3 string) {
	t.Helper()
	wd, c1, c2 = buildStack(t)
	gittest.WriteFile(t, wd, "c3.txt", "three\n")
	gittest.Git(t, wd, "add", "c3.txt")
	gittest.Git(t, wd, "commit", "-q", "-m", "c3")
	c3 = gittest.Git(t, wd, "rev-parse", "HEAD")
	if err := manifest.SaveLastBranch(wd, "feature"); err != nil {
		t.Fatal(err)
	}
	return wd, c1, c2, c3
}

func loadFeature(t *testing.T, wd string) *manifest.Manifest {
	t.Helper()
	m, err := manifest.LoadForBranch(wd, "feature")
	if err != nil {
		t.Fatalf("load manifest: %v", err)
	}
	return m
}

// assertTips checks R1 and R2's tips by subject and that branch_tip is R2's
// tip, with wantBranch the subject of the commit the branch ref points at.
func assertTips(t *testing.T, wd string, m *manifest.Manifest, want1, want2, wantBranch string) {
	t.Helper()
	subject := func(sha string) string { return gittest.Git(t, wd, "log", "-1", "--format=%s", sha) }
	if got := subject(m.Reviews[0].TipSHA); got != want1 {
		t.Errorf("R1 tip = %q; want %q", got, want1)
	}
	if got := subject(m.Reviews[1].TipSHA); got != want2 {
		t.Errorf("R2 tip = %q; want %q", got, want2)
	}
	if m.BranchTip != m.Reviews[1].TipSHA {
		t.Errorf("branch_tip %s != top review tip %s", m.BranchTip, m.Reviews[1].TipSHA)
	}
	if got := subject("refs/heads/feature"); got != wantBranch {
		t.Errorf("branch ref = %q; want %q", got, wantBranch)
	}
	if err := m.Validate(); err != nil {
		t.Errorf("manifest invalid: %v", err)
	}
}

// gs checkout R2 + gs amend with c3 above: R2 is rewritten, c3 is replayed
// on top of it and stays uncovered, R1 is untouched.
func TestAmendTopReviewKeepsUncoveredAbove(t *testing.T) {
	wd, c1, c2, _ := stackWithUncovered(t)
	gittest.Git(t, wd, "checkout", "-q", "--detach", c2)
	gittest.WriteFile(t, wd, "c2.txt", "two, amended\n")
	gittest.Git(t, wd, "add", "c2.txt")

	res, err := Amend(context.Background(), Opts{Workdir: wd, NoEdit: true})
	if err != nil {
		t.Fatalf("Amend: %v", err)
	}
	if res.ReviewID != "R2" {
		t.Errorf("ReviewID = %q; want R2", res.ReviewID)
	}
	m := loadFeature(t, wd)
	assertTips(t, wd, m, "c1", "c2", "c3")
	if m.Reviews[0].TipSHA != c1 {
		t.Errorf("R1 tip moved: %s; want %s", m.Reviews[0].TipSHA, c1)
	}
	if m.Reviews[1].TipSHA != res.NewSHA {
		t.Errorf("R2 tip = %s; want the amended commit %s", m.Reviews[1].TipSHA, res.NewSHA)
	}
}

// gs checkout R1 + gs commit (insert) with c3 above: the new commit joins
// R1, R2 and c3 are replayed above it.
func TestInsertMidStackKeepsUncoveredAbove(t *testing.T) {
	wd, c1, _, _ := stackWithUncovered(t)
	gittest.Git(t, wd, "checkout", "-q", "--detach", c1)
	gittest.WriteFile(t, wd, "c1b.txt", "inserted\n")
	gittest.Git(t, wd, "add", "c1b.txt")

	res, err := Commit(context.Background(), Opts{Workdir: wd, Message: "c1b"})
	if err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if res.ReviewID != "R1" {
		t.Errorf("ReviewID = %q; want R1", res.ReviewID)
	}
	assertTips(t, wd, loadFeature(t, wd), "c1b", "c2", "c3")
}

// A plain gs commit on the branch while HEAD is the uncovered c3: the new
// commit is uncovered too. No review moves, and none is reported extended.
func TestCommitOnUncoveredTipJoinsNoReview(t *testing.T) {
	wd, c1, c2, _ := stackWithUncovered(t)
	gittest.WriteFile(t, wd, "c4.txt", "four\n")
	gittest.Git(t, wd, "add", "c4.txt")

	res, err := Commit(context.Background(), Opts{Workdir: wd, Message: "c4"})
	if err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if res.ReviewID != "" {
		t.Errorf("ReviewID = %q; want none (the commit is uncovered)", res.ReviewID)
	}
	m := loadFeature(t, wd)
	assertTips(t, wd, m, "c1", "c2", "c4")
	if m.Reviews[0].TipSHA != c1 || m.Reviews[1].TipSHA != c2 {
		t.Errorf("review tips moved: %+v", m.Reviews)
	}
}

// gs amend while HEAD is the uncovered c3 rewrites only c3.
func TestAmendUncoveredTipLeavesReviewsAlone(t *testing.T) {
	wd, c1, c2, _ := stackWithUncovered(t)
	gittest.WriteFile(t, wd, "c3.txt", "three, amended\n")
	gittest.Git(t, wd, "add", "c3.txt")

	res, err := Amend(context.Background(), Opts{Workdir: wd, NoEdit: true})
	if err != nil {
		t.Fatalf("Amend: %v", err)
	}
	if res.ReviewID != "" {
		t.Errorf("ReviewID = %q; want none", res.ReviewID)
	}
	m := loadFeature(t, wd)
	assertTips(t, wd, m, "c1", "c2", "c3")
	if m.Reviews[0].TipSHA != c1 || m.Reviews[1].TipSHA != c2 {
		t.Errorf("review tips moved: %+v", m.Reviews)
	}
}

// gs sync's restack onto a moved base replays c3 too; it stays above R2.
func TestRestackOntoKeepsUncoveredAbove(t *testing.T) {
	wd, _, _, _ := stackWithUncovered(t)
	b1 := advanceMain(t, wd, "unrelated.txt", "x\n")

	if _, err := RestackOnto(context.Background(), wd, b1); err != nil {
		t.Fatalf("RestackOnto: %v", err)
	}
	m := loadFeature(t, wd)
	assertTips(t, wd, m, "c1", "c2", "c3")
	for _, r := range m.Reviews {
		if !isAncestor(wd, b1, r.TipSHA) {
			t.Errorf("review %s tip %s not on the new base", r.ReviewID, r.TipSHA)
		}
	}
}
