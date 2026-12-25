package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	server "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// TestReviewPRCommentsEndpoint covers the read-only JSON endpoint the diff
// viewer GETs to refresh a PR-synced review's mirrored comments in place
// (instead of full-page reloading) after a write-back. The endpoint reads the
// PR + comments straight from the inbound store, so no git review is needed —
// just a readable repo and a seeded PR pointer.
func TestReviewPRCommentsEndpoint(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	issueStore, hs := newPRSyncedServer(t)
	ns, name := "acme", "site"

	// Seed a conversation comment + an inline review comment.
	const when = "2026-06-15T00:00:00Z"
	if err := issueStore.UpsertComment(ctx, githubinbound.IssueComment{
		Namespace: ns, Name: name, GitHubID: 700, IssueNumber: 12,
		Body: "hello conversation", AuthorLogin: "octo", CreatedAt: when, UpdatedAt: when,
	}); err != nil {
		t.Fatalf("UpsertComment: %v", err)
	}
	if err := issueStore.UpsertPRReviewComment(ctx, githubinbound.PRReviewComment{
		Namespace: ns, Name: name, GitHubID: 800, PRNumber: 12,
		Path: "main.go", Line: 10, Side: "RIGHT", Body: "inline note",
		AuthorLogin: "octo", CreatedAt: when, UpdatedAt: when,
	}); err != nil {
		t.Fatalf("UpsertPRReviewComment: %v", err)
	}
	// GitHub's LEFT side is the PR diff's base: a removed line.
	if err := issueStore.UpsertPRReviewComment(ctx, githubinbound.PRReviewComment{
		Namespace: ns, Name: name, GitHubID: 801, PRNumber: 12,
		Path: "main.go", Line: 4, Side: "LEFT", Body: "removed note",
		AuthorLogin: "octo", CreatedAt: when, UpdatedAt: when,
	}); err != nil {
		t.Fatalf("UpsertPRReviewComment: %v", err)
	}

	resp, err := http.Get(hs.URL + "/acme/site/reviews/R5/pr-comments")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Fatalf("content-type = %q; want application/json", ct)
	}
	var comments []aggregate.Comment
	if err := json.NewDecoder(resp.Body).Decode(&comments); err != nil {
		t.Fatalf("decode: %v", err)
	}

	var sawConv, sawInline bool
	for _, c := range comments {
		if strings.HasPrefix(c.CommentID, "gh-conv-") && c.BodyHTML != "" {
			sawConv = true
		}
		if strings.HasPrefix(c.CommentID, "gh-rc-") && c.BodyHTML != "" {
			sawInline = true
		}
	}
	for _, c := range comments {
		switch c.CommentID {
		case "gh-rc-800":
			if c.Anchor.IsOld() || c.Display == nil || c.Display.Side != "" {
				t.Errorf("RIGHT comment = %+v / %+v; want the new side", c.Anchor, c.Display)
			}
		case "gh-rc-801":
			if !c.Anchor.IsOld() || c.Display == nil || c.Display.Side != "old" || c.Display.StartLine != 4 {
				t.Errorf("LEFT comment = %+v / %+v; want old line 4", c.Anchor, c.Display)
			}
		}
	}
	if !sawConv || !sawInline {
		t.Fatalf("missing rendered comments: conv=%v inline=%v; got %+v", sawConv, sawInline, comments)
	}

	// The body digest ETag turns an unchanged refetch into a 304.
	etag := resp.Header.Get("ETag")
	if etag == "" {
		t.Fatal("missing ETag")
	}
	req, err := http.NewRequest(http.MethodGet, hs.URL+"/acme/site/reviews/R5/pr-comments", nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("If-None-Match", etag)
	resp304, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("conditional GET: %v", err)
	}
	resp304.Body.Close()
	if resp304.StatusCode != http.StatusNotModified {
		t.Fatalf("conditional status = %d; want 304", resp304.StatusCode)
	}

	// A new comment changes the ETag, so the same conditional GET gets the list.
	if err := issueStore.UpsertComment(ctx, githubinbound.IssueComment{
		Namespace: ns, Name: name, GitHubID: 701, IssueNumber: 12,
		Body: "second", AuthorLogin: "octo", CreatedAt: when, UpdatedAt: when,
	}); err != nil {
		t.Fatalf("UpsertComment: %v", err)
	}
	respNew, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("conditional GET after change: %v", err)
	}
	respNew.Body.Close()
	if respNew.StatusCode != http.StatusOK || respNew.Header.Get("ETag") == etag {
		t.Fatalf("after change: status = %d etag = %q; want 200 with a new ETag", respNew.StatusCode, respNew.Header.Get("ETag"))
	}

	// An unknown review id is not PR-synced → 404.
	resp2, err := http.Get(hs.URL + "/acme/site/reviews/NOPE/pr-comments")
	if err != nil {
		t.Fatalf("GET unknown: %v", err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown review status = %d; want 404", resp2.StatusCode)
	}
}

