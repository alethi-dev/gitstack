package local

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// Units of work (units.go): on Postgres an operation that groups its
// record writes in one unit writes all of them or none. Each test below
// fails a save part way through the unit (reviewdbtest.FailSaves) and
// checks that every record is as it was, then that the operation goes
// through once the database does.

// unitStack is acme/site with a three-review stack on feat, recorded as a
// push would leave it: R1 over commits c1a and c1b, R2 over c2, R3 over c3,
// the branch at c3, the manifest listing them and recorded. The repo is
// in the truth of the test's storage core (onCore) and bare is its
// workbench.
type unitStack struct {
	root, bare string
	repo       gitserver.RepoID
	main       string
	c1a, c1b   string
	c2, c3     string
}

func newUnitStack(t *testing.T) *unitStack {
	t.Helper()
	onCore(t) // before the review data, which it keys by repo id
	root := t.TempDir()
	if err := repotest.Create(root, "acme", "site"); err != nil {
		t.Fatal(err)
	}
	bare := repotest.Path(root, "acme", "site")
	shas := gittest.WriteCommits(t, bare,
		gittest.Commit{Ref: "refs/heads/main", Message: "base", Files: map[string]string{"m.txt": "m\n"}},
		gittest.Commit{Ref: "refs/heads/feat", Parent: ":1", Message: "one a", Files: map[string]string{"a.txt": "a\n"}},
		gittest.Commit{Ref: "refs/heads/feat", Parent: ":2", Message: "one b", Files: map[string]string{"b.txt": "b\n"}},
		gittest.Commit{Ref: "refs/heads/feat", Parent: ":3", Message: "two", Files: map[string]string{"c.txt": "c\n"}},
		gittest.Commit{Ref: "refs/heads/feat", Parent: ":4", Message: "three", Files: map[string]string{"d.txt": "d\n"}},
	)
	s := &unitStack{root: root, bare: bare, repo: repotest.RepoID("acme", "site"),
		main: shas[0], c1a: shas[1], c1b: shas[2], c2: shas[3], c3: shas[4]}
	ctx := context.Background()
	for i, sl := range []struct {
		base, tip string
		commits   []string
	}{
		{s.main, s.c1b, []string{s.c1a, s.c1b}},
		{s.c1b, s.c2, []string{s.c2}},
		{s.c2, s.c3, []string{s.c3}},
	} {
		id := fmt.Sprintf("R%d", i+1)
		if _, err := storetest.SaveReview(ctx, bare, &store.Review{
			ReviewID: id, Repo: "acme/site", BranchName: "feat", BaseBranch: "main", PositionInStack: i + 1,
			AuthorULID: catchUpPusher, Title: "review " + id, Status: store.StatusOpen, DefaultMergeKind: store.MergeKindSquash,
			CreatedAt: "2026-10-21T00:00:00Z",
			Patchsets: []store.Patchset{{Num: 1, Kind: store.PatchsetKindInitial, TipSHA: sl.tip, TipTreeSHA: gittest.Git(t, bare, "rev-parse", sl.tip+"^{tree}"),
				BaseSHA: sl.base, CommitSHAs: sl.commits, BranchPushID: "P1", CreatedAt: "2026-10-21T00:00:00Z", PushedByULID: catchUpPusher}},
		}, ""); err != nil {
			t.Fatal(err)
		}
	}
	writeManifest(t, bare, &manifest.Manifest{Branch: "feat", BranchTip: s.c3, Reviews: []manifest.ManifestRow{
		{ReviewID: "R1", TipSHA: s.c1b}, {ReviewID: "R2", TipSHA: s.c2}, {ReviewID: "R3", TipSHA: s.c3},
	}})
	storetest.RecordManifest(t, bare, "feat")
	storeOnCore(t, bare)
	return s
}

// dir is the repo's cache, where a test reads what the operations wrote
// (coreDir).
func (s *unitStack) dir(t *testing.T) string {
	t.Helper()
	return coreDir(t, s.bare)
}

// records is every record of the repo by id, with its version.
func (s *unitStack) records(t *testing.T) map[string]store.Record {
	t.Helper()
	recs, err := storetest.MustOpen(t, s.bare).ListReviewRecords(context.Background(), store.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]store.Record{}
	for _, r := range recs {
		out[r.Review.ReviewID] = r
	}
	return out
}

