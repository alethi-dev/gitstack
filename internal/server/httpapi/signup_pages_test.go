package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// signupGet drives GET path on ts with the given cookies.
func signupGet(t *testing.T, srv *Server, path string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	return w
}

func TestSignupPageStates(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		mode      string
		full      bool
		invite    string // "live", "dead", or ""
		noGitHub  bool
		wantCode  int
		wantLoc   string
		wantField bool
		wantBody  []string
	}{
		{name: "open", mode: "open", wantCode: 200, wantField: true},
		{name: "allowlist: GitHub decides, handle after", mode: "allowlist", wantCode: 200},
		{name: "closed", mode: "closed", wantCode: 302, wantLoc: "/login?err=signup_closed"},
		{name: "full", mode: "open", full: true, wantCode: 302, wantLoc: "/login?err=server_full"},
		{name: "closed with a live invite", mode: "closed", invite: "live", wantCode: 200, wantField: true,
			wantBody: []string{"data-signup-invited", "@alice"}},
		{name: "closed with a dead invite", mode: "closed", invite: "dead", wantCode: 302, wantLoc: "/login?err=invite_invalid"},
		{name: "open with a dead invite still signs up", mode: "open", invite: "dead", wantCode: 200, wantField: true},
		{name: "no GitHub sign-in", mode: "open", noGitHub: true, wantCode: 302, wantLoc: "/login"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ts := newInviteTestServer(t, users.GitHubProfile{})
			ts.testAuth().SignupMode = tc.mode
			if tc.full {
				ts.testAuth().SignupUserCap = 1
				ts.WithUserCount(func(context.Context) (int64, error) { return 1, nil })
			}
			if tc.noGitHub {
				ts.ghClient = nil
			}
			var cookies []*http.Cookie
			switch tc.invite {
			case "live":
				cookies = append(cookies, &http.Cookie{Name: inviteCookieName, Value: ts.rawToken})
			case "dead":
				cookies = append(cookies, &http.Cookie{Name: inviteCookieName, Value: "not-a-token"})
			}
			w := signupGet(t, ts.Server, "/signup", cookies...)
			if w.Code != tc.wantCode {
				t.Fatalf("status = %d; want %d; body=%s", w.Code, tc.wantCode, w.Body.String())
			}
			if tc.wantLoc != "" {
				if loc := w.Header().Get("Location"); loc != tc.wantLoc {
					t.Errorf("Location = %q; want %q", loc, tc.wantLoc)
				}
				return
			}
			body := w.Body.String()
			if got := strings.Contains(body, `id="gs-signup-handle"`); got != tc.wantField {
				t.Errorf("handle field shown = %v; want %v", got, tc.wantField)
			}
			if !strings.Contains(body, `action="/auth/github/start"`) {
				t.Error("no Continue with GitHub form")
			}
			for _, s := range tc.wantBody {
				if !strings.Contains(body, s) {
					t.Errorf("body lacks %q", s)
				}
			}
		})
	}
}

