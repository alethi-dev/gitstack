package landing

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
	"github.com/alethi-dev/gitstack/internal/storage/repocache"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"github.com/oklog/ulid/v2"
)

// The land under the cloud storage core (docs/design/2026-10-17-cloud-
// storage.md, "A land"): its git runs in the repo's cache under the
// write lease, and every ref update goes through the commit step, which
// refuses a compare-and-swap the truth does not hold. git reports any
// refusal only as "ref updates aborted by hook".

// coreLand is landFix stored in a storage core and written there: w holds
// the repo's lease on a cache synced to the fixture, with the land's
// objects stored.
type coreLand struct {
	*landFix
	core *repocachetest.Core
	id   string
	w    *repocache.Write
}

// newCoreLand stores the fixture once prep, when set, has changed it.
func newCoreLand(t *testing.T, prep func(*landFix)) *coreLand {
	t.Helper()
	// A repo of its own: the truth's rows outlive the test's bucket.
	f := newLandFixAt(t, ulid.Make().String())
	// The land's own commits are loose objects nothing reaches yet: give
	// them refs, so the copy into the truth stores them.
	f.r.git("", "update-ref", "refs/heads/land-new-main", f.newMain)
	f.r.git("", "update-ref", "refs/heads/land-restacked", f.restacked[0].NewTip)
	if prep != nil {
		prep(f)
	}
	core := repocachetest.New(t, repocachetest.Options{})
	id := strings.TrimSuffix(filepath.Base(f.r.bare), ".git")
	core.Store(t, id, f.r.bare)
	w, err := core.Manager.BeginWrite(context.Background(), id, repocache.WriteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.End(context.Background()) })
	// The land's records are on Postgres; its handle names the cache.
	f.h = storetest.MustOpen(t, w.Dir())
	return &coreLand{landFix: f, core: core, id: id, w: w}
}

// moveBehind moves ref in the truth to target under the write's own
// lease, behind the cache's back: the cache still holds the old value, as
// one that missed a write does.
func (c *coreLand) moveBehind(t *testing.T, ref, old, target string) {
	t.Helper()
	if _, err := c.core.Refs.Commit(context.Background(), refstore.CommitRequest{
		Lease: c.w.Lease(), Updates: []refstore.Update{{Name: ref, Old: old, New: target}},
	}); err != nil {
		t.Fatal(err)
	}
}

// A land whose base the truth holds elsewhere passes git's own check
// against the cache, and the commit step refuses it as a moved ref. That
// is a definite loss, as git's own is: nothing of the land committed, so
// it abandons as base_moved, its journal and restacked pin gone, instead
// of keeping the journal as an unknown outcome.
func TestCommitLandRefusedByTheCommitStepAbandons(t *testing.T) {
	var other string
	c := newCoreLand(t, func(f *landFix) {
		other = f.r.commit(f.base, "landed meanwhile", map[string]string{"c.txt": "c\n"})
		f.r.git("", "update-ref", "refs/heads/land-other", other)
	})
	ctx := context.Background()
	c.moveBehind(t, "refs/heads/main", c.base, other)

	err := CommitLand(c.w.Context(ctx), c.h, c.w.Dir(), c.plan, c.newMain, c.landed, c.restacked, nil)
	le, ok := AsLandErr(err)
	if !ok || le.Code != "base_moved" {
		t.Fatalf("CommitLand = %v, want base_moved", err)
	}
	if c.pending() {
		t.Error("the journal of a land the commit step refused was kept")
	}
	truth := c.core.Truth(t, c.id)
	if pin := truth["refs/gitstack/reviews/R2/patchsets/2"]; pin != "" {
		t.Errorf("the restacked pin %s was kept in the truth", pin)
	}
	if truth["refs/heads/main"] != other {
		t.Errorf("main = %s in the truth, want %s", truth["refs/heads/main"], other)
	}
	if rev := c.review("R1"); rev.Status != store.StatusOpen {
		t.Errorf("R1 is %s", rev.Status)
	}
	if err := c.w.End(ctx); err != nil {
		t.Fatalf("End = %v", err)
	}
	c.core.Whole(t, c.id)
}

// UpdateRefCAS under the commit step: a moved ref is a lost CAS; any
// other refusal is not, and neither is a later failure after an earlier
// command's refusal went unread.
func TestUpdateRefCASUnderTheCommitStep(t *testing.T) {
	c := newCoreLand(t, nil)
	ctx := c.w.Context(context.Background())
	main := "refs/heads/main"

	// The truth holds main at newMain, the cache at base.
	c.moveBehind(t, main, c.base, c.newMain)
	err := UpdateRefCAS(ctx, c.w.Dir(), main, c.restacked[0].NewTip, c.base)
	if !errors.Is(err, ErrRefNotAtOld) || !errors.Is(err, refstore.ErrRefMoved) {
		t.Fatalf("a ref the truth holds elsewhere: %v, want ErrRefNotAtOld", err)
	}
	if _, err := c.w.Resync(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Leave a moved-ref refusal unread (a raw update-ref refused the same
	// way), then fail a CAS before git runs the hook (a lock file in the
	// way): no refusal of its own, and the stale one is not taken for it.
	c.moveBehind(t, main, c.newMain, c.base)
	if out, err := gitcmd.Command(ctx, gitcmd.Options{GitDir: c.w.Dir()}, "update-ref", main, c.restacked[0].NewTip, c.newMain).CombinedOutput(); err == nil {
		t.Fatalf("update-ref against a stale cache succeeded:\n%s", out)
	}
	feat := c.r.git("", "rev-parse", "refs/heads/feat")
	lock := filepath.Join(c.w.Dir(), "refs", "heads", "feat.lock")
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	err = UpdateRefCAS(ctx, c.w.Dir(), "refs/heads/feat", c.newMain, feat)
	if err == nil || errors.Is(err, ErrRefNotAtOld) {
		t.Fatalf("a CAS behind a lock file after an unread refusal: %v, want an error that is not ErrRefNotAtOld", err)
	}
	os.Remove(lock)

	// A refusal for another reason (the lease lost) is not a lost CAS.
	if err := c.core.Refs.ReleaseLease(context.Background(), c.w.Lease()); err != nil {
		t.Fatal(err)
	}
	err = UpdateRefCAS(ctx, c.w.Dir(), "refs/heads/feat", c.newMain, feat)
	if err == nil || errors.Is(err, ErrRefNotAtOld) {
		t.Fatalf("a CAS refused for a lost lease: %v, want an error that is not ErrRefNotAtOld", err)
	}
}
