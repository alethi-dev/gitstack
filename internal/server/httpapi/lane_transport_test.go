package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// A signed-in user who is not a member may reach receive-pack on a public
// repo (authz.PermLanePush), to push into their own lane; pre-receive then
// refuses any other ref (gitcallbacks.AuthorizePush). Anonymous callers
// and private repos are refused at the transport as before.
func TestReceivePackAdmitsLaneContributorOnPublicRepo(t *testing.T) {
	t.Parallel()
	alice, eve := aliceUser(), eveUser()
	_, ts := newServerWithUsersAndRepos(t,
		[]users.User{alice, eve},
		[]registry.Repo{
			{ID: repotest.ID("alice", "pub"), Namespace: "alice", Name: "pub", OwnerULID: alice.ULID,
				CreatedAt: "2026-10-31T00:00:00Z", Visibility: registry.VisibilityPublic},
			{ID: repotest.ID("alice", "priv"), Namespace: "alice", Name: "priv", OwnerULID: alice.ULID,
				CreatedAt: "2026-10-31T00:00:00Z", Visibility: registry.VisibilityPrivate},
		},
	)
	advertise := probe{method: "GET", path: "/alice/{repo}.git/info/refs?service=git-receive-pack"}
	rpc := probe{method: "POST", path: "/alice/{repo}.git/git-receive-pack", body: "0000"}
	for _, p := range []probe{advertise, rpc} {
		if res := sendProbe(t, ts, p, "pub", "", eveToken); res.status == http.StatusForbidden || res.status == http.StatusUnauthorized {
			t.Errorf("%s %s on a public repo, signed in non-member: status %d; want admitted", p.method, p.path, res.status)
		}
		if res := sendProbe(t, ts, p, "pub", "", ""); res.status != http.StatusUnauthorized {
			t.Errorf("%s %s on a public repo, anonymous: status %d; want 401", p.method, p.path, res.status)
		}
		if res := sendProbe(t, ts, p, "priv", "", eveToken); res.status != http.StatusNotFound {
			t.Errorf("%s %s on a private repo, stranger: status %d; want 404", p.method, p.path, res.status)
		}
	}
}

// A reader of a private repo has no lane there, so the transport refuses
// their push. The refusal is a 403 with a plain-text body, which git
// prints as remote: lines, saying they can read but not write: a 401
// would read as a bad password to git, which then erases the credential.
// Anonymous and bad-token pushes keep the 401 and its Basic challenge,
// so credential helpers still run.
func TestReceivePackTellsAPrivateRepoReaderTheyNeedWrite(t *testing.T) {
	t.Parallel()
	alice, eve := aliceUser(), eveUser()
	srv, ts := newServerWithUsersAndRepos(t,
		[]users.User{alice, eve},
		[]registry.Repo{
			{ID: repotest.ID("alice", "priv"), Namespace: "alice", Name: "priv", OwnerULID: alice.ULID,
				CreatedAt: "2026-10-31T00:00:00Z", Visibility: registry.VisibilityPrivate},
		},
	)
	mustSeedGrants(t, srv, "alice", "priv", `readers = ["eve"]`)
	advertise := probe{method: "GET", path: "/alice/{repo}.git/info/refs?service=git-receive-pack"}
	rpc := probe{method: "POST", path: "/alice/{repo}.git/git-receive-pack", body: "0000"}
	const want = "error: you have read access to alice/priv, but pushing to it needs write access.\nAsk an owner of alice/priv for write access.\n"
	for _, p := range []probe{advertise, rpc} {
		res := sendProbe(t, ts, p, "priv", "", eveToken)
		if res.status != http.StatusForbidden {
			t.Errorf("%s %s, reader: status %d; want 403", p.method, p.path, res.status)
		}
		if res.body != want {
			t.Errorf("%s %s, reader: body %q; want %q", p.method, p.path, res.body, want)
		}
		if !strings.HasPrefix(res.contentType, "text/plain") {
			t.Errorf("%s %s, reader: Content-Type %q; want text/plain, which git prints", p.method, p.path, res.contentType)
		}
		if res.challenge != "" {
			t.Errorf("%s %s, reader: WWW-Authenticate %q; want none (the credentials are good)", p.method, p.path, res.challenge)
		}
		for _, who := range []struct{ name, token string }{{"anonymous", ""}, {"bad token", "not-a-token"}} {
			res := sendProbe(t, ts, p, "priv", "", who.token)
			if res.status != http.StatusUnauthorized || !strings.Contains(res.challenge, "Basic") {
				t.Errorf("%s %s, %s: status %d, challenge %q; want 401 with a Basic challenge", p.method, p.path, who.name, res.status, res.challenge)
			}
		}
		if res := sendProbe(t, ts, p, "priv", "", aliceToken); res.status == http.StatusForbidden || res.status == http.StatusUnauthorized {
			t.Errorf("%s %s, owner: status %d; want admitted", p.method, p.path, res.status)
		}
	}
}

