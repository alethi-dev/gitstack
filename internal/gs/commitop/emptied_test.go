package commitop

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/gs/gsstate"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// An edit lower in the stack can make a review above it empty, when
// everything that review changed is now in the reviews below. The restack
// that follows must keep that review's commit (empty) so every review keeps
// its own tip; git drops a commit that becomes empty, which shifted every tip
// below it down one commit.

// threeReviewStack is buildStack plus c3 (c3.txt) as R3.
func threeReviewStack(t *testing.T) (wd, c1, c2, c3 string) {
	t.Helper()
	wd, c1, c2 = buildStack(t)
	gittest.WriteFile(t, wd, "c3.txt", "three\n")
	gittest.Git(t, wd, "add", "c3.txt")
	gittest.Git(t, wd, "commit", "-q", "-m", "c3")
	c3 = gittest.Git(t, wd, "rev-parse", "HEAD")
	m := loadFeature(t, wd)
	m.Reviews = append(m.Reviews, manifest.ManifestRow{ReviewID: "R3", TipSHA: c3})
	m.BranchTip = c3
	if err := manifest.Save(wd, m); err != nil {
		t.Fatal(err)
	}
	if err := manifest.SaveLastBranch(wd, "feature"); err != nil {
		t.Fatal(err)
	}
	return wd, c1, c2, c3
}

// assertSubjects checks each review's tip by commit subject, that no two
// reviews share a tip, and that the manifest is valid.
func assertSubjects(t *testing.T, wd string, m *manifest.Manifest, want ...string) {
	t.Helper()
	if len(m.Reviews) != len(want) {
		t.Fatalf("manifest has %d reviews; want %d", len(m.Reviews), len(want))
	}
	seen := map[string]string{}
	for i, r := range m.Reviews {
		if got := gittest.Git(t, wd, "log", "-1", "--format=%s", r.TipSHA); got != want[i] {
			t.Errorf("%s tip = %q; want %q", r.ReviewID, got, want[i])
		}
		if prev, dup := seen[r.TipSHA]; dup {
			t.Errorf("%s and %s share tip %s", prev, r.ReviewID, r.TipSHA)
		}
		seen[r.TipSHA] = r.ReviewID
	}
	if branch := gittest.Git(t, wd, "rev-parse", "refs/heads/feature"); m.BranchTip != branch {
		t.Errorf("branch_tip %s != branch ref %s", m.BranchTip, branch)
	}
	if err := m.Validate(); err != nil {
		t.Errorf("manifest invalid: %v", err)
	}
}

// An amend of R1 that takes in all of R2's change replays R2's commit as
// an empty one: R1, R2 and R3 each keep their own commit, and the result
// names R2 as emptied.
func TestAmendThatEmptiesReviewAboveKeepsEveryTip(t *testing.T) {
	wd, c1, _, _ := threeReviewStack(t)
	gittest.Git(t, wd, "checkout", "-q", "--detach", c1)
	gittest.WriteFile(t, wd, "c2.txt", "two\n") // exactly R2's change
	gittest.Git(t, wd, "add", "c2.txt")

	res, err := Amend(context.Background(), Opts{Workdir: wd, NoEdit: true})
	if err != nil {
		t.Fatalf("Amend: %v", err)
	}
	m := loadFeature(t, wd)
	assertSubjects(t, wd, m, "c1", "c2", "c3")
	if got := gittest.Git(t, wd, "rev-list", "--count", "main..feature"); got != "3" {
		t.Errorf("branch has %s commits above main; want 3", got)
	}
	if !slices.Equal(res.Emptied, []string{"R2"}) {
		t.Errorf("Emptied = %v; want [R2]", res.Emptied)
	}
}

// The issue's own shape: the top review's only commit conflicts when it is
// replayed, and the author resolves the conflict to what the amended review
// below already has. git drops such a commit on --continue whatever --empty
// says; Continue must keep it so the top review keeps a tip of its own.
func TestAmendConflictResolvedToNothingKeepsEveryTip(t *testing.T) {
	wd := conflictedMidStackAmend(t, nil)
	gittest.WriteFile(t, wd, "c2.txt", "amended\n") // the amended R1's version
	gittest.Git(t, wd, "add", "c2.txt")

	res, err := Continue(context.Background(), wd)
	if err != nil {
		t.Fatalf("Continue: %v", err)
	}
	m := loadFeature(t, wd)
	assertSubjects(t, wd, m, "c1", "c2")
	if !slices.Equal(res.Emptied, []string{"R2"}) {
		t.Errorf("Emptied = %v; want [R2]", res.Emptied)
	}
}

// A plain amend that empties nothing reports nothing.
func TestAmendReportsNoEmptiedReviews(t *testing.T) {
	wd, c1, _, _ := threeReviewStack(t)
	gittest.Git(t, wd, "checkout", "-q", "--detach", c1)
	gittest.WriteFile(t, wd, "c1.txt", "one, amended\n")
	gittest.Git(t, wd, "add", "c1.txt")

	res, err := Amend(context.Background(), Opts{Workdir: wd, NoEdit: true})
	if err != nil {
		t.Fatalf("Amend: %v", err)
	}
	assertSubjects(t, wd, loadFeature(t, wd), "c1", "c2", "c3")
	if len(res.Emptied) != 0 {
		t.Errorf("Emptied = %v; want none", res.Emptied)
	}
}

