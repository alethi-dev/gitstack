package adminstate

import (
	"context"
	"slices"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

const ulidCarol = "01J000000000000000000000C0"

// The user page's repos are every repo the account reaches: the ones it
// owns, the ones granted to it, and its orgs' repos, each once with the
// policy's role. A repo reached two ways shows the higher role; a repo it
// cannot reach is left out.
func TestUserDetailRepos(t *testing.T) {
	ctx := context.Background()
	q, _ := seed(t) // alice/site, bob holds a write grant on it
	mustInsertUser(t, q, db.InsertUserParams{ULID: ulidCarol, Handle: "carol", Email: "carol@x.io", CreatedAt: "2026-06-02T00:00:00Z"})

	repo := func(ns, name, owner, vis string) {
		t.Helper()
		if err := q.InsertRepo(ctx, db.InsertRepoParams{
			ID: repotest.ID(ns, name), Namespace: ns, Name: name, OwnerULID: owner,
			CreatedAt: "2026-06-03T00:00:00Z", Visibility: vis, DefaultBranch: "main",
		}); err != nil {
			t.Fatalf("InsertRepo %s/%s: %v", ns, name, err)
		}
	}
	grant := func(ns, name, ulid, role string) {
		t.Helper()
		if err := q.UpsertRepoGrant(ctx, db.UpsertRepoGrantParams{Namespace: ns, Name: name, UserULID: ulid, Role: role}); err != nil {
			t.Fatalf("UpsertRepoGrant %s/%s: %v", ns, name, err)
		}
	}
	org := func(handle, ulid, role string) {
		t.Helper()
		if err := q.InsertOrgNamespace(ctx, db.InsertOrgNamespaceParams{Handle: handle, GitHubOwner: handle, CreatedByULID: ulidAlice}); err != nil {
			t.Fatalf("InsertOrgNamespace %s: %v", handle, err)
		}
		if err := q.UpsertOrgMember(ctx, db.UpsertOrgMemberParams{OrgHandle: handle, UserULID: ulid, Role: role}); err != nil {
			t.Fatalf("UpsertOrgMember %s: %v", handle, err)
		}
	}

	repo("bob", "notes", ulidBob, "private")
	repo("alice", "wiki", ulidAlice, "public")
	repo("alice", "docs", ulidAlice, "private")
	repo("alice", "secret", ulidAlice, "private") // nothing of bob's
	repo("acme", "api", ulidAlice, "private")
	repo("acme", "web", ulidAlice, "public")
	repo("beta", "core", ulidAlice, "private")
	grant("alice", "wiki", ulidBob, "owner")
	grant("alice", "docs", ulidBob, "read")
	org("acme", ulidBob, "member")
	grant("acme", "web", ulidBob, "read") // and a member: write wins
	org("beta", ulidBob, "admin")
	org("gamma", ulidCarol, "owner") // someone else's org

	rep, err := UserDetail(ctx, q, "bob")
	if err != nil {
		t.Fatalf("UserDetail: %v", err)
	}
	want := []UserRepo{
		{Namespace: "acme", Name: "api", Visibility: "private", Role: "write"},
		{Namespace: "acme", Name: "web", Visibility: "public", Role: "write"},
		{Namespace: "alice", Name: "docs", Visibility: "private", Role: "read"},
		{Namespace: "alice", Name: "site", Visibility: "private", Role: "write"},
		{Namespace: "alice", Name: "wiki", Visibility: "public", Role: "owner"},
		{Namespace: "beta", Name: "core", Visibility: "private", Role: "owner"},
		{Namespace: "bob", Name: "notes", Visibility: "private", Role: "owner"},
	}
	if !slices.Equal(rep.Repos, want) {
		t.Fatalf("repos =\n%+v\nwant\n%+v", rep.Repos, want)
	}

	// An account that reaches nothing has no repos, and a site admin's
	// list is only what the account itself holds.
	rep, err = UserDetail(ctx, q, "carol")
	if err != nil {
		t.Fatalf("UserDetail carol: %v", err)
	}
	if len(rep.Repos) != 0 {
		t.Fatalf("carol repos = %+v; want none", rep.Repos)
	}
	rep, err = UserDetail(ctx, q, "alice")
	if err != nil {
		t.Fatalf("UserDetail alice: %v", err)
	}
	if len(rep.Repos) != 7 {
		t.Fatalf("alice repos = %d; want the 7 she owns", len(rep.Repos))
	}
}
