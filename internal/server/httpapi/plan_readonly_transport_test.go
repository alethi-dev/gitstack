package httpapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// newReadOnlyGitTestServer seeds alice with a real bare "demo" repo holding
// poolBytes of storage (over plans.For(TierFree).MaxStorageBytes puts the
// namespace over its pool and freezes it), wires enforcement + the billing
// resolver, and points PublicURL at a fake host.
//
// THE FREEZE IS A STORAGE FREEZE, and since #223 it is the only kind there
// is: being over the repo count -- which is what this fixture used to seed --
// refuses new repos and leaves pushes alone. Testing the transport gate
// through a count would now be testing a path that cannot fire.
func newReadOnlyGitTestServer(t *testing.T, poolBytes int64) (*Server, *httptest.Server) {
	t.Helper()
	alice := aliceUser()
	admin := adminUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice, admin}, nil)
	if err := repotest.CreateWithOptions(srv.cfg.RepoRoot, "alice", "demo", repo.CreateOptions{Seed: true}); err != nil {
		t.Fatalf("create demo bare repo: %v", err)
	}
	if err := srv.repos.Create(context.Background(), registry.Repo{
		ID:        repotest.ID("alice", "demo"),
		Namespace: "alice", Name: "demo", OwnerULID: alice.ULID,
		CreatedAt: "t", Visibility: registry.VisibilityPrivate,
	}); err != nil {
		t.Fatalf("register demo repo: %v", err)
	}
	bare := registeredBare(t, srv, "alice", "demo")
	seedSparseBytes(t, bare, poolBytes)
	noteStorageWrite(t, srv, "alice", "demo") // the fixture wrote behind the git side's back
	srv.cfg.PublicURL = "https://gitstack.example"
	enforcePlans(t, srv)
	return srv, ts
}

func TestInfoRefsReceivePackReadOnlyNamespaceReturns403(t *testing.T) {
	t.Parallel()
	_, ts := newReadOnlyGitTestServer(t, overPoolBytes)

	req, _ := http.NewRequest("GET", ts.URL+"/alice/demo.git/info/refs?service=git-receive-pack", nil)
	req.Header.Set("Authorization", "Bearer "+aliceToken)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d; want 403. body=%s", res.StatusCode, body)
	}
	// The refusal names WHICH quota was hit and by how much (#215).
	if !strings.Contains(string(body), "over its plan storage quota") {
		t.Errorf("body = %q; want the refusal to name the storage quota", body)
	}
	if !strings.Contains(string(body), "over)") || !strings.Contains(string(body), "GiB") {
		t.Errorf("body = %q; want the refusal to quote the overage", body)
	}
	if !strings.Contains(string(body), "email dev@alethi.dev to raise the limit") {
		t.Errorf("body = %q; want the fair-use contact remedy", body)
	}
}

func TestReceivePackRPCReadOnlyNamespaceReturns403(t *testing.T) {
	t.Parallel()
	// Defense-in-depth: hitting the RPC endpoint directly (skipping a fresh
	// info/refs advertise) must be gated too.
	_, ts := newReadOnlyGitTestServer(t, overPoolBytes)

	req, _ := http.NewRequest("POST", ts.URL+"/alice/demo.git/git-receive-pack", strings.NewReader(""))
	req.Header.Set("Authorization", "Bearer "+aliceToken)
	req.Header.Set("Content-Type", "application/x-git-receive-pack-request")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d; want 403. body=%s", res.StatusCode, body)
	}
	if !strings.Contains(string(body), "over its plan storage quota") {
		t.Errorf("body = %q; want the refusal to name the storage quota", body)
	}
}

func TestInfoRefsReceivePackReadOnlyNamespaceAdminBypasses(t *testing.T) {
	t.Parallel()
	_, ts := newReadOnlyGitTestServer(t, overPoolBytes)

	req, _ := http.NewRequest("GET", ts.URL+"/alice/demo.git/info/refs?service=git-receive-pack", nil)
	req.Header.Set("Authorization", "Bearer "+adminToken)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(res.Body)
		t.Fatalf("status = %d; want 200 (site admin bypasses the read-only gate). body=%s", res.StatusCode, b)
	}
}

func TestInfoRefsReceivePackUnderQuotaAllowed(t *testing.T) {
	t.Parallel()
	_, ts := newReadOnlyGitTestServer(t, comfortablyUnder) // well under the free pool

	req, _ := http.NewRequest("GET", ts.URL+"/alice/demo.git/info/refs?service=git-receive-pack", nil)
	req.Header.Set("Authorization", "Bearer "+aliceToken)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(res.Body)
		t.Fatalf("status = %d; want 200 (under quota, writable). body=%s", res.StatusCode, b)
	}
}

// TestInfoRefsUploadPackNeverBlockedByReadOnlyNamespace pins the "never gate
// clone/fetch" rule: a namespace over its plan limits must still serve
// git-upload-pack info/refs.
func TestInfoRefsUploadPackNeverBlockedByReadOnlyNamespace(t *testing.T) {
	t.Parallel()
	_, ts := newReadOnlyGitTestServer(t, overPoolBytes)

	req, _ := http.NewRequest("GET", ts.URL+"/alice/demo.git/info/refs?service=git-upload-pack", nil)
	req.Header.Set("Authorization", "Bearer "+aliceToken)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(res.Body)
		t.Fatalf("status = %d; want 200 (upload-pack/clone must never be gated). body=%s", res.StatusCode, b)
	}
}