// A pusher without write (a lane contributor) gets the lane push cap; a
// writer keeps the plan's pack cap.
func TestLanePushCap(t *testing.T) {
	t.Parallel()
	alice, eve := aliceUser(), eveUser()
	pub := &registry.Repo{Namespace: "alice", Name: "pub", OwnerULID: alice.ULID, Visibility: registry.VisibilityPublic}
	cases := []struct {
		name          string
		user          *users.User
		packCap, lane int64
		want          int64
	}{
		{"writer keeps the pack cap", &alice, 1 << 30, 10 << 20, 1 << 30},
		{"writer, unlimited", &alice, 0, 10 << 20, 0},
		{"contributor, unlimited pack cap", &eve, 0, 10 << 20, 10 << 20},
		{"contributor, looser pack cap", &eve, 1 << 30, 10 << 20, 10 << 20},
		{"contributor, tighter pack cap", &eve, 1 << 20, 10 << 20, 1 << 20},
		{"contributor, lane cap off", &eve, 1 << 30, 0, 1 << 30},
	}
	for _, c := range cases {
		if got := lanePushCap(c.packCap, c.lane, c.user, pub); got != c.want {
			t.Errorf("%s: cap %d; want %d", c.name, got, c.want)
		}
	}
}

// Lane objects count against the contributor: the owner's frozen
// namespace (storage pool, sync quota) refuses its members' pushes at the
// advertise, but a signed-in non-member, who can push only into their own
// lane, gets through to pre-receive and its lane caps.
func TestFrozenNamespaceAdmitsLaneContributors(t *testing.T) {
	t.Parallel()
	_, ts, _ := storageQuotaServer(t, plans.TierFree, overPoolBytes, registry.VisibilityPublic)
	if code, _ := gitAdvertise(t, ts, "git-receive-pack", aliceToken); code != http.StatusForbidden {
		t.Fatalf("owner advertise into a frozen namespace = %d; want 403", code)
	}
	if code, body := gitAdvertise(t, ts, "git-receive-pack", eveToken); code != http.StatusOK {
		t.Fatalf("lane contributor advertise = %d; want 200\n%s", code, body)
	}
}

// GET /api/v1/repos/{ns}/{name} tells the caller their role, so gs can
// route a push: a caller without write on a public repo is a lane
// contributor.
func TestRepoPermissionField(t *testing.T) {
	t.Parallel()
	alice, bob, eve := aliceUser(), bobUser(), eveUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice, bob, eve}, []registry.Repo{
		{ID: repotest.ID("alice", "pub"), Namespace: "alice", Name: "pub", OwnerULID: alice.ULID,
			CreatedAt: "2026-10-31T00:00:00Z", Visibility: registry.VisibilityPublic},
	})
	if err := srv.repos.(*registry.PostgresStore).SetGrant(t.Context(), "alice", "pub", bob.ULID, registry.RoleWrite, alice.ULID); err != nil {
		t.Fatal(err)
	}
	for tok, want := range map[string]string{aliceToken: "admin", bobToken: "write", eveToken: "lane", "": "read"} {
		res := doAuthGET(t, ts, "/api/v1/repos/alice/pub", tok)
		var body map[string]any
		_ = json.NewDecoder(res.Body).Decode(&body)
		res.Body.Close()
		if body["permission"] != want {
			t.Errorf("permission for %q = %v; want %s", tok, body["permission"], want)
		}
	}
}
