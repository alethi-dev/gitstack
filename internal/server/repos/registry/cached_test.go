package registry

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/entitycache"
	"github.com/alethi-dev/gitstack/internal/server/reqmemo"
)

// Over a store that cannot tell a miss from a failed read, the cache keeps
// a found repo and no miss; a nil cache is the store.
func TestCachedKeepsOnlyFoundReposOverAPlainStore(t *testing.T) {
	inner := &fakeRepos{}
	s := Cached(inner, entitycache.New(entitycache.Options{}))
	for range 3 {
		if r, ok := s.Get(reqmemo.With(context.Background()), "o", "r"); !ok || r.Name != "r" {
			t.Fatalf("Get = %+v, %v", r, ok)
		}
	}
	if inner.reads != 1 {
		t.Fatalf("reads = %d; want 1", inner.reads)
	}
	if Cached(inner, nil) != Store(inner) {
		t.Fatal("Cached with no cache wrapped the store")
	}
	members := &fakeMembers{}
	m := CachedOrgMembers(members, entitycache.New(entitycache.Options{}))
	for range 2 {
		m.MembershipsFor(reqmemo.With(context.Background()), "u")
	}
	if members.reads != 1 {
		t.Fatalf("membership reads = %d; want 1 (fakeMembers answers one)", members.reads)
	}
}
