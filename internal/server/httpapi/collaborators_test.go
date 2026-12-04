package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

func decodeStatus(t *testing.T, res *http.Response) map[string]any {
	t.Helper()
	defer res.Body.Close()
	var body map[string]any
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	return body
}

// wantBobStatus asserts what bob gets for a read of alice/site's reviews.
func wantBobStatus(t *testing.T, base string, want int) {
	t.Helper()
	req, _ := http.NewRequest("GET", base+"/api/v1/repos/alice/site/reviews", nil)
	req.Header.Set("Authorization", "Bearer "+bobToken)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != want {
		t.Fatalf("bob reads alice/site: status %d, want %d", res.StatusCode, want)
	}
}

func authedDo(t *testing.T, method, url, body, tok string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// collabFixture is alice's private alice/site and the users the tests act
// as. The user helpers mint a new ULID per call, so each user is made once.
type collabFixture struct {
	srv             *Server
	base            string
	alice, bob, eve users.User
}

func newCollabServer(t *testing.T) collabFixture {
	t.Helper()
	f := collabFixture{alice: aliceUser(), bob: bobUser(), eve: eveUser()}
	srv, ts := newServerWithUsersAndRepos(t,
		[]users.User{adminUser(), f.alice, f.bob, f.eve},
		[]registry.Repo{{ID: repotest.ID("alice", "site"), Namespace: "alice", Name: "site", OwnerULID: f.alice.ULID,
			CreatedAt: "t", Visibility: registry.VisibilityPrivate, DefaultBranch: "main"}})
	if err := repotest.CreateWithOptions(srv.cfg.RepoRoot, "alice", "site", repo.CreateOptions{Seed: true}); err != nil {
		t.Fatalf("seed bare repo: %v", err)
	}
	f.srv, f.base = srv, ts.URL
	return f
}

// A grant takes effect on the next request, and so does its removal.
func TestCollabGrantAndRevokeTakeEffectAtOnce(t *testing.T) {
	t.Parallel()
	f := newCollabServer(t)
	base, bob := f.base, f.bob
	wantBobStatus(t, base, http.StatusNotFound)

	res := authedDo(t, "POST", base+"/api/v1/repos/alice/site/collaborators", `{"ulid":"`+bob.ULID+`","role":"write"}`, aliceToken)
	if body := decodeStatus(t, res); res.StatusCode != 200 || body["status"] != "granted" || body["role"] != "write" {
		t.Fatalf("grant = %d %+v", res.StatusCode, body)
	}
	wantBobStatus(t, base, http.StatusOK)

	res = authedDo(t, "POST", base+"/api/v1/repos/alice/site/collaborators", `{"ulid":"`+bob.ULID+`","role":"write"}`, aliceToken)
	if body := decodeStatus(t, res); res.StatusCode != 200 || body["status"] != "no_change" {
		t.Fatalf("repeat grant = %d %+v", res.StatusCode, body)
	}

	res = authedDo(t, "DELETE", base+"/api/v1/repos/alice/site/collaborators/"+bob.ULID, "", aliceToken)
	if body := decodeStatus(t, res); res.StatusCode != 200 || body["status"] != "removed" {
		t.Fatalf("revoke = %d %+v", res.StatusCode, body)
	}
	wantBobStatus(t, base, http.StatusNotFound)

	res = authedDo(t, "DELETE", base+"/api/v1/repos/alice/site/collaborators/"+bob.ULID, "", aliceToken)
	if body := decodeStatus(t, res); res.StatusCode != 200 || body["status"] != "no_change" {
		t.Fatalf("repeat revoke = %d %+v", res.StatusCode, body)
	}
}

// Who may change grants: repo admins (the owner, a site admin), never a
// stranger, who cannot even see the private repo (#254). The repo's owner
// holds every role and cannot be granted one.
func TestCollabAddPermissions(t *testing.T) {
	t.Parallel()
	f := newCollabServer(t)
	base, eve, alice := f.base, f.eve, f.alice
	for _, tc := range []struct {
		who, body string
		tok       string
		want      int
	}{
		{"stranger", `{"ulid":"` + eve.ULID + `","role":"read"}`, eveToken, 404},
		{"site admin", `{"ulid":"` + eve.ULID + `","role":"read"}`, adminToken, 200},
		{"repo owner as grantee", `{"ulid":"` + alice.ULID + `","role":"read"}`, aliceToken, 400},
		{"bad role", `{"ulid":"` + eve.ULID + `","role":"admin"}`, aliceToken, 400},
		{"unknown user", `{"ulid":"01J000000000000000000000ZZ","role":"read"}`, aliceToken, 400},
	} {
		res := authedDo(t, "POST", base+"/api/v1/repos/alice/site/collaborators", tc.body, tc.tok)
		res.Body.Close()
		if res.StatusCode != tc.want {
			t.Errorf("%s: status %d; want %d", tc.who, res.StatusCode, tc.want)
		}
	}
}

// An owners.toml committed to the default branch grants nothing: access is
// the repo's grant rows, so pushing, landing, restoring or pulling that
// file can never change who has access.
func TestOwnersFileInGitGrantsNothing(t *testing.T) {
	t.Parallel()
	f := newCollabServer(t)
	srv, base, bob := f.srv, f.base, f.bob
	mustSeedOwnersFileInGit(t, srv, "alice", "site", "owners = [\""+bob.ULID+"\"]\nwriters = [\"bob\"]\n")
	wantBobStatus(t, base, http.StatusNotFound)
}

// TestCollabAddBlockedAtFreePrivateCap proves the private-collaborator hard gate
// fires through handleCollabAdd: with enforcement on and a private repo already
// at the free cap (owner + 2), granting a new distinct user is 402, but a role
// change for an existing collaborator is unaffected.
func TestCollabAddBlockedAtFreePrivateCap(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	bob := bobUser()
	eve := eveUser()
	// The 4th account is a plain user, not adminUser(): site admins are staff
	// rather than members and are never gated at all; see
	// TestCollabQuotaExceeded_SiteAdminIsNotAMember.
	dave := users.User{ULID: "01J0000000000000000000DAVE", Handle: "dave", CreatedAt: "t"}
	// Owner alice + bob + eve = 3 distinct users, exactly the free cap.
	srv, ts := newServerWithUsersAndRepos(t,
		[]users.User{alice, bob, eve, dave},
		[]registry.Repo{{ID: repotest.ID("alice", "site"), Namespace: "alice", Name: "site", OwnerULID: alice.ULID,
			CreatedAt: "t", Visibility: registry.VisibilityPrivate}})
	mustSeedGrants(t, srv, "alice", "site",
		"writers = [\""+bob.ULID+"\", \""+eve.ULID+"\"]\n")
	enforcePlans(t, srv)

	res := doAuthPOST(t, ts, "/api/v1/repos/alice/site/collaborators",
		`{"ulid":"`+dave.ULID+`","role":"read"}`, aliceToken)
	if res.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("add 4th user status = %d; want 402", res.StatusCode)
	}

	// A role change for an existing collaborator is never blocked.
	res = doAuthPOST(t, ts, "/api/v1/repos/alice/site/collaborators",
		`{"ulid":"`+bob.ULID+`","role":"read"}`, aliceToken)
	if res.StatusCode != 200 {
		t.Fatalf("existing collaborator role change status = %d; want 200", res.StatusCode)
	}
}
