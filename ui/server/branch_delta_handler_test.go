package server_test

import (
	"context"
	"net/http"
	"net/url"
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

func TestBranchDeltaReviewCreateHandler(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)

	uid, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{
		ULID:        uid,
		Handle:      "alice",
		DisplayName: "Alice",
		CreatedAt:   "2026-05-22T00:00:00Z",
	}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	bare := testutil.MustRegisterRepo(t, opts, "alice", "site", uid)
	seedReadmeRepo(t, bare)

	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{
		UserULID:  uid,
		CSRFToken: "csrf-fixture-token",
		ExpiresAt: time.Now().Add(time.Hour),
	})

	form := url.Values{"base": {"main"}, "compare": {"feature"}, "title": {"merge feature"}}
	req, _ := http.NewRequest(http.MethodPost, hs.URL+"/alice/site/reviews/from-branches", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.AddCookie(&http.Cookie{Name: "gs_session", Value: sid})

	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", resp.StatusCode)
	}
	loc := resp.Header.Get("HX-Redirect")
	if id, ok := strings.CutPrefix(loc, "/alice/site/reviews/"); !ok || id == "" || strings.Contains(id, "/") {
		t.Fatalf("HX-Redirect = %q, want /alice/site/reviews/<id>", loc)
	}

	reviews, err := storetest.ListReviews(context.Background(), bare, store.Filter{
		Repo: "alice/site", Branch: "feature", Status: store.StatusOpen,
	})
	if err != nil {
		t.Fatalf("ListReviews: %v", err)
	}
	if len(reviews) != 1 {
		t.Fatalf("open reviews on feature = %d, want 1", len(reviews))
	}
	if reviews[0].BaseBranch != "main" || reviews[0].Title != "merge feature" {
		t.Errorf("review = %+v, want BaseBranch=main Title=\"merge feature\"", reviews[0])
	}
}

func TestBranchDeltaReviewCreateHandlerConflictOnEmptyDelta(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	uid, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{ULID: uid, Handle: "alice", DisplayName: "Alice", CreatedAt: "2026-05-22T00:00:00Z"}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	bare := testutil.MustRegisterRepo(t, opts, "alice", "site", uid)
	seedReadmeRepo(t, bare)
	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{UserULID: uid, CSRFToken: "csrf-fixture-token", ExpiresAt: time.Now().Add(time.Hour)})

	// base=feature, compare=main → empty delta → 409.
	form := url.Values{"base": {"feature"}, "compare": {"main"}}
	req, _ := http.NewRequest(http.MethodPost, hs.URL+"/alice/site/reviews/from-branches", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: "gs_session", Value: sid})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("status = %d, want 409", resp.StatusCode)
	}
}
