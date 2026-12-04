package httpapi

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// The private-repo existence oracle (#254): a caller who cannot read a
// private repo must get the same response for it as for a repo that does
// not exist, on both the JSON API and the git smart-HTTP transport.
// Otherwise the 404-vs-401/403 split confirms which private names exist
// under a namespace.

// oracleFixture seeds alice/site (private; alice owns it, bob is a reader
// through the owners file, eve is a stranger). alice/ghost never exists.
func oracleFixture(t *testing.T) *httptest.Server {
	t.Helper()
	alice := aliceUser()
	bob := bobUser()
	eve := eveUser()
	srv, ts := newServerWithUsersAndRepos(t,
		[]users.User{alice, bob, eve},
		[]registry.Repo{{ID: repotest.ID("alice", "site"), Namespace: "alice", Name: "site", OwnerULID: alice.ULID,
			CreatedAt: "2026-09-22T00:00:00Z", Visibility: registry.VisibilityPrivate}},
	)
	mustSeedGrants(t, srv, "alice", "site", "readers = [\""+bob.ULID+"\"]\n")
	return ts
}

// probe is one request shape aimed at a repo; repo is substituted for the
// {repo} placeholder in path.
type probe struct {
	name   string
	method string
	path   string
	body   string
}

// oracleResponse is the part of a response a prober could compare.
type oracleResponse struct {
	status      int
	body        string
	challenge   string
	contentType string
}

