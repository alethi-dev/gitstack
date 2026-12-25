package httpapi

import (
	"context"
	"encoding/json"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/connect/githubissues"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/issues"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// fakePRProvider is a minimal githubinbound.WriteBackProvider for the PR
// write-back handler tests. It records the last merge method so the handler's
// allow-list / default-squash behaviour can be asserted.
type fakePRProvider struct {
	lastMergeMethod       string
	lastCommitTitle       string
	lastCommitMessage     string
	lastHeadSHA           string
	mergeSHA              string
	mergeErr              error
	lastReviewReplyTo     int64
	lastReviewReplyBody   string
	lastReviewCommentBody string
	lastPRCommentBody     string
	lastInline            struct {
		commit, path, side string
		line               int
	}
	lastReview      githubapp.PRReviewInput
	lastReviewToken string
	reviewErr       error
	// onReview runs inside CreatePRReview, as if something happened while
	// GitHub was being asked.
	onReview func()
}

func (f *fakePRProvider) CreateIssueComment(context.Context, registry.GitHubLink, int, string, string) (githubapp.GitHubIssueComment, error) {
	return githubapp.GitHubIssueComment{}, nil
}
func (f *fakePRProvider) CreateIssue(context.Context, registry.GitHubLink, string, string, []string, string) (githubapp.GitHubIssue, error) {
	return githubapp.GitHubIssue{}, nil
}

func (f *fakePRProvider) SetIssueState(context.Context, registry.GitHubLink, int, string, string, string) (githubapp.GitHubIssue, error) {
	return githubapp.GitHubIssue{}, nil
}
func (f *fakePRProvider) CreatePRComment(_ context.Context, _ registry.GitHubLink, n int, body, _ string) (githubapp.GitHubIssueComment, error) {
	f.lastPRCommentBody = body
	return githubapp.GitHubIssueComment{ID: 777, IssueNumber: n, Body: body}, nil
}
func (f *fakePRProvider) MergePR(_ context.Context, _ registry.GitHubLink, _ int, headSHA, mergeMethod, commitTitle, commitMessage, _ string) (string, error) {
	f.lastMergeMethod = mergeMethod
	f.lastCommitTitle = commitTitle
	f.lastCommitMessage = commitMessage
	f.lastHeadSHA = headSHA
	if f.mergeErr != nil {
		return "", f.mergeErr
	}
	return f.mergeSHA, nil
}
func (f *fakePRProvider) ClosePR(_ context.Context, _ registry.GitHubLink, n int, _ string) (githubapp.GitHubPullRequest, error) {
	return githubapp.GitHubPullRequest{Number: n, State: "closed"}, nil
}
func (f *fakePRProvider) CreatePRReviewCommentReply(_ context.Context, _ registry.GitHubLink, n int, inReplyToID int64, body, _ string) (githubapp.GitHubPRReviewComment, error) {
	f.lastReviewReplyTo = inReplyToID
	f.lastReviewReplyBody = body
	return githubapp.GitHubPRReviewComment{ID: 901, PRNumber: n, InReplyToID: inReplyToID, Body: body}, nil
}
func (f *fakePRProvider) CreatePRReviewComment(_ context.Context, _ registry.GitHubLink, n int, body, commitID, path string, line int, side, _ string) (githubapp.GitHubPRReviewComment, error) {
	f.lastReviewCommentBody = body
	f.lastInline.commit, f.lastInline.path, f.lastInline.side, f.lastInline.line = commitID, path, side, line
	return githubapp.GitHubPRReviewComment{ID: 902, PRNumber: n, Body: body, Path: path, Line: line, Side: side, CommitSHA: commitID}, nil
}

func (f *fakePRProvider) CreatePRReview(_ context.Context, _ registry.GitHubLink, n int, in githubapp.PRReviewInput, actingToken string) (githubapp.GitHubPRReview, error) {
	f.lastReview = in
	f.lastReviewToken = actingToken
	if f.onReview != nil {
		f.onReview()
	}
	if f.reviewErr != nil {
		return githubapp.GitHubPRReview{}, f.reviewErr
	}
	state := "APPROVED"
	if in.Event == githubapp.PRReviewRequestChanges {
		state = "CHANGES_REQUESTED"
	}
	return githubapp.GitHubPRReview{ID: 7001, PRNumber: n, State: state, Body: in.Body, AuthorLogin: "rootgh",
		AuthorID: 42, CommitSHA: in.CommitID, SubmittedAt: "2026-06-15T09:00:00Z"}, nil
}

// newPRWriteBackServer wires a server with an admin user (token=adminToken),
// a shared database so the registry + inbound stores resolve FKs, an inbound
// PostgresStore, and a WriteBack backed by the supplied fake provider.
func newPRWriteBackServer(t *testing.T, prov githubinbound.WriteBackProvider) (*Server, *httptest.Server, *githubinbound.PostgresStore) {
	t.Helper()
	dir := repocachetest.Root(t)
	sqlDB := dbtest.Open(t)

	adminUID, _ := ulid.New()
	admin := users.User{ULID: adminUID, Handle: "root", DisplayName: "root", IsAdmin: true, CreatedAt: time.Now().UTC().Format(time.RFC3339)}
	us := users.NewPostgresStore(sqlDB)
	if err := us.Add(context.Background(), admin); err != nil {
		t.Fatal(err)
	}

	rps := registry.NewPostgresStore(sqlDB)
	cfg := &config.Config{Listen: "127.0.0.1:0", RepoRoot: dir}
	sess := sessions.NewStore(nil)
	ds := devices.NewPostgresStore(sqlDB)
	devULID, _ := ulid.New()
	if err := ds.Create(context.Background(), devices.Device{
		ULID: devULID, UserULID: adminUID, Name: "root-device",
		TokenHash: auth.HashToken("test-token"), CreatedAt: admin.CreatedAt,
	}); err != nil {
		t.Fatal(err)
	}
	srv, err := New(cfg, "test-token", us, rps, sess, ds, nil)
	if err != nil {
		t.Fatal(err)
	}
	serverDBs.Store(srv, sqlDB)
	srv.WithAdminDB(sqlDB) // share the DB so plan owner-resolution sees users/orgs

	store := githubinbound.NewPostgresStore(sqlDB)
	wb := githubinbound.NewWriteBack(prov, store)
	srv.WithGitHubInbound(store, wb, nil, "topsecret")
	ints := integrations.NewStore(sqlDB, sqlDB, "test-secret")
	srv.WithIntegrations(ints)
	srv.WithIssues(issues.New(sqlDB, sqlDB, ints, connect.Trackers{githubissues.Kind: githubissues.Tracker{Issues: store, Write: wb}}))

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return srv, ts, store
}

func TestPRMergeMethodDisabled(t *testing.T) {
	t.Parallel()
	prov := &fakePRProvider{mergeSHA: "m999"}
	srv, ts, store := newPRWriteBackServer(t, prov)
	mustCreateRepo(t, srv, "root", "site")
	// Only merge-commit is allowed; squash is disabled.
	if err := srv.repos.SetGitHubLink(context.Background(), "root", "site", registry.GitHubLink{
		Owner: "root", Repo: "site", RepoID: 4242, InstallationID: 9,
		AllowMergeCommit: true, AllowSquashMerge: false, AllowRebaseMerge: false,
	}); err != nil {
		t.Fatalf("SetGitHubLink: %v", err)
	}
	// Seed a PR-synced projection row pointing at review R1. The upsert query
	// intentionally does not write review_id (that's materializer-owned), so
	// link it explicitly via SetPullRequestReviewID.
	if err := store.UpsertPullRequest(context.Background(), githubinbound.PullRequest{
		Namespace: "root", Name: "site", Number: 12, State: "open", Title: "wip",
		CreatedAt: "2026-06-13T00:00:00Z", UpdatedAt: "2026-06-13T00:00:00Z",
	}); err != nil {
		t.Fatalf("seed pr: %v", err)
	}
	if err := store.SetPullRequestReviewID(context.Background(), "root", "site", 12, "R1"); err != nil {
		t.Fatalf("link review: %v", err)
	}

	// Default method (squash) is disabled → 409 merge_method_disabled, provider untouched.
	res := authedPost(t, ts.URL+"/api/v1/repos/root/site/reviews/R1/pr/merge", `{}`)
	if res.StatusCode != http.StatusConflict {
		t.Fatalf("disabled-default status = %d; want 409", res.StatusCode)
	}
	var body struct {
		Error struct{ Code string } `json:"error"`
	}
	_ = json.NewDecoder(res.Body).Decode(&body)
	if body.Error.Code != "merge_method_disabled" {
		t.Errorf("code = %q; want merge_method_disabled", body.Error.Code)
	}
	if prov.lastMergeMethod != "" {
		t.Errorf("provider should not be called when method disabled, got %q", prov.lastMergeMethod)
	}

	// A merge commit is refused even though GitHub allows it: GitStack
	// keeps history linear and merges by squash or rebase only.
	res = authedPost(t, ts.URL+"/api/v1/repos/root/site/reviews/R1/pr/merge", `{"merge_method":"merge"}`)
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("merge-commit status = %d; want 400", res.StatusCode)
	}
	body.Error.Code = ""
	_ = json.NewDecoder(res.Body).Decode(&body)
	if body.Error.Code != "merge_kind_removed" {
		t.Errorf("code = %q; want merge_kind_removed", body.Error.Code)
	}
	if prov.lastMergeMethod != "" {
		t.Errorf("provider should not be called for a merge commit, got %q", prov.lastMergeMethod)
	}
}

