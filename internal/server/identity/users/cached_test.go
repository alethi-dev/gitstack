package users

import (
	"context"
	"errors"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/entitycache"
	"github.com/alethi-dev/gitstack/internal/server/reqmemo"
	"github.com/alethi-dev/gitstack/internal/tally"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// countingUsers answers alice by ULID and counts its reads: a store that
// cannot tell a miss from a failed read.
type countingUsers struct {
	Store
	reads int
}

func (f *countingUsers) ByULID(_ context.Context, ulid string) (*User, bool) {
	f.reads++
	if ulid != "alice" {
		return nil, false
	}
	return &User{ULID: "alice", Handle: "alice"}, true
}

func (f *countingUsers) ByHandle(ctx context.Context, h string) (*User, bool) {
	return f.ByULID(ctx, h)
}

// Over a store that cannot tell a miss from a failed read, the cache keeps
// a found user, under both of its keys, and no miss.
func TestCachedKeepsOnlyFoundUsersOverAPlainStore(t *testing.T) {
	inner := &countingUsers{}
	s := Cached(inner, entitycache.New(entitycache.Options{}))
	for range 2 {
		s.ByULID(reqmemo.With(context.Background()), "alice")
		s.ByHandle(reqmemo.With(context.Background()), "ALICE")
		s.ByULID(reqmemo.With(context.Background()), "nobody")
	}
	if inner.reads != 3 {
		t.Fatalf("reads = %d; want 3 (alice once, the miss each time)", inner.reads)
	}
	if Cached(inner, nil) != Store(inner) {
		t.Fatal("Cached with no cache wrapped the store")
	}
}

// ByULIDs serves the users the cache keeps and reads the rest in one
// read, keeping misses as misses; a failed read keeps nothing.
func TestCachedByULIDs(t *testing.T) {
	inner := &batchUsers{}
	s := Cached(inner, entitycache.New(entitycache.Options{}))
	ctx := func() context.Context { return reqmemo.With(context.Background()) }
	s.ByULID(ctx(), "alice")
	got, err := s.ByULIDs(ctx(), []string{"alice", "bob", "nobody", "bob", ""})
	if err != nil || len(got) != 2 || got["alice"] == nil || got["bob"] == nil {
		t.Fatalf("ByULIDs = %v, %v; want alice and bob", got, err)
	}
	if len(inner.batches) != 1 || len(inner.batches[0]) != 2 {
		t.Fatalf("batches = %v; want one read of bob and nobody", inner.batches)
	}
	if _, err := s.ByULIDs(ctx(), []string{"alice", "bob", "nobody"}); err != nil || len(inner.batches) != 1 {
		t.Fatalf("batches = %v, %v; want every ULID, the miss included, kept", inner.batches, err)
	}
	if u, ok := s.ByHandle(ctx(), "bob"); !ok || u.ULID != "bob" || inner.reads != 1 {
		t.Fatalf("ByHandle(bob) = %v, %v after %d reads; want bob kept under his handle too", u, ok, inner.reads)
	}
	inner.fail = true
	if _, err := s.ByULIDs(ctx(), []string{"carol"}); err == nil {
		t.Fatal("a failed read was not the caller's error")
	}
	inner.fail = false
	if got, _ := s.ByULIDs(ctx(), []string{"carol"}); len(got) != 1 || len(inner.batches) != 3 {
		t.Fatalf("got %v after %d batches; want carol read again after the failure", got, len(inner.batches))
	}
}

// batchUsers knows alice, bob and carol, by ULID and handle alike.
type batchUsers struct {
	Store
	reads   int
	batches [][]string
	fail    bool
}

func (f *batchUsers) user(id string) (*User, bool) {
	if id == "alice" || id == "bob" || id == "carol" {
		return &User{ULID: id, Handle: id}, true
	}
	return nil, false
}

func (f *batchUsers) ByULID(_ context.Context, id string) (*User, bool) {
	f.reads++
	return f.user(id)
}

func (f *batchUsers) ByHandle(ctx context.Context, h string) (*User, bool) { return f.ByULID(ctx, h) }

func (f *batchUsers) ByULIDs(_ context.Context, ids []string) (map[string]*User, error) {
	f.batches = append(f.batches, ids)
	if f.fail {
		return nil, errors.New("database is locked")
	}
	out := map[string]*User{}
	for _, id := range ids {
		if u, ok := f.user(id); ok {
			out[id] = u
		}
	}
	return out, nil
}

// Misses go under the cache's misses' cap: asking for many handles nobody
// has keeps the last few of them and never pushes out a user found.
func TestCachedMissesDoNotEvictUsers(t *testing.T) {
	inner := NewPostgresStore(dbtest.Open(t))
	uid, _ := ulid.New()
	if err := inner.Add(context.Background(), User{ULID: uid, Handle: "alice", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	s := Cached(inner, entitycache.New(entitycache.Options{MaxEntries: 1, MaxMisses: 1}))
	queries := func(f func(ctx context.Context)) int64 {
		ctx, totals := tally.With(reqmemo.With(context.Background()))
		f(ctx)
		return totals.Count(tally.Postgres)
	}
	queries(func(ctx context.Context) { s.ByULID(ctx, uid) })
	for _, h := range []string{"x1", "x2", "x3"} {
		queries(func(ctx context.Context) { s.ByHandle(ctx, h) })
	}
	if n := queries(func(ctx context.Context) { s.ByHandle(ctx, "x3") }); n != 0 {
		t.Fatalf("the last miss read %d queries; want it kept", n)
	}
	if n := queries(func(ctx context.Context) { s.ByULID(ctx, uid) }); n != 0 {
		t.Fatalf("alice read %d queries after the misses; want her kept", n)
	}
	if n := queries(func(ctx context.Context) { s.ByHandle(ctx, "x1") }); n != 1 {
		t.Fatalf("the first miss read %d queries; want it pushed out by the later ones", n)
	}
}
