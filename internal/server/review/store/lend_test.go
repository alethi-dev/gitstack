package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// TestLend pins a lent handle's rules: an Open of the same repo under the
// lent context is a view of the handle (it reads and writes the same data,
// and closing it leaves the handle open); an Open of another repo, under an
// ended loan or after the handle closed opens a handle of its own; a view
// refuses once its loan ends or its owner closes; and inside a unit of work
// on the handle a view refuses with ErrInsideApply, as the handle does.
func TestLend(t *testing.T) {
	ctx := context.Background()
	repo := store.Repo{ID: "01HV0000000000000000000REP", Bare: newBare(t)}
	h, err := store.Open(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	lent, end := store.Lend(ctx, h)

	v, err := store.Open(lent, repo)
	if err != nil {
		t.Fatal(err)
	}
	if v == h || v.Owner() != h {
		t.Fatal("an Open under the lent context did not borrow the handle")
	}
	if n, err := store.AllocateReviewID(ctx, v); err != nil || n != 1 {
		t.Fatalf("allocate through the view = %d, %v", n, err)
	}
	if n, err := store.AllocateReviewID(ctx, h); err != nil || n != 2 {
		t.Fatalf("allocate through the handle after the view = %d, %v; want 2", n, err)
	}
	v.Close()
	if _, err := h.LandJournals(ctx); err != nil {
		t.Errorf("closing the view closed the handle: %v", err)
	}
	if _, err := v.LandJournals(ctx); !errors.Is(err, store.ErrHandleClosed) {
		t.Errorf("a closed view read: err = %v, want ErrHandleClosed", err)
	}

	// The same repo without its id borrows nothing, and is refused, as
	// any open without an id is.
	if o, err := store.Open(lent, store.Repo{Bare: repo.Bare}); err == nil {
		o.Close()
		t.Error("an open without the repo's id under the lent context was served")
	}
	// Another repo opens its own.
	for name, other := range map[string]store.Repo{
		"another repo": {ID: "01HV0000000000000000000OTH", Bare: newBare(t)},
		"another path": {ID: repo.ID, Bare: newBare(t)},
	} {
		o, err := store.Open(lent, other)
		if err != nil {
			t.Fatal(err)
		}
		if o.Owner() != nil {
			t.Errorf("%s: borrowed the lent handle", name)
		}
		o.Close()
	}

	// Inside a unit of work on the handle, a view refuses as the handle does.
	v2, err := store.Open(lent, repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Apply(ctx, h, func(w store.Writer) error {
		if _, err := v2.LandJournals(ctx); !errors.Is(err, store.ErrInsideApply) {
			t.Errorf("a view read inside the handle's Apply: err = %v, want ErrInsideApply", err)
		}
		if err := store.Apply(ctx, v2, func(store.Writer) error { return nil }); !errors.Is(err, store.ErrInsideApply) {
			t.Errorf("a view's Apply inside the handle's: err = %v, want ErrInsideApply", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// And the handle refuses inside the view's.
	if err := store.Apply(ctx, v2, func(store.Writer) error {
		if _, err := h.LandJournals(ctx); !errors.Is(err, store.ErrInsideApply) {
			t.Errorf("a handle read inside its view's Apply: err = %v, want ErrInsideApply", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Once the loan ends, its views refuse and the context borrows nothing.
	end()
	if _, err := v2.LandJournals(ctx); !errors.Is(err, store.ErrHandleClosed) {
		t.Errorf("a view after its loan ended: err = %v, want ErrHandleClosed", err)
	}
	if o, err := store.Open(lent, repo); err != nil || o.Owner() != nil {
		t.Errorf("an Open after the loan ended borrowed (%v)", err)
	}

	// A context still lending a closed handle (one derived with
	// WithoutCancel that outlived the operation) opens its own.
	h2, err := store.Open(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	lent2, end2 := store.Lend(ctx, h2)
	defer end2()
	v3, err := store.Open(context.WithoutCancel(lent2), repo)
	if err != nil {
		t.Fatal(err)
	}
	h2.Close()
	if _, err := v3.LandJournals(ctx); !errors.Is(err, store.ErrHandleClosed) {
		t.Errorf("a view after its owner closed: err = %v, want ErrHandleClosed", err)
	}
	o, err := store.Open(context.WithoutCancel(lent2), repo)
	if err != nil {
		t.Fatal(err)
	}
	defer o.Close()
	if o.Owner() != nil {
		t.Error("an Open lent a closed handle")
	}
	if _, err := o.LandJournals(ctx); err != nil {
		t.Errorf("the fresh handle: %v", err)
	}
}
