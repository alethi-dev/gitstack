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
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/ulid"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/prefetch"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// stacksFixture serves alice/site with one open stack (feature, R1), one
// landed (old, R2, still described), and one abandoned (junk, R3), and
// returns a GET helper
// signed in as alice.
func stacksFixture(t *testing.T) func(path string, header map[string]string) (int, http.Header, string) {
	t.Helper()
	_, hs, opts := testutil.NewTestServer(t)
	uid, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{ULID: uid, Handle: "alice", DisplayName: "Alice", CreatedAt: "2026-05-22T00:00:00Z"}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	bare := testutil.MustRegisterRepo(t, opts, "alice", "site", uid)
	seedReadmeRepo(t, bare)
	seedOpenReview(t, bare, "alice/site", "feature", "R1", "feature-only review", uid)
	seedClosedReview(t, bare, "old", "R2", "shipped work", uid, store.StatusLanded)
	seedClosedReview(t, bare, "junk", "R3", "dead end", uid, store.StatusAbandoned)
	// A landed stack's description lasts until its branch is deleted.
	if _, err := storetest.SaveBranchDescription(context.Background(), bare, &store.BranchDescription{
		Branch: "old", Description: "Shipped the old work.\n\nSecond paragraph.", UpdatedAt: "2026-05-20T00:00:00Z",
	}, ""); err != nil {
		t.Fatalf("SaveBranchDescription: %v", err)
	}

	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{UserULID: uid, CSRFToken: "csrf-fixture-token", ExpiresAt: time.Now().Add(time.Hour)})
	return func(path string, header map[string]string) (int, http.Header, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, hs.URL+path, nil)
		req.AddCookie(&http.Cookie{Name: "gs_session", Value: sid})
		for k, v := range header {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header, string(body)
	}
}

func seedClosedReview(t *testing.T, bare, branch, reviewID, title, authorULID, status string) {
	t.Helper()
	rv := &store.Review{
		ReviewID: reviewID, Repo: "alice/site", BranchName: branch, BaseBranch: "main",
		PositionInStack: 1, AuthorULID: authorULID, Title: title, Status: status,
		CreatedAt: "2026-05-20T00:00:00Z",
	}
	if status == store.StatusLanded {
		rv.LandedAt = "2026-05-21T00:00:00Z"
	} else {
		rv.AbandonedAt = "2026-05-21T00:00:00Z"
	}
	if _, err := storetest.SaveReview(context.Background(), bare, rv, ""); err != nil {
		t.Fatalf("SaveReview %s: %v", reviewID, err)
	}
}

func TestRepoStacksPage(t *testing.T) {
	t.Parallel()
	get := stacksFixture(t)

	status, hdr, html := get("/alice/site/stacks", nil)
	if status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	if got := hdr.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q; want no-store", got)
	}
	// A prefetch is left to ui/prefetch's short lifetime: only the click's
	// htmx request can reuse it, so Back still refetches.
	if _, hdr, _ := get("/alice/site/stacks", map[string]string{prefetch.Header: "1"}); hdr.Get("Cache-Control") == "no-store" {
		t.Error("a prefetch of the stacks page got no-store; the click could never reuse it")
	}
	htmltest.Parse(t, html).AssertText(`h1`, "Stacks")
	for _, want := range []string{
		`data-testid="stacks-row" data-branch="feature" data-state="open"`,
		`href="/alice/site/reviews/R1"`,
		`feature-only review`,
		// The owner lands without an LGTM and the repo has no check policy.
		`>Approved</span>`,
		// The page opens on All: every state together, no chips.
		`data-branch="old" data-state="landed"`,
		`data-branch="junk" data-state="abandoned"`,
		`href="/alice/site/stacks?state=open"`,
		`href="/alice/site/stacks?state=landed"`,
		`href="/alice/site/stacks?state=abandoned"`,
		`data-stacks-events="/api/v1/repos/alice/site/events?repo=1"`,
		`data-stacks-url="/alice/site/stacks"`,
		`hx-get="/alice/site/stacks?fragment=cards"`,
		`/static/stacks.js`,
		`>1-3 of 3 stacks<`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("page missing %q", want)
		}
	}
	if strings.Contains(html, `data-stacks-filter=`) {
		t.Errorf("all tab should have no open-stack chips")
	}

	// The Open tab narrows to open stacks; its chips offer the viewer's own.
	_, _, html = get("/alice/site/stacks?state=open", nil)
	for _, want := range []string{`data-branch="feature" data-state="open"`, `data-stacks-filter="review"`, `data-stacks-filter="ready"`, `>1-1 of 1 stack<`} {
		if !strings.Contains(html, want) {
			t.Errorf("open tab missing %q", want)
		}
	}
	for _, gone := range []string{`data-branch="old"`, `data-branch="junk"`} {
		if strings.Contains(html, gone) {
			t.Errorf("open tab lists a closed stack: %s", gone)
		}
	}

	_, _, html = get("/alice/site/stacks?state=landed", nil)
	if !strings.Contains(html, `data-branch="old" data-state="landed"`) || strings.Contains(html, `data-branch="feature"`) {
		t.Errorf("landed tab should list only old")
	}
	if strings.Contains(html, `data-stacks-filter=`) {
		t.Errorf("landed tab should have no open-stack chips")
	}

	// An R-id search finds its stack in the abandoned tab.
	_, _, html = get("/alice/site/stacks?state=abandoned&q=r3", nil)
	if !strings.Contains(html, `data-branch="junk" data-state="abandoned"`) || !strings.Contains(html, `>Abandoned</span>`) {
		t.Errorf("abandoned search for r3 should list junk")
	}
	_, _, html = get("/alice/site/stacks?q=nothing-matches", nil)
	if !strings.Contains(html, `No stack matches &#34;nothing-matches&#34;.`) {
		t.Errorf("empty search should say so")
	}
}

