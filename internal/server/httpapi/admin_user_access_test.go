package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// The admin access writes the API and the console share
// (admin_user_access.go): their guards, their audit rows, and the recent
// sign-in a browser needs to make them through the API.

func TestAdminSetUserAccessRefusesTheLastAdmin(t *testing.T) {
	t.Parallel()
	srv, _ := newAdminStateSrv(t)
	ctx := context.Background()
	no := false
	// No acting admin to keep (a caller with no account of its own): root
	// is the only admin who can sign in, so demoting or disabling root is
	// refused and root stays an admin.
	for _, c := range []users.AccessChange{{Admin: &no}, {Disabled: boolPtr(true)}} {
		_, err := srv.AdminSetUserAccess(ctx, "", "root", c)
		var refusal *adminstate.UserRefusal
		if !errors.As(err, &refusal) || refusal.Code != adminstate.RefusedLastAdmin {
			t.Fatalf("change %+v: err %v; want %s", c, err, adminstate.RefusedLastAdmin)
		}
	}
	if root, _ := srv.users.ByHandle(ctx, "root"); !root.ActiveAdmin() {
		t.Fatalf("root after the refusals = %+v; want an active admin", root)
	}
}

func TestAdminSetUserAccessRefusesSelf(t *testing.T) {
	t.Parallel()
	srv, _ := newAdminStateSrv(t)
	ctx := context.Background()
	root, _ := srv.users.ByHandle(ctx, "root")
	for _, c := range []users.AccessChange{{Admin: boolPtr(false)}, {Disabled: boolPtr(true)}} {
		_, err := srv.AdminSetUserAccess(ctx, root.ULID, "root", c)
		var refusal *adminstate.UserRefusal
		if !errors.As(err, &refusal) || refusal.Code != adminstate.RefusedSelf {
			t.Fatalf("change %+v: err %v; want %s", c, err, adminstate.RefusedSelf)
		}
	}
}

// An account GITSTACK_ADMIN_ACCOUNTS lists would be promoted again at its
// next sign-in, so removing its admin is refused rather than undone later.
// Disabling it is still allowed.
func TestAdminUserPatchRefusesAConfiguredAdmin(t *testing.T) {
	t.Parallel()
	srv, _ := newAdminStateSrv(t)
	ctx := context.Background()
	bob, _ := srv.users.ByHandle(ctx, "bob")
	if _, err := srv.users.SetAccess(ctx, bob.ULID, users.AccessChange{Admin: boolPtr(true)}); err != nil {
		t.Fatal(err)
	}
	srv.cfg.Auth.AdminULIDs = []string{bob.ULID}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	res := doAuthReq(t, ts, http.MethodPatch, "/api/v1/admin/users/bob", `{"is_admin":false}`, adminToken)
	defer res.Body.Close()
	if res.StatusCode != http.StatusConflict {
		t.Fatalf("demote a configured admin = %d; want 409", res.StatusCode)
	}
	if code := errCode(t, res); code != adminstate.RefusedAdminFromConfig {
		t.Fatalf("code = %q; want %s", code, adminstate.RefusedAdminFromConfig)
	}
	if got, _ := srv.users.ByHandle(ctx, "bob"); !got.IsAdmin {
		t.Fatal("bob lost admin")
	}
	disable := doAuthReq(t, ts, http.MethodPatch, "/api/v1/admin/users/bob", `{"disabled":true}`, adminToken)
	disable.Body.Close()
	if disable.StatusCode != http.StatusOK {
		t.Fatalf("disable a configured admin = %d; want 200", disable.StatusCode)
	}
}

// A browser calling the admin API with its session cookie needs a recent
// sign-in, as the console's forms do; a stale one is refused before any
// change, and a bearer token (gsadmin) is not asked.
func TestAdminUserWritesFromABrowserNeedARecentSignIn(t *testing.T) {
	t.Parallel()
	srv, _ := newAdminStateSrv(t)
	ctx := context.Background()
	root, _ := srv.users.ByHandle(ctx, "root")
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	cookieReq := func(method, path, body, sid string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", "csrf-"+sid)
		req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	put := func(sid string, authed time.Time) {
		srv.sessions.Put(ctx, sid, sessions.Session{UserULID: root.ULID, CSRFToken: "csrf-" + sid, ExpiresAt: time.Now().Add(time.Hour), AuthedAt: authed})
	}
	put("stale", time.Now().Add(-time.Hour))
	put("fresh", time.Now())

	for _, w := range []struct{ method, path, body string }{
		{http.MethodPatch, "/api/v1/admin/users/bob", `{"disabled":true}`},
		{http.MethodPost, "/api/v1/admin/users/bob/logout", ""},
		{http.MethodDelete, "/api/v1/admin/users/bob", ""},
	} {
		res := cookieReq(w.method, w.path, w.body, "stale")
		if res.StatusCode != http.StatusForbidden {
			t.Fatalf("stale %s %s = %d; want 403", w.method, w.path, res.StatusCode)
		}
		if code := errCode(t, res); code != codeReauthRequired {
			t.Fatalf("stale %s %s code = %q; want %s", w.method, w.path, code, codeReauthRequired)
		}
		res.Body.Close()
	}
	if bob, _ := srv.users.ByHandle(ctx, "bob"); bob == nil || bob.Disabled {
		t.Fatalf("bob after the stale writes = %+v; want untouched", bob)
	}
	res := cookieReq(http.MethodPatch, "/api/v1/admin/users/bob", `{"disabled":true}`, "fresh")
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("fresh disable = %d; want 200", res.StatusCode)
	}
	if bob, _ := srv.users.ByHandle(ctx, "bob"); !bob.Disabled {
		t.Fatal("bob not disabled")
	}
}