// Once GitHub allows rebase, a rebase merge of a pull request whose
// review may land succeeds and reaches the provider.
func TestPRMergeRebaseReachesProvider(t *testing.T) {
	t.Parallel()
	f := newPRCLAFixture(t, "")
	prov, srv, ts := f.wb, f.srv, f.ts
	prov.mergeSHA = "m999"
	if err := srv.repos.SetGitHubLink(context.Background(), "root", "site", registry.GitHubLink{
		Owner: "root", Repo: "site", RepoID: 4242, InstallationID: 9,
		AllowMergeCommit: true, AllowRebaseMerge: true,
	}); err != nil {
		t.Fatalf("SetGitHubLink: %v", err)
	}
	res := authedPost(t, ts.URL+"/api/v1/repos/root/site/reviews/R1/pr/merge", `{"merge_method":"rebase"}`)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("allowed status = %d; want 200", res.StatusCode)
	}
	var ok struct {
		SHA string `json:"sha"`
	}
	_ = json.NewDecoder(res.Body).Decode(&ok)
	if ok.SHA != "m999" {
		t.Errorf("sha = %q; want m999", ok.SHA)
	}
	if prov.lastMergeMethod != "rebase" {
		t.Errorf("provider merge method = %q; want rebase", prov.lastMergeMethod)
	}
}