func TestRepoStacksFragments(t *testing.T) {
	t.Parallel()
	get := stacksFixture(t)

	// A table navigation gets the region plus the tabs and chips out of
	// band, not the page.
	status, _, html := get("/alice/site/stacks?state=open&filter=ready", map[string]string{"HX-Request": "true", "HX-Target": "stacks-list"})
	if status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	if strings.Contains(html, "<html") {
		t.Errorf("fragment rendered the whole page")
	}
	_, hdr, _ := get("/alice/site/stacks?state=all&filter=&q=&sort=updated", map[string]string{"HX-Request": "true", "HX-Target": "stacks-list"})
	if got := hdr.Get("HX-Replace-Url"); got != "/alice/site/stacks" {
		t.Errorf("form submit HX-Replace-Url = %q; want the short URL", got)
	}
	_, hdr, _ = get("/alice/site/stacks?filter=ready&state=open", map[string]string{"HX-Request": "true", "HX-Target": "stacks-list"})
	if got := hdr.Get("HX-Replace-Url"); got != "" {
		t.Errorf("chip link HX-Replace-Url = %q; want none, so its push stands", got)
	}
	htmltest.Parse(t, html).Assert(`#stacks-states[aria-label="Stack state"][hx-swap-oob="true"]`)
	for _, want := range []string{
		`id="stacks-list"`,
		`id="stacks-filters"`,
		`data-stacks-url="/alice/site/stacks?filter=ready&amp;state=open"`,
		`data-branch="feature"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("fragment missing %q", want)
		}
	}

	// The cards fragment fills the open rows' slots out of band.
	_, _, html = get("/alice/site/stacks?fragment=cards", nil)
	if !strings.Contains(html, `hx-swap-oob="innerHTML"`) || !strings.Contains(html, `feature-only review`) {
		t.Errorf("cards fragment = %s", html)
	}
}

// TestRepoStacksClosedCards pins that landed and abandoned rows get a card
// slot and a loader like open rows, and that the cards fragment fills them
// with the closed card: the outcome, each review's mark, where a landed
// stack landed, and a description that outlived the landing.
func TestRepoStacksClosedCards(t *testing.T) {
	t.Parallel()
	get := stacksFixture(t)
	for _, tc := range []struct{ state, branch, review, mark, outcome, summary string }{
		{"landed", "old", "R2", "landed", "Landed into main.", "Shipped the old work."},
		{"abandoned", "junk", "R3", "abandoned", "Abandoned without landing.", ""},
	} {
		_, _, html := get("/alice/site/stacks?state="+tc.state, nil)
		page := htmltest.Parse(t, html)
		page.Assert(`[data-testid="stacks-row"][data-branch="` + tc.branch + `"] [data-testid="stacks-card"]`)
		page.Assert(`[data-stack-cards-loader][hx-get="/alice/site/stacks?state=` + tc.state + `&fragment=cards"]`)

		_, _, html = get("/alice/site/stacks?state="+tc.state+"&fragment=cards", nil)
		card := htmltest.Parse(t, html).One(`[hx-swap-oob="innerHTML"] [data-stack-card="` + tc.branch + `"][data-stack-card-closed="` + tc.state + `"]`)
		card.AssertText(`[data-stack-card-review="`+tc.review+`"] .sr-only`, tc.mark)
		card.AssertText(`[data-stack-card-outcome]`, tc.outcome)
		card.AssertText(`[data-stack-card-branch]`, tc.branch)
		if tc.summary != "" {
			card.AssertText(`[data-stack-card-summary]`, tc.summary)
		} else {
			card.AssertNone(`[data-stack-card-summary]`)
		}
	}
}
