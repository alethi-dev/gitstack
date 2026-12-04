package issues_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/issues"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// fakeStack is the review side of one branch: its manifest rows and its
// review records.
type fakeStack struct {
	rows    []string
	reviews []store.Review
}

func (f *fakeStack) Manifest(context.Context, gitserver.RepoID, string) (*manifest.Manifest, error) {
	if f.rows == nil {
		return nil, nil
	}
	m := &manifest.Manifest{Branch: "feat"}
	for _, id := range f.rows {
		m.Reviews = append(m.Reviews, manifest.ManifestRow{ReviewID: id})
	}
	return m, nil
}

func (f *fakeStack) ListReviews(_ context.Context, _ gitserver.RepoID, filter store.Filter) ([]gitserver.ReviewRecord, error) {
	var out []gitserver.ReviewRecord
	for _, r := range f.reviews {
		if r.BranchName == filter.Branch && (filter.Status == "" || r.Status == filter.Status) {
			out = append(out, gitserver.ReviewRecord{Review: r})
		}
	}
	return out, nil
}

func review(id string, pos int, status string, uppers ...string) store.Review {
	r := store.Review{ReviewID: id, BranchName: "feat", PositionInStack: pos, Status: status, UppersAtLand: uppers}
	if status == store.StatusLanded {
		r.LandedAt = "2026-11-24T00:0" + string(rune('0'+pos)) + ":00Z"
		r.LandedCommitSHA = strings.Repeat(string(rune('a'+pos-1)), 40)
	}
	return r
}

// closesFixture is newFixture with a "num" tracker answering to "#", the
// stack's review side, and a clock the test moves.
type closesFixture struct {
	*fixture
	tracker integrations.Integration
	stack   *fakeStack
	now     time.Time
}

func newClosesFixture(t *testing.T) *closesFixture {
	t.Helper()
	f := &closesFixture{fixture: newFixture(t), stack: &fakeStack{}, now: time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)}
	f.tracker = f.addTracker(t, "num", "#")
	f.svc.WithClock(func() time.Time { return f.now }).WithCloses(f.stack, func(_ context.Context, id string) (*registry.Repo, bool) {
		return &f.rec, id == f.rec.ID
	})
	return f
}

// complete reports the stack completed by a land or abandon that closed
// completed, then runs the close job once.
func (f *closesFixture) complete(completed ...string) {
	ctx := context.Background()
	f.svc.StackCompleted(ctx, f.rec, "feat", completed, connect.Actor{Handle: "alice", ULID: "01ALICE", ActingToken: "secret"})
	f.svc.DeliverDue(ctx)
}

