package refstore

import (
	"context"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
	"github.com/oklog/ulid/v2"
)

// ReplayHealth counts the pending pushes older than asked, of live repos
// only, with the repos they belong to and the oldest one's wait. Its own
// database, since the counts are database-wide.
func TestReplayHealth(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, pgtest.Fresh(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	read := func() ReplayHealth {
		t.Helper()
		h, err := s.ReplayHealth(ctx, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	if h := read(); h != (ReplayHealth{}) {
		t.Fatalf("fresh: %+v", h)
	}
	pending := func(repo string, age time.Duration) {
		t.Helper()
		if _, err := s.pool.Exec(ctx,
			`INSERT INTO repo_push_pending (repo_id, push, refs, created) VALUES ($1, $2, '[]', now() - make_interval(secs => $3))`,
			repo, ulid.Make().String(), age.Seconds()); err != nil {
			t.Fatal(err)
		}
	}
	a, b, gone := newRepo(t, s), newRepo(t, s), newRepo(t, s)
	pending(a, 10*time.Second) // its writer may still be running post-receive
	if h := read(); h != (ReplayHealth{}) {
		t.Fatalf("a young push counted: %+v", h)
	}
	pending(a, 20*time.Minute)
	pending(a, 2*time.Minute)
	pending(b, 5*time.Minute)
	pending(gone, time.Hour)
	if err := s.MarkDeleted(ctx, gone); err != nil {
		t.Fatal(err)
	}
	h := read()
	if h.Waiting != 3 || h.Repos != 2 {
		t.Fatalf("three old pushes of two live repos: %+v", h)
	}
	if h.Oldest < 20*time.Minute || h.Oldest > 21*time.Minute {
		t.Fatalf("the oldest waited 20 minutes: %s", h.Oldest)
	}
	counts, err := s.PendingPushCounts(ctx, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(counts) != 2 || counts[a].Pushes != 2 || counts[b].Pushes != 1 {
		t.Fatalf("per repo, live ones only: %+v", counts)
	}
	// Oldest is the database's clock and time.Since the host's; a database
	// in a VM (Colima) can run a few tens of milliseconds ahead, so allow
	// a second of skew below 20 minutes.
	if age := time.Since(counts[a].Oldest); age < 20*time.Minute-time.Second || age > 21*time.Minute {
		t.Fatalf("a's oldest push is 20 minutes old: %s", age)
	}
}
