package httpapi

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/entitycache/entitycachetest"
	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// streamAccessFixture is bob's repo bob/secret, which alice reads through
// a read grant, served with a short access recheck.
type streamAccessFixture struct {
	srv          *Server
	ts           *httptest.Server
	alice, bob   users.User
	repoID, path string
}

const streamTestRecheck = 20 * time.Millisecond

func newStreamAccessFixture(t *testing.T, vis registry.Visibility) streamAccessFixture {
	t.Helper()
	alice, bob := aliceUser(), bobUser()
	id := repotest.ID("bob", "secret")
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice, bob}, []registry.Repo{{
		ID: id, Namespace: "bob", Name: "secret", OwnerULID: bob.ULID,
		CreatedAt: "2026-05-19T00:00:00Z", Visibility: vis,
	}})
	srv.eventsRecheck = streamTestRecheck
	if err := srv.repos.SetGrant(context.Background(), "bob", "secret", alice.ULID, registry.RoleRead, bob.ULID); err != nil {
		t.Fatal(err)
	}
	return streamAccessFixture{srv: srv, ts: ts, alice: alice, bob: bob, repoID: id,
		path: "/api/v1/repos/bob/secret/events?review=R1"}
}

// openStream opens f's event stream with the credentials set adds, reads
// its hello, and returns a channel of the event names that follow, closed
// when the stream ends.
func (f streamAccessFixture) openStream(t *testing.T, set func(*http.Request)) <-chan string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, "GET", f.ts.URL+f.path, nil)
	if err != nil {
		t.Fatal(err)
	}
	set(req)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		t.Fatalf("open stream: status %d", res.StatusCode)
	}
	names := make(chan string, 16)
	go func() {
		defer res.Body.Close()
		defer close(names)
		sc := bufio.NewScanner(res.Body)
		for sc.Scan() {
			if name, ok := strings.CutPrefix(sc.Text(), "event: "); ok {
				names <- name
			}
		}
	}()
	if got := <-names; got != "hello" {
		t.Fatalf("first event = %q; want hello", got)
	}
	return names
}

// awaitEnd waits for the stream to end, failing if it delivers an event
// first or outlives many rechecks.
func awaitEnd(t *testing.T, names <-chan string) {
	t.Helper()
	select {
	case name, ok := <-names:
		if ok {
			t.Fatalf("stream delivered %q; want it closed", name)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stream still open after the caller lost read access")
	}
}

func bearer(tok string) func(*http.Request) {
	return func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+tok) }
}