// TestReviewPRCommentsChronological pins the review-wide comment order: formal
// reviews and conversation comments come from separate GitHub lists, but the
// diff viewer renders roots in array order, so the projection must interleave
// them by time rather than emitting one kind after the other.
func TestReviewPRCommentsChronological(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	issueStore, hs := newPRSyncedServer(t)
	ns, name := "acme", "site"

	for _, c := range []githubinbound.IssueComment{
		{GitHubID: 701, Body: "first", CreatedAt: "2026-06-15T01:00:00Z"},
		{GitHubID: 702, Body: "third", CreatedAt: "2026-06-15T03:00:00Z"},
	} {
		c.Namespace, c.Name, c.IssueNumber, c.AuthorLogin, c.UpdatedAt = ns, name, 12, "octo", c.CreatedAt
		if err := issueStore.UpsertComment(ctx, c); err != nil {
			t.Fatalf("UpsertComment: %v", err)
		}
	}
	if err := issueStore.UpsertPRReview(ctx, githubinbound.PRReview{
		Namespace: ns, Name: name, GitHubID: 900, PRNumber: 12, State: "approved",
		AuthorLogin: "octo", SubmittedAt: "2026-06-15T02:00:00Z", UpdatedAt: "2026-06-15T02:00:00Z",
	}); err != nil {
		t.Fatalf("UpsertPRReview: %v", err)
	}

	resp, err := http.Get(hs.URL + "/acme/site/reviews/R5/pr-comments")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer resp.Body.Close()
	var comments []aggregate.Comment
	if err := json.NewDecoder(resp.Body).Decode(&comments); err != nil {
		t.Fatalf("decode: %v", err)
	}
	var got []string
	for _, c := range comments {
		got = append(got, c.CommentID)
	}
	want := []string{"gh-conv-701", "gh-rev-900", "gh-conv-702"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("order = %v; want %v", got, want)
	}
}

// newPRSyncedServer starts a UI server over a public acme/site repo whose R5
// mirrors GitHub PR #12, and returns the inbound store to seed comments into.
// The pr-comments endpoint reads the PR + comments straight from that store,
// so no git review is needed.
func newPRSyncedServer(t *testing.T) (*githubinbound.PostgresStore, *httptest.Server) {
	t.Helper()
	ctx := context.Background()
	issueDB := dbtest.Open(t)
	issueStore := githubinbound.NewPostgresStore(issueDB)

	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.Issues = issueStore
	})

	// Public repo so an anonymous GET passes the read gate (no auth harness).
	ns, name := "acme", "site"
	bare := testutil.RepoPath(t, opts, ns, name)
	if err := os.MkdirAll(filepath.Dir(bare), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if out, err := exec.Command("git", "init", "--bare", bare).CombinedOutput(); err != nil {
		t.Fatalf("git init --bare: %v\n%s", err, out)
	}
	if err := opts.Repos.Create(ctx, registry.Repo{
		ID:        repotest.ID(ns, name),
		Namespace: ns, Name: name,
		CreatedAt:  time.Now().UTC().Format(time.RFC3339),
		Visibility: registry.VisibilityPublic,
	}); err != nil {
		t.Fatalf("Repos.Create: %v", err)
	}
	// The inbound store lives on its own DB; gh_pull_requests FKs to
	// repos(namespace,name) there, so seed the repo row in that DB too.
	if err := registry.NewPostgresStore(issueDB).Create(ctx, registry.Repo{
		ID:        repotest.ID(ns, name),
		Namespace: ns, Name: name,
		CreatedAt:  time.Now().UTC().Format(time.RFC3339),
		Visibility: registry.VisibilityPublic,
	}); err != nil {
		t.Fatalf("issueDB Repos.Create: %v", err)
	}

	const when = "2026-06-15T00:00:00Z"
	if err := issueStore.UpsertPullRequest(ctx, githubinbound.PullRequest{
		Namespace: ns, Name: name, Number: 12, State: "open", Title: "t",
		CreatedAt: when, UpdatedAt: when,
	}); err != nil {
		t.Fatalf("UpsertPullRequest: %v", err)
	}
	if err := issueStore.SetPullRequestReviewID(ctx, ns, name, 12, "R5"); err != nil {
		t.Fatalf("SetPullRequestReviewID: %v", err)
	}
	return issueStore, hs
}
