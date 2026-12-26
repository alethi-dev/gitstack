package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/server/identity/scopedtokens"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// scopedRepo is newWriteRepo's alice/demo (alice owns it, bob and eve
// write) with the scoped token store wired.
type scopedRepo struct {
	*charRepo
	tokens *scopedtokens.Store
	eve    users.User
}

func newScopedRepo(t *testing.T) *scopedRepo {
	t.Helper()
	c, eve := newWriteRepo(t)
	st := scopedtokens.NewStore(c.db, c.db)
	c.srv.WithScopedTokens(st)
	c.srv.WithAdminDB(c.db)
	return &scopedRepo{charRepo: c, tokens: st, eve: eve}
}

// mint makes a token for user on ns/name pushing branches (read only
// when there are none), expiring in a day.
func (f *scopedRepo) mint(t *testing.T, user users.User, ns, name string, branches ...string) (string, scopedtokens.Token) {
	t.Helper()
	spec := scopedtokens.Spec{Branches: branches}
	if len(branches) > 0 {
		spec.Scopes = []string{scopedtokens.ScopePush}
	}
	plain, tok, err := f.tokens.Create(context.Background(), user.ULID, repotest.ID(ns, name), "test", spec, time.Now().Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	return plain, tok
}

// call sends method path (from the server root) with body under the
// bearer tok and returns the status, the error code and the parsed body.
func (f *scopedRepo) call(t *testing.T, tok, method, path, body string) (int, string, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(method, f.ts.URL+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tok)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	var parsed map[string]any
	_ = json.Unmarshal(raw, &parsed)
	code := ""
	if e, ok := parsed["error"].(map[string]any); ok {
		code, _ = e["code"].(string)
	} else if c, ok := parsed["error"].(string); ok {
		code = c
	}
	return res.StatusCode, code, parsed
}

// auditRows counts the audit rows of action on target.
func (f *scopedRepo) auditRows(t *testing.T, action, target string) int {
	t.Helper()
	var n int
	if err := f.db.QueryRow(`SELECT count(*) FROM admin_audit WHERE action = $1 AND target_id = $2`, action, target).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A scoped token signs in as its user, flagged as an agent, with its
// principal on the request; it reaches only the admitted paths.
func TestScopedTokenAuthenticates(t *testing.T) {
	t.Parallel()
	f := newScopedRepo(t)
	plain, tok := f.mint(t, f.bob, "alice", "demo", "sync-*")

	var got *http.Request
	h := f.srv.auth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = r }))
	req := httptest.NewRequest("GET", "/api/v1/repos/alice/demo/reviews", nil)
	req.Header.Set("Authorization", "Bearer "+plain)
	h.ServeHTTP(httptest.NewRecorder(), req)
	if got == nil {
		t.Fatal("the request was refused")
	}
	if u := ctxUser(got); u == nil || u.ULID != f.bob.ULID {
		t.Errorf("user = %+v, want bob", u)
	}
	if !AgentToken(got.Context()) {
		t.Error("a scoped token's request is not flagged as an agent's")
	}
	if p, ok := scopedOf(got); !ok || p.Token.ID != tok.ID {
		t.Errorf("principal = %+v, %v", p, ok)
	}
	if after, _, _ := f.tokens.Get(context.Background(), tok.ID); after.LastUsedAt == "" || after.LastUsedIP == "" {
		t.Errorf("last use not recorded: %+v", after)
	}
}