// When a paused restack finishes with fewer commits than it started with
// (here the author ran a raw `git rebase --skip`), the positional remap
// would mislabel every review below the lost commit. Continue refuses and
// leaves the manifest alone; Abort puts the branch back.
func TestContinueRefusesWhenTheRestackLostACommit(t *testing.T) {
	wd := conflictedMidStackAmend(t, nil)
	before := loadFeature(t, wd)
	st, err := gsstate.Read(wd)
	if err != nil {
		t.Fatal(err)
	}
	if st.OrigBranchTip == "" {
		t.Fatal("paused amend recorded no branch tip to restore")
	}
	gittest.Git(t, wd, "-c", "core.editor=true", "rebase", "--skip")

	if _, err := Continue(context.Background(), wd); err == nil {
		t.Fatal("Continue succeeded after the restack dropped a commit")
	}
	after := loadFeature(t, wd)
	for i := range before.Reviews {
		if after.Reviews[i].TipSHA != before.Reviews[i].TipSHA {
			t.Errorf("%s tip moved %s -> %s on a refused continue",
				before.Reviews[i].ReviewID, before.Reviews[i].TipSHA, after.Reviews[i].TipSHA)
		}
	}
	if s, _ := gsstate.Read(wd); s == nil {
		t.Fatal("refused continue cleared the operation; abort has nothing to undo")
	}

	if err := Abort(context.Background(), wd); err != nil {
		t.Fatalf("Abort: %v", err)
	}
	if got := gittest.Git(t, wd, "rev-parse", "refs/heads/feature"); got != st.OrigBranchTip {
		t.Errorf("abort left feature at %s; want %s", got, st.OrigBranchTip)
	}
	if got := gittest.Git(t, wd, "rev-parse", "HEAD"); got != before.Reviews[0].TipSHA {
		t.Errorf("abort left HEAD at %s; want R1's tip %s", got, before.Reviews[0].TipSHA)
	}
	assertSubjects(t, wd, loadFeature(t, wd), "c1", "c2")
	if _, err := gsstate.Read(wd); !os.IsNotExist(err) {
		t.Errorf("abort left the operation state behind (read err = %v)", err)
	}
}

// gs commit mid-stack inserts a commit into R1; when it holds all of R2's
// change, R2's replay is empty and is kept the same way.
func TestCommitThatEmptiesReviewAboveKeepsEveryTip(t *testing.T) {
	wd, c1, _, _ := threeReviewStack(t)
	gittest.Git(t, wd, "checkout", "-q", "--detach", c1)
	gittest.WriteFile(t, wd, "c2.txt", "two\n")
	gittest.Git(t, wd, "add", "c2.txt")

	res, err := Commit(context.Background(), Opts{Workdir: wd, Message: "c1b"})
	if err != nil {
		t.Fatalf("Commit: %v", err)
	}
	assertSubjects(t, wd, loadFeature(t, wd), "c1b", "c2", "c3")
	if !slices.Equal(res.Emptied, []string{"R2"}) {
		t.Errorf("Emptied = %v; want [R2]", res.Emptied)
	}
}

// A sync restack that pauses on a conflict and is resolved to what the new
// base already has keeps the review's commit too.
func TestSyncConflictResolvedToNothingKeepsEveryTip(t *testing.T) {
	wd, _, _ := buildStack(t)
	b1 := advanceMain(t, wd, "c2.txt", "main\n") // R2 adds c2.txt too
	if _, err := RestackOnto(context.Background(), wd, b1); !errors.Is(err, ErrRebaseConflict) {
		t.Fatalf("RestackOnto err = %v; want ErrRebaseConflict", err)
	}
	gittest.WriteFile(t, wd, "c2.txt", "main\n") // keep main's: R2 is left with nothing
	gittest.Git(t, wd, "add", "c2.txt")

	res, err := Continue(context.Background(), wd)
	if err != nil {
		t.Fatalf("Continue: %v", err)
	}
	assertSubjects(t, wd, loadFeature(t, wd), "c1", "c2")
	if !slices.Equal(res.Emptied, []string{"R2"}) {
		t.Errorf("Emptied = %v; want [R2]", res.Emptied)
	}
}

// A review that was already empty before the edit is not reported again.
func TestAmendDoesNotReportAnAlreadyEmptyReview(t *testing.T) {
	wd, c1, _, _ := threeReviewStack(t)
	gittest.Git(t, wd, "checkout", "-q", "--detach", c1)
	gittest.WriteFile(t, wd, "c2.txt", "two\n")
	gittest.Git(t, wd, "add", "c2.txt")
	if _, err := Amend(context.Background(), Opts{Workdir: wd, NoEdit: true}); err != nil {
		t.Fatalf("first Amend: %v", err)
	}
	gittest.WriteFile(t, wd, "c1.txt", "one, again\n")
	gittest.Git(t, wd, "add", "c1.txt")
	res, err := Amend(context.Background(), Opts{Workdir: wd, NoEdit: true})
	if err != nil {
		t.Fatalf("second Amend: %v", err)
	}
	if len(res.Emptied) != 0 {
		t.Errorf("Emptied = %v on the second amend; want none", res.Emptied)
	}
	assertSubjects(t, wd, loadFeature(t, wd), "c1", "c2", "c3")
}
