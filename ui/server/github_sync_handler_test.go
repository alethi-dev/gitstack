package server_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/ulid"
	"github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// seedSyncFixture builds a server with the GitHubSyncNow seam wired to
// syncFn, an owner "alice" with a session, and a seeded alice/site repo.
// Returns the test server URL, the options, the session id, and the bare path.
func seedSyncFixture(t *testing.T, syncFn func(ctx context.Context, ns, name string) error) (string, server.Options, string, string) {
	t.Helper()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.GitHubSyncNow = syncFn
	})
	uid, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{
		ULID:      uid,
		Handle:    "alice",
		CreatedAt: "2026-05-22T00:00:00Z",
	}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	bare := testutil.MustRegisterRepo(t, opts, "alice", "site", uid)
	seedReadmeRepo(t, bare)
	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{
		UserULID:  uid,
		CSRFToken: "csrf-alice",
		ExpiresAt: time.Now().Add(time.Hour),
	})
	return hs.URL, opts, sid, bare
}

func linkRepoToGitHub(t *testing.T, opts server.Options, ns, name string) {
	t.Helper()
	if err := opts.Repos.SetGitHubLink(context.Background(), ns, name, registry.GitHubLink{
		Owner:          "acme",
		Repo:           "site",
		InstallationID: 99,
	}); err != nil {
		t.Fatalf("SetGitHubLink: %v", err)
	}
}

func getRepoHome(t *testing.T, base, path, sid string) string {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, base+path, nil)
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: status %d", path, resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	return string(body)
}

// TestRepoHomeCommitShaLinksToCommitPage verifies the branch bar's commit hash
// is a link to the commit detail page (it used to be inert text, unlike the
// hashes on the commits changelog).
func TestRepoHomeCommitShaLinksToCommitPage(t *testing.T) {
	t.Parallel()
	base, _, sid, bare := seedSyncFixture(t, nil)

	out, err := exec.Command("git", "-C", bare, "rev-parse", "main").Output()
	if err != nil {
		t.Fatalf("rev-parse main: %v", err)
	}
	sha := strings.TrimSpace(string(out))

	html := getRepoHome(t, base, "/alice/site", sid)
	want := fmt.Sprintf(`href="/alice/site/commit/%s" title="view commit">%s</a>`, sha, sha[:7])
	if !strings.Contains(html, want) {
		t.Fatalf("repo home is missing the commit detail link %q", want)
	}
}

// TestRepoHomeSyncButtonVisibility: the "Sync GitHub" button renders only when
// the repo has a GitHub link AND the sync seam is wired; the notice renders
// only from the two known redirect outcomes.
func TestRepoHomeSyncButtonVisibility(t *testing.T) {
	t.Parallel()
	syncFn := func(ctx context.Context, ns, name string) error { return nil }
	base, opts, sid, _ := seedSyncFixture(t, syncFn)

	if html := getRepoHome(t, base, "/alice/site", sid); strings.Contains(html, `data-testid="github-sync-now"`) {
		t.Fatal("sync button rendered for a repo with no GitHub link")
	}

	linkRepoToGitHub(t, opts, "alice", "site")
	html := getRepoHome(t, base, "/alice/site", sid)
	if !strings.Contains(html, `data-testid="github-sync-now"`) {
		t.Fatal("sync button missing for a linked repo with the seam wired")
	}
	if !strings.Contains(html, `aria-describedby="github-sync-tip"`) || !strings.Contains(html, "Nothing is pushed to GitHub.") {
		t.Fatal("sync button's hover description missing")
	}
	if strings.Contains(html, `data-testid="github-sync-notice"`) {
		t.Fatal("sync notice rendered without a ?github_sync= outcome")
	}

	html = getRepoHome(t, base, "/alice/site?github_sync=ok", sid)
	if !strings.Contains(html, `data-testid="github-sync-notice"`) || !strings.Contains(html, "GitHub sync finished") {
		t.Fatal("ok notice missing after ?github_sync=ok")
	}
	if !strings.Contains(html, "data-github-sync-notice-close") {
		t.Fatal("ok notice has no close button")
	}
	html = getRepoHome(t, base, "/alice/site?github_sync=failed", sid)
	if !strings.Contains(html, "GitHub sync failed") {
		t.Fatal("failed notice missing after ?github_sync=failed")
	}
	if html := getRepoHome(t, base, "/alice/site?github_sync=bogus", sid); strings.Contains(html, `data-testid="github-sync-notice"`) {
		t.Fatal("notice rendered for an unknown ?github_sync= value")
	}
}

// TestRepoHomeSyncButtonHiddenWithoutSeam: a linked repo on a server without
// inbound sync wired (GitHubSyncNow nil) hides the button.
func TestRepoHomeSyncButtonHiddenWithoutSeam(t *testing.T) {
	t.Parallel()
	base, opts, sid, _ := seedSyncFixture(t, nil)
	linkRepoToGitHub(t, opts, "alice", "site")
	if html := getRepoHome(t, base, "/alice/site", sid); strings.Contains(html, `data-testid="github-sync-now"`) {
		t.Fatal("sync button rendered with no GitHubSyncNow seam wired")
	}
}

// TestRepoGitHubSyncPost drives the POST endpoint: it calls the seam and
// answers htmx with an HX-Redirect back to the repo page carrying the outcome.
func TestRepoGitHubSyncPost(t *testing.T) {
	t.Parallel()
	var gotNS, gotName string
	syncErr := error(nil)
	syncFn := func(ctx context.Context, ns, name string) error {
		gotNS, gotName = ns, name
		return syncErr
	}
	base, opts, sid, _ := seedSyncFixture(t, syncFn)
	linkRepoToGitHub(t, opts, "alice", "site")

	resp, _ := postForm(t, base, "/alice/site/github/sync", sid, "csrf-alice", nil, true)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", resp.StatusCode)
	}
	if loc := resp.Header.Get("HX-Redirect"); loc != "/alice/site?github_sync=ok" {
		t.Fatalf("HX-Redirect = %q, want ok outcome", loc)
	}
	if gotNS != "alice" || gotName != "site" {
		t.Fatalf("seam called with %s/%s", gotNS, gotName)
	}

	syncErr = errors.New("github said no")
	resp, _ = postForm(t, base, "/alice/site/github/sync", sid, "csrf-alice", nil, true)
	if loc := resp.Header.Get("HX-Redirect"); loc != "/alice/site?github_sync=failed" {
		t.Fatalf("HX-Redirect = %q, want failed outcome", loc)
	}
}

// TestRepoGitHubSyncPostUnlinked404s: the endpoint 404s for a repo without a
// GitHub link, so the URL is not a probe for the feature on ordinary repos.
func TestRepoGitHubSyncPostUnlinked404s(t *testing.T) {
	t.Parallel()
	called := false
	base, _, sid, _ := seedSyncFixture(t, func(ctx context.Context, ns, name string) error {
		called = true
		return nil
	})
	resp, _ := postForm(t, base, "/alice/site/github/sync", sid, "csrf-alice", nil, true)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", resp.StatusCode)
	}
	if called {
		t.Fatal("seam called for an unlinked repo")
	}
}