func sendProbe(t *testing.T, ts *httptest.Server, p probe, repo, bearer, basic string) oracleResponse {
	t.Helper()
	path := strings.ReplaceAll(p.path, "{repo}", repo)
	var rd io.Reader
	if p.body != "" {
		rd = strings.NewReader(p.body)
	}
	req, err := http.NewRequest(p.method, ts.URL+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	if p.body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if basic != "" {
		req.SetBasicAuth("gs", basic)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return oracleResponse{
		status:      res.StatusCode,
		body:        string(b),
		challenge:   res.Header.Get("WWW-Authenticate"),
		contentType: res.Header.Get("Content-Type"),
	}
}

// jsonProbes covers every family mounted under /api/v1/repos/{ns}/{name}:
// the repo envelope, codebrowse, reviews, the SSE event stream, and a
// write route. None of them may leak existence to a non-reader.
var jsonProbes = []probe{
	{name: "repo envelope", method: "GET", path: "/api/v1/repos/alice/{repo}"},
	{name: "reviews list", method: "GET", path: "/api/v1/repos/alice/{repo}/reviews"},
	{name: "review get", method: "GET", path: "/api/v1/repos/alice/{repo}/reviews/R1"},
	{name: "review commits", method: "GET", path: "/api/v1/repos/alice/{repo}/reviews/R1/commits"},
	{name: "review patch", method: "GET", path: "/api/v1/repos/alice/{repo}/reviews/R1/patch"},
	{name: "events stream", method: "GET", path: "/api/v1/repos/alice/{repo}/events?review=R1"},
	{name: "events stream (review+branch)", method: "GET", path: "/api/v1/repos/alice/{repo}/events?review=R1&branch=main"},
	{name: "codebrowse tree", method: "GET", path: "/api/v1/repos/alice/{repo}/tree/main/"},
	{name: "codebrowse blob", method: "GET", path: "/api/v1/repos/alice/{repo}/blob/main/README.md"},
	{name: "branch manifest", method: "GET", path: "/api/v1/repos/alice/{repo}/branches/main/manifest"},
	{name: "reviewer candidates", method: "GET", path: "/api/v1/repos/alice/{repo}/reviewer-candidates"},
	{name: "review create", method: "POST", path: "/api/v1/repos/alice/{repo}/reviews", body: `{}`},
	{name: "visibility patch", method: "PATCH", path: "/api/v1/repos/alice/{repo}", body: `{"visibility":"public"}`},
}

// gitProbes covers the smart-HTTP transport: the advertise step for both
// services and both RPC endpoints.
var gitProbes = []probe{
	{name: "info/refs upload-pack", method: "GET", path: "/alice/{repo}.git/info/refs?service=git-upload-pack"},
	{name: "info/refs receive-pack", method: "GET", path: "/alice/{repo}.git/info/refs?service=git-receive-pack"},
	{name: "git-upload-pack", method: "POST", path: "/alice/{repo}.git/git-upload-pack", body: "0000"},
	{name: "git-receive-pack", method: "POST", path: "/alice/{repo}.git/git-receive-pack", body: "0000"},
}

// assertIndistinguishable sends p at the private repo and at the missing
// repo with the same credentials and requires byte-identical responses,
// then checks the status the audience should see.
func assertIndistinguishable(t *testing.T, ts *httptest.Server, p probe, bearer, basic string, wantStatus int, wantBasic bool) {
	t.Helper()
	private := sendProbe(t, ts, p, "site", bearer, basic)
	missing := sendProbe(t, ts, p, "ghost", bearer, basic)
	if private != missing {
		t.Errorf("private repo and missing repo are distinguishable:\n private: %+v\n missing: %+v", private, missing)
	}
	if private.status != wantStatus {
		t.Errorf("private repo status = %d; want %d (body %q)", private.status, wantStatus, private.body)
	}
	if wantBasic && !strings.Contains(private.challenge, "Basic") {
		t.Errorf("WWW-Authenticate = %q; want Basic challenge", private.challenge)
	}
	if !wantBasic && private.challenge != "" {
		t.Errorf("WWW-Authenticate = %q; want none", private.challenge)
	}
}

// TestPrivateRepoOracleAnonymousJSON: anonymous JSON callers get a plain 401
// (no Basic challenge) whether the private repo exists or not.
func TestPrivateRepoOracleAnonymousJSON(t *testing.T) {
	t.Parallel()
	ts := oracleFixture(t)
	for _, p := range jsonProbes {
		t.Run(p.name, func(t *testing.T) {
			assertIndistinguishable(t, ts, p, "", "", http.StatusUnauthorized, false)
		})
	}
}

// TestPrivateRepoOracleAnonymousGit: anonymous git callers get 401 + Basic
// for both, so the git CLI prompts for credentials either way.
func TestPrivateRepoOracleAnonymousGit(t *testing.T) {
	t.Parallel()
	ts := oracleFixture(t)
	for _, p := range gitProbes {
		t.Run(p.name, func(t *testing.T) {
			assertIndistinguishable(t, ts, p, "", "", http.StatusUnauthorized, true)
		})
	}
}

// TestPrivateRepoOracleStrangerJSON: an authenticated non-collaborator gets
// the not-found envelope for both.
func TestPrivateRepoOracleStrangerJSON(t *testing.T) {
	t.Parallel()
	ts := oracleFixture(t)
	for _, p := range jsonProbes {
		t.Run(p.name, func(t *testing.T) {
			assertIndistinguishable(t, ts, p, eveToken, "", http.StatusNotFound, false)
		})
	}
}

// TestPrivateRepoOracleStrangerGit: same for an authenticated
// non-collaborator on the transport (Basic credentials, as the git CLI
// sends them).
func TestPrivateRepoOracleStrangerGit(t *testing.T) {
	t.Parallel()
	ts := oracleFixture(t)
	for _, p := range gitProbes {
		t.Run(p.name, func(t *testing.T) {
			assertIndistinguishable(t, ts, p, "", eveToken, http.StatusNotFound, false)
		})
	}
}

// TestPrivateRepoOracleReaderStillGets403: a reader without write access
// already knows the repo exists, so write routes keep answering 403 (and the
// read route proves the grant is in effect).
func TestPrivateRepoOracleReaderStillGets403(t *testing.T) {
	t.Parallel()
	ts := oracleFixture(t)

	read := sendProbe(t, ts, probe{method: "GET", path: "/api/v1/repos/alice/{repo}/reviews"}, "site", bobToken, "")
	if read.status != http.StatusOK {
		t.Fatalf("reader GET reviews = %d; want 200 (body %q)", read.status, read.body)
	}

	writes := []struct {
		name   string
		p      probe
		bearer string
		basic  string
	}{
		{name: "json review create", bearer: bobToken,
			p: probe{method: "POST", path: "/api/v1/repos/alice/{repo}/reviews", body: `{}`}},
		{name: "json visibility patch", bearer: bobToken,
			p: probe{method: "PATCH", path: "/api/v1/repos/alice/{repo}", body: `{"visibility":"public"}`}},
		{name: "git-receive-pack", basic: bobToken,
			p: probe{method: "POST", path: "/alice/{repo}.git/git-receive-pack", body: "0000"}},
	}
	for _, tc := range writes {
		t.Run(tc.name, func(t *testing.T) {
			res := sendProbe(t, ts, tc.p, "site", tc.bearer, tc.basic)
			if res.status != http.StatusForbidden {
				t.Errorf("reader status = %d; want 403 (body %q)", res.status, res.body)
			}
		})
	}
}
