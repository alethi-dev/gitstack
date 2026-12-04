package repocache

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/storage/objstore"
	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// allKeys lists every key in the bucket.
func allKeys(t *testing.T, objs objstore.Store) []string {
	t.Helper()
	var out []string
	if err := objs.List(context.Background(), "", func(o objstore.Object) error {
		out = append(out, o.Key)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// The configuration the deleting jobs must survive: a database that does
// not know the bucket's data (a fresh empty one, a wrong URL, one restored
// to before the uploads) pointed at a bucket full of it. The sweep, the
// tombstone cleanup and the purge delete nothing at all: first because
// the bucket is not bound to that database; and still nothing when an
// operator binds it by mistake, because nothing in that database is
// evidence that any file is garbage; and still nothing when the database
// even has rows for the same repos, but not their uploads or packs.
func TestADatabaseThatDoesNotKnowTheBucketDeletesNothing(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	wr := e.writer(t)
	wr.set("refs/heads/main", "refs/heads/topic")
	wr.del("refs/heads/topic")
	compact(t, wr.s, wr.repo, now) // replaced packs, old enough
	orphanWrite(t, e, wr.repo)     // an orphan with its upload record
	gone := e.writer(t)
	gone.set("refs/heads/main")
	e.markDeleted(t, gone.repo) // deleted long enough ago
	before := allKeys(t, e.objs)

	other, err := refstore.Open(ctx, pgtest.Fresh(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(other.Close)
	opts := Options{Root: t.TempDir(), Refs: other, Objects: e.objs, Holder: "stranger", HooksDir: t.TempDir()}
	repos := []string{wr.repo, gone.repo}
	runAll := func(stage string, m *Manager) {
		t.Helper()
		SweepOrphans(ctx, other, e.objs, SweepOptions{MinAge: time.Microsecond, MaxFiles: 1 << 20, MaxRepoShare: 1})
		for _, r := range repos {
			CleanTombstones(ctx, other, e.objs, r, TombstoneOptions{RefAge: time.Microsecond, PackAge: time.Microsecond})
			if m != nil {
				m.Purge(ctx, r, PurgeOptions{Age: time.Microsecond})
			}
		}
		if got := allKeys(t, e.objs); !slices.Equal(got, before) {
			t.Fatalf("%s: the bucket lost %d files", stage, len(before)-len(got))
		}
	}

	// Unlinked, the storage core does not even start: the bucket's marker
	// names another database.
	if _, err := New(ctx, opts); !errors.Is(err, ErrBucketInUse) {
		t.Fatalf("a storage core on the stranger's database: %v, want ErrBucketInUse", err)
	}
	runAll("unbound", nil)

	// A plain bind against the wrong database refuses: the bucket has a
	// marker this database never made.
	if _, err := Bind(ctx, other, e.objs, BindOptions{}); !errors.Is(err, ErrMarkerExists) {
		t.Fatalf("a plain bind of the wrong database: %v, want ErrMarkerExists", err)
	}
	runAll("refused bind", nil)
	// An operator adopts it anyway, typing the marker's id back.
	marker, err := readMarker(ctx, e.objs)
	if err != nil {
		t.Fatal(err)
	}
	if res, err := Bind(ctx, other, e.objs, BindOptions{Adopt: marker.ID}); err != nil || !res.Adopted {
		t.Fatalf("adopting by mistake: %+v %v", res, err)
	}
	if err := VerifyBinding(ctx, other, e.objs); err != nil {
		t.Fatal(err)
	}
	m, err := New(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	runAll("bound by mistake", m)

	// It even has rows for the same repos (deleted long ago, too), just
	// none of their uploads or packs, as a restore from before them would.
	for _, r := range repos {
		if err := other.CreateRepo(ctx, r, "main"); err != nil {
			t.Fatal(err)
		}
	}
	res, err := SweepOrphans(ctx, other, e.objs, SweepOptions{MinAge: time.Microsecond, MaxFiles: 1 << 20, MaxRepoShare: 1})
	if err != nil || len(res.Deleted) != 0 {
		t.Fatalf("sweep from a database with the repos but no records: %+v %v", res, err)
	}
	runAll("rows without records", m)
}