// setPosition moves id to pos, leaving a gap a unit's compaction heals.
func (s *unitStack) setPosition(t *testing.T, id string, pos int) {
	t.Helper()
	if err := storetest.Mutate(context.Background(), s.bare, id, func(r *store.Review) error {
		r.PositionInStack = pos
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func (s *unitStack) stacks() *Stacks {
	return NewStacks(s.root, StacksConfig{}, &fakeCallbacks{})
}

// failing arms a save fault that fails the saves match picks, and returns
// what disarms it.
func failing(t *testing.T, match func(r *store.Review) bool) (disarm func()) {
	t.Helper()
	armed := true
	reviewdbtest.FailSaves(t, func(r *store.Review) error {
		if armed && match(r) {
			return errors.New("the test's database failure")
		}
		return nil
	})
	return func() { armed = false }
}

// checkUnchanged fails t unless every record is at the version it had.
func checkUnchanged(t *testing.T, before, after map[string]store.Record) {
	t.Helper()
	if len(after) != len(before) {
		t.Errorf("records %v after a failed unit; want %v", slicesKeys(after), slicesKeys(before))
	}
	for id, b := range before {
		if a, ok := after[id]; !ok || a.Version != b.Version {
			t.Errorf("%s moved from %s to %s in a unit that failed", id, b.Version, a.Version)
		}
	}
}

// position is id's position in recs, -1 when it has no record.
func position(recs map[string]store.Record, id string) int {
	if r, ok := recs[id]; ok {
		return r.Review.PositionInStack
	}
	return -1
}

func slicesKeys(m map[string]store.Record) []string {
	return slices.Sorted(maps.Keys(m))
}

// A split's new number, the shift of the reviews above it and its new
// record are one unit: a save failing on the new record leaves R2 and R3
// where they were, and spends no review number.
func TestSplitIsOneUnit(t *testing.T) {
	s := newUnitStack(t)
	before := s.records(t)
	disarm := failing(t, func(r *store.Review) bool { return r.ReviewID == "R4" })
	req := gitserver.SplitRequest{Repo: s.repo, ReviewID: "R1", AtSHA: s.c1a, Title: "half"}
	if _, err := s.stacks().SplitReview(context.Background(), req); err == nil {
		t.Fatal("split went through a failing save")
	}
	checkUnchanged(t, before, s.records(t))

	disarm()
	res, err := s.stacks().SplitReview(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	after := s.records(t)
	if len(res.Reviews) != 1 || res.Reviews[0].Review.ReviewID != "R4" || position(after, "R4") != 2 ||
		position(after, "R2") != 3 || position(after, "R3") != 4 {
		t.Errorf("split = %+v; positions R2 %d R3 %d R4 %d", res.Reviews, position(after, "R2"),
			position(after, "R3"), position(after, "R4"))
	}
}

// A fold's position heal, the lower's new title and the upper's abandon are
// one unit: a save failing on the upper leaves the lower's title and the
// healed gap as they were.
func TestFoldIsOneUnit(t *testing.T) {
	s := newUnitStack(t)
	s.setPosition(t, "R3", 5)
	before := s.records(t)
	disarm := failing(t, func(r *store.Review) bool { return r.ReviewID == "R3" && r.Status == store.StatusAbandoned })
	req := gitserver.FoldRequest{Repo: s.repo, Lower: "R2", Upper: "R3", Title: "two and three"}
	if _, err := s.stacks().FoldReviews(context.Background(), req); err == nil {
		t.Fatal("fold went through a failing save")
	}
	checkUnchanged(t, before, s.records(t))

	disarm()
	if _, err := s.stacks().FoldReviews(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	after := s.records(t)
	if r2, r3 := after["R2"].Review, after["R3"].Review; r2 == nil || r3 == nil || r2.Title != "two and three" || r3.Status != store.StatusAbandoned || r3.PositionInStack != 3 {
		t.Errorf("after the fold: R2 %q, R3 %s at %d", r2.Title, r3.Status, r3.PositionInStack)
	}
}

// A reorder's new positions are one unit: a save failing on the second
// leaves the first where it was.
func TestReorderIsOneUnit(t *testing.T) {
	s := newUnitStack(t)
	s.setPosition(t, "R1", 3)
	s.setPosition(t, "R3", 1)
	before := s.records(t)
	disarm := failing(t, func(r *store.Review) bool { return r.ReviewID == "R3" })
	req := gitserver.ReorderRequest{Repo: s.repo, Branch: "feat", Order: []string{"R1", "R2", "R3"}}
	if _, err := s.stacks().ReorderStack(context.Background(), req); err == nil {
		t.Fatal("reorder went through a failing save")
	}
	checkUnchanged(t, before, s.records(t))

	disarm()
	if _, err := s.stacks().ReorderStack(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"R1", "R2", "R3"} {
		if got := position(s.records(t), id); got != i+1 {
			t.Errorf("%s at %d; want %d", id, got, i+1)
		}
	}
}

// A carve's position heal, its number and its record are one unit: a save
// failing on the new record leaves the gap unhealed and spends no number.
func TestCarveIsOneUnit(t *testing.T) {
	s := newUnitStack(t)
	s.setPosition(t, "R3", 5)
	before := s.records(t)
	disarm := failing(t, func(r *store.Review) bool { return r.ReviewID == "R4" })
	req := gitserver.CarveRequest{Repo: s.repo, Branch: "feat", Title: "four", DefaultBranch: "main"}
	if _, err := s.stacks().CarveReview(context.Background(), req); err == nil {
		t.Fatal("carve went through a failing save")
	}
	checkUnchanged(t, before, s.records(t))

	disarm()
	rec, err := s.stacks().CarveReview(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Review.ReviewID != "R4" || rec.Review.PositionInStack != 4 || position(s.records(t), "R3") != 3 {
		t.Errorf("carved %s at %d; R3 at %d", rec.Review.ReviewID, rec.Review.PositionInStack, position(s.records(t), "R3"))
	}
}

// A land's record apply and its journal's delete are one unit. A save that
// fails part way, after the base moved, leaves every record as the plan
// read it and the journal pending, as a crash there does: the next
// recovery (RecoverLands, run on review reads) finishes the land from the
// journal and retires it, with the restacked review's patchset and pin.
func TestLandApplyIsOneUnitAndRecovers(t *testing.T) {
	s := newUnitStack(t)
	ctx := context.Background()
	before := s.records(t)
	disarm := failing(t, func(r *store.Review) bool { return r.ReviewID == "R2" && r.Status == store.StatusLanded })
	_, err := s.stacks().Land(ctx, gitserver.LandRequest{Repo: s.repo, Branch: "feat", TargetReviewID: "R2",
		LanderULID: catchUpPusher, DefaultBranch: "main"})
	if err == nil {
		t.Fatal("land went through a failing save")
	}
	if main := gittest.Git(t, s.dir(t), "rev-parse", "refs/heads/main"); main == s.main {
		t.Fatal("the base did not move; the failure was not after the land's linearization point")
	}
	checkUnchanged(t, before, s.records(t))
	if ids, err := storetest.LandJournals(ctx, s.bare); err != nil || len(ids) != 1 {
		t.Fatalf("journals after the failed apply = %v, %v; want the land's", ids, err)
	}

	disarm()
	if err := s.stacks().RecoverLands(ctx, s.repo); err != nil {
		t.Fatal(err)
	}
	after := s.records(t)
	if r1, r2 := after["R1"].Review, after["R2"].Review; r1.Status != store.StatusLanded || r2.Status != store.StatusLanded {
		t.Errorf("after recovery: R1 %s, R2 %s; want both landed", r1.Status, r2.Status)
	}
	r3 := after["R3"].Review
	if len(r3.Patchsets) != 2 || r3.PositionInStack != 1 || r3.Patchsets[1].Kind != store.PatchsetKindRebase {
		t.Errorf("R3 after recovery = %+v; want restacked to the bottom", r3)
	}
	if pin := gittest.Git(t, s.dir(t), "rev-parse", "refs/gitstack/reviews/R3/patchsets/2"); len(r3.Patchsets) == 2 && pin != r3.Patchsets[1].TipSHA {
		t.Errorf("R3's pin %s; want its new tip %s", pin, r3.Patchsets[1].TipSHA)
	}
	if ids, err := storetest.LandJournals(ctx, s.bare); err != nil || len(ids) != 0 {
		t.Errorf("journals after recovery = %v, %v; want none", ids, err)
	}
}

// The retry of a land interrupted after its base moved finishes the land
// (the reconcile before the plan) and then says the review landed, rather
// than "no such open review": the review it names is on main now.
func TestLandRetryAfterAnInterruptedLandSaysItLanded(t *testing.T) {
	s := newUnitStack(t)
	ctx := context.Background()
	req := gitserver.LandRequest{Repo: s.repo, Branch: "feat", TargetReviewID: "R2", LanderULID: catchUpPusher, DefaultBranch: "main"}
	disarm := failing(t, func(r *store.Review) bool { return r.ReviewID == "R2" && r.Status == store.StatusLanded })
	if _, err := s.stacks().Land(ctx, req); err == nil {
		t.Fatal("land went through a failing save")
	}
	disarm()
	_, err := s.stacks().Land(ctx, req)
	var serr *gitserver.StackError
	if !errors.As(err, &serr) || serr.Code != "already_landed" || !strings.Contains(serr.Message, "R2 has already landed") {
		t.Fatalf("retried land = %v; want already_landed", err)
	}
	if r2 := s.records(t)["R2"].Review; r2.Status != store.StatusLanded {
		t.Errorf("R2 after the retry is %s; want landed", r2.Status)
	}
}
