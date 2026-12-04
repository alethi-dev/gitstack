package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// openErr opens a handle on repo and returns Open's error.
func openErr(repo store.Repo) error {
	h, err := store.Open(context.Background(), repo)
	if err == nil {
		h.Close()
	}
	return err
}

// A Chooser that names no backend refuses the repo: there is no git to
// fall back to.
func TestOpenWithNoBackendRefuses(t *testing.T) {
	repo := storetest.Repo(t, newBare(t))
	release := store.UseChooser(func(context.Context, store.Repo) (store.Backend, error) { return nil, nil })
	defer release()
	if err := openErr(repo); !errors.Is(err, store.ErrUnavailable) {
		t.Errorf("Open with no backend: err = %v, want ErrUnavailable", err)
	}
}

// Open asks the installed Chooser, with the repo's ID and bare path, and
// serves what it returns; a refusal refuses the Open; once released, the
// Chooser it replaced serves again.
func TestOpenAsksTheChooser(t *testing.T) {
	repo := storetest.Repo(t, newBare(t))
	inner := reviewdbtest.Chooser(t)
	var asked []store.Repo
	release := store.UseChooser(func(ctx context.Context, r store.Repo) (store.Backend, error) {
		asked = append(asked, r)
		if len(asked) == 1 {
			return inner(ctx, r)
		}
		return nil, store.ErrUnavailable
	})
	defer release()
	h, err := store.Open(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := store.AllocateReviewID(context.Background(), h); err != nil || n != 1 {
		t.Errorf("allocate through the chosen backend = %d, %v; want 1", n, err)
	}
	h.Close()
	if err := openErr(repo); !errors.Is(err, store.ErrUnavailable) {
		t.Errorf("a chooser that refuses: Open err = %v, want ErrUnavailable", err)
	}
	if len(asked) != 2 || asked[0] != repo {
		t.Errorf("chooser asked %+v, want the repo twice", asked)
	}
	release()
	if err := openErr(repo); err != nil {
		t.Errorf("after release: %v", err)
	}
	if len(asked) != 2 {
		t.Error("a released chooser was still asked")
	}
}

// Releasing a Chooser that a later one replaced leaves the later one in
// place.
func TestReleaseLeavesALaterChooser(t *testing.T) {
	repo := storetest.Repo(t, newBare(t))
	first := store.UseChooser(func(context.Context, store.Repo) (store.Backend, error) { return nil, errors.New("first") })
	second := store.UseChooser(func(context.Context, store.Repo) (store.Backend, error) { return nil, errors.New("second") })
	defer second()
	first() // no longer installed: must not uninstall the second
	if err := openErr(repo); err == nil || err.Error() != "second" {
		t.Errorf("Open err = %v, want the second chooser's", err)
	}
}

// A release puts back the Chooser it replaced, skipping one released out of
// order, so a test that swaps the package's Chooser for a while leaves it
// as it found it.
func TestReleaseRestoresTheReplacedChooser(t *testing.T) {
	repo := storetest.Repo(t, newBare(t))
	outer := store.UseChooser(func(context.Context, store.Repo) (store.Backend, error) { return nil, errors.New("outer") })
	first := store.UseChooser(func(context.Context, store.Repo) (store.Backend, error) { return nil, errors.New("first") })
	second := store.UseChooser(func(context.Context, store.Repo) (store.Backend, error) { return nil, errors.New("second") })
	first()
	second()
	if err := openErr(repo); err == nil || err.Error() != "outer" {
		t.Errorf("Open err = %v, want the outer chooser's once both inner ones are released", err)
	}
	outer()
	if err := openErr(repo); err != nil {
		t.Errorf("Open err = %v, want the package's chooser once every chooser this test installed is released", err)
	}
}