func (f *closesFixture) closes(t *testing.T) []issues.Close {
	t.Helper()
	got, err := f.svc.RepoCloses(context.Background(), f.rec.ID, 50)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestCloseWhenEveryReviewLanded(t *testing.T) {
	f := newClosesFixture(t)
	f.svc.LinkFixes(context.Background(), f.rec, "feat", []string{"#121", "#122"}, issues.Pusher{})
	f.stack.rows = []string{"R1", "R2"}
	f.stack.reviews = []store.Review{review("R1", 1, store.StatusLanded), review("R2", 2, store.StatusLanded)}
	f.complete()
	got := f.gh.closes()
	slices.Sort(got)
	want := "Closed by GitStack: stack `feat` is complete (every review landed or abandoned). Landed reviews: R1 (aaaaaaaa), R2 (bbbbbbbb)."
	if !slices.Equal(got, []string{"121: " + want, "122: " + want}) {
		t.Fatalf("closes = %q", got)
	}
	for _, c := range f.closes(t) {
		if c.State != issues.CloseDone || c.Completion != "R1,R2" || c.Done.By.Handle != "alice" || c.Done.By.ActingToken != "" {
			t.Errorf("close = %+v", c)
		}
	}
	links, _ := f.svc.RepoLinks(context.Background(), f.rec.ID)
	for _, l := range links {
		if l.ClosedAt == "" {
			t.Errorf("link %s not marked closed", l.Key)
		}
	}
	// Completing again (an abandon racing the land) closes nothing more.
	f.complete("R2")
	if n := len(f.gh.closes()); n != 2 {
		t.Fatalf("a second completion closed again: %d closes", n)
	}
}

func TestNoCloseWhileAReviewIsOpen(t *testing.T) {
	f := newClosesFixture(t)
	f.svc.LinkFixes(context.Background(), f.rec, "feat", []string{"#121"}, issues.Pusher{})
	f.stack.rows = []string{"R1", "R2"}
	f.stack.reviews = []store.Review{review("R1", 1, store.StatusLanded), review("R2", 2, store.StatusOpen)}
	f.complete("R1")
	if got := f.gh.closes(); len(got) != 0 || len(f.closes(t)) != 0 {
		t.Fatalf("closes while R2 is open = %v", got)
	}
}

func TestNoCloseWhenEveryReviewAbandoned(t *testing.T) {
	f := newClosesFixture(t)
	f.svc.LinkFixes(context.Background(), f.rec, "feat", []string{"#121"}, issues.Pusher{})
	f.stack.rows = []string{"R1"}
	f.stack.reviews = []store.Review{review("R1", 1, store.StatusAbandoned)}
	f.complete("R1")
	if got := f.gh.closes(); len(got) != 0 {
		t.Fatalf("an abandoned stack closed %v", got)
	}
}

// A branch reused for a new stack does not close the new stack's issues
// on the old stack's landed reviews, and a stray open review of the old
// stack does not wedge the new one.
func TestReusedBranchUsesTheCurrentStack(t *testing.T) {
	f := newClosesFixture(t)
	f.svc.LinkFixes(context.Background(), f.rec, "feat", []string{"#200"}, issues.Pusher{})
	f.stack.reviews = []store.Review{
		review("R1", 1, store.StatusLanded, "R2"), // the old stack
		review("R2", 2, store.StatusOpen),         // its stray, dropped from the manifest
		review("R3", 1, store.StatusAbandoned),    // the new stack, abandoned
	}
	f.stack.rows = []string{}
	f.complete("R3")
	if got := f.gh.closes(); len(got) != 0 {
		t.Fatalf("the abandoned new stack closed %v on the old stack's land", got)
	}
	f.stack.reviews[2] = review("R3", 1, store.StatusLanded)
	f.stack.reviews[2].LandedAt = "2026-11-24T00:09:00Z"
	f.complete("R3")
	if got := f.gh.closes(); len(got) != 1 || !strings.Contains(got[0], "Landed reviews: R3 (") || strings.Contains(got[0], "R1") {
		t.Fatalf("closes = %v, want #200 closed by R3 alone", got)
	}
}

// A partial land drops the landed rows from the manifest; the landed set
// follows UppersAtLand back to them.
func TestLandedRowsDroppedFromTheManifest(t *testing.T) {
	f := newClosesFixture(t)
	f.svc.LinkFixes(context.Background(), f.rec, "feat", []string{"#121"}, issues.Pusher{})
	f.stack.rows = []string{"R3"}
	f.stack.reviews = []store.Review{
		review("R1", 1, store.StatusLanded, "R2", "R3"),
		review("R2", 2, store.StatusLanded, "R3"),
		review("R3", 3, store.StatusAbandoned),
	}
	f.complete("R3")
	if got := f.gh.closes(); len(got) != 1 || !strings.Contains(got[0], "R1 (aaaaaaaa), R2 (bbbbbbbb).") {
		t.Fatalf("closes = %v", got)
	}
}

// A close that fails waits and tries again, and a later pass delivers it;
// one past its lifetime fails for good.
func TestCloseRetriesThenFails(t *testing.T) {
	f := newClosesFixture(t)
	ctx := context.Background()
	f.svc.LinkFixes(ctx, f.rec, "feat", []string{"#121", "#122"}, issues.Pusher{})
	f.stack.rows = []string{"R1"}
	f.stack.reviews = []store.Review{review("R1", 1, store.StatusLanded)}
	down := true
	f.gh.closeErr = func(key string) error {
		if down {
			return errors.New("github: status 502")
		}
		return nil
	}
	f.complete("R1")
	for _, c := range f.closes(t) {
		if c.State != issues.ClosePending || c.Attempt != 1 || !strings.Contains(c.LastError, "502") || !c.NextAt.After(f.now) {
			t.Fatalf("failed close = %+v", c)
		}
	}
	f.svc.DeliverDue(ctx) // not due yet
	if got := f.gh.closes(); len(got) != 0 {
		t.Fatalf("a close not due was sent: %v", got)
	}
	down = false
	f.now = f.now.Add(time.Minute)
	f.svc.DeliverDue(ctx)
	if got := f.gh.closes(); len(got) != 2 {
		t.Fatalf("closes after the retry = %v", got)
	}
	for _, c := range f.closes(t) {
		if c.State != issues.CloseDone || c.Attempt != 2 {
			t.Errorf("close after the retry = %+v", c)
		}
	}

	// A second stack whose close never gets through.
	f.svc.LinkFixes(ctx, f.rec, "feat", []string{"#123"}, issues.Pusher{})
	down = true
	f.complete("R1")
	for range 40 {
		f.now = f.now.Add(time.Hour)
		f.svc.DeliverDue(ctx)
	}
	failed := 0
	for _, c := range f.closes(t) {
		if c.Key == "123" {
			if c.State != issues.CloseFailed {
				t.Errorf("close past its lifetime = %+v", c)
			}
			failed++
		}
	}
	if failed != 1 {
		t.Fatalf("closes of #123 = %d", failed)
	}
}

// A tracker that refuses the integration's credentials marks it broken:
// that close fails for good and so do the rest of its queue.
func TestBrokenTrackerFailsItsCloses(t *testing.T) {
	f := newClosesFixture(t)
	ctx := context.Background()
	f.svc.LinkFixes(ctx, f.rec, "feat", []string{"#121", "#122"}, issues.Pusher{})
	f.stack.rows = []string{"R1"}
	f.stack.reviews = []store.Review{review("R1", 1, store.StatusLanded)}
	f.gh.closeErr = func(string) error { return &connect.Error{Message: "the token was revoked", Broken: true} }
	f.complete("R1")
	for _, c := range f.closes(t) {
		if c.State != issues.CloseFailed {
			t.Errorf("close = %+v, want failed", c)
		}
	}
	in, _, _ := f.ints.Get(ctx, f.tracker.ID)
	if in.Status != integrations.StatusBroken || in.StatusDetail != "the token was revoked" {
		t.Fatalf("tracker = %+v, want broken", in)
	}
}

// A tracker turned off keeps its links, and a stack that completes while
// it is off still closes them: its issues are kept, closed by the stack.
func TestOffTrackerStillCloses(t *testing.T) {
	f := newClosesFixture(t)
	ctx := context.Background()
	f.svc.LinkFixes(ctx, f.rec, "feat", []string{"#121"}, issues.Pusher{})
	if err := f.ints.SetStatus(ctx, f.tracker.ID, integrations.StatusOff, ""); err != nil {
		t.Fatal(err)
	}
	f.stack.rows = []string{"R1"}
	f.stack.reviews = []store.Review{review("R1", 1, store.StatusLanded)}
	f.complete("R1")
	if got := f.gh.closes(); len(got) != 1 || !strings.HasPrefix(got[0], "121: ") {
		t.Fatalf("closes = %q, want #121 closed", got)
	}
}
