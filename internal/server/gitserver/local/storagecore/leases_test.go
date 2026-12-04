package storagecore_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// epoch is repo's lease epoch, which every acquire of its lease raises.
func (h *harness) epoch(repo gitserver.RepoID) int64 {
	h.t.Helper()
	row, err := h.refs.RepoRow(context.Background(), repo.ID)
	if err != nil {
		h.t.Fatal(err)
	}
	return row.LeaseEpoch
}

// A push's advertise takes no lease when there is nothing to repair: it
// looks for dangling patchset pins in a read view.
// A dangling patchset makes it take the lease once, repair it in that
// write and advertise from it; the next advertise takes none again.
func TestPushAdvertiseTakesTheLeaseOnlyToRepair(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	repo := newRepo("advertised")
	h.create(repo)
	url := h.serve(repo)
	work := newClient(t)
	mustClient(t, work, "push", "--quiet", url, "main")
	mustClient(t, work, "push", "--quiet", url, "HEAD:refs/heads/stacked")
	carved, err := h.stacks.CarveReview(ctx, gitserver.CarveRequest{
		Repo: repo, Branch: "stacked", Title: "stacked", DefaultBranch: "main", AuthorULID: pusherULID})
	if err != nil {
		t.Fatalf("CarveReview: %v", err)
	}
	id := carved.Review.ReviewID
	advertise := func(want int64) {
		t.Helper()
		before := h.epoch(repo)
		var adv bytes.Buffer
		req := gitserver.TransportRequest{Repo: repo, Service: "git-receive-pack", ActorULID: pusherULID}
		if err := h.tr.AdvertiseRefs(ctx, req, &adv); err != nil {
			t.Fatalf("AdvertiseRefs: %v", err)
		}
		if !bytes.Contains(adv.Bytes(), []byte("report-status")) {
			t.Fatalf("advertisement:\n%s", adv.String())
		}
		if got := h.epoch(repo) - before; got != want {
			t.Fatalf("the advertise took the lease %d times, want %d", got, want)
		}
	}
	advertise(0)

	const missing = "feedfacefeedfacefeedfacefeedfacefeedface"
	if err := storetest.Mutate(ctx, h.cacheDir(repo), id, func(r *store.Review) error {
		r.Patchsets = append(r.Patchsets, store.Patchset{Num: len(r.Patchsets) + 1, Kind: store.PatchsetKindForcePush,
			TipSHA: missing, CommitSHAs: []string{missing}, CreatedAt: "2026-11-12T00:00:00Z", PushedByULID: pusherULID})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	advertise(1)
	rev, _, err := storetest.LoadReview(ctx, h.cacheDir(repo), id)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range rev.Patchsets {
		if p.TipSHA == missing {
			t.Fatalf("the dangling patchset %d is still there", p.Num)
		}
	}
	advertise(0)
}

// pktLine is s as one pkt-line.
func pktLine(s string) string { return fmt.Sprintf("%04x%s", len(s)+4, s) }

// A push whose old value the truth has moved past since the client's
// advertise is refused by pre-receive, with a message naming the ref,
// before git's ref transaction: the branch keeps the truth's value.
func TestPreReceiveRefusesAPushTheTruthMovedPast(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	repo := newRepo("stale")
	h.create(repo)
	url := h.serve(repo)
	work := newClient(t)
	first := mustClient(t, work, "rev-parse", "HEAD")
	mustClient(t, work, "push", "--quiet", url, "main")
	mustClient(t, work, "push", "--quiet", url, "HEAD:refs/heads/feature")
	second := commitFile(t, work, "b.txt", "b\n")
	mustClient(t, work, "push", "--quiet", url, "HEAD:refs/heads/feature")

	// The client advertised feature at first, and asks to delete it from
	// there: the truth has it at second.
	zero := strings.Repeat("0", 40)
	body := pktLine(first+" "+zero+" refs/heads/feature\x00report-status side-band-64k\n") + "0000"
	var out bytes.Buffer
	req := gitserver.ReceivePackRequest{TransportRequest: gitserver.TransportRequest{Repo: repo, Service: "git-receive-pack", ActorULID: pusherULID}}
	if _, err := h.tr.ReceivePack(ctx, req, strings.NewReader(body), &out); err != nil {
		t.Logf("ReceivePack: %v", err)
	}
	got := out.String()
	if !strings.Contains(got, "refs/heads/feature moved since you fetched: it is at "+second) {
		t.Fatalf("the stale push's answer:\n%q\nwant pre-receive's message naming feature", got)
	}
	if truth := h.truth(repo)["refs/heads/feature"]; truth != second {
		t.Fatalf("feature in the truth = %q, want %s kept", truth, second)
	}
	h.whole(repo)
}

// A push whose repo's write another operation holds waits a bounded time
// for it, then fails with ErrRepoBusy having written nothing, so the app
// can answer 503 instead of hanging the client. The advertise takes no
// lease when there is nothing to repair, so it answers at once. Once the
// write is free the push goes through.
func TestPushWaitsABoundedTimeForTheLease(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	repo := newRepo("busy")
	h.create(repo)
	defer local.SetPushLeaseWait(300 * time.Millisecond)()
	held, err := repolock.Acquire(ctx, repolock.Repo{ID: repo.ID})
	if err != nil {
		t.Fatal(err)
	}
	req := gitserver.TransportRequest{Repo: repo, Service: "git-receive-pack", ActorULID: pusherULID}
	var adv bytes.Buffer
	start := time.Now()
	if err := h.tr.AdvertiseRefs(ctx, req, &adv); err != nil || !bytes.Contains(adv.Bytes(), []byte("report-status")) {
		t.Fatalf("advertise behind a held write = %v, wrote:\n%s", err, adv.String())
	}
	var out bytes.Buffer
	_, err = h.tr.ReceivePack(ctx, gitserver.ReceivePackRequest{TransportRequest: req}, strings.NewReader("0000"), &out)
	if !errors.Is(err, gitserver.ErrRepoBusy) || out.Len() != 0 {
		t.Fatalf("receive-pack behind a held write = %v, wrote %d bytes; want ErrRepoBusy and nothing written", err, out.Len())
	}
	if waited := time.Since(start); waited > 10*time.Second {
		t.Fatalf("the advertise and the wait took %s, past the bound", waited)
	}
	if err := held.End(ctx); err != nil {
		t.Fatal(err)
	}
	url := h.serve(repo)
	work := newClient(t)
	mustClient(t, work, "push", "--quiet", url, "main")
}

// A push whose ref transaction the commit step refuses tells its client
// why on the sideband: here the push's lease is taken from it after
// pre-receive's checks, so the commit step's fencing refuses the update,
// and the client sees the reason beside git's "failed to update ref".
func TestCommitStepRefusalReachesThePushingClient(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	repo := newRepo("refused")
	h.create(repo)
	url := h.serve(repo)
	work := newClient(t)
	mustClient(t, work, "push", "--quiet", url, "main")
	commitFile(t, work, "c.txt", "c\n")
	var once sync.Once
	h.app.mu.Lock()
	h.app.onAuthorizePush = func() {
		once.Do(func() {
			if _, err := h.refs.ReleaseHolderLeases(ctx, h.holder); err != nil {
				t.Errorf("free the push's lease: %v", err)
			}
		})
	}
	h.app.mu.Unlock()
	before := h.truth(repo)["refs/heads/topic"]
	out, err := client(work, "push", url, "HEAD:refs/heads/topic")
	if err == nil {
		t.Fatalf("a push whose lease was lost succeeded:\n%s", out)
	}
	t.Logf("the client was told:\n%s", out)
	if !strings.Contains(out, "remote: error: the server's storage refused the ref update: write lease lost") {
		t.Fatalf("the client was told:\n%s\nwant the commit step's reason", out)
	}
	if got := h.truth(repo)["refs/heads/topic"]; got != before {
		t.Fatalf("topic in the truth moved to %s", got)
	}
	h.whole(repo)
}
