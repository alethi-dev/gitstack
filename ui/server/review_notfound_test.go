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

// reviewNotFoundFixture serves tester/demo with one stored review (R1) and
// returns the server URL plus a signed-in owner session id.
func reviewNotFoundFixture(t *testing.T) (baseURL, sid string) {
	t.Helper()
	_, hs, opts := testutil.NewTestServer(t)
	ownerID, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{
		ULID:      ownerID,
		Handle:    "tester",
		CreatedAt: "2026-05-22T00:00:00Z",
	}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	bare := testutil.MustRegisterRepo(t, opts, "tester", "demo", ownerID)
	if _, err := storetest.SaveReview(context.Background(), bare, &store.Review{
		ReviewID:        "R1",
		Repo:            "tester/demo",
		BranchName:      "feature",
		BaseBranch:      "main",
		PositionInStack: 1,
		AuthorULID:      ownerID,
		Title:           "pending review",
		Status:          store.StatusOpen,
		CreatedAt:       "2026-05-22T00:00:00Z",
	}, ""); err != nil {
		t.Fatalf("SaveReview: %v", err)
	}
	sid = randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{
		UserULID:  ownerID,
		CSRFToken: "csrf-fixture-token",
		ExpiresAt: time.Now().Add(time.Hour),
	})
	return hs.URL, sid
}

func getNoRedirect(t *testing.T, url, sid string) (*http.Response, string) {
	t.Helper()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	req.AddCookie(&http.Cookie{Name: "gs_session", Value: sid})
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, string(body)
}

// TestReviewPagesMalformedIDRenderNotFound pins #294: a review id that is not
// R<n> (and a well-formed id with no stored review) renders the standard
// not-found page on both review page routes rather than a 500.
func TestReviewPagesMalformedIDRenderNotFound(t *testing.T) {
	t.Parallel()
	baseURL, sid := reviewNotFoundFixture(t)
	for _, path := range []string{
		"/tester/demo/reviews/abc",
		"/tester/demo/reviews/R",
		"/tester/demo/reviews/R-1",
		"/tester/demo/reviews/3x",
		"/tester/demo/reviews/R999",
		"/tester/demo/reviews/abc/1",
		"/tester/demo/reviews/R-1/1",
		"/tester/demo/reviews/R999/1",
	} {
		resp, body := getNoRedirect(t, baseURL+path, sid)
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s status = %d, want 404\n%s", path, resp.StatusCode, body)
			continue
		}
		if !strings.Contains(body, "This page is not in the stack") {
			t.Errorf("GET %s did not render the not-found page\n%s", path, body)
		}
	}
}

// TestReviewPagesBareNumberRedirectsToCanonicalID: the CLI accepts r3 and R3,
// so a bare number or lowercase id in the URL redirects to the canonical R<n>
// form, keeping the patchset segment and query string.
func TestReviewPagesBareNumberRedirectsToCanonicalID(t *testing.T) {
	t.Parallel()
	baseURL, sid := reviewNotFoundFixture(t)
	for path, want := range map[string]string{
		"/tester/demo/reviews/1":            "/tester/demo/reviews/R1",
		"/tester/demo/reviews/r1":           "/tester/demo/reviews/R1",
		"/tester/demo/reviews/3":            "/tester/demo/reviews/R3",
		"/tester/demo/reviews/1/2?base=abc": "/tester/demo/reviews/R1/2?base=abc",
		"/tester/demo/reviews/r1/1":         "/tester/demo/reviews/R1/1",
	} {
		resp, body := getNoRedirect(t, baseURL+path, sid)
		if resp.StatusCode != http.StatusFound {
			t.Errorf("GET %s status = %d, want 302\n%s", path, resp.StatusCode, body)
			continue
		}
		if got := resp.Header.Get("Location"); got != want {
			t.Errorf("GET %s Location = %q, want %q", path, got, want)
		}
	}
}