func TestPRMergeNotPRSynced(t *testing.T) {
	t.Parallel()
	prov := &fakePRProvider{}
	srv, ts, _ := newPRWriteBackServer(t, prov)
	mustCreateRepo(t, srv, "root", "site")
	if err := srv.repos.SetGitHubLink(context.Background(), "root", "site", registry.GitHubLink{
		Owner: "root", Repo: "site", RepoID: 4242, InstallationID: 9, AllowSquashMerge: true,
	}); err != nil {
		t.Fatalf("SetGitHubLink: %v", err)
	}
	// No PR row seeded → review R1 isn't PR-synced → 404 not_found.
	res := authedPost(t, ts.URL+"/api/v1/repos/root/site/reviews/R1/pr/merge", `{"merge_method":"squash"}`)
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d; want 404", res.StatusCode)
	}
}

func TestParseReviewCommentID(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in     string
		want   int64
		wantOK bool
	}{
		{"gh-rc-555", 555, true},
		{"gh-rc-1", 1, true},
		{"gh-conv-9", 0, false},
		{"gh-rev-9", 0, false},
		{"01ULIDNATIVE", 0, false},
		{"gh-rc-", 0, false},
		{"gh-rc-0", 0, false},
		{"gh-rc--3", 0, false},
		{"gh-rc-abc", 0, false},
	}
	for _, c := range cases {
		got, ok := parseReviewCommentID(c.in)
		if ok != c.wantOK || got != c.want {
			t.Errorf("parseReviewCommentID(%q) = (%d,%v); want (%d,%v)", c.in, got, ok, c.want, c.wantOK)
		}
	}
}

func TestReviewCommentExists(t *testing.T) {
	t.Parallel()
	cmts := []githubinbound.PRReviewComment{{GitHubID: 555}, {GitHubID: 777}}
	if !reviewCommentExists(cmts, 555) {
		t.Error("555 should exist")
	}
	if reviewCommentExists(cmts, 999) {
		t.Error("999 should not exist")
	}
}

func seedPRSyncedRepo(t *testing.T, srv *Server, store *githubinbound.PostgresStore, prNumber int, reviewID string) {
	t.Helper()
	mustCreateRepo(t, srv, "root", "site")
	if err := srv.repos.SetGitHubLink(context.Background(), "root", "site", registry.GitHubLink{
		Owner: "root", Repo: "site", RepoID: 4242, InstallationID: 9,
		AllowSquashMerge: true,
	}); err != nil {
		t.Fatalf("SetGitHubLink: %v", err)
	}
	if err := store.UpsertPullRequest(context.Background(), githubinbound.PullRequest{
		Namespace: "root", Name: "site", Number: prNumber, State: "open", Title: "wip",
		CreatedAt: "2026-06-13T00:00:00Z", UpdatedAt: "2026-06-13T00:00:00Z",
	}); err != nil {
		t.Fatalf("seed pr: %v", err)
	}
	if err := store.SetPullRequestReviewID(context.Background(), "root", "site", prNumber, reviewID); err != nil {
		t.Fatalf("link review: %v", err)
	}
}