// Outside the admitted paths a scoped token is refused before any route:
// the account routes, the event stream, land, LGTM, settings.
func TestScopedTokenRefusedOutsideAdmittedPaths(t *testing.T) {
	t.Parallel()
	f := newScopedRepo(t)
	f.charStack(t, f.bob.ULID, 1, "")
	plain, _ := f.mint(t, f.bob, "alice", "demo", "feat")
	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/v1/me"},
		{"GET", "/api/v1/devices"},
		{"DELETE", "/api/v1/devices/01J000000000000000000000ZZ"},
		{"GET", "/api/v1/tokens"},
		{"POST", "/api/v1/tokens"},
		{"GET", "/api/v1/repos"},
		{"GET", "/api/v1/repos/alice/demo/events?repo=1"},
		{"GET", "/api/v1/me/events"},
		{"POST", "/api/v1/repos/alice/demo/reviews/R1/land"},
		{"POST", "/api/v1/repos/alice/demo/reviews/land_stack"},
		{"POST", "/api/v1/repos/alice/demo/reviews/R1/submit"},
		{"POST", "/api/v1/repos/alice/demo/reviews/R1/lgtm_stack"},
		{"POST", "/api/v1/repos/alice/demo/reviews/R1/automerge"},
		{"POST", "/api/v1/repos/alice/demo/reviews/R1/rebase"},
		{"POST", "/api/v1/repos/alice/demo/commits"},
		{"PATCH", "/api/v1/repos/alice/demo"},
		{"DELETE", "/api/v1/repos/alice/demo"},
		{"POST", "/api/v1/repos/alice/demo/collaborators"},
		{"GET", "/api/v1/admin/status"},
		{"GET", "/api/v1/repos/alice/demo/reviews/R1/../../../../../me"},
		{"GET", "/settings"},
	} {
		status, code, _ := f.call(t, plain, tc.method, tc.path, "{}")
		if status != http.StatusForbidden || code != "token_scope" {
			t.Errorf("%s %s = %d %s, want 403 token_scope", tc.method, tc.path, status, code)
		}
	}
}

// An expired token is refused with token_expired and audited once; an
// unknown or revoked one, or one whose user is disabled, as any unknown
// credential is.
func TestScopedTokenLifecycle(t *testing.T) {
	t.Parallel()
	f := newScopedRepo(t)
	ctx := context.Background()
	const path = "/api/v1/repos/alice/demo"

	plain, tok := f.mint(t, f.bob, "alice", "demo")
	if status, _, _ := f.call(t, plain, "GET", path, ""); status != 200 {
		t.Fatalf("a fresh token = %d, want 200", status)
	}
	if err := f.tokens.Delete(ctx, tok.ID); err != nil {
		t.Fatal(err)
	}
	if status, _, _ := f.call(t, plain, "GET", path, ""); status != http.StatusUnauthorized {
		t.Errorf("a revoked token = %d, want 401 at once", status)
	}
	if status, _, _ := f.call(t, scopedtokens.Prefix+"not-a-token", "GET", path, ""); status != http.StatusUnauthorized {
		t.Errorf("an unknown token = %d, want 401", status)
	}
	// On git, a revoked or unknown token gets a 403 that says so, which git
	// prints, where a 401 would only print "Authentication failed".
	for _, tk := range []string{plain, scopedtokens.Prefix + "not-a-token"} {
		req, _ := http.NewRequest("GET", f.ts.URL+"/alice/demo.git/info/refs?service=git-upload-pack", nil)
		req.SetBasicAuth("x", tk)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if want := "gs-token-scope: this token is not valid: it was revoked, or it does not exist"; res.StatusCode != http.StatusForbidden || !strings.HasPrefix(string(raw), want) {
			t.Errorf("a revoked or unknown token's fetch = %d %q, want 403 %q", res.StatusCode, raw, want)
		}
	}

	expired, etok, err := f.tokens.Create(ctx, f.bob.ULID, repotest.ID("alice", "demo"), "old", scopedtokens.Spec{}, time.Now().Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		status, code, body := f.call(t, expired, "GET", path, "")
		if status != http.StatusUnauthorized || code != "token_expired" {
			t.Errorf("an expired token = %d %s, want 401 token_expired", status, code)
		}
		if msg, _ := body["error"].(map[string]any)["message"].(string); !strings.Contains(msg, etok.Expires().Format("2006-01-02")) {
			t.Errorf("message %q does not name the expiry date", msg)
		}
	}
	// On git, a 403 whose plain-text body git shows, never a 401.
	req, _ := http.NewRequest("GET", f.ts.URL+"/alice/demo.git/info/refs?service=git-upload-pack", nil)
	req.SetBasicAuth("x", expired)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if want := "gs-token-scope: this token expired on " + etok.Expires().Format("2006-01-02"); res.StatusCode != http.StatusForbidden || !strings.HasPrefix(string(raw), want) {
		t.Errorf("an expired token's fetch = %d %q, want 403 %q", res.StatusCode, raw, want)
	}
	if n := f.auditRows(t, "token.expired_use", etok.ID); n != 1 {
		t.Errorf("token.expired_use rows = %d, want 1 for two uses within the hour", n)
	}

	eveTok, _ := f.mint(t, f.eve, "alice", "demo")
	disabled := true
	if _, err := f.srv.users.SetAccess(ctx, f.eve.ULID, users.AccessChange{Disabled: &disabled}); err != nil {
		t.Fatal(err)
	}
	if status, _, _ := f.call(t, eveTok, "GET", path, ""); status != http.StatusUnauthorized {
		t.Errorf("a disabled user's token = %d, want 401", status)
	}
}

