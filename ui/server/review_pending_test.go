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

func TestReviewWithoutPatchsetsRendersPendingPushPage(t *testing.T) {
	t.Parallel()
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

	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{
		UserULID:  ownerID,
		CSRFToken: "csrf-fixture-token",
		ExpiresAt: time.Now().Add(time.Hour),
	})

	for _, path := range []string{"/tester/demo/reviews/R1", "/tester/demo/reviews/R1/1"} {
		req, _ := http.NewRequest(http.MethodGet, hs.URL+path, nil)
		req.AddCookie(&http.Cookie{Name: "gs_session", Value: sid})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status: %d\n%s", path, resp.StatusCode, body)
		}
		html := string(body)
		for _, want := range []string{
			`pending review`,
			`data-testid="review-pending-push"`,
			`No patchsets yet`,
			`Run <code>gs push</code>`,
		} {
			if !strings.Contains(html, want) {
				t.Errorf("GET %s missing %q\nbody:\n%s", path, want, html)
			}
		}
		if strings.Contains(html, `data-widget="diff-viewer"`) {
			t.Errorf("GET %s should not mount diff viewer before a patchset exists\nbody:\n%s", path, html)
		}
	}
}
