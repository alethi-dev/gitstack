package refstore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

// commitPacks writes n commits with one pack each, p1..pn, and returns the
// pack names.
func commitPacks(t *testing.T, s *Store, l Lease, n int) []string {
	t.Helper()
	var files []string
	for i := range n {
		f := fmt.Sprintf("p%d-%s", i+1, oid()[:8])
		if _, err := s.Commit(context.Background(), CommitRequest{Lease: l,
			Updates: []Update{{Name: "refs/heads/" + f, New: oid()}},
			Packs:   []Pack{{File: f, Bytes: 1, Objects: 1}}}); err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	return files
}

func liveFiles(t *testing.T, s *Store, repo string) []string {
	t.Helper()
	sn, err := s.Snapshot(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	defer sn.Close(context.Background())
	packs, err := sn.LivePacks(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, p := range packs {
		out = append(out, fmt.Sprintf("%s@%d", p.File, p.Seq))
	}
	return out
}

// The swap: the new pack takes the highest seq of the packs it replaces,
// they become tombstones naming it, and the version does not move.
func TestReplacePacks(t *testing.T) {
	t.Parallel()
	s := store(t)
	ctx := context.Background()
	repo := newRepo(t, s)
	l := lease(t, s, repo)
	files := commitPacks(t, s, l, 3) // seq 1..3
	seq, err := s.ReplacePacks(ctx, l, files[:2], Pack{File: "c", Bytes: 2, Objects: 2})
	if err != nil || seq != 2 {
		t.Fatalf("replace: seq %d, %v", seq, err)
	}
	if got, want := liveFiles(t, s, repo), []string{"c@2", files[2] + "@3"}; !slices.Equal(got, want) {
		t.Fatalf("live packs %v, want %v", got, want)
	}
	if v := version(t, s, repo); v != 3 {
		t.Fatalf("version %d after a swap, want 3", v)
	}
	var replaced int
	if err := s.pool.QueryRow(ctx,
		`SELECT count(*) FROM repo_packs WHERE repo_id = $1 AND replaced_by = 'c' AND replaced_at IS NOT NULL`, repo).
		Scan(&replaced); err != nil || replaced != 2 {
		t.Fatalf("tombstones: %d %v", replaced, err)
	}
}

// A pack already replaced, or never a row, cannot be replaced again: two
// compactions never both win.
func TestReplacePacksRefusesChangedPacks(t *testing.T) {
	t.Parallel()
	s := store(t)
	ctx := context.Background()
	repo := newRepo(t, s)
	l := lease(t, s, repo)
	files := commitPacks(t, s, l, 3)
	if _, err := s.ReplacePacks(ctx, l, files[:2], Pack{File: "c1", Bytes: 1, Objects: 1}); err != nil {
		t.Fatal(err)
	}
	for _, old := range [][]string{files[1:], {"nope"}} {
		if _, err := s.ReplacePacks(ctx, l, old, Pack{File: "c2", Bytes: 1, Objects: 1}); !errors.Is(err, ErrPacksChanged) {
			t.Fatalf("replace %v: %v, want ErrPacksChanged", old, err)
		}
	}
	if _, err := s.ReplacePacks(ctx, l, []string{"c1"}, Pack{File: "c1", Bytes: 1, Objects: 1}); err == nil {
		t.Fatal("a pack replaced itself")
	}
	if got, want := liveFiles(t, s, repo), []string{"c1@2", files[2] + "@3"}; !slices.Equal(got, want) {
		t.Fatalf("live packs %v, want %v", got, want)
	}
}

// The swap is fenced like Commit.
func TestReplacePacksIsFenced(t *testing.T) {
	t.Parallel()
	s := store(t)
	ctx := context.Background()
	repo := newRepo(t, s)
	l := lease(t, s, repo)
	files := commitPacks(t, s, l, 2)
	if err := s.ReleaseLease(ctx, l); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReplacePacks(ctx, l, files, Pack{File: "c", Bytes: 1, Objects: 1}); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("replace with a released lease: %v", err)
	}
	l2 := lease(t, s, repo)
	if err := s.MarkDeleted(ctx, repo); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReplacePacks(ctx, l2, files, Pack{File: "c", Bytes: 1, Objects: 1}); !errors.Is(err, ErrRepoDeleted) {
		t.Fatalf("replace on a deleted repo: %v", err)
	}
}

func TestLivePacksAged(t *testing.T) {
	t.Parallel()
	s := store(t)
	ctx := context.Background()
	repo := newRepo(t, s)
	l := lease(t, s, repo)
	old := commitPacks(t, s, l, 2)
	time.Sleep(700 * time.Millisecond)
	young := commitPacks(t, s, l, 1)
	aged := func() map[string]bool {
		got, err := s.LivePacksAged(ctx, repo, 500*time.Millisecond)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		for _, p := range got {
			out[p.File] = p.Old
		}
		return out
	}
	if got := aged(); len(got) != 3 || !got[old[0]] || !got[old[1]] || got[young[0]] {
		t.Fatalf("aged packs %v", got)
	}
	if _, err := s.ReplacePacks(ctx, l, old, Pack{File: "c", Bytes: 1, Objects: 1}); err != nil {
		t.Fatal(err)
	}
	// Replaced packs are not live; the new one was added just now.
	if got := aged(); len(got) != 2 || got["c"] || got[young[0]] {
		t.Fatalf("after the swap: %v", got)
	}
}