// Signing a user out everywhere but one session (the acting admin's own
// browser) keeps that one and revokes the rest and every device, audited
// with kept_session.
func TestAdminSignOutUserKeepsOneSession(t *testing.T) {
	t.Parallel()
	srv, _ := newAdminStateSrv(t)
	ctx := context.Background()
	root, _ := srv.users.ByHandle(ctx, "root")
	for _, sid := range []string{"here", "elsewhere"} {
		srv.sessions.Put(ctx, sid, sessions.Session{UserULID: root.ULID, ExpiresAt: time.Now().Add(time.Hour)})
	}
	if err := srv.AdminSignOutUser(ctx, root.ULID, "root", "here"); err != nil {
		t.Fatal(err)
	}
	if _, ok := srv.sessions.Get(context.Background(), "here"); !ok {
		t.Fatal("the kept session was signed out")
	}
	if _, ok := srv.sessions.Get(context.Background(), "elsewhere"); ok {
		t.Fatal("the other session survived")
	}
	if n := len(srv.devices.ByUser(ctx, root.ULID)); n != 0 {
		t.Fatalf("root has %d devices; want 0", n)
	}
	rows, err := adminstate.ListAudit(ctx, srv.adminQueries(), adminstate.AuditFilter{Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 || rows[0].Action != "user.logout" || !strings.Contains(rows[0].Args, `"kept_session":true`) {
		t.Fatalf("audit = %+v; want user.logout with kept_session", rows)
	}
	if err := srv.AdminSignOutUser(ctx, root.ULID, "nobody", ""); !errors.Is(err, adminstate.ErrUserNotFound) {
		t.Fatalf("unknown handle: %v; want ErrUserNotFound", err)
	}
}

// Deleting the only admin who can sign in is refused even when a disabled
// admin exists: a disabled admin does not count, as for SetAccess.
func TestAdminUserDeleteCountsOnlyActiveAdmins(t *testing.T) {
	t.Parallel()
	srv, _ := newAdminStateSrv(t)
	ctx := context.Background()
	root, _ := srv.users.ByHandle(ctx, "root")
	bob, _ := srv.users.ByHandle(ctx, "bob")
	if _, err := srv.users.SetAccess(ctx, bob.ULID, users.AccessChange{Admin: boolPtr(true), Disabled: boolPtr(true)}); err != nil {
		t.Fatal(err)
	}
	if orphan, err := srv.wouldOrphanAdmins(ctx, root); err != nil || !orphan {
		t.Fatalf("delete root beside a disabled admin: orphan %v, %v; want refused", orphan, err)
	}
	bob, _ = srv.users.ByHandle(ctx, "bob")
	if orphan, err := srv.wouldOrphanAdmins(ctx, bob); err != nil || orphan {
		t.Fatalf("delete the disabled admin: orphan %v, %v; want allowed", orphan, err)
	}
	if _, err := srv.users.SetAccess(ctx, bob.ULID, users.AccessChange{Disabled: boolPtr(false)}); err != nil {
		t.Fatal(err)
	}
	if orphan, err := srv.wouldOrphanAdmins(ctx, root); err != nil || orphan {
		t.Fatalf("delete root beside an active admin: orphan %v, %v; want allowed", orphan, err)
	}
}

// A browser signing its own account out everywhere through the API keeps
// itself, as the console does; the account's other sessions go.
func TestAdminUserLogoutFromABrowserKeepsItself(t *testing.T) {
	t.Parallel()
	srv, _ := newAdminStateSrv(t)
	ctx := context.Background()
	root, _ := srv.users.ByHandle(ctx, "root")
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	for _, sid := range []string{"here", "elsewhere"} {
		srv.sessions.Put(ctx, sid, sessions.Session{UserULID: root.ULID, CSRFToken: "csrf-" + sid, ExpiresAt: time.Now().Add(time.Hour), AuthedAt: time.Now()})
	}
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/admin/users/root/logout", nil)
	req.Header.Set("X-CSRF-Token", "csrf-here")
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: "here"})
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("logout = %d; want 200", res.StatusCode)
	}
	if _, ok := srv.sessions.Get(context.Background(), "here"); !ok {
		t.Fatal("the calling browser was signed out")
	}
	if _, ok := srv.sessions.Get(context.Background(), "elsewhere"); ok {
		t.Fatal("root's other session survived")
	}
}

func boolPtr(b bool) *bool { return &b }
