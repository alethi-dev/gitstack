package server_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/ulid"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// newReviewFixture registers alice/site (main plus a feature branch one
// commit ahead) owned by alice and returns the bare path, alice's ULID, and
// a GET helper carrying her session.
func newReviewFixture(t *testing.T) (bare, uid string, get func(path string) (int, string)) {
	t.Helper()
	_, hs, opts := testutil.NewTestServer(t)
	uid, _ = ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{ULID: uid, Handle: "alice", DisplayName: "Alice", CreatedAt: "2026-05-22T00:00:00Z"}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	bare = testutil.MustRegisterRepo(t, opts, "alice", "site", uid)
	seedReadmeRepo(t, bare)
	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{UserULID: uid, CSRFToken: "csrf-fixture-token", ExpiresAt: time.Now().Add(time.Hour)})
	get = func(path string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, hs.URL+path, nil)
		req.AddCookie(&http.Cookie{Name: "gs_session", Value: sid})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}
	return bare, uid, get
}

func TestRepoHomeRendersNewReviewPopover(t *testing.T) {
	t.Parallel()
	_, _, get := newReviewFixture(t)
	_, html := get("/alice/site")
	for _, want := range []string{
		`data-testid="repo-new-review"`,
		`aria-label="New review from a branch"`,
		`hx-post="/alice/site/reviews/from-branches"`,
		`hx-get="/alice/site/reviews/from-branches/preview"`,
		`name="compare" value="feature" checked`,
		`name="base"`,
		`<option value="main" selected`,
		`placeholder="feature readme"`,
		`Only branches ahead of their base with no open stack.`,
		`data-copy-text="gs review create"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("repo home (owner) missing %q", want)
		}
	}
	// A two-branch list gets no filter.
	if strings.Contains(html, `data-list-filter`) {
		t.Errorf("repo home renders a filter for a two-branch list")
	}
}

func TestRepoHomeNewReviewPopoverEmptyWhenEveryBranchHasAStack(t *testing.T) {
	t.Parallel()
	bare, uid, get := newReviewFixture(t)
	seedOpenReview(t, bare, "alice/site", "feature", "R1", "feature review", uid)
	_, html := get("/alice/site")
	if !strings.Contains(html, `data-testid="repo-new-review"`) {
		t.Fatal("popover trigger missing")
	}
	if !strings.Contains(html, "No branches are ready.") {
		t.Error("empty state missing")
	}
	if strings.Contains(html, `name="compare"`) {
		t.Error("empty state still renders the branch form")
	}
}

func TestBranchDeltaPreviewHandler(t *testing.T) {
	t.Parallel()
	_, _, get := newReviewFixture(t)

	status, html := get("/alice/site/reviews/from-branches/preview?base=main&compare=feature&title=kept")
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200; body:\n%s", status, html)
	}
	for _, want := range []string{
		`id="new-review-stats" hx-swap-oob="true"`,
		`1 file`,
		`+1`,
		`-1`,
		`value="kept"`,
		`placeholder="feature readme"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("preview missing %q\nbody:\n%s", want, html)
		}
	}
	if strings.Contains(html, `data-testid="repo-new-review-problem"`) {
		t.Error("valid pair rendered a problem")
	}

	_, html = get("/alice/site/reviews/from-branches/preview?base=feature&compare=main")
	if !strings.Contains(html, "No commits to review against this base.") {
		t.Errorf("empty delta: missing problem\nbody:\n%s", html)
	}
	if !strings.Contains(html, "disabled") {
		t.Error("empty delta: Create is not disabled")
	}
}

func TestBranchDeltaPreviewHandlerRequiresSignIn(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	uid, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{ULID: uid, Handle: "alice", DisplayName: "Alice", CreatedAt: "2026-05-22T00:00:00Z"}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	seedReadmeRepo(t, testutil.MustRegisterRepo(t, opts, "alice", "site", uid))
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Get(hs.URL + "/alice/site/reviews/from-branches/preview?base=main&compare=feature")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatalf("anonymous preview status = 200, want a refusal")
	}
}
