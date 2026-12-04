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

// TestRepoHomeLazyFragments serves the repo home's two lazy fragments from a
// real repo: the stack cards (out-of-band into each row's slot) and the
// branch switcher's full list.
func TestRepoHomeLazyFragments(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	uid, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{ULID: uid, Handle: "alice", DisplayName: "Alice", CreatedAt: "2026-05-22T00:00:00Z"}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	bare := testutil.MustRegisterRepo(t, opts, "alice", "site", uid)
	seedReadmeRepo(t, bare)
	seedOpenReview(t, bare, "alice/site", "feature", "R1", "feature-only review", uid)
	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{UserULID: uid, CSRFToken: "csrf-fixture-token", ExpiresAt: time.Now().Add(time.Hour)})

	get := func(path string) (int, string) {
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

	// The panel names the rows it shows; a branch it didn't name gets no card.
	if _, none := get("/alice/site/-/stack-cards?b=other"); strings.Contains(none, "stack-card-") {
		t.Errorf("stack-cards for an unnamed branch rendered a card:\n%s", none)
	}
	code, cards := get("/alice/site/-/stack-cards?b=feature")
	if code != http.StatusOK {
		t.Fatalf("stack-cards status = %d", code)
	}
	for _, want := range []string{
		`<div id="stack-card-616c6963652f736974653a66656174757265" hx-swap-oob="innerHTML">`, // hex("alice/site:feature")
		`>feature-only review</span>`,
		// The default policy needs no LGTM and nobody gave one: the card
		// must not call the review approved.
		`>No LGTM needed to land.</span>`,
	} {
		if !strings.Contains(cards, want) {
			t.Errorf("stack-cards missing %q\nbody:\n%s", want, cards)
		}
	}

	code, rows := get("/alice/site/-/repo-branch-menu?branch=main")
	if code != http.StatusOK {
		t.Fatalf("repo-branch-menu status = %d", code)
	}
	if !strings.Contains(rows, `href="/alice/site?branch=feature"`) || strings.Contains(rows, `href="/alice/site?branch=main"`) {
		t.Errorf("repo-branch-menu should list feature but not the current main\nbody:\n%s", rows)
	}

	if code, _ := get("/alice/site/-/repo-branch-menu?branch=nope"); code != http.StatusNotFound {
		t.Errorf("unknown branch status = %d; want 404", code)
	}
}
