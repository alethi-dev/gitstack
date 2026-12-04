package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/hooks/socket"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// Catch-up first (catchupfirst.go): every repo-locked operation on a
// branch records what the branch owes before it reads its records.

const (
	// owedPusher pushed the push the branch owes in these tests.
	owedPusher = "01HEEEEEEEEEEEEEEEEEEEEEEP"
	owedToken  = "01HFFFFFFFFFFFFFFFFFFFFFFF"
	owedThread = "01HV0000000000000000000TH2"
	reviewerID = "01HGGGGGGGGGGGGGGGGGGGGGGG"
)

// owedStack is acme/site with feat's two-review stack recorded (R1, R2, as
// unrecordedPush pushed it, then recorded by the job), a comment thread on
// R2, and then a second push nobody recorded: R2 rewritten to r2b by
// owedPusher, its manifest resolving the thread. Its pre-receive wrote the
// push's row; its post-receive never ran.
type owedStack struct {
	root, bare string
	repo       gitserver.RepoID
	tips       []string
	r2b, blob  string
	// first is the first push's manifest, which the records reflected
	// before the owed push.
	first string
	cb    *lockCheckingCallbacks
}

func newOwedStack(t *testing.T) *owedStack {
	t.Helper()
	root, bare, first, tips := unrecordedPush(t)
	ctx := context.Background()
	repo := repotest.RepoID("acme", "site")
	(&catchUpJob{srv: New(root), cb: catchUpCallbacks{&fakeCallbacks{}}, now: time.Now}).runOnce(ctx, []gitserver.RepoID{repo})
	if ps := mustPatchsets(t, bare, "R2"); len(ps) != 1 {
		t.Fatalf("R2 after the first push = %+v", ps)
	}
	if err := store.Apply(ctx, storetest.MustOpen(t, bare), func(w store.Writer) error {
		return w.AppendOps(ctx, store.OpBundle{ReviewID: "R2", AuthorULID: reviewerID, At: time.Now(), Ops: []json.RawMessage{json.RawMessage(fmt.Sprintf(
			`{"op":"comment_created","op_id":"01HV0000000000000000000C01","author":"%s","created_at":"2026-10-21T00:00:00Z","comment_id":"%s","body":"needs c","anchor":{"kind":"change"}}`,
			reviewerID, owedThread))}})
	}); err != nil {
		t.Fatal(err)
	}
	r2b := gittest.WriteCommits(t, bare, gittest.Commit{Ref: "refs/heads/feat", Parent: tips[0], Message: "two, again",
		Files: map[string]string{"a.txt": "a\n", "c.txt": "c\n"}})[0]
	blob := sendManifest(t, bare, &manifest.Manifest{Branch: "feat", BranchTip: r2b, Resolves: []string{owedThread}, Reviews: []manifest.ManifestRow{
		{ReviewID: "R1", TipSHA: tips[0]}, {ReviewID: "R2", TipSHA: r2b},
	}})
	if err := socket.RecordPusher(ctx, storetest.MustOpen(t, bare), owedToken, "feat", blob, owedPusher, false); err != nil {
		t.Fatal(err)
	}
	return &owedStack{root: root, bare: bare, repo: repo, tips: tips, r2b: r2b, blob: blob, first: first,
		cb: &lockCheckingCallbacks{catchUpCallbacks: catchUpCallbacks{&fakeCallbacks{}}, bare: bare}}
}

// checkRecorded fails t unless the owed push is recorded as its own push:
// R2's patchset 2 at r2b, pushed by owedPusher, the thread resolved by
// them, the push's row holding its lines, and the recorded manifest moved
// past it. The catch-up's events went out with the repo lock released.
func (s *owedStack) checkRecorded(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	ps := mustPatchsets(t, s.bare, "R2")
	if len(ps) < 2 || ps[1].TipSHA != s.r2b || ps[1].PushedByULID != owedPusher || !strings.HasPrefix(ps[1].BranchPushID, "P") {
		t.Fatalf("R2 patchsets = %+v; want #2 at %s pushed by %s", ps, s.r2b, owedPusher)
	}
	h := storetest.MustOpen(t, s.bare)
	state, err := projection.ResolutionState(ctx, h, "R2")
	if err != nil {
		t.Fatal(err)
	}
	if r := state[owedThread]; !r.Resolved || r.LatestAuthor != owedPusher {
		t.Errorf("thread = %+v; want resolved by the pusher", r)
	}
	push, err := h.Push(ctx, owedToken)
	if err != nil || !push.Recorded || !strings.Contains(push.Output, "gs-patchset R2 2 ") || !strings.Contains(push.Output, "gs-resolved "+owedThread) {
		t.Errorf("the owed push's row = %+v, %v", push, err)
	}
	if rb, _ := h.RecordedBranch(ctx, "feat"); rb.Manifest == "" || rb.Manifest == s.first {
		t.Errorf("recorded manifest = %q", rb.Manifest)
	}
	s.cb.checkCatchUpEvents(t)
}

