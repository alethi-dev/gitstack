package repolock

import (
	"context"
	"errors"
	"testing"
)

type fakeLocker struct{ repos []Repo }

func (f *fakeLocker) Acquire(_ context.Context, repo Repo) (Write, error) {
	f.repos = append(f.repos, repo)
	return nil, ErrRepoGone
}

func TestUseSwapsTheBackend(t *testing.T) {
	f := &fakeLocker{}
	restore := Use(f)
	if _, err := Acquire(context.Background(), Repo{ID: "01J", Bare: "/repo/e.git"}); err != ErrRepoGone {
		t.Fatalf("Acquire under the fake = %v", err)
	}
	restore()
	if len(f.repos) != 1 || f.repos[0].ID != "01J" {
		t.Fatalf("fake saw %v", f.repos)
	}
	if _, err := Acquire(context.Background(), Repo{ID: "01J", Bare: "/repo/e.git"}); !errors.Is(err, ErrNoBackend) {
		t.Fatalf("Acquire after the restore = %v, want ErrNoBackend", err)
	}
	if len(f.repos) != 1 {
		t.Fatal("restore left the fake in use")
	}
}

// With no backend installed every call fails, and says so: a write, a
// read, and the questions only a backend that keeps repos answers. A hook
// that brings a token is refused as for any write it cannot rejoin.
func TestNoBackendRefusesEverything(t *testing.T) {
	ctx := context.Background()
	repo := Repo{ID: "01J", Bare: "/repo/f.git"}
	if _, err := Acquire(ctx, repo); !errors.Is(err, ErrNoBackend) {
		t.Errorf("Acquire = %v", err)
	}
	if _, err := OpenRead(ctx, repo); !errors.Is(err, ErrNoBackend) {
		t.Errorf("OpenRead = %v", err)
	}
	if err := Exists(ctx, repo); !errors.Is(err, ErrNoBackend) {
		t.Errorf("Exists = %v", err)
	}
	if err := Create(ctx, repo, "main"); !errors.Is(err, ErrNoBackend) {
		t.Errorf("Create = %v", err)
	}
	if err := Remove(ctx, repo); !errors.Is(err, ErrNoBackend) {
		t.Errorf("Remove = %v", err)
	}
	if _, err := ForHook("token", repo.Bare); err != ErrNoWrite {
		t.Errorf("ForHook = %v, want ErrNoWrite", err)
	}
	if err := Prime(ctx, []Repo{repo}); err != nil {
		t.Errorf("Prime, only a saving, = %v", err)
	}
}

type fakeReader struct {
	fakeLocker
	opened []Repo
}

type fakeView string

func (v fakeView) Dir() string                       { return string(v) }
func (fakeView) Recover(context.Context, error) bool { return false }
func (fakeView) Close()                              {}

func (f *fakeReader) OpenRead(_ context.Context, repo Repo) (View, error) {
	f.opened = append(f.opened, repo)
	return fakeView("/cache/" + repo.ID + ".git"), nil
}

// A backend that is a Reader serves the reads.
func TestOpenReadAsksAReaderBackend(t *testing.T) {
	f := &fakeReader{}
	defer Use(f)()
	v, err := OpenRead(context.Background(), Repo{ID: "01J", Bare: "/repo/h.git"})
	if err != nil {
		t.Fatal(err)
	}
	if v.Dir() != "/cache/01J.git" || len(f.opened) != 1 {
		t.Fatalf("Dir = %q, opened %v", v.Dir(), f.opened)
	}
}
