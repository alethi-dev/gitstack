package refstore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
)

// AddPacks records uploaded packs with no ref change: their upload
// records go, the version moves (the packs' seq), a cache behind sees
// them, and they count as ahead of the refs until a ref commit passes
// them. A swept file is refused and a lost lease writes nothing.
func TestAddPacks(t *testing.T) {
	t.Parallel()
	s := store(t)
	ctx := context.Background()
	repo := newRepo(t, s)
	l := lease(t, s, repo)
	committed := commitPacks(t, s, l, 1)
	before := version(t, s, repo)
	if ahead, err := s.PacksAheadOfRefs(ctx, repo); err != nil || len(ahead) != 0 {
		t.Fatalf("ahead before any AddPacks: %v %v", ahead, err)
	}

	var files []string
	for i := range 2 {
		f := fmt.Sprintf("a%d-%s", i, oid()[:8])
		if err := s.BeginUpload(ctx, repo, f); err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	v, err := s.AddPacks(ctx, l, []Pack{{File: files[0], Bytes: 3, Objects: 2}, {File: files[1], Bytes: 4, Objects: 1}})
	if err != nil || v != before+1 || version(t, s, repo) != v {
		t.Fatalf("add packs: version %d, %v; want %d", v, err, before+1)
	}
	if got := liveFiles(t, s, repo); !slices.Equal(got, []string{committed[0] + "@1", fmt.Sprintf("%s@%d", files[0], v), fmt.Sprintf("%s@%d", files[1], v)}) {
		t.Fatalf("live packs %v", got)
	}
	if left, err := s.Uploads(ctx, repo); err != nil || len(left) != 0 {
		t.Fatalf("upload records after AddPacks: %v %v", left, err)
	}
	ahead, err := s.PacksAheadOfRefs(ctx, repo)
	if err != nil || len(ahead) != 2 {
		t.Fatalf("ahead: %v %v", ahead, err)
	}
	sn, err := s.Snapshot(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	since, err := sn.PacksSince(ctx, before)
	sn.Close(ctx)
	if err != nil || len(since) != 2 {
		t.Fatalf("a cache at version %d finds %v %v, want the two packs", before, since, err)
	}

	// The refs that reach them commit: no longer ahead.
	commit(t, s, l, Update{Name: "refs/heads/main", New: oid()})
	if ahead, err := s.PacksAheadOfRefs(ctx, repo); err != nil || len(ahead) != 0 {
		t.Fatalf("ahead after the ref commit: %v %v", ahead, err)
	}

	// A swept file is refused, with nothing written.
	swept := "s-" + oid()[:8]
	if err := s.BeginUpload(ctx, repo, swept); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimOrphans(ctx, repo, []string{swept}); err != nil {
		t.Fatal(err)
	}
	v = version(t, s, repo)
	if _, err := s.AddPacks(ctx, l, []Pack{{File: swept, Bytes: 1, Objects: 1}}); !errors.Is(err, ErrPackSwept) || version(t, s, repo) != v {
		t.Fatalf("add a swept pack: %v (version %d, was %d)", err, version(t, s, repo), v)
	}

	// A lost lease writes nothing.
	if err := s.ReleaseLease(ctx, l); err != nil {
		t.Fatal(err)
	}
	lost := "l-" + oid()[:8]
	if _, err := s.AddPacks(ctx, l, []Pack{{File: lost, Bytes: 1, Objects: 1}}); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("add with a released lease: %v", err)
	}
	if got := liveFiles(t, s, repo); slices.ContainsFunc(got, func(f string) bool { return f[:2] == "l-" || f[:2] == "s-" }) {
		t.Fatalf("live packs after the refusals: %v", got)
	}
}
