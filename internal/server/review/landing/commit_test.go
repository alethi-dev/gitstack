package landing

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// landFix is a two-review stack ready to commit its bottom review's land:
// R1 squashed onto main, R2 restacked onto the squash.
type landFix struct {
	r         *trailerRepo
	h         *store.Handle
	base      string
	newMain   string
	plan      *Plan
	landed    []LandedRec
	restacked []RestackRec
}

func newLandFix(t *testing.T) *landFix {
	t.Helper()
	return newLandFixAt(t, repotest.ID("acme", "land"))
}

// newLandFixAt is newLandFix in a repo with stable id id.
func newLandFixAt(t *testing.T, id string) *landFix {
	t.Helper()
	// Named for a repo id: its records are on Postgres (reviewdbtest).
	bare := filepath.Join(t.TempDir(), id+".git")
	if out, err := exec.Command("git", "init", "--bare", "--initial-branch=main", bare).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	r := &trailerRepo{t: t, bare: bare}
	base := r.commit("", "base", map[string]string{"a.txt": "a\n"})
	c1 := r.commit(base, "R1", map[string]string{"a.txt": "b\n"})
	c2 := r.commit(c1, "R2", map[string]string{"a.txt": "b\n", "b.txt": "c\n"})
	r.git("", "update-ref", "refs/heads/main", base)
	r.git("", "update-ref", "refs/heads/feat", c2)

	ctx := context.Background()
	rev1 := r.review("R1", store.MergeKindSquash, base, c1)
	rev1.PositionInStack = 1
	rev2 := r.review("R2", store.MergeKindSquash, c1, c2)
	rev2.PositionInStack = 2
	versions := map[string]string{}
	for _, rev := range []*store.Review{rev1, rev2} {
		v, err := storetest.SaveReview(ctx, bare, rev, "")
		if err != nil {
			t.Fatal(err)
		}
		versions[rev.ReviewID] = v
	}
	newMain := r.commit(base, "R1 (squashed)", map[string]string{"a.txt": "b\n"})
	r2 := r.commit(newMain, "R2", map[string]string{"a.txt": "b\n", "b.txt": "c\n"})
	return &landFix{
		r: r, h: storetest.MustOpen(t, bare), base: base, newMain: newMain,
		plan:   &Plan{BaseSnapshot: base, Landing: []*store.Review{rev1}, Uppers: []*store.Review{rev2}, Versions: versions},
		landed: []LandedRec{{ReviewID: "R1", CommitSHA: newMain, BaseSHA: base, MergeKind: store.MergeKindSquash}},
		restacked: []RestackRec{{ReviewID: "R2", NewTip: r2, NewPosition: 1, NewPatchsetNum: 2,
			NewTipTree: r.git("", "rev-parse", r2+"^{tree}"), BaseTree: r.git("", "rev-parse", newMain+"^{tree}"),
			CommitSHAs: []string{r2}}},
	}
}

func (f *landFix) commit() error {
	return CommitLand(context.Background(), f.h, f.r.bare, f.plan, f.newMain, f.landed, f.restacked, nil)
}

func (f *landFix) pending() bool {
	f.r.t.Helper()
	p, err := HasPending(context.Background(), f.h)
	if err != nil {
		f.r.t.Fatal(err)
	}
	return p
}

func (f *landFix) pin() string {
	return f.r.git("", "for-each-ref", "--format=%(objectname)", "refs/gitstack/reviews/R2/patchsets/2")
}

func (f *landFix) review(id string) *store.Review {
	f.r.t.Helper()
	rev, _, err := storetest.LoadReview(context.Background(), f.r.bare, id)
	if err != nil {
		f.r.t.Fatal(err)
	}
	return rev
}

// A base that really moved is a definite compare-and-swap loss: the land
// is undone as it always was (journal and pins deleted) and reported as
// base_moved, for the caller to retry.
func TestCommitLandBaseMovedAbandons(t *testing.T) {
	f := newLandFix(t)
	other := f.r.commit(f.base, "landed meanwhile", map[string]string{"c.txt": "c\n"})
	f.r.git("", "update-ref", "refs/heads/main", other, f.base)
	err := f.commit()
	le, ok := AsLandErr(err)
	if !ok || le.Code != "base_moved" {
		t.Fatalf("CommitLand = %v, want base_moved", err)
	}
	if f.pending() {
		t.Error("the journal of a land that lost its base CAS was kept")
	}
	if pin := f.pin(); pin != "" {
		t.Errorf("the restacked pin %s was kept", pin)
	}
	if got := f.r.git("", "rev-parse", "refs/heads/main"); got != other {
		t.Errorf("main = %s, want %s", got, other)
	}
	if rev := f.review("R1"); rev.Status != store.StatusOpen {
		t.Errorf("R1 is %s", rev.Status)
	}
}

