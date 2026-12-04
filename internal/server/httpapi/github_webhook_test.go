package httpapi

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// webhookSign computes the X-Hub-Signature-256 header value for a given secret and body.
func webhookSign(secret, body string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// newWebhookTestServer builds a fully wired server on a shared SQLite database
// so that the githubinbound.SQLiteStore (which has FK references to repos) and
// the registry.SQLiteStore live in the same file. Returns the *Server,
// *httptest.Server, *githubinbound.SQLiteStore, and the sqlDB for further setup.
func newWebhookTestServer(t *testing.T) (*Server, *httptest.Server, *githubinbound.SQLiteStore, *sql.DB) {
	t.Helper()
	dir := repocachetest.Root(t)
	sqlDB := dbtest.Open(t)

	// Seed the "acme" namespace owner.
	aUID, _ := ulid.New()
	acme := users.User{ULID: aUID, Handle: "acme", DisplayName: "Acme Corp", CreatedAt: time.Now().UTC().Format(time.RFC3339)}
	us := users.NewSQLiteStore(sqlDB)
	if err := us.Add(context.Background(), acme); err != nil {
		t.Fatal(err)
	}

	rps := registry.NewSQLiteStore(sqlDB)
	cfg := &config.Config{Listen: "127.0.0.1:0", RepoRoot: dir}
	sess := sessions.NewStore(nil)
	ds := seedDevicesForUsers(t, []users.User{acme}, sqlDB)
	srv, err := New(cfg, "test-token", us, rps, sess, ds, nil)
	if err != nil {
		t.Fatal(err)
	}

	// The inbound store must share the same database so FK (repos) resolves.
	store := githubinbound.NewSQLiteStore(sqlDB)

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return srv, ts, store, sqlDB
}

// TestGitHubWebhookInboundPipeline is an end-to-end proof of the inbound
// GitHub webhook pipeline:
//
//  1. A valid-signed issues/opened payload lands in the SQLite projection.
//  2. A bad-signed payload is rejected 401 and does NOT write to the store.
//  3. (Bonus) A valid-signed check_run payload lands in the projection.
func TestGitHubWebhookInboundPipeline(t *testing.T) {
	t.Parallel()
	const (
		webhookSecret = "topsecret"
		ghRepoID      = int64(4242)
		ns            = "acme"
		repoName      = "site"
		issueNumber   = 7
		checkSHA      = "deadbeef1234567890abcdef1234567890abcdef"
	)

	srv, ts, store, _ := newWebhookTestServer(t)

	// Create the bare repo on disk + registry row.
	mustCreateRepo(t, srv, ns, repoName)

	// Wire the GitHubLink so ByGitHubRepoID(4242) resolves to ("acme","site").
	if err := srv.repos.SetGitHubLink(context.Background(), ns, repoName, registry.GitHubLink{
		Owner:          "acme",
		Repo:           "site",
		RepoID:         ghRepoID,
		InstallationID: 9,
	}); err != nil {
		t.Fatalf("SetGitHubLink: %v", err)
	}

	// Wire the inbound store.
	srv.WithGitHubInbound(store, nil, nil, webhookSecret)
	srv.WithChecks(ghCheckReader{store})

	// ── Point 1: valid-signed issues/opened → 200 + projection written ───

	issuePayload := `{"action":"opened","issue":{"number":7,"id":1001,"title":"Bug","state":"open","html_url":"https://github.com/acme/site/issues/7","created_at":"2026-06-13T01:00:00Z","updated_at":"2026-06-13T02:00:00Z"},"repository":{"id":4242,"name":"site","owner":{"login":"acme"}},"installation":{"id":9}}`

	req, err := http.NewRequest(http.MethodPost, ts.URL+"/hooks/github", strings.NewReader(issuePayload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-GitHub-Event", "issues")
	req.Header.Set("X-Hub-Signature-256", webhookSign(webhookSecret, issuePayload))
	req.Header.Set("Content-Type", "application/json")

	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	respBody, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("valid webhook: status = %d; want 200; body: %s", res.StatusCode, respBody)
	}

	// Assert the issue landed in the projection.
	issue, ok, err := store.GetIssue(context.Background(), ns, repoName, issueNumber)
	if err != nil {
		t.Fatalf("GetIssue: %v", err)
	}
	if !ok {
		t.Fatal("issue not found in projection after valid webhook")
	}
	if issue.Title != "Bug" {
		t.Errorf("issue.Title = %q; want %q", issue.Title, "Bug")
	}
	if issue.Number != issueNumber {
		t.Errorf("issue.Number = %d; want %d", issue.Number, issueNumber)
	}

	// ── Point 2: bad signature → 401 + no projection write ───────────────

	issue2Payload := `{"action":"opened","issue":{"number":8,"id":1002,"title":"Ghost","state":"open","html_url":"https://github.com/acme/site/issues/8","created_at":"2026-06-13T03:00:00Z","updated_at":"2026-06-13T03:00:00Z"},"repository":{"id":4242,"name":"site","owner":{"login":"acme"}},"installation":{"id":9}}`

	req2, err := http.NewRequest(http.MethodPost, ts.URL+"/hooks/github", strings.NewReader(issue2Payload))
	if err != nil {
		t.Fatal(err)
	}
	req2.Header.Set("X-GitHub-Event", "issues")
	req2.Header.Set("X-Hub-Signature-256", "sha256=badhash")
	req2.Header.Set("Content-Type", "application/json")

	res2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, res2.Body)
	res2.Body.Close()
	if res2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bad-signature webhook: status = %d; want 401", res2.StatusCode)
	}

	// Confirm issue #8 (Ghost) was NOT written.
	_, ghostOK, err := store.GetIssue(context.Background(), ns, repoName, 8)
	if err != nil {
		t.Fatalf("GetIssue(ghost): %v", err)
	}
	if ghostOK {
		t.Error("bad-signature webhook should not have written issue #8 to projection")
	}

	// ── Point 4 (bonus): check_run completed/success → projection ─────────

	checkPayload := `{"action":"completed","check_run":{"id":5001,"name":"CI / build","head_sha":"` + checkSHA + `","status":"completed","conclusion":"success","html_url":"https://github.com/acme/site/runs/5001","started_at":"2026-06-13T01:00:00Z","completed_at":"2026-06-13T01:05:00Z"},"repository":{"id":4242,"name":"site","owner":{"login":"acme"}},"installation":{"id":9}}`

	req3, err := http.NewRequest(http.MethodPost, ts.URL+"/hooks/github", strings.NewReader(checkPayload))
	if err != nil {
		t.Fatal(err)
	}
	req3.Header.Set("X-GitHub-Event", "check_run")
	req3.Header.Set("X-Hub-Signature-256", webhookSign(webhookSecret, checkPayload))
	req3.Header.Set("Content-Type", "application/json")

	res3, err := http.DefaultClient.Do(req3)
	if err != nil {
		t.Fatal(err)
	}
	checkRespBody, _ := io.ReadAll(res3.Body)
	res3.Body.Close()
	if res3.StatusCode != http.StatusOK {
		t.Fatalf("check_run webhook: status = %d; want 200; body: %s", res3.StatusCode, checkRespBody)
	}

	// Confirm the check landed in the projection.
	checksMap, err := store.ChecksForCommits(context.Background(), ns, repoName, []string{checkSHA})
	if err != nil {
		t.Fatalf("ChecksForCommits: %v", err)
	}
	checks, found := checksMap[checkSHA]
	if !found || len(checks) == 0 {
		t.Fatalf("check_run not found in projection for SHA %s", checkSHA)
	}
	if checks[0].Conclusion != "success" {
		t.Errorf("check.Conclusion = %q; want %q", checks[0].Conclusion, "success")
	}
}