// lockCheckingCallbacks is catchUpCallbacks that notes, for each event a
// catch-up publishes, whether the repo lock was free: an operation
// publishes what its catch-up recorded only once it has released the lock.
type lockCheckingCallbacks struct {
	catchUpCallbacks
	bare string

	mu        sync.Mutex
	caughtUp  int
	underLock int
	lockErrs  []error
}

func (c *lockCheckingCallbacks) Publish(ctx context.Context, ev gitserver.Event) error {
	if isCatchUpEvent(ev) {
		// The lock is the backend's (the core's write lease): a write of
		// the test's own waits for it.
		free := make(chan error, 1)
		go func() {
			w, err := repolock.Acquire(context.Background(), repolock.Repo{ID: repoIDOf(c.bare), Bare: c.bare})
			if err == nil {
				err = w.End(context.Background())
			}
			free <- err
		}()
		c.mu.Lock()
		c.caughtUp++
		select {
		case err := <-free:
			if err != nil {
				c.lockErrs = append(c.lockErrs, err)
			}
		case <-time.After(2 * time.Second):
			c.underLock++
		}
		c.mu.Unlock()
	}
	return c.catchUpCallbacks.Publish(ctx, ev)
}

// isCatchUpEvent reports whether ev is one a catch-up publishes: a push's
// ReviewsChanged, or the CI sweep's BranchesMoved that moves nothing.
func isCatchUpEvent(ev gitserver.Event) bool {
	switch e := ev.(type) {
	case gitserver.ReviewsChanged:
		return e.Cause == gitserver.CausePush
	case gitserver.BranchesMoved:
		return e.Cause == gitserver.CauseCatchUp
	}
	return false
}

func (c *lockCheckingCallbacks) checkCatchUpEvents(t *testing.T) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.caughtUp != 2 || c.underLock != 0 {
		t.Errorf("catch-up events: %d published, %d of them under the repo lock; want 2, none under it", c.caughtUp, c.underLock)
	}
	if len(c.lockErrs) > 0 {
		t.Errorf("taking the repo lock after a catch-up event: %v", c.lockErrs)
	}
}

// Every repo-locked operation on a branch records the push it owes before
// it acts, attributed to its own pusher with its own resolves, whatever the
// operation then does (some of these refuse after the catch-up, which is
// fine: the push is recorded either way).
func TestOperationsCatchUpFirst(t *testing.T) {
	ops := map[string]func(t *testing.T, s *owedStack) error{
		"land": func(t *testing.T, s *owedStack) error {
			_, err := NewStacks(s.root, StacksConfig{}, s.cb).Land(context.Background(), gitserver.LandRequest{
				Repo: s.repo, Branch: "feat", TargetReviewID: "R1", LanderULID: catchUpPusher, DefaultBranch: "main"})
			return err
		},
		"abandon": func(t *testing.T, s *owedStack) error {
			_, err := NewStacks(s.root, StacksConfig{}, s.cb).Abandon(context.Background(), gitserver.AbandonRequest{Repo: s.repo, ReviewID: "R1"})
			return err
		},
		"rebase": func(t *testing.T, s *owedStack) error {
			_, err := NewStacks(s.root, StacksConfig{}, s.cb).Rebase(context.Background(), gitserver.RebaseRequest{
				Repo: s.repo, ReviewID: "R2", DefaultBranch: "main"})
			return err
		},
		"split": func(t *testing.T, s *owedStack) error {
			_, err := NewStacks(s.root, StacksConfig{}, s.cb).SplitReview(context.Background(), gitserver.SplitRequest{
				Repo: s.repo, ReviewID: "R2", AtSHA: s.tips[0], Title: "half"})
			return err
		},
		"fold": func(t *testing.T, s *owedStack) error {
			_, err := NewStacks(s.root, StacksConfig{}, s.cb).FoldReviews(context.Background(), gitserver.FoldRequest{
				Repo: s.repo, Lower: "R1", Upper: "R2"})
			return err
		},
		"reorder": func(t *testing.T, s *owedStack) error {
			_, err := NewStacks(s.root, StacksConfig{}, s.cb).ReorderStack(context.Background(), gitserver.ReorderRequest{
				Repo: s.repo, Branch: "feat", Order: []string{"R1", "R2"}})
			return err
		},
		"carve": func(t *testing.T, s *owedStack) error {
			_, err := NewStacks(s.root, StacksConfig{}, s.cb).CarveReview(context.Background(), gitserver.CarveRequest{
				Repo: s.repo, Branch: "feat", Title: "third", DefaultBranch: "main"})
			return err
		},
		"create": func(t *testing.T, s *owedStack) error {
			_, err := NewStacks(s.root, StacksConfig{}, s.cb).CreateReview(context.Background(), gitserver.CreateReviewRequest{
				Repo: s.repo, Branch: "feat", Title: "third", DefaultBranch: "main"})
			return err
		},
		"edit review": func(t *testing.T, s *owedStack) error {
			title := "renamed"
			_, err := New(s.root, WithPublisher(s.cb)).EditReview(context.Background(), gitserver.EditReviewRequest{
				Repo: s.repo, ReviewID: "R2", Title: &title})
			return err
		},
		"set description": func(t *testing.T, s *owedStack) error {
			return New(s.root, WithPublisher(s.cb)).SetDescription(context.Background(), s.repo, "feat", "why", catchUpPusher)
		},
		"request ci": func(t *testing.T, s *owedStack) error {
			_, err := New(s.root, WithPublisher(s.cb)).RequestCI(context.Background(), s.repo, "R1")
			return err
		},
		"follow branch delete": func(t *testing.T, s *owedStack) error {
			out, err := New(s.root, WithPublisher(s.cb)).FollowBranchDelete(context.Background(), gitserver.FollowBranchDeleteRequest{
				Repo: s.repo, Branch: "feat", DeletedSHA: s.r2b, BaseBranch: "main"})
			if err == nil && out != gitserver.BranchDeleteKeptOpenReviews {
				return fmt.Errorf("outcome %q; want the branch kept for its open reviews", out)
			}
			return err
		},
		"restore base": func(t *testing.T, s *owedStack) error {
			main := gitOutT(t, coreDir(t, s.bare), "rev-parse", "refs/heads/main")
			_, err := New(s.root, WithPublisher(s.cb)).Repair(context.Background(), gitserver.RepairRequest{
				Repo: s.repo, Kind: gitserver.RepairRestoreBase, BaseBranch: "main", SHA: main})
			return err
		},
	}
	for name, op := range ops {
		t.Run(name, func(t *testing.T) {
			s := newOwedStack(t)
			if err := op(t, s); err != nil {
				var serr *gitserver.StackError
				if !errors.As(err, &serr) || serr.Status >= 500 {
					t.Fatalf("%s: %v", name, err)
				}
				t.Logf("%s refused after its catch-up (fine here): %v", name, err)
			}
			s.checkRecorded(t)
		})
	}
}

