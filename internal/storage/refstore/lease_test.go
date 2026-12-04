package refstore

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestLeaseLifecycle(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	repo := newRepo(t, s)
	a, err := s.AcquireLease(ctx, repo, "server-a", DefaultLeaseTTL)
	if err != nil || a.Epoch != 1 {
		t.Fatalf("acquire: %+v %v", a, err)
	}
	if _, err := s.AcquireLease(ctx, repo, "server-b", DefaultLeaseTTL); !errors.Is(err, ErrLeaseHeld) {
		t.Fatalf("second holder: %v", err)
	}
	if _, err := s.AcquireLease(ctx, repo, "server-a", DefaultLeaseTTL); !errors.Is(err, ErrLeaseHeld) {
		t.Fatalf("same holder again: %v", err)
	}
	if err := s.RenewLease(ctx, a, DefaultLeaseTTL); err != nil {
		t.Fatal(err)
	}
	if live, err := s.LeaseLive(ctx, a); err != nil || !live {
		t.Fatalf("live lease reported %v %v", live, err)
	}
	if err := s.ReleaseLease(ctx, a); err != nil {
		t.Fatal(err)
	}
	if err := s.RenewLease(ctx, a, DefaultLeaseTTL); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("renew after release: %v", err)
	}
	if err := s.ReleaseLease(ctx, a); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("second release: %v", err)
	}
	b, err := s.AcquireLease(ctx, repo, "server-b", 200*time.Millisecond)
	if err != nil || b.Epoch != 2 {
		t.Fatalf("acquire after release: %+v %v", b, err)
	}
	// An expired lease is free for anyone, and its holder cannot renew.
	time.Sleep(300 * time.Millisecond)
	c, err := s.AcquireLease(ctx, repo, "server-c", DefaultLeaseTTL)
	if err != nil || c.Epoch != 3 {
		t.Fatalf("acquire over an expired lease: %+v %v", c, err)
	}
	if err := s.RenewLease(ctx, b, DefaultLeaseTTL); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("renew of a taken lease: %v", err)
	}
	if live, err := s.LeaseLive(ctx, b); err != nil || live {
		t.Fatalf("taken lease reported live: %v %v", live, err)
	}
	if err := s.ReleaseLease(ctx, b); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("release of a taken lease: %v", err)
	}
	if _, err := s.AcquireLease(ctx, "no-such-repo", "server-a", DefaultLeaseTTL); !errors.Is(err, ErrRepoNotFound) {
		t.Fatalf("acquire of a missing repo: %v", err)
	}
}

// A server restarting under its persistent identity frees the leases its
// dead process left, at once and only those; the dead holding stays
// fenced out, before and after the next acquire.
func TestReleaseHolderLeases(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	holder := "server-" + newRepo(t, s) // unique per run
	mine, theirs := newRepo(t, s), newRepo(t, s)
	dead, err := s.AcquireLease(ctx, mine, holder, DefaultLeaseTTL)
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.AcquireLease(ctx, theirs, "someone-else", DefaultLeaseTTL)
	if err != nil {
		t.Fatal(err)
	}
	n, err := s.ReleaseHolderLeases(ctx, holder)
	if err != nil || n != 1 {
		t.Fatalf("released %d, %v; want 1", n, err)
	}
	if _, err := s.Commit(ctx, CommitRequest{Lease: dead, Updates: []Update{{Name: "refs/heads/x", New: oid()}}}); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("the dead holding committed after the release: %v", err)
	}
	again, err := s.AcquireLease(ctx, mine, holder, DefaultLeaseTTL)
	if err != nil || again.Epoch <= dead.Epoch {
		t.Fatalf("reacquire at once: %+v %v (dead epoch %d)", again, err, dead.Epoch)
	}
	if err := s.RenewLease(ctx, dead, DefaultLeaseTTL); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("the dead holding renewed: %v", err)
	}
	if _, err := s.Commit(ctx, CommitRequest{Lease: dead, Updates: []Update{{Name: "refs/heads/x", New: oid()}}}); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("the dead holding committed after the reacquire: %v", err)
	}
	if live, err := s.LeaseLive(ctx, other); err != nil || !live {
		t.Fatalf("another holder's lease was touched: %v %v", live, err)
	}
	if _, err := s.ReleaseHolderLeases(ctx, ""); err == nil {
		t.Fatal("an empty holder was accepted")
	}
}

// Every refusal of a lost lease says how the lease stands: released,
// taken over by whom, or expired, and by how much by the database's
// clock. The fence, a renewal, a release, the pending-push delete and the
// default branch's change each say it, so an operator can tell a takeover
// from a lease that ran out (a database whose clock jumped ahead expires
// every lease at once).
func TestLeaseLostSaysWhy(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	ops := map[string]func(Lease) error{
		"commit": func(l Lease) error {
			_, err := s.Commit(ctx, CommitRequest{Lease: l, Updates: []Update{{Name: "refs/heads/x", New: oid()}}})
			return err
		},
		"renew":          func(l Lease) error { return s.RenewLease(ctx, l, DefaultLeaseTTL) },
		"release":        func(l Lease) error { return s.ReleaseLease(ctx, l) },
		"delete pending": func(l Lease) error { return s.DeletePendingPushes(ctx, l, []string{"p"}) },
		"default branch": func(l Lease) error {
			_, err := s.SetDefaultBranch(ctx, l, "trunk")
			return err
		},
	}
	check := func(t *testing.T, l Lease, want string, skip ...string) {
		t.Helper()
		for op, refuse := range ops {
			if slices.Contains(skip, op) {
				continue
			}
			if err := refuse(l); !errors.Is(err, ErrLeaseLost) || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: %v, want %v saying %q", op, err, ErrLeaseLost, want)
			}
		}
	}

	t.Run("released", func(t *testing.T) {
		repo := newRepo(t, s)
		a, err := s.AcquireLease(ctx, repo, "server-a", DefaultLeaseTTL)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.ReleaseLease(ctx, a); err != nil {
			t.Fatal(err)
		}
		check(t, a, "released")
	})
	t.Run("taken over", func(t *testing.T) {
		repo := newRepo(t, s)
		a, err := s.AcquireLease(ctx, repo, "server-a", DefaultLeaseTTL)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.ReleaseLease(ctx, a); err != nil {
			t.Fatal(err)
		}
		if _, err := s.AcquireLease(ctx, repo, "server-b", DefaultLeaseTTL); err != nil {
			t.Fatal(err)
		}
		check(t, a, "held by server-b at epoch 2")
	})
	// The database's clock jumps five minutes ahead of the lease, as a
	// virtual machine's clock does when its host wakes from sleep: the
	// lease has expired, though no holder had time to notice.
	t.Run("expired", func(t *testing.T) {
		repo := newRepo(t, s)
		a, err := s.AcquireLease(ctx, repo, "server-a", DefaultLeaseTTL)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.pool.Exec(ctx,
			`UPDATE repo_state SET lease_expires = clock_timestamp() - interval '5 minutes' WHERE repo_id = $1`, repo); err != nil {
			t.Fatal(err)
		}
		// The release of an expired lease of its own frees it, so it
		// goes last, on its own.
		check(t, a, "expired 5m", "release")
		check(t, a, "ago by the database's clock", "release")
		if err := s.ReleaseLease(ctx, a); err != nil {
			t.Fatalf("release of an expired lease: %v", err)
		}
	})
}
