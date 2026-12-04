package server_test

import (
	"context"
	"errors"
	"io"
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

// descriptionUpdateFixture builds a server with a writer session and a
// seeded repo (branches main + feature). Returns the base URL, bare repo
// path, session id, and user ULID.
func descriptionUpdateFixture(t *testing.T) (hsURL, bare, sid, uid string) {
	t.Helper()
	_, hs, opts := testutil.NewTestServer(t)

	u, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{
		ULID:        u,
		Handle:      "alice",
		DisplayName: "Alice",
		CreatedAt:   "2026-05-22T00:00:00Z",
	}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	b := testutil.MustRegisterRepo(t, opts, "alice", "site", u)
	seedReadmeRepo(t, b)

	s := randID(t)
	opts.Sessions.Put(context.Background(), s, sessions.Session{
		UserULID:  u,
		CSRFToken: "csrf-fixture-token",
		ExpiresAt: time.Now().Add(time.Hour),
	})
	return hs.URL, b, s, u
}

func postDescription(t *testing.T, hsURL, sid, branch, description string, htmx bool) *http.Response {
	t.Helper()
	form := url.Values{"description": {description}}
	req, _ := http.NewRequest(http.MethodPost,
		hsURL+"/alice/site/branches/"+url.PathEscape(branch)+"/description",
		strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if htmx {
		req.Header.Set("HX-Request", "true")
	}
	req.AddCookie(&http.Cookie{Name: "gs_session", Value: sid})
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST description: %v", err)
	}
	return resp
}

func TestBranchDescriptionUpdateHandlerSavesAndRedirects(t *testing.T) {
	t.Parallel()
	hsURL, bare, sid, uid := descriptionUpdateFixture(t)

	// htmx save → 204 + HX-Redirect back to the branch page.
	resp := postDescription(t, hsURL, sid, "feature", "Stack overview.", true)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", resp.StatusCode)
	}
	if loc := resp.Header.Get("HX-Redirect"); loc != "/alice/site/branches/feature" {
		t.Fatalf("HX-Redirect = %q, want /alice/site/branches/feature", loc)
	}
	d, _, err := storetest.LoadBranchDescription(context.Background(), bare, "feature")
	if err != nil {
		t.Fatalf("LoadBranchDescription: %v", err)
	}
	if d.Description != "Stack overview." || d.UpdatedBy != uid {
		t.Errorf("stored = %+v, want description %q by %s", d, "Stack overview.", uid)
	}

	// Non-htmx save → 303 to the branch page.
	resp2 := postDescription(t, hsURL, sid, "feature", "Revised overview.", false)
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", resp2.StatusCode)
	}
	if loc := resp2.Header.Get("Location"); loc != "/alice/site/branches/feature" {
		t.Fatalf("Location = %q, want /alice/site/branches/feature", loc)
	}
}

func TestBranchDescriptionUpdateHandlerUnknownBranch404(t *testing.T) {
	t.Parallel()
	hsURL, bare, sid, _ := descriptionUpdateFixture(t)

	resp := postDescription(t, hsURL, sid, "no-such-branch", "orphan text", true)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", resp.StatusCode)
	}
	// No orphan description ref may be minted for a nonexistent branch.
	if _, _, err := storetest.LoadBranchDescription(context.Background(), bare, "no-such-branch"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("LoadBranchDescription err = %v, want ErrNotFound", err)
	}
}

func TestBranchDescriptionUpdateHandlerEmptyClears(t *testing.T) {
	t.Parallel()
	hsURL, bare, sid, _ := descriptionUpdateFixture(t)

	if err := storetest.SetBranchDescription(context.Background(), bare, "feature", "existing text", ""); err != nil {
		t.Fatalf("seed description: %v", err)
	}
	resp := postDescription(t, hsURL, sid, "feature", "   ", true)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", resp.StatusCode)
	}
	if _, _, err := storetest.LoadBranchDescription(context.Background(), bare, "feature"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("LoadBranchDescription err = %v, want ErrNotFound after clear", err)
	}
}

func TestBranchDescriptionUpdateHandlerTooLong(t *testing.T) {
	t.Parallel()
	hsURL, bare, sid, _ := descriptionUpdateFixture(t)

	// Over the cap but under the MaxBytesReader bound → the explicit length
	// check rejects with 400.
	resp := postDescription(t, hsURL, sid, "feature", strings.Repeat("a", store.MaxDescriptionBytes+1), true)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", resp.StatusCode)
	}

	// Far over the body bound → MaxBytesReader stops the read → 413.
	resp2 := postDescription(t, hsURL, sid, "feature", strings.Repeat("a", 2*store.MaxDescriptionBytes), true)
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", resp2.StatusCode)
	}

	if _, _, err := storetest.LoadBranchDescription(context.Background(), bare, "feature"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("LoadBranchDescription err = %v, want ErrNotFound (nothing stored)", err)
	}
}

// A description Postgres cannot store (a NUL character, text that is not
// valid UTF-8) is a plain 400 naming what is wrong, and nothing is stored.
func TestBranchDescriptionUpdateHandlerRefusesUnstorableText(t *testing.T) {
	t.Parallel()
	hsURL, bare, sid, _ := descriptionUpdateFixture(t)
	for desc, want := range map[string]string{
		"why\x00": "description cannot contain a NUL character",
		"why\xff": "description is not valid UTF-8",
	} {
		resp := postDescription(t, hsURL, sid, "feature", desc, true)
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest || strings.TrimSpace(string(body)) != want {
			t.Errorf("%q: %d %q; want 400 %q", desc, resp.StatusCode, body, want)
		}
	}
	if _, _, err := storetest.LoadBranchDescription(context.Background(), bare, "feature"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("LoadBranchDescription err = %v, want ErrNotFound (nothing stored)", err)
	}
}