// A review that only an unrecorded push carries has no record yet: an
// operation on it finds the branch whose manifest lists it, records the
// push, and acts on the review.
func TestOperationOnAReviewOnlyAnOwedPushCarries(t *testing.T) {
	root, bare, _, tips := unrecordedPush(t)
	title := "named after its push"
	rec, err := New(root).EditReview(context.Background(), gitserver.EditReviewRequest{
		Repo: repotest.RepoID("acme", "site"), ReviewID: "R2", Title: &title})
	if err != nil {
		t.Fatalf("edit a review its push has not recorded: %v", err)
	}
	if rec.Review.Title != title || len(rec.Review.Patchsets) != 1 || rec.Review.Patchsets[0].TipSHA != tips[1] ||
		rec.Review.Patchsets[0].PushedByULID != catchUpPusher {
		t.Errorf("R2 = %+v", rec.Review)
	}
	if ps := mustPatchsets(t, bare, "R1"); len(ps) != 1 {
		t.Errorf("R1 = %+v; want its first patchset recorded with the push", ps)
	}
}

// refusingCallbacks is catchUpCallbacks whose AuthorizeStack refuses
// actor as a blocked user and allows everyone else.
type refusingCallbacks struct {
	catchUpCallbacks
	actor string
}

func (c refusingCallbacks) AuthorizeStack(_ context.Context, _ gitserver.RepoID, actor, _ string) (gitserver.Verdict, error) {
	if actor == c.actor {
		return gitserver.Verdict{Code: "blocked", Message: "you are blocked from this repo"}, nil
	}
	return gitserver.Verdict{Allow: true}, nil
}

// A review only an unrecorded push carries still goes through
// AuthorizeStack: the operation catches the branch up first, so the
// review has its record when the actor is asked about, and a refused
// actor's abandon is refused with the review left open.
func TestAuthorizationCoversAReviewOnlyAnOwedPushCarries(t *testing.T) {
	root, bare, _, _ := unrecordedPush(t)
	ctx := context.Background()
	const blocked = "01HHHHHHHHHHHHHHHHHHHHHHHH"
	cb := refusingCallbacks{catchUpCallbacks: catchUpCallbacks{&fakeCallbacks{}}, actor: blocked}
	_, err := NewStacks(root, StacksConfig{}, cb).Abandon(ctx, gitserver.AbandonRequest{
		Repo: repotest.RepoID("acme", "site"), ReviewID: "R2", ActorULID: blocked})
	var serr *gitserver.StackError
	if !errors.As(err, &serr) || serr.Status != 403 || serr.Code != "blocked" {
		t.Fatalf("abandon by a refused actor = %v; want 403 blocked", err)
	}
	if rec, _, err := storetest.LoadReview(ctx, bare, "R2"); err != nil || rec.Status != store.StatusOpen {
		t.Errorf("R2 after the refused abandon = %+v, %v; want it recorded and open", rec, err)
	}
}

