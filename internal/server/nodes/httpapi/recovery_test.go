package httpapinode_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/feedback"
	"github.com/alethi-dev/gitstack/internal/server/httpapi"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/loginlinks"
	"github.com/alethi-dev/gitstack/internal/server/identity/passkeys"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// Admin recovery on a server with no method an account can add
// (docs/design/2026-11-01-sign-in.md, "Recovery login link"): its public
// URL is an IP address, so it has no passkeys, and it has no GitHub sign-in
// or OIDC provider; dev login lets it start, and is no method an account
// holds. A recovery session for an admin, or from a link minted with
// --admin, is shown the settings that give the server a method; anyone
// else is told to ask the admin. Either way the session reaches nothing
// else.
func TestRecoveryOnAServerWithNoMethodToAdd(t *testing.T) {
	const publicURL = "http://10.0.0.5:8080"
	if err := passkeys.Check(publicURL); err == nil {
		t.Fatalf("passkeys on %s; want them off", publicURL)
	}
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	rps := registry.NewPostgresStore(sqlDB)
	sess := sessions.NewStore(nil)
	bus := events.New()
	cfg := &config.Config{Listen: "127.0.0.1:0", RepoRoot: t.TempDir(), CanonicalPublicURL: publicURL, PublicURL: publicURL}
	ds := devices.NewPostgresStore(sqlDB)
	srv, err := httpapi.New(cfg, "", us, rps, sess, ds, bus)
	if err != nil {
		t.Fatal(err)
	}
	srv.WithDevAuth(true)
	links := loginlinks.NewStore(sqlDB)
	srv.WithLoginLinks(links)
	if err := uiserver.RegisterRoutes(srv.Router(), uiserver.Options{
		Users: us, Repos: rps, RepoRoot: cfg.RepoRoot, Sessions: sess, Bus: bus, Devices: ds,
		Feedback:      feedback.NewPostgresStore(sqlDB),
		SignInMethods: srv.SignInMethods,
		ReauthMethods: srv.ReauthMethods,
	}); err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	ctx := context.Background()
	for i, u := range []users.User{
		{Handle: "ada", IsAdmin: true},
		{Handle: "root"},
		{Handle: "rita"},
	} {
		u.ULID = "01HZ" + strings.Repeat(string(rune('A'+i)), 22)
		if err := us.Add(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	// recover uses a link to handle's account and returns the recovery
	// page and the session's cookie.
	recoverAs := func(handle string, admin bool) (string, *http.Cookie) {
		t.Helper()
		u, _ := us.ByHandle(ctx, handle)
		tok, _, err := links.Mint(ctx, u.ULID, admin)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/auth/link", strings.NewReader(url.Values{"token": {tok}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/settings/recover" {
			t.Fatalf("%s: use link: %d to %q", handle, w.Code, w.Header().Get("Location"))
		}
		var cookie *http.Cookie
		for _, c := range w.Result().Cookies() {
			if c.Name == sessions.CookieName && c.MaxAge > 0 {
				cookie = c
			}
		}
		page := get(t, h, "/settings/recover", cookie)
		if page.Code != http.StatusOK {
			t.Fatalf("%s: recovery page: %d", handle, page.Code)
		}
		body, _ := io.ReadAll(page.Body)
		return string(body), cookie
	}

	for _, c := range []struct {
		handle string
		admin  bool
		setup  bool
	}{
		{"ada", false, true},   // an admin
		{"root", true, true},   // a link minted with --admin
		{"rita", false, false}, // anyone else
	} {
		html, cookie := recoverAs(c.handle, c.admin)
		doc := htmltest.Parse(t, html)
		doc.AssertNone(`form[data-passkey-add]`, `[data-add-sign-in]`)
		if c.setup {
			doc.Assert(`[data-recover-setup]`)
			doc.AssertNone(`[data-recover-no-method]`)
			if n := doc.Count(`[data-login-fix]`); n != 4 {
				t.Errorf("%s: %d fixes listed; want 4", c.handle, n)
			}
		} else {
			doc.Assert(`[data-recover-no-method]`)
			doc.AssertNone(`[data-recover-setup]`, `[data-login-fix]`)
		}
		// No settings page to configure a method exists yet, so the
		// session reaches nothing beyond the recovery page, admin or not.
		for _, path := range []string{"/admin", "/settings", "/dashboard"} {
			if w := get(t, h, path, cookie); w.Code != http.StatusFound || w.Header().Get("Location") != "/settings/recover" {
				t.Errorf("%s: GET %s: %d to %q; want the recovery page", c.handle, path, w.Code, w.Header().Get("Location"))
			}
		}
		// --admin has not applied: nothing completed the recovery.
		if u, _ := us.ByHandle(ctx, c.handle); c.handle == "root" && u.IsAdmin {
			t.Error("--admin applied with no method added")
		}
	}
}

// get is a GET through h with cookie.
func get(t *testing.T, h http.Handler, path string, cookie *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}