// TestGitHubWebhookAsyncQueue proves the production async path end to end: with a
// queue wired, a valid delivery returns 202 immediately and the background worker
// applies it to the projection shortly after.
func TestGitHubWebhookAsyncQueue(t *testing.T) {
	t.Parallel()
	const (
		webhookSecret = "topsecret"
		ghRepoID      = int64(4242)
		ns            = "acme"
		repoName      = "site"
		issueNumber   = 7
	)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv, ts, store, sqlDB := newWebhookTestServer(t)
	mustCreateRepo(t, srv, ns, repoName)
	if err := srv.repos.SetGitHubLink(ctx, ns, repoName, registry.GitHubLink{
		Owner: "acme", Repo: "site", RepoID: ghRepoID, InstallationID: 9,
	}); err != nil {
		t.Fatalf("SetGitHubLink: %v", err)
	}
	srv.WithGitHubInbound(store, nil, nil, webhookSecret)
	srv.WithChecks(ghCheckReader{store})
	srv.WithWebhookQueue(githubinbound.NewWebhookQueue(sqlDB))
	srv.WithJobs(jobs.NewLocal())
	srv.StartWebhookWorker(ctx)

	payload := `{"action":"opened","issue":{"number":7,"id":1001,"title":"Async","state":"open","html_url":"https://github.com/acme/site/issues/7","created_at":"2026-06-13T01:00:00Z","updated_at":"2026-06-13T02:00:00Z"},"repository":{"id":4242,"name":"site","owner":{"login":"acme"}},"installation":{"id":9}}`

	req, err := http.NewRequest(http.MethodPost, ts.URL+"/hooks/github", strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-GitHub-Event", "issues")
	req.Header.Set("X-GitHub-Delivery", "async-delivery-1")
	req.Header.Set("X-Hub-Signature-256", webhookSign(webhookSecret, payload))

	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("async webhook: status = %d; want 202", res.StatusCode)
	}

	// The worker applies the delivery shortly after the 202.
	deadline := time.Now().Add(3 * time.Second)
	for {
		_, ok, err := store.GetIssue(context.Background(), ns, repoName, issueNumber)
		if err != nil {
			t.Fatalf("GetIssue: %v", err)
		}
		if ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("worker did not apply the queued delivery within 3s")
		}
		time.Sleep(15 * time.Millisecond)
	}
}