func TestScopedAdmits(t *testing.T) {
	for _, tc := range []struct {
		method, path string
		ok           bool
	}{
		{"GET", "/alice/demo.git/info/refs?service=git-upload-pack", true},
		{"GET", "/alice/demo.git/info/refs?service=git-receive-pack", true},
		{"POST", "/alice/demo.git/git-upload-pack", true},
		{"POST", "/alice/demo.git/git-receive-pack", true},
		{"GET", "/api/v1/repos/alice/demo", true},
		{"GET", "/api/v1/repos/alice/demo/reviews?branch=sync&status=open", true},
		{"GET", "/api/v1/repos/alice/demo/branches/sync/manifest", true},
		{"GET", "/api/v1/tokens/self", true},
		{"POST", "/api/v1/repos/alice/demo/reviews", true},
		{"POST", "/api/v1/repos/alice/demo/branches/sync%2Fx/description", true},
		{"POST", "/api/v1/repos/alice/demo/reviews/R12/abandon", true},
		{"POST", "/api/v1/repos/alice/demo/reviews/R12/retitle", true},
		{"GET", "/api/v1/repos/alice/demo/events", false},
		{"GET", "/api/v1/repos", false},
		{"GET", "/api/v1/tokens", false},
		{"POST", "/api/v1/repos/alice/demo/reviews/R12/split", false},
		{"POST", "/api/v1/repos/alice/demo/reviews/R12/abandon_stack", false},
		{"POST", "/api/v1/repos/alice/demo/reviews/merge_adjacent", false},
		{"DELETE", "/api/v1/repos/alice/demo/reviews/R12/reviewers/x", false},
		{"GET", "/api/v1/repos/alice/demo/../other", false},
		{"GET", "/api/v1/repos/alice/demo/./reviews", false},
		{"GET", "/api/v1/repos/alice//demo", false},
		{"GET", "/alice/demo", false},
		// An encoded slash past the repo's name stays in one segment: a
		// branch or file path gs escapes.
		{"GET", "/api/v1/repos/alice/demo/branches/bot%2Fgen/manifest", true},
		{"GET", "/api/v1/repos/alice/demo/tree/bot%2Fgen/src", true},
		// Anywhere else it could make a path read as another route.
		{"GET", "/api/v1/admin/feedback/x.git%2Finfo%2Frefs?service=git-upload-pack", false},
		{"POST", "/api/v1/admin/feedback/x.git%2Fgit-upload-pack", false},
		{"POST", "/alice/demo.git%2Fgit-receive-pack", false},
		{"GET", "/api/v1/repos/alice%2Fdemo/x/reviews", false},
		{"GET", "/api/v1/repos/alice/demo%2Fx/reviews", false},
		{"POST", "/api/v1/repos/alice%2Fdemo/x/reviews", false},
		{"GET", "/api/v1%2Frepos/alice/demo", false},
		// Git is its full route shape, not a suffix.
		{"GET", "/api/v1/admin/x.git/info/refs?service=git-upload-pack", false},
		{"POST", "/a/b/c.git/git-upload-pack", false},
		{"POST", "/alice/demo.git/info/refs", false},
	} {
		r := httptest.NewRequest(tc.method, "http://x"+tc.path, nil)
		if got := scopedAdmits(r); got != tc.ok {
			t.Errorf("%s %s admitted = %v, want %v", tc.method, tc.path, got, tc.ok)
		}
	}
}

// The prefixes a device token is kept clear of are the ones the auth
// middleware dispatches on.
func TestReservedTokenPrefixes(t *testing.T) {
	for _, p := range []string{scopedtokens.Prefix, integrations.TokenPrefix} {
		if !slices.Contains(auth.ReservedPrefixes, p) {
			t.Errorf("auth.ReservedPrefixes %v leaves out %q", auth.ReservedPrefixes, p)
		}
	}
}