// The page's form carries next and the landing visit's campaign tags to
// /auth/github/start, as the login page's GitHub link does.
func TestSignupPageCarriesNextAndCampaign(t *testing.T) {
	t.Parallel()
	ts := newInviteTestServer(t, users.GitHubProfile{})
	ts.testAuth().SignupMode = "open"
	w := signupGet(t, ts.Server, "/signup?next=%2Fjoel%2Fsite&utm_source=bsky")
	body := w.Body.String()
	for _, want := range []string{
		`name="next" value="/joel/site"`,
		`name="utm_source" value="bsky"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("form lacks %s", want)
		}
	}
}

func TestSignupPageRedirectsSignedInUser(t *testing.T) {
	t.Parallel()
	ts := newInviteTestServer(t, users.GitHubProfile{})
	ts.testAuth().SignupMode = "open"
	ts.sessions.Put(context.Background(), "sid-alice", sessions.Session{
		UserULID: ts.inviter.ULID, CSRFToken: "c", ExpiresAt: time.Now().Add(time.Hour),
	})
	w := signupGet(t, ts.Server, "/signup", &http.Cookie{Name: sessions.CookieName, Value: "sid-alice"})
	if w.Code != http.StatusFound || w.Header().Get("Location") != "/alice" {
		t.Fatalf("signed-in /signup = %d %q; want 302 /alice", w.Code, w.Header().Get("Location"))
	}
}

// handleCheck asks the handle check about h and returns the status and the
// fragment's data-handle-state.
func handleCheck(t *testing.T, srv *Server, h string, cookies ...*http.Cookie) (int, string) {
	t.Helper()
	w := signupGet(t, srv, "/signup/handle?handle="+h, cookies...)
	body := w.Body.String()
	const attr = `data-handle-state="`
	i := strings.Index(body, attr)
	if i < 0 {
		return w.Code, ""
	}
	rest := body[i+len(attr):]
	return w.Code, rest[:strings.Index(rest, `"`)]
}

func TestSignupHandleCheckStates(t *testing.T) {
	t.Parallel()
	ts := newInviteTestServer(t, users.GitHubProfile{})
	ts.testAuth().SignupMode = "open"
	ts.WithOrgNamespaces(fakeOrgNamespaces{"acme": true})
	for h, want := range map[string]string{
		"newbie":      "free",
		"NewBie":      "free", // read lowercased
		"alice":       "taken",
		"acme":        "taken", // an org's handle
		"admin":       "reserved",
		"signup":      "reserved",
		"not_valid":   "invalid",
		"a--b":        "invalid",
		"":            "empty",
		"%20alice%20": "taken",
	} {
		code, got := handleCheck(t, ts.Server, h)
		if code != http.StatusOK || got != want {
			t.Errorf("check %q = %d %q; want 200 %q", h, code, got, want)
		}
		// Each check spends from the auth-tier budget; refill it so the
		// table is not cut short by the limit under test below.
		ts.signupCheckLimiter = newIPRateLimiter(time.Now, authBeginPerSecond, authBeginBurst)
	}
}

// The check answers only a visitor who may sign up: anyone in open mode, an
// invite holder otherwise. Everyone else gets a 403 htmx leaves unswapped.
func TestSignupHandleCheckAnswersOnlyPossibleSigners(t *testing.T) {
	t.Parallel()
	ts := newInviteTestServer(t, users.GitHubProfile{}) // closed mode
	if code, st := handleCheck(t, ts.Server, "newbie"); code != http.StatusForbidden || st != "" {
		t.Errorf("closed, no invite: %d %q; want 403 and no answer", code, st)
	}
	if code, st := handleCheck(t, ts.Server, "newbie", &http.Cookie{Name: inviteCookieName, Value: "forged"}); code != http.StatusForbidden || st != "" {
		t.Errorf("closed, forged invite: %d %q; want 403", code, st)
	}
	if code, st := handleCheck(t, ts.Server, "newbie", &http.Cookie{Name: inviteCookieName, Value: ts.rawToken}); code != http.StatusOK || st != "free" {
		t.Errorf("closed, live invite: %d %q; want 200 free", code, st)
	}
	ts.testAuth().SignupMode = "allowlist"
	ts.testAuth().Allowlist = []string{"newbie"}
	if code, _ := handleCheck(t, ts.Server, "newbie"); code != http.StatusForbidden {
		t.Errorf("allowlist, no invite: %d; want 403", code)
	}
	ts.testAuth().SignupMode = "open"
	ts.ghClient = nil
	if code, _ := handleCheck(t, ts.Server, "newbie"); code != http.StatusForbidden {
		t.Errorf("open without GitHub sign-in: %d; want 403", code)
	}
}

// Past the auth tier's burst the check says to wait, without looking.
func TestSignupHandleCheckRateLimited(t *testing.T) {
	t.Parallel()
	ts := newInviteTestServer(t, users.GitHubProfile{})
	ts.testAuth().SignupMode = "open"
	for i := 0; i < authBeginBurst; i++ {
		if _, st := handleCheck(t, ts.Server, "newbie"); st != "free" {
			t.Fatalf("check %d = %q; want free", i, st)
		}
	}
	if code, st := handleCheck(t, ts.Server, "newbie"); code != http.StatusOK || st != "rate_limited" {
		t.Errorf("over the burst: %d %q; want 200 rate_limited", code, st)
	}
}

// fakeOrgNamespaces holds the org handles a test names.
type fakeOrgNamespaces map[string]bool

func (f fakeOrgNamespaces) ByHandle(_ context.Context, h string) (*registry.OrgNamespace, bool) {
	if !f[h] {
		return nil, false
	}
	return &registry.OrgNamespace{Handle: h}, true
}
func (f fakeOrgNamespaces) Add(context.Context, registry.OrgNamespace) error { return nil }
func (f fakeOrgNamespaces) Delete(context.Context, string) error             { return nil }
func (f fakeOrgNamespaces) All(context.Context) []registry.OrgNamespace      { return nil }
func (f fakeOrgNamespaces) SetGitHubOwner(context.Context, string, string, int64) error {
	return nil
}

// The handle prefix shows a domain name only: an IP address or localhost
// would read as part of the handle.
func TestAddressHost(t *testing.T) {
	t.Parallel()
	for host, want := range map[string]string{
		"gitstack.sh":          "gitstack.sh",
		"git.example.com:8443": "git.example.com:8443",
		"127.0.0.1:24555":      "",
		"10.0.0.5":             "",
		"[::1]:8080":           "",
		"localhost:8080":       "",
		"LOCALHOST":            "",
		"":                     "",
	} {
		if got := addressHost(host); got != want {
			t.Errorf("addressHost(%q) = %q, want %q", host, got, want)
		}
	}
}
