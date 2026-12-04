package refstore

import (
	"context"
	"slices"
	"testing"
	"time"
)

// Only tombstones older than the age go, the horizon rises to the newest
// of them, and live refs (a deleted ref created again among them) stay.
func TestDropTombstonesOlderThan(t *testing.T) {
	t.Parallel()
	s := store(t)
	ctx := context.Background()
	repo := newRepo(t, s)
	l := lease(t, s, repo)
	a, b := oid(), oid()
	commit(t, s, l, Update{Name: "refs/heads/a", New: a}, Update{Name: "refs/heads/b", New: a}, Update{Name: "refs/heads/c", New: a}) // v1
	commit(t, s, l, Update{Name: "refs/heads/a", Old: a})                                                                             // v2
	commit(t, s, l, Update{Name: "refs/heads/c", Old: a})                                                                             // v3
	commit(t, s, l, Update{Name: "refs/heads/c", New: b})                                                                             // v4, c again
	time.Sleep(600 * time.Millisecond)
	commit(t, s, l, Update{Name: "refs/heads/b", Old: a}) // v5, young
	if n, h, err := s.DropTombstonesOlderThan(ctx, repo, time.Hour); err != nil || n != 0 || h != 0 {
		t.Fatalf("nothing old enough: %d %d %v", n, h, err)
	}
	n, h, err := s.DropTombstonesOlderThan(ctx, repo, 400*time.Millisecond)
	if err != nil || n != 1 || h != 2 {
		t.Fatalf("drop: %d dropped, horizon %d, %v; want 1 and 2", n, h, err)
	}
	if got, want := rows(t, s, repo), []string{"refs/heads/b=-@5", "refs/heads/c=" + short(b) + "@4"}; !slices.Equal(got, want) {
		t.Fatalf("rows %v, want %v", got, want)
	}
	if st, _ := s.State(ctx, repo); st.TombstoneHorizon != 2 {
		t.Fatalf("horizon %d", st.TombstoneHorizon)
	}
}

// Each pack tombstone names the live pack at the end of its chain.
func TestReplacedPacksOlderThan(t *testing.T) {
	t.Parallel()
	s := store(t)
	ctx := context.Background()
	repo := newRepo(t, s)
	l := lease(t, s, repo)
	p := commitPacks(t, s, l, 4)
	if _, err := s.ReplacePacks(ctx, l, p[:2], Pack{File: "c12", Bytes: 1, Objects: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReplacePacks(ctx, l, []string{"c12", p[2]}, Pack{File: "c123", Bytes: 1, Objects: 1}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ReplacedPacksOlderThan(ctx, repo, time.Hour); err != nil || len(got) != 0 {
		t.Fatalf("nothing replaced an hour ago: %v %v", got, err)
	}
	time.Sleep(50 * time.Millisecond)
	got, err := s.ReplacedPacksOlderThan(ctx, repo, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	// Oldest swap first. Rows of one swap may differ in replaced_at by
	// microseconds, so each swap's group is compared as a set.
	swaps := func(got []ReplacedPack, groups ...[]string) bool {
		for _, g := range groups {
			if len(got) < len(g) {
				return false
			}
			var names []string
			for _, r := range got[:len(g)] {
				if r.Live != "c123" || r.Covered {
					return false
				}
				names = append(names, r.File)
			}
			slices.Sort(names)
			if !slices.Equal(names, slices.Sorted(slices.Values(g))) {
				return false
			}
			got = got[len(g):]
		}
		return len(got) == 0
	}
	if !swaps(got, []string{p[0], p[1]}, []string{"c12", p[2]}) {
		t.Fatalf("tombstones %v", got)
	}
	// Dropping a tombstone's row never touches a live one.
	for _, f := range []string{p[0], "c123", p[3]} {
		if err := s.DropReplacedPack(ctx, repo, f); err != nil {
			t.Fatal(err)
		}
	}
	if got := liveFiles(t, s, repo); !slices.Equal(got, []string{"c123@3", p[3] + "@4"}) {
		t.Fatalf("live packs %v", got)
	}
	got, _ = s.ReplacedPacksOlderThan(ctx, repo, time.Millisecond)
	if !swaps(got, []string{p[1]}, []string{"c12", p[2]}) {
		t.Fatalf("after dropping %s: %v", p[0], got)
	}
}
