package registry

import (
	"context"
	"errors"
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

// failingMemberList is an org membership store whose member list read
// fails until ok is set.
type failingMemberList struct {
	OrgMemberStore
	ok bool
}

func (f *failingMemberList) ListByOrgChecked(context.Context, string) ([]OrgMember, error) {
	if !f.ok {
		return nil, errors.New("read failed")
	}
	return []OrgMember{{OrgHandle: "acme", UserULID: "u", Role: OrgRoleOwner}}, nil
}

// The cache reports a failed member list read, never keeps it, and reads
// the list again on the next call.
func TestCachedOrgMembersReportsAFailedList(t *testing.T) {
	inner := &failingMemberList{}
	m := CachedOrgMembers(inner, entitycache.New(entitycache.Options{}))
	ctx := reqmemo.With(context.Background())
	if ms, err := m.ListByOrgChecked(ctx, "acme"); err == nil || ms != nil {
		t.Fatalf("ListByOrgChecked over a failed read = %v, %v; want the error", ms, err)
	}
	if ms := m.ListByOrg(ctx, "acme"); len(ms) != 0 {
		t.Fatalf("ListByOrg over a failed read = %v; want none", ms)
	}
	inner.ok = true
	if ms, err := m.ListByOrgChecked(ctx, "acme"); err != nil || len(ms) != 1 {
		t.Fatalf("ListByOrgChecked once the read works = %v, %v; want the owner", ms, err)
	}
}
