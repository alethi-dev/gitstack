package login

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/clierr"
)

// scopedSelf answers GET /api/v1/tokens/self as the server does for a
// scoped token, and fails the test on /me or /devices, which refuse one.
func scopedSelf(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/tokens/self" {
			t.Errorf("whoami with a scoped token called %s", r.URL.Path)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer gst_abc" {
			t.Errorf("Authorization = %q", got)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GS_TOKEN", "gst_abc")
	t.Setenv("GS_SERVER", srv.URL)
	return srv
}

const selfBody = `{"token":{"id":"01JTOK","name":"upstream sync","repo":"alice/dotfiles","repo_id":"r1",
"scopes":["read","push"],"branches":["sync-upstream"],"agent":true,"created_at":"2026-12-25T10:00:00Z",
"expires_at":"2027-03-25T10:00:00Z","expired":false,"last_used_at":"","last_used_ip":""},
"user":{"ulid":"01JUSER","handle":"alice"}}`

func TestStatusScopedToken(t *testing.T) {
	scopedSelf(t, http.StatusOK, selfBody)
	var out bytes.Buffer
	if err := Status(&out, false); err != nil {
		t.Fatalf("Status: %v", err)
	}
	for _, want := range []string{
		"Signed in as alice (ulid: 01JUSER) with a scoped token",
		"Token:       upstream sync (01JTOK)",
		"Repo:        alice/dotfiles",
		"Scopes:      read, push",
		"Push:        sync-upstream",
		"Expires:     2027-03-25\n",
		"(via GS_TOKEN)",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output missing %q:\n%s", want, out.String())
		}
	}
}

func TestStatusScopedTokenJSON(t *testing.T) {
	srv := scopedSelf(t, http.StatusOK, selfBody)
	var out bytes.Buffer
	if err := Status(&out, true); err != nil {
		t.Fatalf("Status: %v", err)
	}
	var got WhoAmI
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out.String())
	}
	if got.Handle != "alice" || got.ULID != "01JUSER" || got.Server != srv.URL || got.Token == nil {
		t.Fatalf("whoami = %+v", got)
	}
	if got.Token.Repo != "alice/dotfiles" || strings.Join(got.Token.Branches, ",") != "sync-upstream" || got.Token.ExpiresAt != "2027-03-25T10:00:00Z" {
		t.Errorf("token = %+v", *got.Token)
	}
}

func TestStatusScopedTokenExpired(t *testing.T) {
	scopedSelf(t, http.StatusUnauthorized, `{"error":{"code":"token_expired","message":"this token expired on 2027-03-24; make a new one"}}`)
	var out bytes.Buffer
	err := Status(&out, true)
	d := clierr.Describe(err)
	if d.Code != "token_expired" || d.Message != "this token expired on 2027-03-24" || !strings.Contains(d.Hint, "gs token create") {
		t.Errorf("error = %+v", d)
	}
}

func TestStatusScopedTokenRevoked(t *testing.T) {
	scopedSelf(t, http.StatusUnauthorized, `{"error":{"code":"unauthorized","message":"unauthorized"}}`)
	var out bytes.Buffer
	err := Status(&out, false)
	d := clierr.Describe(err)
	if d.Code != clierr.CodeTokenRejected || !strings.Contains(d.Message, "revoked") || !clierr.IsReported(err) {
		t.Errorf("error = %+v (reported %v)", d, clierr.IsReported(err))
	}
	if !strings.Contains(out.String(), "a scoped token, but /api/v1/tokens/self failed") {
		t.Errorf("output = %q", out.String())
	}
}
