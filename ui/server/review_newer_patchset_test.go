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
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// A push made while a review page is open reaches the page as the header's
// live refresh: the header re-fetches the page pinned to the patchset it
// shows and swaps itself and the bar's compare control. That response must
// say a newer patchset exists (the header link, the count, the Latest link)
// while still describing the viewed patchset, since Land sends its tip.
func TestReviewPageRefreshShowsNewerPatchset(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	uid, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{ULID: uid, Handle: "alice", CreatedAt: "2026-05-22T00:00:00Z"}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	bare := testutil.MustRegisterRepo(t, opts, "alice", "site", uid)
	seedReadmeRepo(t, bare)
	seedOpenReview(t, bare, "alice/site", "feature", "R1", "feature review", uid)
	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{UserULID: uid, CSRFToken: "csrf-fixture-token", ExpiresAt: time.Now().Add(time.Hour)})
	get := func(path string, htmx bool) string {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, hs.URL+path, nil)
		req.AddCookie(&http.Cookie{Name: "gs_session", Value: sid})
		if htmx {
			req.Header.Set("HX-Request", "true")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d\n%s", path, resp.StatusCode, body)
		}
		return string(body)
	}

	page := get("/alice/site/reviews/R1", false)
	for _, want := range []string{
		`hx-get="/alice/site/reviews/R1/1?base=`,
		`hx-select-oob="#rv-rail-stack:innerHTML,#rv-compare,#rv-sticky"`,
		`id="rv-compare"`,
		`Patch 1 of 1`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page missing %q", want)
		}
	}
	if strings.Contains(page, `data-testid="review-newer-patchset"`) {
		t.Error("page on the latest patchset links to a newer one")
	}

	rev, _, err := storetest.LoadReview(context.Background(), bare, "R1")
	if err != nil {
		t.Fatalf("LoadReview: %v", err)
	}
	ps1 := rev.Patchsets[0]
	ps2 := ps1
	ps2.Num, ps2.Kind, ps2.BranchPushID = 2, store.PatchsetKindForcePush, "p2"
	ps2.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	if err := storetest.AppendPatchset(context.Background(), bare, "R1", ps2); err != nil {
		t.Fatalf("AppendPatchset: %v", err)
	}

	refresh := get("/alice/site/reviews/R1/1?base=", true)
	for _, want := range []string{
		// Still the viewed patchset.
		`Patch 1 of 2`,
		// The way to the newer one: the header's notice, the bar's Latest
		// link, and the patch list row.
		`data-testid="review-newer-patchset">Go to patch 2</a>`,
		`data-testid="review-latest-link"`,
		`href="/alice/site/reviews/R1/1?base=`,
	} {
		if !strings.Contains(refresh, want) {
			t.Errorf("refresh missing %q", want)
		}
	}
	if !strings.Contains(refresh, `href="/alice/site/reviews/R1" data-testid="review-newer-patchset"`) {
		t.Error("header's newer-patchset link does not point at the bare review URL")
	}
}
