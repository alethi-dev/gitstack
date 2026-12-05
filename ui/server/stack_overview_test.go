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
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/ulid"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/server/internal/fixtures"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// stackOverviewServer serves tester/demo with SeedBranchStackWithUncoveredTip
// (R1 and R2 open on "stack", one commit above R2) and returns a GET of a
// path as the owner.
func stackOverviewServer(t *testing.T) (bare string, get func(path string) htmltest.Node) {
	t.Helper()
	_, hs, opts := testutil.NewTestServer(t)
	ownerID, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{ULID: ownerID, Handle: "tester", CreatedAt: "2026-05-22T00:00:00Z"}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	bare = testutil.MustRegisterRepo(t, opts, "tester", "demo", ownerID)
	fixtures.SeedBranchStackWithUncoveredTip(t, bare)
	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{
		UserULID: ownerID, CSRFToken: "csrf-fixture-token", ExpiresAt: time.Now().Add(time.Hour),
	})
	return bare, func(path string) htmltest.Node {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, hs.URL+path, nil)
		req.AddCookie(&http.Cookie{Name: "gs_session", Value: sid})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: status %d\n%s", path, resp.StatusCode, body)
		}
		return htmltest.Parse(t, string(body))
	}
}

// TestStackOverviewListsReviewsWithStatusChips pins the stack overview: the
// review shell with the rail's Overview row current, one row per review
// with its status chip (the state its own page's header shows) and an empty
// card slot the island fills on hover, the uncovered commits, and the bar's
// one link to the review to look at next.
func TestStackOverviewListsReviewsWithStatusChips(t *testing.T) {
	t.Parallel()
	_, get := stackOverviewServer(t)
	doc := get("/tester/demo/branches/stack")

	doc.One(`main.c__rv[data-testid="stack-overview"]`)
	ov := doc.One(`#rv-rail-stack a.c__rv-ov.is-current[aria-current="page"]`)
	if href := ov.Attr("href"); href != "/tester/demo/branches/stack" {
		t.Errorf("overview row href = %q", href)
	}
	doc.AssertText(`[data-testid="stack-overview-header"] h1 .c__rv-tid`, "Stack")
	doc.AssertText(`[data-testid="stack-overview-header"] h1 .c__so-title`, "stack")
	doc.AssertText(`[data-testid="stack-overview-meta"] .c__so-branch b`, "stack")

	rows := doc.All(`[data-testid="stack-overview-row"]`)
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	for i, id := range []string{"R1", "R2"} {
		row := rows[i]
		if got := row.Attr("data-review-id"); got != id {
			t.Errorf("row %d = %s, want %s", i, got, id)
		}
		row.Assert(`a.c__so-link[href="/tester/demo/reviews/` + id + `"]`)
		// No LGTM yet: the chip reads Needs LGTM, as its review page's would.
		row.Assert(`button[data-testid="stack-overview-chip"][aria-describedby="so-card-` + id + `"] .c__rv-chip[data-review-chip="` + id + `"][data-state="need"]`)
		row.Assert(`.c__so-card#so-card-` + id + `[data-so-card="` + id + `"]:empty`)
	}
	doc.AssertText(`[data-testid="stack-overview-uncovered"] .id`, "Uncovered")
	doc.AssertText(`[data-testid="stack-overview-next"]`, "Review R1")

	doc.Assert(`[data-widget="stack-overview"][data-widget-id="so-1"]`)
	propsJSON := doc.One(`script#props-so-1`).Text()
	if want := `"reviews":[{"review_id":"R1","patchset":1},{"review_id":"R2","patchset":1}]`; !strings.Contains(propsJSON, want) {
		t.Errorf("island props = %s, want %s", propsJSON, want)
	}
}

// TestStackOverviewDescription pins the stack description on the overview:
// its heading titles the page, the rest renders under it, the rail names
// the Overview row with the heading as text, and only writers get the edit
// form.
func TestStackOverviewDescription(t *testing.T) {
	t.Parallel()
	bare, get := stackOverviewServer(t)
	if err := storetest.SetBranchDescription(context.Background(), bare, "stack", "# Greeting\n\nAuth **end to end**; lands bottom-up.", ""); err != nil {
		t.Fatalf("SetBranchDescription: %v", err)
	}
	doc := get("/tester/demo/branches/stack")
	doc.AssertText(`[data-testid="stack-overview-header"] h1 .c__so-title`, "Greeting")
	doc.AssertText(`[data-testid="stack-description"] strong`, "end to end")
	doc.AssertText(`#rv-rail-stack a.c__rv-ov .t`, "Greeting")
	doc.Assert(`[data-testid="stack-description-edit"]`)
	form := doc.One(`form[data-testid="stack-description-form"][hidden]`)
	form.Assert(`textarea[name="description"]`)
	if got := form.Attr("hx-post"); got != "/tester/demo/branches/stack/description" {
		t.Errorf("form hx-post = %q", got)
	}
}

// TestStackOverviewNoManifest pins the empty state for a branch with no
// review carved yet.
func TestStackOverviewNoManifest(t *testing.T) {
	t.Parallel()
	_, get := stackOverviewServer(t)
	doc := get("/tester/demo/branches/nothing-here")
	doc.AssertNone(`[data-testid="stack-overview-reviews"]`, `[data-testid="stack-overview-bar"]`, `[data-widget="stack-overview"]`)
	if !strings.Contains(doc.Text(), "No reviews yet") {
		t.Errorf("missing empty state")
	}
}
