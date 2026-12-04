package httpapi

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// TestServerRebaseTopMirrorsBranchAdvance guards the mirror half of a
// server-side stack rebase (issue #243). Rebasing the TOP review advances
// refs/heads/<branch>, and a GitHub-mirrored repo must enqueue that advance —
// otherwise GitHub serves the stale tip, CI never runs on the rebased commits,
// and the later submit dead-ends in checks_missing. A LOWER-review rebase
// moves no branch ref and must enqueue nothing (asserted via the provider
// call count once the top push has drained).
func TestServerRebaseTopMirrorsBranchAdvance(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	r1tip := commitFile(t, bare, base, "a.txt", "a\n")
	r2tip := commitFile(t, bare, r1tip, "b.txt", "b\n")
	mustUpdateRef(t, bare, "refs/heads/feat", r2tip)
	r1 := openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, base, r1tip)
	r2 := openReviewWithPatchsetTree(t, bare, "R2", "feat", 2, r1tip, r2tip)
	_, e1 := storetest.SaveReview(context.Background(), bare, r1, "")
	must2(t, e1)
	_, e2 := storetest.SaveReview(context.Background(), bare, r2, "")
	must2(t, e2)
	newMain := commitFile(t, bare, base, "c.txt", "c\n")
	mustUpdateRef(t, bare, "refs/heads/main", newMain)

	target, provider := installTestMirror(t, srv, "tester", "demo")
	seedMirrorTarget(t, bare, target, "refs/heads/feat", r2tip)

	// Lower-review rebase: branch ref does not move, nothing may be enqueued.
	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/rebase", `{"onto":"main"}`)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("R1 rebase status %d, want 200", res.StatusCode)
	}

	// Top-review rebase: the branch advances and the advance must reach the
	// mirror.
	res = authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R2/rebase", `{"onto":"main"}`)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("R2 rebase status %d, want 200", res.StatusCode)
	}
	r2n, _, _ := storetest.LoadReview(context.Background(), bare, "R2")
	r2new := r2n.Patchsets[len(r2n.Patchsets)-1].TipSHA
	if got := mustRevParse(t, bare, "refs/heads/feat"); got != r2new {
		t.Fatalf("branch tip %s, want R2 new tip %s", got, r2new)
	}
	waitMirrorRef(t, target, "refs/heads/feat", r2new)
	// Exactly one push drained: the lower rebase enqueued nothing. (Pushes are
	// FIFO per repo, so a spurious earlier push would have bumped the count
	// before the top's push completed.)
	if got := provider.calls.Load(); got != 1 {
		t.Errorf("mirror pushes = %d; want 1 (lower-review rebase must not enqueue)", got)
	}
}

// A no-op rebase (slice already on the correct base) moves no refs and must
// not enqueue a mirror push.
func TestServerRebaseNoOpDoesNotMirror(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	r1tip := commitFile(t, bare, base, "a.txt", "a\n")
	mustUpdateRef(t, bare, "refs/heads/feat", r1tip)
	r1 := openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, base, r1tip)
	_, e1 := storetest.SaveReview(context.Background(), bare, r1, "")
	must2(t, e1)

	target, provider := installTestMirror(t, srv, "tester", "demo")
	seedMirrorTarget(t, bare, target, "refs/heads/feat", r1tip)

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/rebase", `{"onto":"main"}`)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("no-op rebase status %d, want 200", res.StatusCode)
	}

	// Drain the queue behind a barrier push, then assert the no-op enqueued
	// nothing: only the barrier itself may have pushed.
	mirrorBarrier(t, srv, "tester", "demo", "refs/heads/barrier", r1tip)
	if got := provider.calls.Load(); got != 1 {
		t.Errorf("mirror pushes = %d; want 1 (no-op rebase must not enqueue)", got)
	}
}
