package server_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/ulid"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// The SSR pages resolve their viewer separately from the JSON API middleware,
// so currentUser must load OrgMemberships itself: a stored org member's
// cookie session reads a private org repo page, and a signed-in non-member
// still 404s.
func TestOrgMemberReadsPrivateOrgRepoPage(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)

	addUser := func(handle string) string {
		t.Helper()
		uid, _ := ulid.New()
		if err := opts.Users.Add(context.Background(), users.User{ULID: uid, Handle: handle, CreatedAt: "2026-07-10T00:00:00Z"}); err != nil {
			t.Fatalf("Users.Add(%s): %v", handle, err)
		}
		return uid
	}
	sessionFor := func(uid, sid string) {
		t.Helper()
		opts.Sessions.Put(context.Background(), sid, sessions.Session{
			UserULID: uid, CSRFToken: "csrf-" + sid, ExpiresAt: time.Now().Add(time.Hour),
		})
	}
	getRepoPage := func(sid string) int {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, hs.URL+"/acme/site", nil)
		req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET /acme/site: %v", err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}

	owner := addUser("alice")
	member := addUser("bob")
	outsider := addUser("carol")
	if err := opts.OrgNamespaces.Add(context.Background(), registry.OrgNamespace{
		Handle: "acme", GitHubOwner: "acme", CreatedByULID: owner, CreatedAt: "2026-07-10T00:00:00Z",
	}); err != nil {
		t.Fatalf("OrgNamespaces.Add: %v", err)
	}
	if err := opts.OrgMembers.Upsert(context.Background(), registry.OrgMember{
		OrgHandle: "acme", UserULID: member, Role: registry.OrgRoleMember, CreatedAt: "2026-07-10T00:00:00Z",
	}); err != nil {
		t.Fatalf("OrgMembers.Upsert: %v", err)
	}
	testutil.MustRegisterRepo(t, opts, "acme", "site", owner)

	sessionFor(member, "sid-member")
	sessionFor(outsider, "sid-outsider")

	if got := getRepoPage("sid-member"); got != http.StatusOK {
		t.Errorf("org member GET /acme/site = %d; want 200", got)
	}
	if got := getRepoPage("sid-outsider"); got != http.StatusNotFound {
		t.Errorf("non-member GET /acme/site = %d; want 404", got)
	}
}