// An open event stream ends within a recheck once its caller can no
// longer read the repo, however they lost it.
func TestEventStreamEndsWhenReadAccessEnds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		vis    registry.Visibility
		cookie bool // alice streams with a session cookie, not her token
		anon   bool // an anonymous caller streams a public repo
		revoke func(t *testing.T, f streamAccessFixture, sid string)
	}{
		{name: "grant removed", vis: registry.VisibilityPrivate,
			revoke: func(t *testing.T, f streamAccessFixture, _ string) {
				if _, err := f.srv.repos.RemoveGrant(ctx, "bob", "secret", f.alice.ULID); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "made private", vis: registry.VisibilityPublic, anon: true,
			revoke: func(t *testing.T, f streamAccessFixture, _ string) {
				if err := f.srv.repos.SetVisibility(ctx, "bob", "secret", registry.VisibilityPrivate); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "user disabled", vis: registry.VisibilityPrivate,
			revoke: func(t *testing.T, f streamAccessFixture, _ string) {
				disabled := true
				if _, err := f.srv.users.SetAccess(ctx, f.alice.ULID, users.AccessChange{Disabled: &disabled}); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "device token revoked", vis: registry.VisibilityPrivate,
			revoke: func(t *testing.T, f streamAccessFixture, _ string) {
				d, ok := f.srv.devices.ByTokenHash(ctx, auth.HashToken(aliceToken))
				if !ok {
					t.Fatal("alice's device not found")
				}
				if err := f.srv.devices.Delete(ctx, d.ULID); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "signed out", vis: registry.VisibilityPrivate, cookie: true,
			revoke: func(t *testing.T, f streamAccessFixture, sid string) {
				if err := f.srv.sessions.Delete(ctx, sid); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "repo deleted and created again", vis: registry.VisibilityPrivate,
			revoke: func(t *testing.T, f streamAccessFixture, _ string) {
				if err := f.srv.repos.Delete(ctx, "bob", "secret"); err != nil {
					t.Fatal(err)
				}
				// The new repo under the name lets alice read it too: it
				// is still another repo.
				if err := f.srv.repos.Create(ctx, registry.Repo{
					ID: repotest.ID("bob", "secret-again"), Namespace: "bob", Name: "secret", OwnerULID: f.bob.ULID,
					CreatedAt: "2026-05-20T00:00:00Z", Visibility: registry.VisibilityPublic,
				}); err != nil {
					t.Fatal(err)
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newStreamAccessFixture(t, tc.vis)
			set := bearer(aliceToken)
			sid := "stream-session-" + f.alice.ULID
			switch {
			case tc.anon:
				set = func(*http.Request) {}
			case tc.cookie:
				f.srv.sessions.Put(ctx, sid, sessions.Session{UserULID: f.alice.ULID, CSRFToken: "csrf", ExpiresAt: time.Now().Add(time.Hour), AuthedAt: time.Now()})
				set = func(r *http.Request) {
					r.Header.Set("Accept", "text/event-stream")
					r.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
				}
			}
			names := f.openStream(t, set)
			// A few rechecks pass while access holds.
			time.Sleep(5 * streamTestRecheck)
			f.srv.bus.Publish(events.Event{Name: "comment.created", Payload: []byte(`{}`)}, events.ReviewTopic(f.repoID, "R1"))
			select {
			case got, ok := <-names:
				if !ok || got != "comment.created" {
					t.Fatalf("before the revoke: got %q (open %v); want comment.created", got, ok)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("before the revoke: no event")
			}
			tc.revoke(t, f, sid)
			awaitEnd(t, names)
		})
	}
}

// An org member's stream on a private org repo, which they read only
// through the org, survives its rechecks and ends once they leave the org.
func TestEventStreamFollowsOrgMembership(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	alice, bob := aliceUser(), bobUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice, bob}, nil)
	srv.eventsRecheck = streamTestRecheck
	orgNS := registry.NewOrgNamespacePostgresStore(srv.sqlDB)
	if err := orgNS.Add(ctx, registry.OrgNamespace{
		Handle: "acme", GitHubOwner: "acme", CreatedByULID: bob.ULID, CreatedAt: "2026-05-19T00:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	members := registry.NewOrgMemberPostgresStore(srv.sqlDB)
	for _, m := range []registry.OrgMember{
		{OrgHandle: "acme", UserULID: bob.ULID, Role: registry.OrgRoleOwner, CreatedAt: "2026-05-19T00:00:00Z"},
		{OrgHandle: "acme", UserULID: alice.ULID, Role: registry.OrgRoleMember, CreatedAt: "2026-05-19T00:00:00Z"},
	} {
		if err := members.Upsert(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	srv.WithOrgNamespaces(orgNS)
	srv.WithOrgMembers(registry.MemoizedOrgMembers(registry.CachedOrgMembers(members, entitycachetest.Start(t, srv.sqlDB))))
	id := repotest.ID("acme", "app")
	if err := srv.repos.Create(ctx, registry.Repo{
		ID: id, Namespace: "acme", Name: "app", OwnerULID: bob.ULID,
		CreatedAt: "2026-05-19T00:00:00Z", Visibility: registry.VisibilityPrivate,
	}); err != nil {
		t.Fatal(err)
	}
	f := streamAccessFixture{srv: srv, ts: ts, alice: alice, bob: bob, repoID: id,
		path: "/api/v1/repos/acme/app/events?review=R1"}
	names := f.openStream(t, bearer(aliceToken))
	// A few rechecks pass while she is a member, her only access.
	time.Sleep(5 * streamTestRecheck)
	srv.bus.Publish(events.Event{Name: "comment.created", Payload: []byte(`{}`)}, events.ReviewTopic(f.repoID, "R1"))
	select {
	case got, ok := <-names:
		if !ok || got != "comment.created" {
			t.Fatalf("as a member: got %q (open %v); want comment.created", got, ok)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("as a member: no event")
	}
	if err := members.Remove(ctx, "acme", alice.ULID); err != nil {
		t.Fatal(err)
	}
	awaitEnd(t, names)
}