// Any other failure of the base update leaves its outcome unknown (under
// the cloud storage commit step, the base may have moved in the truth
// while git reported an error). The journal and the pins stay, the error
// is not base_moved, and ReconcilePending settles it under the next lock
// whichever way it went. The failure here is a lock file in the way,
// which git refuses before it writes anything; the cases where the base
// moved then move it by hand, as the write that happened anyway would
// have, and what moved it next.
func TestCommitLandUnknownOutcomeKeepsTheJournal(t *testing.T) {
	for _, tc := range []struct {
		name string
		// after changes the repo once the land failed.
		after func(f *landFix)
		// applied: recovery finishes the land; otherwise it discards it.
		applied bool
		// pinKept: the restacked pin survives a discard (it was taken).
		pinKept bool
	}{
		{name: "the base did not move", after: func(*landFix) {}},
		{name: "the base moved", applied: true, after: func(f *landFix) {
			f.r.git("", "update-ref", "refs/heads/main", f.newMain, f.base)
		}},
		{name: "the base moved, then a push moved it on", applied: true, after: func(f *landFix) {
			f.r.git("", "update-ref", "refs/heads/main", f.newMain, f.base)
			next := f.r.commit(f.newMain, "pushed after", map[string]string{"a.txt": "b\n", "d.txt": "d\n"})
			f.r.git("", "update-ref", "refs/heads/main", next, f.newMain)
		}},
		{name: "a push moved the base elsewhere", after: func(f *landFix) {
			other := f.r.commit(f.base, "pushed instead", map[string]string{"e.txt": "e\n"})
			f.r.git("", "update-ref", "refs/heads/main", other, f.base)
		}},
		{name: "the base branch was deleted", after: func(f *landFix) {
			f.r.git("", "update-ref", "-d", "refs/heads/main", f.base)
		}},
		{name: "a push took the pin's patchset number", pinKept: true, after: func(f *landFix) {
			pushed := f.r.commit(f.base, "R2 pushed again", map[string]string{"b.txt": "x\n"})
			f.r.git("", "update-ref", "refs/gitstack/reviews/R2/patchsets/2", pushed)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLandFix(t)
			lock := filepath.Join(f.r.bare, "refs", "heads", "main.lock")
			if err := os.WriteFile(lock, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			err := f.commit()
			if err == nil {
				t.Fatal("CommitLand succeeded past a lock file")
			}
			if _, ok := AsLandErr(err); ok || errors.Is(err, ErrRefNotAtOld) {
				t.Fatalf("CommitLand = %v, want an error that is not a lost CAS", err)
			}
			if !f.pending() {
				t.Fatal("the journal of a land whose outcome is unknown was deleted")
			}
			if f.pin() != f.restacked[0].NewTip {
				t.Fatal("the restacked pin of a land whose outcome is unknown was deleted")
			}
			os.Remove(lock)
			tc.after(f)
			pinBefore := f.pin()

			if err := ReconcilePending(context.Background(), f.h, f.r.bare); err != nil {
				t.Fatal(err)
			}
			if f.pending() {
				t.Fatal("ReconcilePending left the journal")
			}
			r1, r2 := f.review("R1"), f.review("R2")
			if tc.applied {
				if r1.Status != store.StatusLanded || r1.LandedCommitSHA != f.newMain {
					t.Errorf("R1: %s at %q, want landed at the new main", r1.Status, r1.LandedCommitSHA)
				}
				if last := r2.Patchsets[len(r2.Patchsets)-1]; r2.PositionInStack != 1 || last.Num != 2 || last.TipSHA != f.restacked[0].NewTip {
					t.Errorf("R2: position %d, last patchset %d at %s; want restacked", r2.PositionInStack, last.Num, last.TipSHA)
				}
				if f.pin() != f.restacked[0].NewTip {
					t.Error("the finished land lost its restacked pin")
				}
				return
			}
			if r1.Status != store.StatusOpen || r2.PositionInStack != 2 || len(r2.Patchsets) != 1 {
				t.Errorf("a land that never happened was applied: R1 %s, R2 position %d with %d patchsets", r1.Status, r2.PositionInStack, len(r2.Patchsets))
			}
			switch pin := f.pin(); {
			case tc.pinKept && pin != pinBefore:
				t.Errorf("the discard deleted a pin a push had taken (%s, now %q)", pinBefore, pin)
			case !tc.pinKept && pin != "":
				t.Errorf("the discarded land's pin %s was left", pin)
			}
		})
	}
}

// UpdateRefCAS marks git's own compare-and-swap refusal, and only that.
func TestUpdateRefCASMarksALostCAS(t *testing.T) {
	f := newLandFix(t)
	ctx := context.Background()
	if err := UpdateRefCAS(ctx, f.r.bare, "refs/heads/main", f.newMain, f.newMain); !errors.Is(err, ErrRefNotAtOld) {
		t.Errorf("a ref at another value: %v, want ErrRefNotAtOld", err)
	}
	if err := UpdateRefCAS(ctx, f.r.bare, "refs/heads/none", f.newMain, f.base); !errors.Is(err, ErrRefNotAtOld) {
		t.Errorf("a missing ref: %v, want ErrRefNotAtOld", err)
	}
	if err := UpdateRefCAS(ctx, f.r.bare, "refs/heads/main", f.newMain, zeroOID); !errors.Is(err, ErrRefNotAtOld) {
		t.Errorf("a create of a ref that exists: %v, want ErrRefNotAtOld", err)
	}
	lock := filepath.Join(f.r.bare, "refs", "heads", "main.lock")
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := UpdateRefCAS(ctx, f.r.bare, "refs/heads/main", f.newMain, f.base); err == nil || errors.Is(err, ErrRefNotAtOld) {
		t.Errorf("a ref behind a lock file: %v, want an error that is not ErrRefNotAtOld", err)
	}
	os.Remove(lock)
	if err := UpdateRefCAS(ctx, f.r.bare, "refs/heads/main", f.newMain, f.base); err != nil {
		t.Errorf("a ref at its expected value: %v", err)
	}
}