// TestPRCommentAllowedOnFreePlan proves writing back to GitHub is on every
// plan: with enforcement on and a free namespace, posting a PR comment back to
// GitHub goes through.
func TestPRCommentAllowedOnFreePlan(t *testing.T) {
	t.Parallel()
	prov := &fakePRProvider{}
	srv, ts, store := newPRWriteBackServer(t, prov)
	seedPRSyncedRepo(t, srv, store, 12, "R1")
	enforcePlans(t, srv) // namespace "root" has no row → free → sync still allowed

	res := authedPost(t, ts.URL+"/api/v1/repos/root/site/reviews/R1/pr/comment", `{"body":"hi"}`)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; want 200 (free tier includes two-way sync)", res.StatusCode)
	}

	// A Pro namespace behaves the same.
	if err := srv.plans.Set(context.Background(), "root", plans.TierPro); err != nil {
		t.Fatalf("set pro: %v", err)
	}
	res = authedPost(t, ts.URL+"/api/v1/repos/root/site/reviews/R1/pr/comment", `{"body":"hi"}`)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("pro status = %d; want 200", res.StatusCode)
	}
}

func TestPRInlineComment(t *testing.T) {
	t.Parallel()
	prov := &fakePRProvider{}
	srv, ts, store := newPRWriteBackServer(t, prov)
	seedPRSyncedRepo(t, srv, store, 12, "R1")

	res := authedPost(t, ts.URL+"/api/v1/repos/root/site/reviews/R1/pr/inline-comment",
		`{"commit_id":"abc123","path":"foo/bar.go","line":42,"body":"nit: rename this"}`)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; want 200", res.StatusCode)
	}
	if prov.lastReviewCommentBody != "nit: rename this" {
		t.Errorf("lastReviewCommentBody = %q; want %q", prov.lastReviewCommentBody, "nit: rename this")
	}
}

func TestPRInlineCommentBadRequest(t *testing.T) {
	t.Parallel()
	prov := &fakePRProvider{}
	srv, ts, store := newPRWriteBackServer(t, prov)
	seedPRSyncedRepo(t, srv, store, 12, "R1")

	base := ts.URL + "/api/v1/repos/root/site/reviews/R1/pr/inline-comment"
	cases := []struct {
		name string
		body string
	}{
		{"missing commit_id", `{"path":"foo/bar.go","line":42,"body":"x"}`},
		{"missing path", `{"commit_id":"abc123","line":42,"body":"x"}`},
		{"non-positive line", `{"commit_id":"abc123","path":"foo/bar.go","line":0,"body":"x"}`},
		{"empty body", `{"commit_id":"abc123","path":"foo/bar.go","line":42,"body":""}`},
		{"invalid side", `{"commit_id":"abc123","path":"foo/bar.go","line":42,"side":"MIDDLE","body":"x"}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res := authedPost(t, base, c.body)
			if res.StatusCode != http.StatusBadRequest {
				t.Fatalf("status = %d; want 400", res.StatusCode)
			}
		})
	}
	if prov.lastReviewCommentBody != "" {
		t.Errorf("provider should not be called on a bad request, got body %q", prov.lastReviewCommentBody)
	}
}

func TestPRReply(t *testing.T) {
	t.Parallel()
	prov := &fakePRProvider{}
	srv, ts, store := newPRWriteBackServer(t, prov)
	seedPRSyncedRepo(t, srv, store, 12, "R1")

	// Seed a review comment row so the existence check passes.
	if err := store.UpsertPRReviewComment(context.Background(), githubinbound.PRReviewComment{
		Namespace: "root", Name: "site", PRNumber: 12, GitHubID: 555,
		CommitSHA: "abc123", Path: "foo/bar.go", Line: 42, Side: "RIGHT", Body: "original",
		CreatedAt: "2026-06-13T00:00:00Z", UpdatedAt: "2026-06-13T00:00:00Z",
	}); err != nil {
		t.Fatalf("seed review comment: %v", err)
	}

	res := authedPost(t, ts.URL+"/api/v1/repos/root/site/reviews/R1/pr/reply",
		`{"root_id":"gh-rc-555","body":"agreed"}`)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; want 200", res.StatusCode)
	}
	if prov.lastReviewReplyTo != 555 {
		t.Errorf("lastReviewReplyTo = %d; want 555", prov.lastReviewReplyTo)
	}
	if prov.lastReviewReplyBody != "agreed" {
		t.Errorf("lastReviewReplyBody = %q; want agreed", prov.lastReviewReplyBody)
	}
}

func TestPRReplyNotFound(t *testing.T) {
	t.Parallel()
	prov := &fakePRProvider{}
	srv, ts, store := newPRWriteBackServer(t, prov)
	seedPRSyncedRepo(t, srv, store, 12, "R1")
	// No review comment seeded → 404.
	res := authedPost(t, ts.URL+"/api/v1/repos/root/site/reviews/R1/pr/reply",
		`{"root_id":"gh-rc-999","body":"oops"}`)
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d; want 404", res.StatusCode)
	}
}