// A branch whose catch-up fails refuses the operation: 409
// review_catchup_failed naming skip-push for a failure that needs an
// operator, review storage unavailable for one that does not. Nothing the
// operation would have done is done.
func TestOperationsRefuseWhenTheCatchUpFails(t *testing.T) {
	for _, tc := range []struct {
		name      string
		fault     error
		transient bool
	}{
		{"broken", errors.New("the test's broken catch-up"), false},
		{"storage down", fmt.Errorf("%w: the test's outage", store.ErrUnavailable), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newOwedStack(t)
			defer socket.SetCatchUpFault(func(string) error { return tc.fault })()
			ctx := context.Background()

			_, err := NewStacks(s.root, StacksConfig{}, s.cb).Abandon(ctx, gitserver.AbandonRequest{Repo: s.repo, ReviewID: "R1"})
			var serr *gitserver.StackError
			switch {
			case !errors.As(err, &serr):
				t.Fatalf("abandon: %v; want a refusal", err)
			case tc.transient && (serr.Status != 503 || serr.Code != gitserver.CodeReviewStorageUnavailable):
				t.Errorf("abandon = %d %s; want 503 %s", serr.Status, serr.Code, gitserver.CodeReviewStorageUnavailable)
			case !tc.transient && (serr.Status != 409 || serr.Code != gitserver.CodeReviewCatchupFailed ||
				!strings.Contains(serr.Message, "gsadmin reviews skip-push acme/site feat")):
				t.Errorf("abandon = %d %s %q; want 409 %s naming skip-push", serr.Status, serr.Code, serr.Message, gitserver.CodeReviewCatchupFailed)
			}
			if rec, _, _ := storetest.LoadReview(ctx, s.bare, "R1"); rec.Status != store.StatusOpen {
				t.Errorf("R1 = %s after a refused abandon", rec.Status)
			}

			title := "renamed"
			_, err = New(s.root).EditReview(ctx, gitserver.EditReviewRequest{Repo: s.repo, ReviewID: "R2", Title: &title})
			var refusal *gitserver.Refusal
			switch {
			case tc.transient && !errors.Is(err, store.ErrUnavailable):
				t.Errorf("edit: %v; want review storage unavailable", err)
			case !tc.transient && (!errors.As(err, &refusal) || refusal.Code != gitserver.CodeReviewCatchupFailed):
				t.Errorf("edit: %v; want a %s refusal", err, gitserver.CodeReviewCatchupFailed)
			}
			if rec, _, _ := storetest.LoadReview(ctx, s.bare, "R2"); rec.Title == title || len(rec.Patchsets) != 1 {
				t.Errorf("R2 = %+v after a refused edit", rec)
			}
		})
	}
}

// A push the branch owes is recorded with its own pusher and resolves
// before an abandon rewrites the branch's manifest (the review data
// design's step 8, closing what step 7 left open): before catch-up first,
// the server's rewrite landed over the unrecorded push, and the next
// catch-up recorded that push with the server's change as the system
// user's, its resolves reported failed to no one.
func TestAbandonOverAnUnrecordedPushKeepsItsPusher(t *testing.T) {
	s := newOwedStack(t)
	ctx := context.Background()
	res, err := NewStacks(s.root, StacksConfig{}, s.cb).Abandon(ctx, gitserver.AbandonRequest{Repo: s.repo, ReviewID: "R1"})
	if err != nil {
		t.Fatal(err)
	}
	s.checkRecorded(t)
	ps := mustPatchsets(t, s.bare, "R2")
	if len(ps) != 3 || res.Patchsets == nil || res.Patchsets[0].Num != 3 || ps[2].PushedByULID == owedPusher {
		t.Fatalf("R2 patchsets = %+v (abandon reported %+v); want the push's #2, then the absorbed slice as #3", ps, res.Patchsets)
	}
	// The abandon's rewrite recorded itself over the push it followed:
	// nothing is owed afterwards.
	h := storetest.MustOpen(t, s.bare)
	cu, err := socket.CatchUpBranch(ctx, h, coreDir(t, s.bare), "feat", "main", "acme/site")
	if err != nil || cu.Recorded {
		t.Errorf("catch-up after the abandon = %+v, %v; want nothing owed", cu, err)
	}
}