// A delivery is applied only when it comes from the installation the repo
// is linked through: the same repository id from another installation, or
// from none, is acknowledged and dropped. Before the fix the repository id
// alone routed it.
func TestGitHubWebhookFromAnotherInstallationIsIgnored(t *testing.T) {
	t.Parallel()
	const webhookSecret = "topsecret"
	srv, ts, store, _ := newWebhookTestServer(t)
	mustCreateRepo(t, srv, "acme", "site")
	if err := srv.repos.SetGitHubLink(context.Background(), "acme", "site", registry.GitHubLink{
		Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9,
	}); err != nil {
		t.Fatalf("SetGitHubLink: %v", err)
	}
	srv.WithGitHubInbound(store, nil, nil, webhookSecret)
	post := func(number int, inst string) {
		t.Helper()
		payload := fmt.Sprintf(`{"action":"opened","issue":{"number":%d,"id":%d,"title":"t","state":"open","html_url":"https://github.com/acme/site/issues/%d","created_at":"2026-06-13T01:00:00Z","updated_at":"2026-06-13T02:00:00Z"},"repository":{"id":4242,"name":"site","owner":{"login":"acme"}}%s}`,
			number, 1000+number, number, inst)
		req, err := http.NewRequest(http.MethodPost, ts.URL+"/hooks/github", strings.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-GitHub-Event", "issues")
		req.Header.Set("X-Hub-Signature-256", webhookSign(webhookSecret, payload))
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, res.Body)
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("issue %d: status = %d; want 200", number, res.StatusCode)
		}
	}
	post(1, `,"installation":{"id":8}`)
	post(2, ``)
	post(3, `,"installation":{"id":9}`)
	for number, want := range map[int]bool{1: false, 2: false, 3: true} {
		_, ok, err := store.GetIssue(context.Background(), "acme", "site", number)
		if err != nil {
			t.Fatal(err)
		}
		if ok != want {
			t.Errorf("issue %d stored = %v; want %v", number, ok, want)
		}
	}
}
