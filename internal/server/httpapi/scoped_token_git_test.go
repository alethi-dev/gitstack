package httpapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// A scoped token fetches its repo; it reaches receive-pack only with push
// and a user who can write, and a refusal is a 403 with a plain-text
// reason, never a 401 that would make git's helpers erase the token.
func TestScopedTokenGitAdmission(t *testing.T) {
	t.Parallel()
	f := newScopedRepo(t)
	f.charStack(t, f.bob.ULID, 1, "")
	push, _ := f.mint(t, f.bob, "alice", "demo", "feat")
	readOnly, _ := f.mint(t, f.bob, "alice", "demo")
	git := func(tok, method, path string) (int, string) {
		req, _ := http.NewRequest(method, f.ts.URL+"/alice/demo.git"+path, strings.NewReader(""))
		req.SetBasicAuth("x", tok)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(body)
	}
	if status, body := git(readOnly, "GET", "/info/refs?service=git-upload-pack"); status != 200 {
		t.Errorf("fetch advertise = %d %s, want 200", status, body)
	}
	if status, body := git(push, "GET", "/info/refs?service=git-receive-pack"); status != 200 {
		t.Errorf("push advertise with push = %d %s, want 200", status, body)
	}
	for _, path := range []string{"/info/refs?service=git-receive-pack", "/git-receive-pack"} {
		method := "GET"
		if path == "/git-receive-pack" {
			method = "POST"
		}
		status, body := git(readOnly, method, path)
		if status != http.StatusForbidden || !strings.HasPrefix(body, "gs-token-scope: this token may only read alice/demo") {
			t.Errorf("read-only token %s %s = %d %q, want 403 gs-token-scope", method, path, status, body)
		}
	}
	if err := f.srv.repos.SetGrant(context.Background(), "alice", "demo", f.bob.ULID, registry.RoleRead, ""); err != nil {
		t.Fatal(err)
	}
	status, body := git(push, "GET", "/info/refs?service=git-receive-pack")
	if status != http.StatusForbidden || !strings.Contains(body, "no write access to alice/demo") {
		t.Errorf("push token of a reader = %d %q, want 403 naming the repo", status, body)
	}
}

// The token's id reaches the git side with the pusher, flagged as an
// agent; any other credential carries none.
func TestGitTransportRequestCarriesTheToken(t *testing.T) {
	t.Parallel()
	f := newScopedRepo(t)
	push, tok := f.mint(t, f.bob, "alice", "demo", "feat")
	var got, gotDevice *http.Request
	for _, tc := range []struct {
		cred string
		dst  **http.Request
	}{{push, &got}, {bobToken, &gotDevice}} {
		dst := tc.dst
		h := f.srv.auth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { *dst = r }))
		req := httptest.NewRequest("POST", "/alice/demo.git/git-receive-pack", nil)
		req.SetBasicAuth("x", tc.cred)
		h.ServeHTTP(httptest.NewRecorder(), req)
	}
	rec, _ := f.srv.repos.Get(context.Background(), "alice", "demo")
	tr := gitTransportRequest(got, rec, "git-receive-pack")
	if tr.ActorULID != f.bob.ULID || !tr.ActorAgent || tr.ActorToken != tok.ID {
		t.Errorf("scoped token transport request = %+v", tr)
	}
	if tr := gitTransportRequest(gotDevice, rec, "git-receive-pack"); tr.ActorToken != "" || tr.ActorAgent {
		t.Errorf("device token transport request = %+v; want no token, no agent", tr)
	}
}
