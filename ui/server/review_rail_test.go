package server_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	"github.com/alethi-dev/gitstack/internal/server/review/diffmap"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	"github.com/alethi-dev/gitstack/internal/ulid"
	"github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// The review page's rail is server HTML while comments change in the diff
// island, so the Comments section re-fetches itself from the rail fragment.
// The page wires that request, and the fragment answers with the section as
// the page would now render it: the new thread's link, the moved counts, and
// the Files section's comment pill out of band.
func TestReviewRailFragmentFollowsComments(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var extra []aggregate.Comment
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.ReviewAggregate = func(ctx context.Context, ns, name, reviewID, viewPatchset, filter, callerULID string) (*aggregate.Aggregate, string, checkpolicy.Result, error) {
			deps := aggregate.Deps{Repos: o.Repos, Users: o.Users, Reviews: local.New(o.RepoRoot)}
			agg, _, err := aggregate.GetReview(ctx, deps, ns, name, reviewID, viewPatchset, filter, callerULID)
			if err != nil {
				return nil, "", checkpolicy.Result{}, err
			}
			mu.Lock()
			agg.Comments = append(agg.Comments, extra...)
			mu.Unlock()
			return agg, "", checkpolicy.Result{}, nil
		}
	})
	uid, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{ULID: uid, Handle: "alice", CreatedAt: "2026-05-22T00:00:00Z"}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	bare := testutil.MustRegisterRepo(t, opts, "alice", "site", uid)
	seedReadmeRepo(t, bare)
	seedOpenReview(t, bare, "alice/site", "feature", "R1", "feature review", uid)
	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{UserULID: uid, CSRFToken: "csrf-fixture-token", ExpiresAt: time.Now().Add(time.Hour)})
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(path string, htmx bool) (int, http.Header, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, hs.URL+path, nil)
		req.AddCookie(&http.Cookie{Name: "gs_session", Value: sid})
		if htmx {
			req.Header.Set("HX-Request", "true")
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header, string(body)
	}

	status, _, page := get("/alice/site/reviews/R1/1", false)
	if status != http.StatusOK {
		t.Fatalf("page status = %d\n%s", status, page)
	}
	for _, want := range []string{
		`id="rv-rail-files"`,
		`hx-get="/alice/site/reviews/R1/1/rail`,
		`hx-trigger="gs-review-threads-changed from:body"`,
		`hx-swap="innerHTML"`,
		`hx-disinherit="*"`,
		`No comment threads.`,
		// The header, the Stack section and the bar's compare control
		// follow a stack change the same way, re-fetching this page.
		`id="rv-rail-stack"`,
		`hx-get="/alice/site/reviews/R1/1?base=`,
		`hx-trigger="gs-review-page-changed from:body"`,
		`hx-select="#rv-header"`,
		`hx-select-oob="#rv-rail-stack:innerHTML,#rv-compare,#rv-sticky"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page missing %q", want)
		}
	}

	mu.Lock()
	extra = []aggregate.Comment{
		{
			CommentID: "C-INLINE",
			ReviewID:  "R1",
			Author:    aggregate.Identity{Handle: "dev2"},
			Body:      "tighten this line",
			Anchor:    ops.Anchor{Kind: ops.AnchorLine, File: "README.md", StartLine: 3, EndLine: 3},
			Display:   &diffmap.DisplayPosition{Status: diffmap.StatusActive, File: "README.md", StartLine: 3, EndLine: 3},
		},
		{
			CommentID: "C-REVIEW",
			ReviewID:  "R1",
			Author:    aggregate.Identity{Handle: "alice"},
			Body:      "looks close",
			Anchor:    ops.Anchor{Kind: ops.AnchorReview},
			Thread:    aggregate.Thread{Resolved: true},
		},
	}
	mu.Unlock()

	status, hdr, frag := get("/alice/site/reviews/R1/1/rail", true)
	if status != http.StatusOK {
		t.Fatalf("rail status = %d\n%s", status, frag)
	}
	if got := hdr.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q; want no-store", got)
	}
	for _, want := range []string{
		`<span class="text-console-amber">1 open</span>`,
		`· 1 resolved`,
		`href="#comment-C-INLINE"`,
		`README.md:3`,
		`tighten this line`,
		`href="#comment-C-REVIEW"`,
		`hx-swap-oob="innerHTML:#rv-rail-files"`,
		`data-testid="file-list"`,
		`title="1 comments"`,
	} {
		if !strings.Contains(frag, want) {
			t.Errorf("rail fragment missing %q\n%s", want, frag)
		}
	}
	for _, unwanted := range []string{`<html`, `data-rail-section=`, `No comment threads.`} {
		if strings.Contains(frag, unwanted) {
			t.Errorf("rail fragment carries %q: it must be the sections' content only", unwanted)
		}
	}

	// A plain browser GET (no htmx) goes to the review page.
	status, hdr, _ = get("/alice/site/reviews/R1/1/rail", false)
	if status != http.StatusFound || hdr.Get("Location") != "/alice/site/reviews/R1/1" {
		t.Errorf("plain GET = %d to %q; want 302 to the review page", status, hdr.Get("Location"))
	}
	if status, _, _ := get("/alice/site/reviews/R1/9/rail", true); status != http.StatusNotFound {
		t.Errorf("unknown patchset status = %d; want 404", status)
	}
}
